"""Tests for server-level OpenTelemetry tracing."""

from __future__ import annotations

from unittest.mock import patch

import pytest
from opentelemetry import trace
from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter
from opentelemetry.trace import Span, SpanKind, Status, StatusCode

import fastmcp
from fastmcp import Client, FastMCP
from fastmcp.exceptions import MCPError, NotFoundError, ToolError
from fastmcp.server import create_proxy
from fastmcp.server.auth import AccessToken
from fastmcp.server.context import reset_transport, set_transport
from fastmcp.server.middleware.middleware import CallNext, Middleware, MiddlewareContext
from fastmcp.tools import ToolResult
from fastmcp.utilities.tests import asgi_client


class TestToolTracing:
    async def test_call_tool_creates_span(self, trace_exporter: InMemorySpanExporter):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        result = await mcp.call_tool("greet", {"name": "World"})
        assert "Hello, World!" in str(result)

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.name == "tools/call greet"
        assert span.kind == SpanKind.SERVER
        assert span.attributes is not None
        # Standard MCP semantic conventions
        assert span.attributes["mcp.method.name"] == "tools/call"
        # gen_ai semantic conventions
        assert span.attributes["gen_ai.tool.name"] == "greet"
        assert span.attributes["gen_ai.operation.name"] == "execute_tool"
        # RPC attributes must NOT be present
        assert "rpc.system" not in span.attributes
        assert "rpc.service" not in span.attributes
        assert "rpc.method" not in span.attributes
        # FastMCP-specific attributes
        assert span.attributes["fastmcp.server.name"] == "test-server"
        assert span.attributes["fastmcp.component.type"] == "tool"
        assert span.attributes["fastmcp.component.key"] == "tool:greet@"

    async def test_call_tool_with_error_sets_status(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def failing_tool() -> str:
            raise ValueError("Something went wrong")

        with pytest.raises(ToolError):
            await mcp.call_tool("failing_tool", {})

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.name == "tools/call failing_tool"
        assert span.status.status_code == StatusCode.ERROR
        assert span.status.description is not None
        assert "Something went wrong" in span.status.description
        assert span.attributes is not None
        assert span.attributes["error.type"] == "tool_error"
        assert len(span.events) > 0  # Exception recorded

    async def test_call_nonexistent_tool_sets_error(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        with pytest.raises(NotFoundError):
            await mcp.call_tool("nonexistent", {})

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.name == "tools/call nonexistent"
        assert span.status.status_code == StatusCode.ERROR
        assert span.attributes is not None
        # NotFoundError is not a ToolError, so uses class name as fallback
        assert span.attributes["error.type"] == "NotFoundError"


class TestToolErrorResultTracing:
    """A tool failure returned as a result marks the span like a raised one."""

    @pytest.mark.parametrize("proxied", [False, True], ids=["direct", "proxied"])
    @pytest.mark.parametrize(
        ("tool_name", "failed"),
        [("succeeds", False), ("raises", True), ("returns_error", True)],
    )
    async def test_server_span_reports_tool_failure(
        self,
        trace_exporter: InMemorySpanExporter,
        proxied: bool,
        tool_name: str,
        failed: bool,
    ):
        backend = FastMCP("backend")

        @backend.tool
        def succeeds() -> str:
            return "fine"

        @backend.tool
        def raises() -> str:
            raise ValueError("boom")

        @backend.tool
        def returns_error() -> ToolResult:
            return ToolResult(content="boom", is_error=True)

        server = create_proxy(backend, name="gateway") if proxied else backend

        async with Client(server) as client:
            trace_exporter.clear()
            result = await client.call_tool_mcp(tool_name, {})

        assert result.is_error is failed
        spans = [
            span
            for span in trace_exporter.get_finished_spans()
            if span.kind == SpanKind.SERVER
            and span.attributes is not None
            and span.attributes["mcp.method.name"] == "tools/call"
        ]
        assert len(spans) == (2 if proxied else 1)
        for span in spans:
            assert span.attributes is not None
            raised_here = tool_name == "raises" and (
                span.attributes["fastmcp.server.name"] == "backend"
            )
            expected_status = StatusCode.ERROR if failed else StatusCode.UNSET
            assert span.status.status_code == expected_status
            assert span.attributes.get("error.type") == (
                "tool_error" if failed else None
            )
            # A returned failure has no exception to record; a raised one is
            # still recorded exactly once, on the server where it was raised.
            assert len(span.events) == (1 if raised_here else 0)

    async def test_in_process_call_reports_returned_failure(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool
        def returns_error() -> ToolResult:
            return ToolResult(content="boom", is_error=True)

        await mcp.call_tool("returns_error")

        (span,) = trace_exporter.get_finished_spans()
        assert span.status.status_code == StatusCode.ERROR
        assert span.attributes is not None
        assert span.attributes["error.type"] == "tool_error"

    async def test_returned_failure_keeps_details_set_by_the_tool(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool
        def returns_error() -> ToolResult:
            span = trace.get_current_span()
            span.set_attributes({"error.type": "db_timeout"})
            span.set_status(Status(StatusCode.ERROR, "database unavailable"))
            return ToolResult(content="boom", is_error=True)

        await mcp.call_tool("returns_error")

        (span,) = trace_exporter.get_finished_spans()
        assert span.status.description == "database unavailable"
        assert span.attributes is not None
        assert span.attributes["error.type"] == "db_timeout"

    @pytest.mark.parametrize(
        ("behaviour", "client_error"),
        [("retries", False), ("recovers", False), ("rejects", True)],
    )
    async def test_server_span_follows_the_result_middleware_returns(
        self,
        trace_exporter: InMemorySpanExporter,
        behaviour: str,
        client_error: bool,
    ):
        mcp = FastMCP("test-server")
        attempts: list[None] = []

        @mcp.tool
        def flaky() -> ToolResult:
            attempts.append(None)
            return ToolResult(
                content="x",
                is_error=behaviour != "rejects" and len(attempts) == 1,
            )

        class ChangeOutcome(Middleware):
            async def on_call_tool(self, context: MiddlewareContext, call_next):
                if behaviour == "rejects":
                    return ToolResult(content="denied", is_error=True)
                result = await call_next(context)
                if behaviour == "recovers":
                    return ToolResult(content="recovered")
                return await call_next(context) if result.is_error else result

        mcp.add_middleware(ChangeOutcome())

        async with Client(mcp) as client:
            trace_exporter.clear()
            result = await client.call_tool_mcp("flaky", {})

        assert result.is_error is client_error
        (span,) = [
            span
            for span in trace_exporter.get_finished_spans()
            if span.kind == SpanKind.SERVER
            and span.attributes is not None
            and span.attributes["mcp.method.name"] == "tools/call"
        ]
        expected = StatusCode.ERROR if client_error else StatusCode.UNSET
        assert span.status.status_code == expected


class TestResourceTracing:
    async def test_read_resource_creates_span(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.resource("config://app")
        def get_config() -> str:
            return "app_config_data"

        result = await mcp.read_resource("config://app")
        assert "app_config_data" in str(result)

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.name == "resources/read"
        assert span.kind == SpanKind.SERVER
        assert span.attributes is not None
        # Standard MCP semantic conventions
        assert span.attributes["mcp.method.name"] == "resources/read"
        assert span.attributes["mcp.resource.uri"] == "config://app"
        # RPC attributes must NOT be present
        assert "rpc.system" not in span.attributes
        assert "rpc.service" not in span.attributes
        assert "rpc.method" not in span.attributes
        # FastMCP-specific attributes
        assert span.attributes["fastmcp.server.name"] == "test-server"
        assert span.attributes["fastmcp.component.type"] == "resource"
        assert span.attributes["fastmcp.component.key"] == "resource:config://app@"

    async def test_read_resource_template_creates_span(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.resource("users://{user_id}/profile")
        def get_user_profile(user_id: str) -> str:
            return f"profile for {user_id}"

        result = await mcp.read_resource("users://123/profile")
        assert "profile for 123" in str(result)

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.name == "resources/read"
        assert span.kind == SpanKind.SERVER
        assert span.attributes is not None
        # Standard MCP semantic conventions
        assert span.attributes["mcp.method.name"] == "resources/read"
        assert span.attributes["mcp.resource.uri"] == "users://123/profile"
        # RPC attributes must NOT be present
        assert "rpc.system" not in span.attributes
        assert "rpc.method" not in span.attributes
        # Template component type is set by get_span_attributes
        assert span.attributes["fastmcp.component.type"] == "resource_template"
        assert (
            span.attributes["fastmcp.component.key"]
            == "template:users://{user_id}/profile@"
        )

    async def test_read_nonexistent_resource_sets_error(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        with pytest.raises(NotFoundError):
            await mcp.read_resource("nonexistent://resource")

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.name == "resources/read"
        assert span.status.status_code == StatusCode.ERROR


class TestPromptTracing:
    async def test_render_prompt_creates_span(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.prompt()
        def greeting(name: str) -> str:
            return f"Hello, {name}!"

        result = await mcp.render_prompt("greeting", {"name": "World"})
        assert "Hello, World!" in str(result)

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.name == "prompts/get greeting"
        assert span.kind == SpanKind.SERVER
        assert span.attributes is not None
        # Standard MCP semantic conventions
        assert span.attributes["mcp.method.name"] == "prompts/get"
        # gen_ai semantic conventions
        assert span.attributes["gen_ai.prompt.name"] == "greeting"
        assert "gen_ai.operation.name" not in span.attributes
        # RPC attributes must NOT be present
        assert "rpc.system" not in span.attributes
        assert "rpc.service" not in span.attributes
        assert "rpc.method" not in span.attributes
        # FastMCP-specific attributes
        assert span.attributes["fastmcp.server.name"] == "test-server"
        assert span.attributes["fastmcp.component.type"] == "prompt"
        assert span.attributes["fastmcp.component.key"] == "prompt:greeting@"

    async def test_render_nonexistent_prompt_sets_error(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        with pytest.raises(NotFoundError):
            await mcp.render_prompt("nonexistent", {})

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.name == "prompts/get nonexistent"
        assert span.status.status_code == StatusCode.ERROR


class TestAuthAttributesOnSpans:
    async def test_tool_span_includes_auth_attributes_when_authenticated(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        test_token = AccessToken(
            token="test-token",
            client_id="test-client-123",
            scopes=["read", "write"],
        )

        with patch(
            "fastmcp.server.dependencies.get_access_token", return_value=test_token
        ):
            await mcp.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.attributes is not None
        assert span.attributes["enduser.id"] == "test-client-123"
        assert span.attributes["enduser.scope"] == "read write"

    async def test_resource_span_includes_auth_attributes_when_authenticated(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.resource("config://app")
        def get_config() -> str:
            return "config_data"

        test_token = AccessToken(
            token="test-token",
            client_id="user-456",
            scopes=["config:read"],
        )

        with patch(
            "fastmcp.server.dependencies.get_access_token", return_value=test_token
        ):
            await mcp.read_resource("config://app")

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.attributes is not None
        assert span.attributes["enduser.id"] == "user-456"
        assert span.attributes["enduser.scope"] == "config:read"

    async def test_prompt_span_includes_auth_attributes_when_authenticated(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.prompt()
        def greeting(name: str) -> str:
            return f"Hello, {name}!"

        test_token = AccessToken(
            token="test-token",
            client_id="prompt-user",
            scopes=["prompts"],
        )

        with patch(
            "fastmcp.server.dependencies.get_access_token", return_value=test_token
        ):
            await mcp.render_prompt("greeting", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.attributes is not None
        assert span.attributes["enduser.id"] == "prompt-user"
        assert span.attributes["enduser.scope"] == "prompts"

    async def test_span_omits_auth_attributes_when_not_authenticated(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        # No mock - get_access_token returns None by default (no auth context)
        await mcp.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.attributes is not None
        # Auth attributes should not be present
        assert "enduser.id" not in span.attributes
        assert "enduser.scope" not in span.attributes

    async def test_span_omits_scope_when_no_scopes(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        test_token = AccessToken(
            token="test-token",
            client_id="client-no-scopes",
            scopes=[],  # Empty scopes
        )

        with patch(
            "fastmcp.server.dependencies.get_access_token", return_value=test_token
        ):
            await mcp.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1

        span = spans[0]
        assert span.attributes is not None
        assert span.attributes["enduser.id"] == "client-no-scopes"
        # Scope attribute should not be present when scopes list is empty
        assert "enduser.scope" not in span.attributes


class TestSingleServerSpan:
    """Full-dispatch tests guarding against duplicate SERVER spans.

    The SDK seeds its own `OpenTelemetryMiddleware` into every lowlevel server,
    which would emit a second SERVER span per request alongside FastMCP's. These
    tests exercise the real request path (through a `Client`) so a regression
    that re-enables the SDK middleware would surface as an extra SERVER span.
    Note the in-process `mcp.call_tool` tests above bypass the dispatcher and so
    cannot catch this.
    """

    async def test_tool_call_emits_single_server_span(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        async with Client(mcp) as client:
            await client.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        # Exactly one SERVER span for the tools/call request. Match by method name
        # (not just the "tools/call greet" name) so a seam-level span accidentally
        # opened for this high-level method — which would be named "tools/call" —
        # is also counted and would trip the assertion.
        tool_call_server_spans = [
            s
            for s in spans
            if s.kind == SpanKind.SERVER
            and s.attributes is not None
            and s.attributes.get("mcp.method.name") == "tools/call"
        ]
        assert len(tool_call_server_spans) == 1
        span = tool_call_server_spans[0]
        assert span.name == "tools/call greet"
        # The single span carries the rich component attributes that the
        # high-level path enriches the seam span with (attribute parity: the
        # enrichment must not lose the component context by opening a second
        # span or by leaving the seam span bare).
        assert span.attributes is not None
        assert span.attributes["fastmcp.component.key"] == "tool:greet@"
        assert span.attributes["gen_ai.tool.name"] == "greet"
        assert span.attributes["fastmcp.component.type"] == "tool"

    async def test_server_span_shares_client_trace(
        self, trace_exporter: InMemorySpanExporter
    ):
        """FastMCP extracts inbound W3C trace context from `_meta`, so the single
        SERVER span must still join the client's distributed trace."""
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        async with Client(mcp) as client:
            await client.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        server_span = next(
            s
            for s in spans
            if s.kind == SpanKind.SERVER and s.name == "tools/call greet"
        )
        client_span = next(
            s
            for s in spans
            if s.kind == SpanKind.CLIENT and s.name == "MCP send tools/call greet"
        )
        assert server_span.context is not None
        assert client_span.context is not None
        assert server_span.context.trace_id == client_span.context.trace_id
        assert server_span.parent is not None


class TestSeamServerSpan:
    """SERVER spans for methods outside the high-level tool/resource/prompt path.

    FastMCP's rich SERVER spans are created deep in the high-level path, so
    methods like `logging/setLevel`, `tasks/*`, `ping`, and `initialize` — which
    never reach that code — would have no span at all once the SDK's
    `OpenTelemetryMiddleware` is removed. The FastMCP middleware seam
    (`FastMCPServerMiddleware`) emits a span for exactly those methods, so every
    request method carries a SERVER span again.
    """

    async def test_set_logging_level_emits_seam_span(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        # `logging/setLevel` was dropped from the modern protocol version
        # (SEP-2577), so exercising it needs the older protocol.
        async with Client(mcp, mode="legacy") as client:
            await client.set_logging_level("info")

        spans = trace_exporter.get_finished_spans()
        seam_spans = [
            s
            for s in spans
            if s.kind == SpanKind.SERVER and s.name == "logging/setLevel"
        ]
        assert len(seam_spans) == 1
        span = seam_spans[0]
        assert span.attributes is not None
        assert span.attributes["mcp.method.name"] == "logging/setLevel"
        assert span.attributes["fastmcp.server.name"] == "test-server"

    async def test_seam_method_emits_single_server_span(
        self, trace_exporter: InMemorySpanExporter
    ):
        """A seam-spanned method must produce exactly one SERVER span, not two."""
        mcp = FastMCP("test-server")

        # `logging/setLevel` only exists on the older protocol; see the pin
        # note in `test_set_logging_level_emits_seam_span` above.
        async with Client(mcp, mode="legacy") as client:
            await client.set_logging_level("info")

        spans = trace_exporter.get_finished_spans()
        set_level_server_spans = [
            s
            for s in spans
            if s.kind == SpanKind.SERVER
            and s.attributes is not None
            and s.attributes.get("mcp.method.name") == "logging/setLevel"
        ]
        assert len(set_level_server_spans) == 1


class TestFailurePathServerSpan:
    """A tools/call rejected before the high-level handler must still be traced.

    The rich SERVER span for tools/call is created deep in the high-level path,
    after FastMCP middleware runs. A request rejected *before* that point (a
    raising middleware, a not-found tool) never reaches it, so without the seam
    span such failures would produce no SERVER span at all — the failure-path
    observability regression this guards against. The seam span opened by
    `FastMCPServerMiddleware` wraps the whole request, so every tools/call
    carries a SERVER span with `mcp.method.name=tools/call`, and an exception
    that propagates past the handler marks that span's status as an error.
    """

    async def test_middleware_error_before_handler_emits_error_span(
        self, trace_exporter: InMemorySpanExporter
    ):
        """An unexpected error raised in FastMCP middleware, before the
        high-level path, propagates to the seam span, which records it as an
        error — where previously this method produced no SERVER span at all."""

        class RaisingMiddleware(Middleware):
            async def on_call_tool(
                self,
                context: MiddlewareContext,
                call_next: CallNext,
            ):
                raise RuntimeError("rejected before handler")

        mcp = FastMCP("test-server", middleware=[RaisingMiddleware()])

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        async with Client(mcp) as client:
            with pytest.raises(Exception):
                await client.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        tool_call_server_spans = [
            s
            for s in spans
            if s.kind == SpanKind.SERVER
            and s.attributes is not None
            and s.attributes.get("mcp.method.name") == "tools/call"
        ]
        assert len(tool_call_server_spans) == 1
        span = tool_call_server_spans[0]
        assert span.status.status_code == StatusCode.ERROR
        assert span.attributes is not None
        assert span.attributes["mcp.method.name"] == "tools/call"
        assert span.attributes["error.type"] == "RuntimeError"
        assert len(span.events) > 0  # exception recorded

    async def test_tool_visible_rejection_before_handler_still_spans(
        self, trace_exporter: InMemorySpanExporter
    ):
        """A tool-visible error raised in middleware is returned as an error
        result (correct MCP semantics, so the span status is unset), but the
        seam span still guarantees exactly one SERVER span for the tools/call —
        the request is no longer invisible to tracing."""

        class RejectingMiddleware(Middleware):
            async def on_call_tool(
                self,
                context: MiddlewareContext,
                call_next: CallNext,
            ):
                raise ToolError("rejected before handler")

        mcp = FastMCP("test-server", middleware=[RejectingMiddleware()])

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        async with Client(mcp) as client:
            with pytest.raises(ToolError):
                await client.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        tool_call_server_spans = [
            s
            for s in spans
            if s.kind == SpanKind.SERVER
            and s.attributes is not None
            and s.attributes.get("mcp.method.name") == "tools/call"
        ]
        assert len(tool_call_server_spans) == 1
        assert (
            tool_call_server_spans[0].attributes is not None
            and tool_call_server_spans[0].attributes["mcp.method.name"] == "tools/call"
        )


class TestTelemetryEnabledByDefault:
    """Instrumentation is on by default and controllable via the off-switch.

    FastMCP uses only the OpenTelemetry API, so spans are created unconditionally
    and light up when an SDK is configured. `FASTMCP_TELEMETRY_MODE=off`
    (`fastmcp.settings.telemetry_mode`) turns span creation off entirely, so no
    FastMCP spans are exported even with an SDK configured.
    """

    async def test_spans_fire_by_default(self, trace_exporter: InMemorySpanExporter):
        """No opt-in required: a tool call produces a span out of the box."""
        assert fastmcp.settings.telemetry_mode == "native"

        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        await mcp.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 1
        assert spans[0].name == "tools/call greet"

    async def test_off_switch_suppresses_spans(
        self,
        trace_exporter: InMemorySpanExporter,
        monkeypatch: pytest.MonkeyPatch,
    ):
        """With telemetry disabled, no spans are created even with an SDK
        configured (the exporter fixture installs one)."""
        monkeypatch.setattr(fastmcp.settings, "telemetry_mode", "off")

        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        result = await mcp.call_tool("greet", {"name": "World"})
        assert "Hello, World!" in str(result)

        spans = trace_exporter.get_finished_spans()
        assert len(spans) == 0

    async def test_off_switch_suppresses_spans_via_client(
        self,
        trace_exporter: InMemorySpanExporter,
        monkeypatch: pytest.MonkeyPatch,
    ):
        """The off-switch suppresses every FastMCP span on the full request path
        (seam SERVER span and FastMCP CLIENT span alike).

        The SDK's own low-level `mcp-python-sdk` CLIENT spans ("MCP send ...")
        are governed by the user's OpenTelemetry SDK, not FastMCP's off-switch,
        so they may still appear — the assertion filters them out.
        """
        monkeypatch.setattr(fastmcp.settings, "telemetry_mode", "off")

        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        async with Client(mcp) as client:
            await client.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        fastmcp_spans = [
            s
            for s in spans
            if s.instrumentation_scope is not None
            and s.instrumentation_scope.name == "fastmcp"
        ]
        assert fastmcp_spans == []
        # In particular, no FastMCP SERVER span (FastMCP owns all SERVER spans).
        assert [s for s in spans if s.kind == SpanKind.SERVER] == []

    async def test_off_switch_leaves_enclosing_span_current(
        self,
        trace_exporter: InMemorySpanExporter,
        monkeypatch: pytest.MonkeyPatch,
    ):
        """Disabling telemetry must be a transparent pass-through.

        The stock OpenTelemetry `NoOpTracer.start_as_current_span` attaches a
        `NonRecordingSpan` as the current span, which would hijack the trace
        context from an enclosing application span. With FastMCP's off-switch,
        `trace.get_current_span()` inside a handler must still return the
        caller's enclosing span, and attributes written there must land on it.
        """
        monkeypatch.setattr(fastmcp.settings, "telemetry_mode", "off")

        tracer = trace.get_tracer("test-enclosing")
        captured: dict[str, Span] = {}

        mcp = FastMCP("test-server")

        @mcp.tool()
        def annotate() -> str:
            current = trace.get_current_span()
            captured["current"] = current
            current.set_attribute("tool.touched", True)
            return "ok"

        with tracer.start_as_current_span("enclosing-app-span") as enclosing:
            await mcp.call_tool("annotate", {})
            # The tool ran with the enclosing span still current — FastMCP did
            # not attach a replacement (non-recording) span.
            assert captured["current"] is enclosing
            assert enclosing.is_recording()

        spans = trace_exporter.get_finished_spans()
        app_spans = [s for s in spans if s.name == "enclosing-app-span"]
        assert len(app_spans) == 1
        assert app_spans[0].attributes is not None
        assert app_spans[0].attributes["tool.touched"] is True
        # No FastMCP spans were exported.
        fastmcp_spans = [
            s
            for s in spans
            if s.instrumentation_scope is not None
            and s.instrumentation_scope.name == "fastmcp"
        ]
        assert fastmcp_spans == []


class TestProtocolVersionAttribute:
    """The SERVER span carries `mcp.protocol.version`, matching the SDK.

    FastMCP drops the SDK's `OpenTelemetryMiddleware` to avoid a duplicate SERVER
    span, so it re-emits the SDK's `mcp.protocol.version` attribute on its own
    span for parity.
    """

    async def test_tool_call_span_has_protocol_version(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        async with Client(mcp) as client:
            await client.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        server_span = next(
            s
            for s in spans
            if s.kind == SpanKind.SERVER
            and s.attributes is not None
            and s.attributes.get("mcp.method.name") == "tools/call"
        )
        assert server_span.attributes is not None
        version = server_span.attributes.get("mcp.protocol.version")
        assert isinstance(version, str)
        assert version

    async def test_seam_span_has_protocol_version(
        self, trace_exporter: InMemorySpanExporter
    ):
        """Seam-only methods (never reaching the high-level path) also carry the
        protocol version.

        Pinned to legacy: `logging/setLevel` is a handshake-era seam method the
        modern (2026-07-28) protocol drops, so the span exists only on legacy.
        """
        mcp = FastMCP("test-server")

        async with Client(mcp, mode="legacy") as client:
            await client.set_logging_level("info")

        spans = trace_exporter.get_finished_spans()
        seam_span = next(
            s
            for s in spans
            if s.kind == SpanKind.SERVER and s.name == "logging/setLevel"
        )
        assert seam_span.attributes is not None
        version = seam_span.attributes.get("mcp.protocol.version")
        assert isinstance(version, str)
        assert version

    async def test_server_span_has_jsonrpc_request_id(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        async with Client(mcp) as client:
            await client.call_tool("greet", {"name": "World"})

        spans = trace_exporter.get_finished_spans()
        server_span = next(
            s
            for s in spans
            if s.kind == SpanKind.SERVER and s.name == "tools/call greet"
        )
        sdk_span = next(s for s in spans if s.name == "MCP send tools/call greet")
        assert server_span.attributes is not None
        assert sdk_span.attributes is not None
        assert (
            server_span.attributes["jsonrpc.request.id"]
            == sdk_span.attributes["jsonrpc.request.id"]
        )

    async def test_server_span_has_http_network_attributes(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        async with asgi_client(mcp) as client:
            await client.call_tool("greet", {"name": "World"})

        server_span = next(
            s
            for s in trace_exporter.get_finished_spans()
            if s.kind == SpanKind.SERVER and s.name == "tools/call greet"
        )
        assert server_span.attributes is not None
        assert server_span.attributes["network.transport"] == "tcp"
        assert server_span.attributes["network.protocol.name"] == "http"
        assert server_span.attributes["network.protocol.version"] == "1.1"

    async def test_server_span_has_stdio_network_transport(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        token = set_transport("stdio")
        try:
            async with Client(mcp) as client:
                await client.call_tool("greet", {"name": "World"})
        finally:
            reset_transport(token)

        server_span = next(
            s
            for s in trace_exporter.get_finished_spans()
            if s.kind == SpanKind.SERVER and s.name == "tools/call greet"
        )
        assert server_span.attributes is not None
        assert server_span.attributes["network.transport"] == "pipe"
        assert "network.protocol.name" not in server_span.attributes

    async def test_in_memory_server_span_has_no_network_attributes(
        self, trace_exporter: InMemorySpanExporter
    ):
        mcp = FastMCP("test-server")

        @mcp.tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        async with Client(mcp) as client:
            await client.call_tool("greet", {"name": "World"})

        server_span = next(
            s
            for s in trace_exporter.get_finished_spans()
            if s.kind == SpanKind.SERVER and s.name == "tools/call greet"
        )
        assert server_span.attributes is not None
        assert "network.transport" not in server_span.attributes

    async def test_jsonrpc_error_reports_error_code(
        self, trace_exporter: InMemorySpanExporter
    ):
        """A JSON-RPC error sets `error.type` and `rpc.response.status_code` to
        the error code, not the exception class name."""
        mcp = FastMCP("test-server")

        async with Client(mcp) as client:
            with pytest.raises(MCPError) as caught:
                await client.read_resource("missing://x")

        code = str(caught.value.error.code)
        server_span = next(
            s
            for s in trace_exporter.get_finished_spans()
            if s.kind == SpanKind.SERVER and s.name == "resources/read"
        )
        assert server_span.status.status_code == StatusCode.ERROR
        assert server_span.attributes is not None
        assert server_span.attributes["error.type"] == code
        assert server_span.attributes["rpc.response.status_code"] == code

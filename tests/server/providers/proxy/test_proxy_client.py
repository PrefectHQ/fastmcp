from dataclasses import dataclass
from typing import Any, cast

import anyio
import pytest
from anyio import create_task_group
from mcp import CreateMessageResult
from mcp.shared.subscriptions import ToolsListChanged
from mcp_types import (
    ElicitRequestFormParams,
    ElicitRequestURLParams,
    ImageContent,
    LoggingLevel,
    ModelHint,
    ModelPreferences,
    Root,
    SamplingCapability,
    SamplingToolsCapability,
    TextContent,
    Tool,
    ToolChoice,
)
from pydantic import BaseModel, Field

from fastmcp import Client, Context, FastMCP
from fastmcp.resources import ResourceResult
from fastmcp.client.elicitation import ElicitRequestParams, ElicitResult
from fastmcp.client.logging import LogMessage
from fastmcp.client.sampling import RequestContext, SamplingMessage, SamplingParams
from fastmcp.exceptions import ToolError
from fastmcp.server import create_proxy
from fastmcp.server.elicitation import AcceptedElicitation
from fastmcp.server.providers.proxy import (
    ProxyClient,
    _create_client_factory,
    default_proxy_elicitation_handler,
)


class TestProxyClientEraDefault:
    """`ProxyClient` pins the handshake era independently of `Client`'s default.

    `fastmcp.Client` defaults to `mode="auto"` (negotiate the newest mutual era),
    but a proxy backend forwards the initialize handshake and server-initiated
    push features (sampling / elicitation / roots / logging), which live only on
    the handshake era. So `ProxyClient` must default to `"legacy"` regardless of
    what `Client` defaults to — flipping the general client default must never
    change proxy behavior.
    """

    def test_client_default_is_auto(self):
        mcp = FastMCP("Backend")
        assert Client(mcp).mode == "auto"

    def test_proxy_client_defaults_to_legacy(self):
        mcp = FastMCP("Backend")
        assert ProxyClient(mcp).mode == "legacy"

    def test_proxy_client_can_opt_into_auto(self):
        """The legacy default is an override-able floor, not a hard pin."""
        mcp = FastMCP("Backend")
        assert ProxyClient(mcp, mode="auto").mode == "auto"

    def test_create_proxy_backend_defaults_to_legacy(self):
        """The backend client `create_proxy` builds is legacy by default too."""
        mcp = FastMCP("Backend")
        factory = _create_client_factory(mcp)
        assert cast(Client, factory()).mode == "legacy"

    def test_create_proxy_backend_honors_explicit_mode(self):
        mcp = FastMCP("Backend")
        factory = _create_client_factory(mcp, mode="auto")
        assert cast(Client, factory()).mode == "auto"


async def _backend_list_roots(context: Context) -> list[Root]:
    """Issue a handshake-era `roots/list` from a backend server.

    `Context` has no `list_roots()`: server-initiated requests are not part of
    FastMCP's server API. These helpers reach the SDK session directly to stand
    in for a legacy upstream, which is the only thing the proxy relay forwards.
    """
    result = await context.session.list_roots()  # ty: ignore[deprecated]
    return result.roots


async def _backend_sample(context: Context) -> str:
    """Issue a handshake-era `sampling/createMessage` from a backend server."""
    result = await context.session.create_message(  # ty: ignore[deprecated]
        messages=[
            SamplingMessage(
                role="user", content=TextContent(type="text", text="Hello, world!")
            )
        ],
        system_prompt="You love FastMCP",
        include_context="thisServer",
        temperature=0.5,
        max_tokens=100,
        stop_sequences=["STOP"],
        metadata={"trace": "abc"},
        model_preferences=ModelPreferences(hints=[ModelHint(name="gpt-4o")]),
        related_request_id=context.origin_request_id,
    )
    return result.content.text if isinstance(result.content, TextContent) else ""


SAMPLING_WITH_TOOLS = SamplingCapability(tools=SamplingToolsCapability())


async def _backend_sample_with_tools(context: Context) -> str:
    """Issue a handshake-era `sampling/createMessage` that offers the model a tool."""
    await context.session.create_message(  # ty: ignore[deprecated]
        messages=[
            SamplingMessage(
                role="user", content=TextContent(type="text", text="Weather in Boston?")
            )
        ],
        max_tokens=100,
        tools=[Tool(name="get_weather", input_schema={"type": "object"})],
        tool_choice=ToolChoice(mode="required"),
        related_request_id=context.origin_request_id,
    )
    return "sampled"


async def _backend_sample_result(context: Context) -> dict[str, Any]:
    """Issue a handshake-era `sampling/createMessage` and return the whole result."""
    result = await context.session.create_message(  # ty: ignore[deprecated]
        messages=[
            SamplingMessage(role="user", content=TextContent(type="text", text="Hi"))
        ],
        max_tokens=100,
        related_request_id=context.origin_request_id,
    )
    return result.model_dump(mode="json", by_alias=True, exclude_none=True)


@pytest.fixture
def fastmcp_server():
    mcp = FastMCP("TestServer")

    @mcp.tool(tags={"echo"})
    def echo(message: str) -> str:
        return f"echo: {message}"

    @mcp.tool
    async def list_roots(context: Context) -> list[str]:
        return [str(r.uri) for r in await _backend_list_roots(context)]

    @mcp.tool
    async def sampling(
        context: Context,
    ) -> str:
        return await _backend_sample(context)

    @mcp.tool
    async def sampling_with_tools(context: Context) -> str:
        return await _backend_sample_with_tools(context)

    @mcp.tool
    async def sampling_result(context: Context) -> dict[str, Any]:
        return await _backend_sample_result(context)

    @dataclass
    class Person:
        name: str

    @mcp.tool
    async def elicit(context: Context) -> str:
        result = await context.elicit(
            message="What is your name?",
            response_type=Person,
        )

        if result.action == "accept":
            assert isinstance(result, AcceptedElicitation)
            assert isinstance(result.data, Person)
            return f"Hello, {result.data.name}!"
        else:
            return "No name provided."

    @mcp.tool
    async def elicit_url(context: Context) -> str:
        # Handshake-era URL-mode elicitation, sent through the SDK session.
        result = await context.session.elicit_url(
            message="Sign in to continue",
            url="https://example.com/oauth/start",
            elicitation_id="elicit-1",
            related_request_id=context.origin_request_id,
        )
        return result.action

    @mcp.tool
    async def log(
        message: str, level: LoggingLevel, logger: str, context: Context
    ) -> None:
        await context.log(message=message, level=level, logger_name=logger)

    @mcp.tool
    async def log_raw(data: Any, context: Context) -> None:
        # Unlike `context.log`, this sends the payload as-is, the way an MCP
        # server that is not built on FastMCP would.
        await context.session.send_log_message(  # ty: ignore[deprecated]
            level="info",
            data=data,
            logger="raw",
            related_request_id=context.origin_request_id,
        )

    @mcp.tool
    async def report_progress(context: Context) -> int:
        for i in range(3):
            await context.report_progress(
                progress=i + 1,
                total=3,
                message=f"{(i + 1) / 3 * 100:.2f}% complete",
            )
        return 100

    @mcp.tool
    async def hide_echo(context: Context) -> None:
        await context.disable_components(names={"echo"})

    return mcp


@pytest.fixture
async def proxy_server(fastmcp_server: FastMCP):
    """
    A proxy server that forwards interactions with the proxy client to the given fastmcp server.

    `ProxyClient(fastmcp_server)` defaults to `mode="legacy"` (see
    `TestProxyClientEraDefault` above — a directly-constructed `ProxyClient`
    always pins the handshake era, independent of `create_proxy`'s era
    mirroring). Tests below that exercise a handshake-only feature (roots /
    sampling / elicitation push, logging, progress) pin their front `Client`
    to `mode="legacy"` too: the modern era has no back-channel for
    server-initiated requests at all, so these forwarding paths cannot exist
    there.
    """
    return create_proxy(ProxyClient(fastmcp_server))


class TestProxyClient:
    async def test_forward_tool_meta(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards the `echo` tool meta.
        """
        async with Client(proxy_server) as client:
            tools = await client.list_tools()
            echo_tool = next(t for t in tools if t.name == "echo")
            assert echo_tool.meta == {"fastmcp": {"tags": ["echo"]}}

    async def test_forward_error_response(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards an error response.
        """
        async with Client(proxy_server, mode="legacy") as client:
            with pytest.raises(ToolError, match="Elicitation not supported"):
                await client.call_tool("elicit", {})

    async def test_forward_list_roots_request(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards the `list_roots` request.
        """
        roots_handler_called = False

        async def roots_handler(ctx: RequestContext):
            nonlocal roots_handler_called
            roots_handler_called = True
            return []

        async with Client(proxy_server, mode="legacy", roots=roots_handler) as client:
            await client.call_tool("list_roots", {})

        assert roots_handler_called

    async def test_forward_list_roots_response(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards the `list_roots` response.
        """
        async with Client(
            proxy_server, mode="legacy", roots=["file://x/y/z"]
        ) as client:
            result = await client.call_tool("list_roots", {})
            assert result.data == ["file://x/y/z"]

    async def test_forward_sampling_request(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards the `sampling` request.
        """
        sampling_handler_called = False

        def sampling_handler(
            messages: list[SamplingMessage],
            params: SamplingParams,
            ctx: RequestContext,
        ) -> str:
            nonlocal sampling_handler_called
            sampling_handler_called = True
            assert messages == [
                SamplingMessage(
                    role="user",
                    content=TextContent(type="text", text="Hello, world!"),
                )
            ]
            assert params.system_prompt == "You love FastMCP"
            assert params.include_context == "thisServer"
            assert params.temperature == 0.5
            assert params.max_tokens == 100
            assert params.stop_sequences == ["STOP"]
            assert params.metadata == {"trace": "abc"}
            assert params.model_preferences == ModelPreferences(
                hints=[ModelHint(name="gpt-4o")]
            )
            return ""

        async with Client(
            proxy_server, mode="legacy", sampling_handler=sampling_handler
        ) as client:
            await client.call_tool("sampling", {})

        assert sampling_handler_called

    async def test_forward_sampling_response(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards the `sampling` response.
        """
        async with Client(
            proxy_server, mode="legacy", sampling_handler=lambda *args: "I love FastMCP"
        ) as client:
            result = await client.call_tool("sampling", {})
            assert result.data == "I love FastMCP"

    async def test_forward_sampling_request_with_tools(self, fastmcp_server: FastMCP):
        """
        Test that a proxy opted into sampling tools forwards the backend's tools.
        """
        received: list[SamplingParams] = []

        def sampling_handler(
            messages: list[SamplingMessage],
            params: SamplingParams,
            ctx: RequestContext,
        ) -> str:
            received.append(params)
            return ""

        proxy = create_proxy(
            ProxyClient(fastmcp_server, sampling_capabilities=SAMPLING_WITH_TOOLS)
        )
        async with Client(
            proxy,
            mode="legacy",
            sampling_handler=sampling_handler,
            sampling_capabilities=SAMPLING_WITH_TOOLS,
        ) as client:
            result = await client.call_tool("sampling_with_tools", {})
            assert result.data == "sampled"

        assert len(received) == 1
        assert [tool.name for tool in received[0].tools or []] == ["get_weather"]
        assert received[0].tool_choice == ToolChoice(mode="required")

    async def test_forward_sampling_tools_to_client_without_support(
        self, fastmcp_server: FastMCP
    ):
        """
        Test that forwarded sampling tools fail as they would directly when the
        client does not support them.
        """
        proxy = create_proxy(
            ProxyClient(fastmcp_server, sampling_capabilities=SAMPLING_WITH_TOOLS)
        )
        async with Client(
            proxy, mode="legacy", sampling_handler=lambda *args: ""
        ) as client:
            with pytest.raises(ToolError, match="sampling tools capability"):
                await client.call_tool("sampling_with_tools", {})

    @pytest.mark.parametrize(
        "content",
        [
            TextContent(type="text", text="I love FastMCP"),
            ImageContent(type="image", data="aGVsbG8=", mime_type="image/png"),
        ],
        ids=["text", "image"],
    )
    async def test_forward_sampling_response_unchanged(
        self, proxy_server: FastMCP, content: TextContent | ImageContent
    ):
        """
        The backend receives the client's sampling result as the client sent it:
        its model, stop reason and content, not a text-only placeholder.
        """
        answer = CreateMessageResult(
            role="assistant",
            model="claude-sonnet-5-5",
            content=content,
            stop_reason="endTurn",
        )
        async with Client(
            proxy_server, mode="legacy", sampling_handler=lambda *args: answer
        ) as client:
            result = await client.call_tool("sampling_result", {})
        assert result.data == answer.model_dump(
            mode="json", by_alias=True, exclude_none=True
        )

    async def test_elicit_request(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards the `elicit` request.
        """
        elicitation_handler_called = False

        async def elicitation_handler(
            message, response_type, params: ElicitRequestParams, ctx
        ):
            nonlocal elicitation_handler_called
            elicitation_handler_called = True
            assert message == "What is your name?"
            assert "Person" in str(response_type)
            assert isinstance(params, ElicitRequestFormParams)
            assert params.requested_schema == {
                "title": "Person",
                "type": "object",
                "properties": {"name": {"title": "Name", "type": "string"}},
                "required": ["name"],
            }
            return ElicitResult(action="accept", content=response_type(name="Alice"))

        async with Client(
            proxy_server, mode="legacy", elicitation_handler=elicitation_handler
        ) as client:
            await client.call_tool("elicit", {})

        assert elicitation_handler_called

    async def test_elicit_url_request(self, proxy_server: FastMCP):
        """
        Test that the proxy client forwards a URL-mode `elicit` request as URL mode.
        """
        received: list[ElicitRequestParams] = []

        async def elicitation_handler(
            message, response_type, params: ElicitRequestParams, ctx
        ):
            received.append(params)
            return ElicitResult(action="accept")

        async with Client(
            proxy_server, mode="legacy", elicitation_handler=elicitation_handler
        ) as client:
            result = await client.call_tool("elicit_url", {})
            assert result.data == "accept"

        assert len(received) == 1
        assert isinstance(received[0], ElicitRequestURLParams)
        assert received[0].message == "Sign in to continue"
        assert received[0].url == "https://example.com/oauth/start"
        assert received[0].elicitation_id == "elicit-1"

    async def test_elicit_url_request_without_elicitation_id(self):
        """
        Test that the proxy rejects a URL-mode request that has no elicitation ID.
        """
        params = ElicitRequestURLParams(
            mode="url", message="Sign in", url="https://example.com/oauth/start"
        )
        with pytest.raises(ValueError, match="no elicitationId"):
            await default_proxy_elicitation_handler(
                "Sign in",
                dict,
                params,
                None,  # ty: ignore[invalid-argument-type]
            )

    async def test_elicit_accept_response(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards the `elicit` accept response.
        """

        async def elicitation_handler(
            message, response_type, params: ElicitRequestParams, ctx
        ):
            return ElicitResult(action="accept", content=response_type(name="Alice"))

        async with Client(
            proxy_server,
            mode="legacy",
            elicitation_handler=elicitation_handler,
        ) as client:
            result = await client.call_tool("elicit", {})
            assert result.data == "Hello, Alice!"

    async def test_elicit_decline_response(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards the `elicit` decline response.
        """

        async def elicitation_handler(
            message, response_type, params: ElicitRequestParams, ctx
        ):
            return ElicitResult(action="decline")

        async with Client(
            proxy_server, mode="legacy", elicitation_handler=elicitation_handler
        ) as client:
            result = await client.call_tool("elicit", {})
            assert result.data == "No name provided."

    async def test_log_request(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards the `log` request.
        """
        log_handler_called = False

        async def log_handler(message: LogMessage) -> None:
            nonlocal log_handler_called
            log_handler_called = True
            assert message.data == "Hello, world!"
            assert message.level == "info"
            assert message.logger == "test"

        async with Client(
            proxy_server, mode="legacy", log_handler=log_handler
        ) as client:
            await client.call_tool(
                "log", {"message": "Hello, world!", "level": "info", "logger": "test"}
            )

        assert log_handler_called

    @pytest.mark.parametrize(
        ("data", "expected_msg"),
        [
            ("plain string log", "plain string log"),
            ({"message": "no msg key", "n": 1}, '{"message": "no msg key", "n": 1}'),
            (["a", 2], '["a", 2]'),
            (42, "42"),
        ],
    )
    async def test_log_request_with_non_fastmcp_payload(
        self, proxy_server: FastMCP, data: Any, expected_msg: str
    ):
        """
        Test that the proxy forwards log data that is not FastMCP's `msg`/`extra` dict.
        """
        received: list[LogMessage] = []

        async def log_handler(message: LogMessage) -> None:
            received.append(message)

        async with Client(
            proxy_server, mode="legacy", log_handler=log_handler
        ) as client:
            await client.call_tool("log_raw", {"data": data})

        assert [(m.level, m.logger, m.data["msg"]) for m in received] == [
            ("info", "raw", expected_msg)
        ]

    async def test_report_progress_request(self, proxy_server: FastMCP):
        """
        Test that the proxy client correctly forwards the `report_progress` request.
        """

        EXPECTED_PROGRESS_MESSAGES = [
            dict(progress=1, total=3, message="33.33% complete"),
            dict(progress=2, total=3, message="66.67% complete"),
            dict(progress=3, total=3, message="100.00% complete"),
        ]
        PROGRESS_MESSAGES = []

        async def progress_handler(
            progress: float, total: float | None, message: str | None
        ) -> None:
            PROGRESS_MESSAGES.append(
                dict(progress=progress, total=total, message=message)
            )

        async with Client(
            proxy_server, mode="legacy", progress_handler=progress_handler
        ) as client:
            await client.call_tool("report_progress", {})

        assert PROGRESS_MESSAGES == EXPECTED_PROGRESS_MESSAGES

    async def test_forward_list_changed_notifications(self, proxy_server: FastMCP):
        received: list[str] = []

        async def message_handler(message: Any) -> None:
            if not isinstance(message, Exception):
                received.append(message.method)

        async with Client(
            proxy_server, mode="legacy", message_handler=message_handler
        ) as client:
            await client.call_tool("hide_echo", {})

        assert received == [
            "notifications/tools/list_changed",
            "notifications/resources/list_changed",
            "notifications/prompts/list_changed",
        ]

    async def test_forward_list_changed_to_modern_listen_stream(
        self, proxy_server: FastMCP
    ):
        """A 2026-07-28 client has no push channel; the proxy relays an
        upstream list change onto its listen stream instead."""
        async with Client(proxy_server) as client:
            assert client.protocol_version == "2026-07-28"
            async with client.listen(tools_list_changed=True) as subscription:
                await client.call_tool("hide_echo", {})
                with anyio.fail_after(2):
                    event = await anext(aiter(subscription))

        assert event == ToolsListChanged()

    async def test_proxy_added_as_provider_relays_to_parent_listen_stream(
        self, proxy_server: FastMCP
    ):
        """An upstream list change relayed by a proxy also reaches clients
        listening on a server the proxy is attached to with `add_provider`."""
        parent = FastMCP("parent")
        parent.add_provider(proxy_server, namespace="up")
        async with Client(parent) as client:
            async with client.listen(tools_list_changed=True) as subscription:
                await client.call_tool("up_hide_echo", {})
                with anyio.fail_after(2):
                    event = await anext(aiter(subscription))

        assert event == ToolsListChanged()

    async def test_concurrent_log_requests_no_mixing(self, proxy_server: FastMCP):
        """Test that concurrent log requests don't mix handlers (fixes #1068)."""
        results: dict[str, LogMessage] = {}

        async def log_handler_a(message: LogMessage) -> None:
            results["logger_a"] = message

        async def log_handler_b(message: LogMessage) -> None:
            results["logger_b"] = message

        async with (
            Client(proxy_server, mode="legacy", log_handler=log_handler_a) as client_a,
            Client(proxy_server, mode="legacy", log_handler=log_handler_b) as client_b,
        ):
            async with create_task_group() as tg:
                tg.start_soon(
                    client_a.call_tool,
                    "log",
                    {"message": "Hello, world!", "level": "info", "logger": "a"},
                )
                tg.start_soon(
                    client_b.call_tool,
                    "log",
                    {"message": "Hello, world!", "level": "info", "logger": "b"},
                )

        assert results["logger_a"].logger == "a"
        assert results["logger_b"].logger == "b"

    async def test_concurrent_elicitation_no_mixing(self, proxy_server: FastMCP):
        """Test that concurrent elicitation requests don't mix handlers (fixes #1068)."""
        results = {}

        async def elicitation_handler_a(
            message: str,
            response_type: type,
            params: ElicitRequestParams,
            ctx: RequestContext,
        ) -> ElicitResult:
            return ElicitResult(action="accept", content=response_type(name="Alice"))

        async def elicitation_handler_b(
            message: str,
            response_type: type,
            params: ElicitRequestParams,
            ctx: RequestContext,
        ) -> ElicitResult:
            return ElicitResult(action="accept", content=response_type(name="Bob"))

        async def get_and_store(name, coro):
            result = await coro
            results[name] = result.data

        async with (
            Client(
                proxy_server, mode="legacy", elicitation_handler=elicitation_handler_a
            ) as client_a,
            Client(
                proxy_server, mode="legacy", elicitation_handler=elicitation_handler_b
            ) as client_b,
        ):
            async with create_task_group() as tg:
                tg.start_soon(
                    get_and_store,
                    "elicitation_a",
                    client_a.call_tool("elicit", {}),
                )
                tg.start_soon(
                    get_and_store,
                    "elicitation_b",
                    client_b.call_tool("elicit", {}),
                )

        assert results["elicitation_a"] == "Hello, Alice!"
        assert results["elicitation_b"] == "Hello, Bob!"

    async def test_elicit_with_default_values(self, fastmcp_server: FastMCP):
        """
        Test that the proxy client correctly handles elicitation with default values (fixes #1167).
        """

        @fastmcp_server.tool
        async def elicit_with_defaults(context: Context) -> str:
            class TestModel(BaseModel):
                content: str = Field(description="Your reply content")
                acknowledge: bool = Field(
                    default=False, description="Send immediately or save as draft"
                )

            result = await context.elicit(
                "Please provide input:", response_type=TestModel
            )

            if result.action == "accept":
                assert isinstance(result, AcceptedElicitation)
                assert isinstance(result.data, TestModel)
                return f"Content: {result.data.content}, Acknowledge: {result.data.acknowledge}"
            else:
                return f"Elicitation {result.action}"

        proxy_server = create_proxy(ProxyClient(fastmcp_server))

        # Test that elicitation works correctly through the proxy
        async def elicitation_handler(
            message: str,
            response_type: type,
            params: ElicitRequestParams,
            ctx: RequestContext,
        ):
            # Verify the schema is correct - acknowledge should have default=False, not be nullable
            assert isinstance(params, ElicitRequestFormParams)
            schema = params.requested_schema
            assert schema["properties"]["acknowledge"]["type"] == "boolean"
            assert schema["properties"]["acknowledge"]["default"] is False

            return {"content": "Test content", "acknowledge": True}

        async with Client(
            proxy_server, mode="legacy", elicitation_handler=elicitation_handler
        ) as client:
            result = await client.call_tool("elicit_with_defaults", {})
            assert result.data == "Content: Test content, Acknowledge: True"

    async def test_client_factory_creates_fresh_sessions(self, fastmcp_server: FastMCP):
        """Test that the client factory pattern creates fresh sessions for each request."""
        from fastmcp.server.providers.proxy import FastMCPProxy

        # Create a disconnected client (should use fresh sessions per request)
        base_client = Client(fastmcp_server)

        # Test both create_proxy convenience function and direct client_factory usage
        proxy_via_create_proxy = create_proxy(base_client)
        proxy_via_factory = FastMCPProxy(client_factory=base_client.new)

        # Verify the proxies are created successfully - this tests the client factory pattern
        assert proxy_via_create_proxy is not None
        assert proxy_via_factory is not None

        # Verify they have the expected client factory behavior
        assert hasattr(proxy_via_create_proxy, "_local_provider")
        assert hasattr(proxy_via_factory, "_local_provider")

    async def test_connected_proxy_client_uses_fresh_sessions(
        self, fastmcp_server: FastMCP
    ):
        """Connected ProxyClient targets should create fresh sessions to avoid stale context."""
        async with ProxyClient(fastmcp_server) as connected_client:
            factory = _create_client_factory(connected_client)

            client_a = factory()
            client_b = factory()

            assert isinstance(client_a, Client)
            assert isinstance(client_b, Client)
            assert client_a is not connected_client
            assert client_b is not connected_client
            assert client_a is not client_b
            assert not client_a.is_connected()
            assert not client_b.is_connected()


@pytest.fixture
def roots_backend_server():
    """A backend server whose resource, template, and prompt all issue a
    server-initiated `list_roots` request via the request context."""
    mcp = FastMCP("RootsBackend")

    @mcp.resource("data://roots")
    async def roots_resource(context: Context) -> list[str]:
        return [str(r.uri) for r in await _backend_list_roots(context)]

    @mcp.resource("data://roots/{key}")
    async def roots_template(key: str, context: Context) -> str:
        roots = await _backend_list_roots(context)
        return ", ".join(f"{key}:{r.uri}" for r in roots)

    @mcp.prompt
    async def roots_prompt(context: Context) -> str:
        roots = await _backend_list_roots(context)
        return ", ".join(str(r.uri) for r in roots)

    return mcp


@pytest.fixture
async def roots_proxy_server(roots_backend_server: FastMCP):
    return create_proxy(ProxyClient(roots_backend_server))


class TestProxyServerInitiatedForwardingNonTool:
    """Regression tests: a proxied resource/template/prompt whose backend issues
    a server-initiated request (list_roots) must reach the proxy client's roots
    handler instead of hanging until the test timeout.

    Before the fix, only ProxyTool.run stashed the proxy's request context, so
    resources/templates/prompts forwarded the request into the backend's own
    context and deadlocked.

    Every test here pins the front to `mode="legacy"`: `roots/list` is a
    server-initiated request over the handshake's back-channel, which the
    modern (2026-07-28) era removes entirely — a modern front raises "this
    transport context has no back-channel for server-initiated requests"
    rather than reaching the roots handler at all.
    """

    async def test_proxied_resource_forwards_list_roots(
        self, roots_proxy_server: FastMCP
    ):
        roots_handler_called = False

        async def roots_handler(ctx: RequestContext):
            nonlocal roots_handler_called
            roots_handler_called = True
            return ["file://from/client"]

        async with Client(
            roots_proxy_server, mode="legacy", roots=roots_handler
        ) as client:
            result = await client.read_resource("data://roots")

        assert roots_handler_called
        assert result[0].text == '["file://from/client"]'

    async def test_proxied_template_forwards_list_roots(
        self, roots_proxy_server: FastMCP
    ):
        roots_handler_called = False

        async def roots_handler(ctx: RequestContext):
            nonlocal roots_handler_called
            roots_handler_called = True
            return ["file://from/client"]

        async with Client(
            roots_proxy_server, mode="legacy", roots=roots_handler
        ) as client:
            result = await client.read_resource("data://roots/abc")

        assert roots_handler_called
        assert result[0].text == "abc:file://from/client"

    async def test_proxied_prompt_forwards_list_roots(
        self, roots_proxy_server: FastMCP
    ):
        roots_handler_called = False

        async def roots_handler(ctx: RequestContext):
            nonlocal roots_handler_called
            roots_handler_called = True
            return ["file://from/client"]

        async with Client(
            roots_proxy_server, mode="legacy", roots=roots_handler
        ) as client:
            result = await client.get_prompt("roots_prompt")

        assert roots_handler_called
        assert result.messages[0].content.text == "file://from/client"

async def test_proxy_preserves_resource_cache_hints():
    """Proxy resource and template reads forward ttl_ms and cache_scope."""
    backend = FastMCP("backend")

    @backend.resource("data://static")
    def static_resource() -> ResourceResult:
        return ResourceResult("hello", ttl_ms=60000, cache_scope="public")

    @backend.resource("data://items/{id}")
    def templated_resource(id: str) -> ResourceResult:
        return ResourceResult(f"item-{id}", ttl_ms=30000, cache_scope="public")

    proxy = create_proxy(backend)

    async with Client(proxy, mode="auto") as client:
        static_read = await client.session.read_resource("data://static")
        templated_read = await client.session.read_resource("data://items/42")

    assert static_read.ttl_ms == 60000
    assert static_read.cache_scope == "public"
    assert templated_read.ttl_ms == 30000
    assert templated_read.cache_scope == "public"

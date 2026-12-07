import asyncio
from contextlib import asynccontextmanager
from pathlib import Path
from typing import Any
from unittest.mock import AsyncMock, MagicMock, patch

import anyio
import mcp_types as types
import pytest
from mcp.shared.exceptions import MCPError
from mcp.shared.message import SessionMessage

from fastmcp import Context, FastMCP
from fastmcp.apps.config import UI_EXTENSION_ID
from fastmcp.cli.run import run_with_reload
from fastmcp.server.low_level import client_supports_extension
from fastmcp.server.middleware import Middleware, MiddlewareContext


def _make_calculator_server() -> FastMCP:
    server = FastMCP("stateless-stdio-test")

    @server.tool
    def add(a: int, b: int) -> int:
        return a + b

    @server.tool
    async def notify_and_add(a: int, b: int, ctx: Context) -> int:
        await ctx.info("computing sum")
        return a + b

    return server


async def _run_stdio_session(
    server: FastMCP,
    inbound_payloads: list[dict[str, Any]],
    *,
    stateless: bool,
) -> list[dict[str, Any]]:
    """Drive server.run_stdio_async over in-memory streams until all replies arrive."""
    read_send, read_receive = anyio.create_memory_object_stream[
        SessionMessage | Exception
    ](16)
    write_send, write_receive = anyio.create_memory_object_stream[SessionMessage](16)

    @asynccontextmanager
    async def fake_stdio_server():
        yield read_receive, write_send

    outbound: list[dict[str, Any]] = []
    reply_events: dict[Any, anyio.Event] = {
        payload["id"]: anyio.Event() for payload in inbound_payloads if "id" in payload
    }

    async def pump_inbound() -> None:
        async with read_send:
            for payload in inbound_payloads:
                msg = types.jsonrpc_message_adapter.validate_python(
                    payload, by_name=False
                )
                await read_send.send(SessionMessage(msg))
                if "id" in payload:
                    await reply_events[payload["id"]].wait()

    async def drain_outbound() -> None:
        async with write_receive:
            async for session_message in write_receive:
                dumped = session_message.message.model_dump(
                    by_alias=True, exclude_unset=True
                )
                outbound.append(dumped)
                if "id" in dumped and dumped["id"] in reply_events:
                    reply_events[dumped["id"]].set()

    with patch("fastmcp.server.mixins.transport.stdio_server", fake_stdio_server):
        async with anyio.create_task_group() as tg:
            tg.start_soon(
                lambda: server.run_stdio_async(show_banner=False, stateless=stateless)
            )
            tg.start_soon(pump_inbound)
            tg.start_soon(drain_outbound)

    return outbound


async def test_stateless_stdio_serves_legacy_request_without_initialize() -> None:
    """Stateless stdio serves post-reload requests without a prior initialize handshake."""
    server = _make_calculator_server()
    messages = await _run_stdio_session(
        server,
        [
            {
                "jsonrpc": "2.0",
                "id": 7,
                "method": "tools/call",
                "params": {"name": "add", "arguments": {"a": 1, "b": 2}},
            }
        ],
        stateless=True,
    )

    assert len(messages) == 1
    reply = messages[0]
    assert reply["id"] == 7
    assert "error" not in reply
    assert reply["result"]["structuredContent"]["result"] == 3
    assert type(reply["result"]["structuredContent"]["result"]) is int


async def test_stateful_stdio_still_rejects_request_without_initialize() -> None:
    """Default (stateless=False) stdio continues rejecting requests before initialize."""
    server = _make_calculator_server()
    messages = await _run_stdio_session(
        server,
        [
            {
                "jsonrpc": "2.0",
                "id": 7,
                "method": "tools/call",
                "params": {"name": "add", "arguments": {"a": 1, "b": 2}},
            }
        ],
        stateless=False,
    )

    assert len(messages) == 1
    assert messages[0]["id"] == 7
    assert messages[0]["error"]["code"] == types.INVALID_PARAMS


async def test_stateless_stdio_accepts_optional_initialize_handshake() -> None:
    """Initial pre-reload connections that send initialize still negotiate normally."""
    server = _make_calculator_server()
    messages = await _run_stdio_session(
        server,
        [
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {
                    "protocolVersion": "2025-11-25",
                    "capabilities": {},
                    "clientInfo": {"name": "test-client", "version": "1.0"},
                },
            },
            {"jsonrpc": "2.0", "method": "notifications/initialized"},
            {
                "jsonrpc": "2.0",
                "id": 2,
                "method": "tools/call",
                "params": {"name": "add", "arguments": {"a": 4, "b": 5}},
            },
        ],
        stateless=True,
    )

    assert len(messages) == 2
    assert messages[0]["id"] == 1
    assert messages[0]["result"]["protocolVersion"] == "2025-11-25"
    assert messages[1]["id"] == 2
    assert messages[1]["result"]["structuredContent"]["result"] == 9


async def test_stateless_stdio_routes_modern_envelope_to_modern_loop() -> None:
    """Clients opening with a 2026-07-28 envelope use the modern single-exchange loop."""
    server = _make_calculator_server()
    messages = await _run_stdio_session(
        server,
        [
            {
                "jsonrpc": "2.0",
                "id": 8,
                "method": "tools/call",
                "params": {
                    "name": "add",
                    "arguments": {"a": 10, "b": 15},
                    "_meta": {
                        types.PROTOCOL_VERSION_META_KEY: "2026-07-28",
                        types.CLIENT_CAPABILITIES_META_KEY: {},
                    },
                },
            }
        ],
        stateless=True,
    )

    assert len(messages) == 1
    result = messages[0]["result"]
    assert result["resultType"] == "complete"
    assert result["structuredContent"]["result"] == 25
    assert types.SERVER_INFO_META_KEY in result["_meta"]


async def test_stateless_stdio_rejects_modern_envelope_after_legacy_opening() -> None:
    """A connection locked to the legacy era rejects later 2026-07-28 enveloped calls."""
    server = _make_calculator_server()
    messages = await _run_stdio_session(
        server,
        [
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "tools/call",
                "params": {"name": "add", "arguments": {"a": 1, "b": 2}},
            },
            {
                "jsonrpc": "2.0",
                "id": 2,
                "method": "tools/call",
                "params": {
                    "name": "add",
                    "arguments": {"a": 3, "b": 4},
                    "_meta": {
                        types.PROTOCOL_VERSION_META_KEY: "2026-07-28",
                        types.CLIENT_CAPABILITIES_META_KEY: {},
                    },
                },
            },
        ],
        stateless=True,
    )

    by_id = {m["id"]: m for m in messages}
    assert by_id[1]["result"]["structuredContent"]["result"] == 3
    assert by_id[2]["error"]["code"] == types.INVALID_REQUEST


async def test_stateless_stdio_rejects_initialize_after_modern_opening() -> None:
    """A connection locked to the modern era rejects a subsequent initialize call."""
    server = _make_calculator_server()
    messages = await _run_stdio_session(
        server,
        [
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "tools/call",
                "params": {
                    "name": "add",
                    "arguments": {"a": 2, "b": 3},
                    "_meta": {
                        types.PROTOCOL_VERSION_META_KEY: "2026-07-28",
                        types.CLIENT_CAPABILITIES_META_KEY: {},
                    },
                },
            },
            {
                "jsonrpc": "2.0",
                "id": 2,
                "method": "initialize",
                "params": {
                    "protocolVersion": "2025-11-25",
                    "capabilities": {},
                    "clientInfo": {"name": "test-client", "version": "1.0"},
                },
            },
        ],
        stateless=True,
    )

    by_id = {m["id"]: m for m in messages}
    assert by_id[1]["result"]["structuredContent"]["result"] == 5
    assert by_id[2]["error"]["code"] == types.UNSUPPORTED_PROTOCOL_VERSION


async def test_stateless_stdio_preserves_duplex_server_notifications() -> None:
    """Stateless legacy stdio retains the duplex channel for server notifications."""
    server = _make_calculator_server()
    messages = await _run_stdio_session(
        server,
        [
            {
                "jsonrpc": "2.0",
                "id": 9,
                "method": "tools/call",
                "params": {"name": "notify_and_add", "arguments": {"a": 6, "b": 7}},
            }
        ],
        stateless=True,
    )

    notifications = [m for m in messages if m.get("method") == "notifications/message"]
    responses = [m for m in messages if m.get("id") == 9]
    assert len(notifications) == 1
    assert notifications[0]["params"]["data"] == {
        "msg": "computing sum",
        "extra": None,
    }
    assert len(responses) == 1
    assert responses[0]["result"]["structuredContent"]["result"] == 13


async def test_stateless_stdio_preserves_more_than_eight_pre_request_notifications() -> (
    None
):
    """Queued notifications beyond eight before the first request are all replayed."""
    seen: list[str] = []

    class RecordingMiddleware(Middleware):
        async def on_notification(
            self, context: MiddlewareContext[Any], call_next: Any
        ) -> Any:
            seen.append(context.method or "")
            return await call_next(context)

    server = _make_calculator_server()
    server.add_middleware(RecordingMiddleware())

    payloads: list[dict[str, Any]] = [
        {"jsonrpc": "2.0", "method": f"notifications/custom_{i}"} for i in range(12)
    ]
    payloads.append(
        {
            "jsonrpc": "2.0",
            "id": 10,
            "method": "tools/call",
            "params": {"name": "add", "arguments": {"a": 1, "b": 2}},
        }
    )

    messages = await _run_stdio_session(server, payloads, stateless=True)
    assert len(seen) == 12
    assert seen == [f"notifications/custom_{i}" for i in range(12)]
    assert messages == [
        {
            "jsonrpc": "2.0",
            "id": 10,
            "result": {
                "_meta": {"fastmcp": {"wrap_result": True}},
                "content": [{"type": "text", "text": "3"}],
                "isError": False,
                "structuredContent": {"result": 3},
            },
        }
    ]


async def test_stateless_stdio_streams_many_pre_request_notifications_without_buffering() -> (
    None
):
    """Hundreds of opening notifications dispatch without hitting a replay buffer cap."""
    seen = 0

    class CountingMiddleware(Middleware):
        async def on_notification(
            self, context: MiddlewareContext[Any], call_next: Any
        ) -> Any:
            nonlocal seen
            if context.method == "notifications/custom":
                seen += 1
            return await call_next(context)

    server = _make_calculator_server()
    server.add_middleware(CountingMiddleware())

    payloads: list[dict[str, Any]] = [
        {"jsonrpc": "2.0", "method": "notifications/custom"} for _ in range(1050)
    ]
    payloads.append(
        {
            "jsonrpc": "2.0",
            "id": 11,
            "method": "tools/call",
            "params": {"name": "add", "arguments": {"a": 2, "b": 5}},
        }
    )

    messages = await _run_stdio_session(server, payloads, stateless=True)
    assert seen == 1050
    assert len(messages) == 1
    assert messages[0]["id"] == 11
    assert messages[0]["result"]["structuredContent"]["result"] == 7


async def test_stateless_stdio_preserves_negotiation_across_restarts(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Negotiated protocol version, clientInfo, and capabilities survive reload restarts."""
    handshake_file = tmp_path / "handshake.json"
    monkeypatch.setenv("FASTMCP_STDIO_HANDSHAKE_FILE", str(handshake_file))

    first_server = _make_calculator_server()
    init_messages = await _run_stdio_session(
        first_server,
        [
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {
                    "protocolVersion": "2025-03-26",
                    "capabilities": {
                        "sampling": {},
                        "extensions": {UI_EXTENSION_ID: {}},
                    },
                    "clientInfo": {"name": "reload-ide", "version": "2.1"},
                },
            },
            {"jsonrpc": "2.0", "method": "notifications/initialized"},
        ],
        stateless=True,
    )
    assert init_messages[0]["result"]["protocolVersion"] == "2025-03-26"
    assert handshake_file.is_file()

    # Simulate a fresh restarted child process without a new initialize handshake.
    restarted_server = FastMCP("stateless-stdio-restarted")

    @restarted_server.tool
    def inspect_connection(ctx: Context) -> dict[str, Any]:
        session = ctx.session
        caps = types.ClientCapabilities(sampling=types.SamplingCapability())
        client_params = session.client_params
        return {
            "protocol_version": session.protocol_version,
            "client_name": client_params.client_info.name if client_params else None,
            "sampling": session.check_client_capability(caps),
            "ui_extension": client_supports_extension(session, UI_EXTENSION_ID),
        }

    messages = await _run_stdio_session(
        restarted_server,
        [
            {
                "jsonrpc": "2.0",
                "id": 2,
                "method": "tools/call",
                "params": {"name": "inspect_connection", "arguments": {}},
            }
        ],
        stateless=True,
    )

    assert len(messages) == 1
    assert messages[0]["id"] == 2
    assert messages[0]["result"]["structuredContent"] == {
        "protocol_version": "2025-03-26",
        "client_name": "reload-ide",
        "sampling": True,
        "ui_extension": True,
    }


async def test_run_with_reload_stdio_provisions_and_cleans_handshake_file() -> None:
    """run_with_reload(is_stdio=True) passes FASTMCP_STDIO_HANDSHAKE_FILE and cleans it up."""
    shutdown_event = asyncio.Event()
    observed_envs: list[str] = []

    async def mock_create_subprocess(*_args: Any, **kwargs: Any) -> AsyncMock:
        env = kwargs.get("env") or {}
        if "FASTMCP_STDIO_HANDSHAKE_FILE" in env:
            observed_envs.append(env["FASTMCP_STDIO_HANDSHAKE_FILE"])
        proc = AsyncMock()
        proc.kill = MagicMock()
        proc.terminate = MagicMock()
        proc.wait.return_value = 0
        proc.pid = 99999
        proc.returncode = None
        if len(observed_envs) >= 2:
            shutdown_event.set()
        return proc

    mock_watch = MagicMock()
    mock_watch.__aiter__.return_value = iter([[("Change.modified", "server.py")]])

    with (
        patch(
            "fastmcp.cli.run.asyncio.create_subprocess_exec",
            side_effect=mock_create_subprocess,
        ),
        patch("fastmcp.cli.run.awatch", return_value=mock_watch),
        patch("fastmcp.cli.run.asyncio.Event", return_value=shutdown_event),
    ):
        await run_with_reload(
            ["fastmcp", "run", "server.py", "--no-reload", "--stateless"],
            reload_dirs=[Path(".")],
            is_stdio=True,
        )

    assert len(observed_envs) == 2
    assert observed_envs[0] == observed_envs[1]
    assert not Path(observed_envs[0]).parent.exists()


async def _drive_idle_notification(method: str) -> list[str]:
    """Send a single notification on an open stateless stdio stream and wait for dispatch."""
    seen: list[str] = []
    handled = anyio.Event()

    class RecordingMiddleware(Middleware):
        async def on_notification(
            self, context: MiddlewareContext[Any], call_next: Any
        ) -> Any:
            seen.append(context.method or "")
            handled.set()
            return await call_next(context)

    server = _make_calculator_server()
    server.add_middleware(RecordingMiddleware())

    read_send, read_receive = anyio.create_memory_object_stream[
        SessionMessage | Exception
    ](16)
    write_send, write_receive = anyio.create_memory_object_stream[SessionMessage](16)

    @asynccontextmanager
    async def fake_stdio_server():
        yield read_receive, write_send

    async def send_and_wait() -> None:
        notification = types.jsonrpc_message_adapter.validate_python(
            {"jsonrpc": "2.0", "method": method},
            by_name=False,
        )
        await read_send.send(SessionMessage(notification))
        # Must dispatch while read_send stays open and before any request arrives.
        await handled.wait()
        await read_send.aclose()

    async def drain_outbound() -> None:
        async with write_receive:
            async for _ in write_receive:
                pass

    with patch("fastmcp.server.mixins.transport.stdio_server", fake_stdio_server):
        async with anyio.create_task_group() as tg:
            tg.start_soon(
                lambda: server.run_stdio_async(show_banner=False, stateless=True)
            )
            tg.start_soon(send_and_wait)
            tg.start_soon(drain_outbound)

    return seen


async def test_stateless_stdio_dispatches_idle_notification_after_restart(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Idle notifications after a reload restart dispatch without waiting for a request."""
    handshake_file = tmp_path / "handshake.json"
    monkeypatch.setenv("FASTMCP_STDIO_HANDSHAKE_FILE", str(handshake_file))

    first_server = _make_calculator_server()
    await _run_stdio_session(
        first_server,
        [
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {
                    "protocolVersion": "2025-11-25",
                    "capabilities": {"roots": {"listChanged": True}},
                    "clientInfo": {"name": "reload-ide", "version": "2.1"},
                },
            },
            {"jsonrpc": "2.0", "method": "notifications/initialized"},
        ],
        stateless=True,
    )
    assert handshake_file.is_file()

    seen = await _drive_idle_notification("notifications/roots/list_changed")
    assert seen == ["notifications/roots/list_changed"]


async def test_stateless_stdio_dispatches_idle_legacy_notification_without_handshake_file(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """Legacy-only notifications dispatch immediately even with no persisted handshake file."""
    monkeypatch.delenv("FASTMCP_STDIO_HANDSHAKE_FILE", raising=False)

    seen = await _drive_idle_notification("notifications/roots/list_changed")
    assert seen == ["notifications/roots/list_changed"]


async def test_stateless_stdio_dispatches_idle_custom_notification_without_handshake_file(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """Un-enveloped custom notifications dispatch immediately without waiting for requests."""
    monkeypatch.delenv("FASTMCP_STDIO_HANDSHAKE_FILE", raising=False)

    seen = await _drive_idle_notification("notifications/custom")
    assert seen == ["notifications/custom"]


async def test_stateless_stdio_allows_modern_request_after_opening_custom_notification(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """An opening custom notification dispatches immediately without locking out 2026-07-28."""
    monkeypatch.delenv("FASTMCP_STDIO_HANDSHAKE_FILE", raising=False)

    seen: list[str] = []
    notified = anyio.Event()

    class RecordingMiddleware(Middleware):
        async def on_notification(
            self, context: MiddlewareContext[Any], call_next: Any
        ) -> Any:
            seen.append(context.method or "")
            notified.set()
            return await call_next(context)

    server = _make_calculator_server()
    server.add_middleware(RecordingMiddleware())

    read_send, read_receive = anyio.create_memory_object_stream[
        SessionMessage | Exception
    ](16)
    write_send, write_receive = anyio.create_memory_object_stream[SessionMessage](16)

    @asynccontextmanager
    async def fake_stdio_server():
        yield read_receive, write_send

    outbound: list[dict[str, Any]] = []
    replies: dict[Any, anyio.Event] = {1: anyio.Event(), 2: anyio.Event()}

    async def drive() -> None:
        async with read_send:
            custom_notif = types.jsonrpc_message_adapter.validate_python(
                {"jsonrpc": "2.0", "method": "notifications/custom"},
                by_name=False,
            )
            await read_send.send(SessionMessage(custom_notif))
            await notified.wait()

            modern_req = types.jsonrpc_message_adapter.validate_python(
                {
                    "jsonrpc": "2.0",
                    "id": 1,
                    "method": "tools/call",
                    "params": {
                        "name": "add",
                        "arguments": {"a": 10, "b": 20},
                        "_meta": {
                            types.PROTOCOL_VERSION_META_KEY: "2026-07-28",
                            types.CLIENT_CAPABILITIES_META_KEY: {},
                        },
                    },
                },
                by_name=False,
            )
            await read_send.send(SessionMessage(modern_req))
            await replies[1].wait()

            init_req = types.jsonrpc_message_adapter.validate_python(
                {
                    "jsonrpc": "2.0",
                    "id": 2,
                    "method": "initialize",
                    "params": {
                        "protocolVersion": "2025-11-25",
                        "capabilities": {},
                        "clientInfo": {"name": "legacy-client", "version": "1.0"},
                    },
                },
                by_name=False,
            )
            await read_send.send(SessionMessage(init_req))
            await replies[2].wait()

    async def drain() -> None:
        async with write_receive:
            async for msg in write_receive:
                dumped = msg.message.model_dump(by_alias=True, exclude_unset=True)
                outbound.append(dumped)
                if "id" in dumped and dumped["id"] in replies:
                    replies[dumped["id"]].set()

    with patch("fastmcp.server.mixins.transport.stdio_server", fake_stdio_server):
        async with anyio.create_task_group() as tg:
            tg.start_soon(
                lambda: server.run_stdio_async(show_banner=False, stateless=True)
            )
            tg.start_soon(drive)
            tg.start_soon(drain)

    assert seen == ["notifications/custom"]
    by_id = {m["id"]: m for m in outbound}
    assert by_id[1]["result"]["resultType"] == "complete"
    assert by_id[1]["result"]["structuredContent"]["result"] == 30
    assert by_id[2]["error"]["code"] == types.UNSUPPORTED_PROTOCOL_VERSION


async def test_stateless_stdio_discover_middleware_rejection_allows_initialize_fallback(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """When discovery middleware rejects server/discover, initialize fallback still succeeds."""
    handshake_file = tmp_path / "handshake.json"
    monkeypatch.setenv("FASTMCP_STDIO_HANDSHAKE_FILE", str(handshake_file))

    class RejectDiscoverMiddleware(Middleware):
        async def on_request(
            self, context: MiddlewareContext[Any], call_next: Any
        ) -> Any:
            if context.method == "server/discover":
                raise MCPError(
                    code=types.INTERNAL_ERROR,
                    message="discover rejected by policy",
                )
            return await call_next(context)

    server = _make_calculator_server()
    server.add_middleware(RejectDiscoverMiddleware())

    messages = await _run_stdio_session(
        server,
        [
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "server/discover",
                "params": {
                    "_meta": {
                        types.PROTOCOL_VERSION_META_KEY: "2026-07-28",
                        types.CLIENT_CAPABILITIES_META_KEY: {},
                    }
                },
            },
            {
                "jsonrpc": "2.0",
                "id": 2,
                "method": "initialize",
                "params": {
                    "protocolVersion": "2025-11-25",
                    "capabilities": {},
                    "clientInfo": {"name": "auto-client", "version": "1.0"},
                },
            },
            {"jsonrpc": "2.0", "method": "notifications/initialized"},
            {
                "jsonrpc": "2.0",
                "id": 3,
                "method": "tools/call",
                "params": {"name": "add", "arguments": {"a": 4, "b": 6}},
            },
        ],
        stateless=True,
    )

    by_id = {m["id"]: m for m in messages}
    assert by_id[1]["error"]["code"] == types.INTERNAL_ERROR
    assert by_id[2]["result"]["protocolVersion"] == "2025-11-25"
    assert by_id[3]["result"]["structuredContent"]["result"] == 10
    assert handshake_file.is_file()


async def test_stateless_stdio_unsupported_discover_probe_allows_initialize_fallback(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """An unsupported modern discovery probe leaves the era undecided for initialize fallback."""
    monkeypatch.delenv("FASTMCP_STDIO_HANDSHAKE_FILE", raising=False)
    server = _make_calculator_server()

    messages = await _run_stdio_session(
        server,
        [
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "server/discover",
                "params": {
                    "_meta": {
                        types.PROTOCOL_VERSION_META_KEY: "2099-01-01",
                        types.CLIENT_CAPABILITIES_META_KEY: {},
                    }
                },
            },
            {
                "jsonrpc": "2.0",
                "id": 2,
                "method": "initialize",
                "params": {
                    "protocolVersion": "2025-06-18",
                    "capabilities": {},
                    "clientInfo": {"name": "future-client", "version": "1.0"},
                },
            },
        ],
        stateless=True,
    )

    by_id = {m["id"]: m for m in messages}
    assert by_id[1]["error"]["code"] == types.UNSUPPORTED_PROTOCOL_VERSION
    assert by_id[2]["result"]["protocolVersion"] == "2025-06-18"


async def test_stateless_stdio_rewritten_discover_probe_allows_initialize_fallback(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """Even after a 200 server/discover reply, client-side fallback to initialize succeeds."""
    monkeypatch.delenv("FASTMCP_STDIO_HANDSHAKE_FILE", raising=False)
    server = _make_calculator_server()

    messages = await _run_stdio_session(
        server,
        [
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "server/discover",
                "params": {
                    "_meta": {
                        types.PROTOCOL_VERSION_META_KEY: "2026-07-28",
                        types.CLIENT_CAPABILITIES_META_KEY: {},
                    }
                },
            },
            {
                "jsonrpc": "2.0",
                "id": 2,
                "method": "initialize",
                "params": {
                    "protocolVersion": "2025-11-25",
                    "capabilities": {},
                    "clientInfo": {"name": "auto-client", "version": "1.0"},
                },
            },
        ],
        stateless=True,
    )

    by_id = {m["id"]: m for m in messages}
    assert "result" in by_id[1]
    assert by_id[2]["result"]["protocolVersion"] == "2025-11-25"


async def test_stateless_stdio_modern_notification_populates_envelope_metadata(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """Modern custom notifications populate clientInfo and clientCapabilities on session."""
    monkeypatch.delenv("FASTMCP_STDIO_HANDSHAKE_FILE", raising=False)

    observed: list[dict[str, Any]] = []
    done = anyio.Event()

    class EnvelopeInspectMiddleware(Middleware):
        async def on_notification(
            self, context: MiddlewareContext[Any], call_next: Any
        ) -> Any:
            fastmcp_ctx = context.fastmcp_context
            assert fastmcp_ctx is not None
            session = fastmcp_ctx.session
            caps = types.ClientCapabilities(sampling=types.SamplingCapability())
            observed.append(
                {
                    "method": context.method,
                    "protocol_version": session.protocol_version,
                    "client_name": (
                        session.client_params.client_info.name
                        if session.client_params is not None
                        else None
                    ),
                    "sampling": session.check_client_capability(caps),
                    "ui_extension": client_supports_extension(session, UI_EXTENSION_ID),
                }
            )
            if len(observed) >= 2:
                done.set()
            return await call_next(context)

    server = _make_calculator_server()
    server.add_middleware(EnvelopeInspectMiddleware())

    read_send, read_receive = anyio.create_memory_object_stream[
        SessionMessage | Exception
    ](16)
    write_send, write_receive = anyio.create_memory_object_stream[SessionMessage](16)

    @asynccontextmanager
    async def fake_stdio_server():
        yield read_receive, write_send

    async def drive() -> None:
        async with read_send:
            full_notif = types.jsonrpc_message_adapter.validate_python(
                {
                    "jsonrpc": "2.0",
                    "method": "notifications/custom_full",
                    "params": {
                        "_meta": {
                            types.PROTOCOL_VERSION_META_KEY: "2026-07-28",
                            types.CLIENT_INFO_META_KEY: {
                                "name": "modern-ide",
                                "version": "3.0",
                            },
                            types.CLIENT_CAPABILITIES_META_KEY: {
                                "sampling": {},
                                "extensions": {UI_EXTENSION_ID: {}},
                            },
                        }
                    },
                },
                by_name=False,
            )
            await read_send.send(SessionMessage(full_notif))

            info_only_notif = types.jsonrpc_message_adapter.validate_python(
                {
                    "jsonrpc": "2.0",
                    "method": "notifications/custom_info",
                    "params": {
                        "_meta": {
                            types.CLIENT_INFO_META_KEY: {
                                "name": "info-only-client",
                                "version": "1.2",
                            }
                        }
                    },
                },
                by_name=False,
            )
            await read_send.send(SessionMessage(info_only_notif))
            await done.wait()

    async def drain() -> None:
        async with write_receive:
            async for _ in write_receive:
                pass

    with patch("fastmcp.server.mixins.transport.stdio_server", fake_stdio_server):
        async with anyio.create_task_group() as tg:
            tg.start_soon(
                lambda: server.run_stdio_async(show_banner=False, stateless=True)
            )
            tg.start_soon(drive)
            tg.start_soon(drain)

    by_method = {item["method"]: item for item in observed}
    assert by_method["notifications/custom_full"] == {
        "method": "notifications/custom_full",
        "protocol_version": "2026-07-28",
        "client_name": "modern-ide",
        "sampling": True,
        "ui_extension": True,
    }
    assert by_method["notifications/custom_info"] == {
        "method": "notifications/custom_info",
        "protocol_version": "2026-07-28",
        "client_name": "info-only-client",
        "sampling": False,
        "ui_extension": False,
    }

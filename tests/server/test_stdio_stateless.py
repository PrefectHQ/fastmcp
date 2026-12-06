from contextlib import asynccontextmanager
from typing import Any
from unittest.mock import patch

import anyio
import mcp_types as types
from mcp.shared.message import SessionMessage

from fastmcp import Context, FastMCP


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

"""A multi-server transport reports which configured servers it mounted."""

import asyncio
import dataclasses
from collections.abc import AsyncGenerator
from contextlib import asynccontextmanager
from typing import Any

import pytest
from mcp import ClientSession, MCPError
from mcp_types import METHOD_NOT_FOUND
from mcp_types.version import MODERN_PROTOCOL_VERSIONS
from pydantic import ConfigDict

from fastmcp import Client, FastMCP
from fastmcp.client.transports import (
    FastMCPTransport,
    MCPConfigTransport,
    StdioTransport,
)
from fastmcp.mcp_config import MCPConfig, StdioMCPServer
from fastmcp.server.middleware import Middleware, MiddlewareContext


class Hold:
    """A connection step that waits until the test releases it."""

    def __init__(self, then: str = "ok") -> None:
        self.then = then
        self.entered = asyncio.Event()
        self.release = asyncio.Event()

    async def wait(self) -> str:
        self.entered.set()
        await self.release.wait()
        return self.then


class Backend(StdioMCPServer):
    """An in-memory config entry whose connections follow a script.

    Each connection takes the next step ("ok", "fail" or a `Hold`), then "ok".
    """

    model_config = ConfigDict(extra="allow", arbitrary_types_allowed=True)

    command: str = "in-memory"
    server: FastMCP
    steps: list[Any]
    era: str = "modern"

    def to_transport(self) -> FastMCPTransport:
        cls = LegacyOnlyTransport if self.era == "legacy-only" else ScriptedTransport
        return cls(self)


class ScriptedTransport(FastMCPTransport):
    def __init__(self, backend: Backend) -> None:
        super().__init__(backend.server)
        self.backend = backend

    @asynccontextmanager
    async def connect_session(self, **kwargs: Any) -> AsyncGenerator[ClientSession]:
        step = self.backend.steps.pop(0) if self.backend.steps else "ok"
        if isinstance(step, Hold):
            step = await step.wait()
        if step == "fail":
            raise ConnectionError("synthetic backend failure")
        async with super().connect_session(**kwargs) as session:
            if self.backend.era == "handshake":
                # Found to be handshake-era only while connecting.
                async def reject(version: str) -> dict[str, Any]:
                    raise MCPError(code=METHOD_NOT_FOUND, message="Method not found")

                session.send_discover = reject
            yield session


class LegacyOnlyTransport(ScriptedTransport):
    legacy_only = True


def backend(*steps: Any, era: str = "modern", tool: bool = False) -> Backend:
    server = FastMCP("backend")
    if tool:

        @server.tool
        def add(a: int, b: int) -> int:
            return a + b

    return Backend(server=server, steps=list(steps), era=era)


def transport_for(
    *, name_as_prefix: bool = True, **backends: Backend
) -> MCPConfigTransport:
    config = MCPConfig(mcpServers=dict(backends))
    return MCPConfigTransport(config, name_as_prefix=name_as_prefix)


def membership(
    transport: MCPConfigTransport,
) -> tuple[tuple[str, ...], tuple[str, ...]] | None:
    report = transport.last_connection_report
    return None if report is None else (report.included, report.skipped)


async def connect(client: Client) -> None:
    async with client:
        pass


@pytest.mark.parametrize(
    "step, expected",
    [
        ("ok", (("healthy", "other"), ())),
        ("fail", (("healthy",), ("other",))),
    ],
    ids=["no-tools", "skipped"],
)
async def test_report_tells_a_skipped_server_from_one_with_no_tools(
    step: str, expected: tuple[tuple[str, ...], tuple[str, ...]]
) -> None:
    transport = transport_for(healthy=backend(tool=True), other=backend(step))

    async with Client(transport) as client:
        tools = [tool.name for tool in await client.list_tools()]

    assert tools == ["healthy_add"]
    assert membership(transport) == expected


async def test_report_is_set_on_connect_and_kept_after_disconnect() -> None:
    transport = transport_for(a=backend(), b=backend())
    assert membership(transport) is None

    client = Client(transport)
    async with client:
        assert membership(transport) == (("a", "b"), ())
    assert membership(transport) == (("a", "b"), ())

    await client.close()
    assert membership(transport) == (("a", "b"), ())


async def test_single_server_config_has_no_report() -> None:
    transport = transport_for(only=backend())

    async with Client(transport):
        assert membership(transport) is None


@pytest.mark.parametrize("name_as_prefix", [True, False])
async def test_names_follow_config_order_not_connection_order(
    name_as_prefix: bool,
) -> None:
    transport = transport_for(
        name_as_prefix=name_as_prefix,
        zulu=backend("fail"),
        yankee=backend(),
        bravo=backend(era="legacy-only"),
        alpha=backend("fail"),
    )

    async with Client(transport):
        assert membership(transport) == (("yankee", "bravo"), ("zulu", "alpha"))


async def test_all_servers_failing_leaves_no_report() -> None:
    transport = transport_for(a=backend("ok", "fail"), b=backend("ok", "fail"))
    client = Client(transport)
    await connect(client)

    with pytest.raises(RuntimeError, match="All MCP servers failed to connect"):
        await connect(client)
    assert membership(transport) is None

    async with client:
        assert membership(transport) == (("a", "b"), ())


async def test_report_is_replaced_on_every_reconnect() -> None:
    transport = transport_for(a=backend(), b=backend("fail", "ok", "fail"))
    client = Client(transport)
    seen = []

    for _ in range(3):
        async with client:
            seen.append(membership(transport))

    assert seen == [
        (("a",), ("b",)),
        (("a", "b"), ()),
        (("a",), ("b",)),
    ]


@pytest.mark.parametrize(
    "steps, expected",
    [
        (("ok", "fail"), (("a", "old"), ("b",))),
        (("fail", "ok"), (("a", "b", "old"), ())),
    ],
    ids=["fails-in-final-pass", "fails-in-discovery-only"],
)
async def test_report_describes_the_final_pass_of_an_auto_fallback(
    steps: tuple[str, str], expected: tuple[tuple[str, ...], tuple[str, ...]]
) -> None:
    b = backend(*steps)
    transport = transport_for(a=backend(), b=b, old=backend(era="handshake"))

    async with Client(transport, mode="auto"):
        assert membership(transport) == expected

    assert b.steps == []  # both passes connected to it


async def test_final_fallback_pass_failing_entirely_leaves_no_report() -> None:
    a, old = backend("ok", "fail"), backend("ok", "fail", era="handshake")
    transport = transport_for(a=a, old=old)

    with pytest.raises(RuntimeError, match="All MCP servers failed to connect"):
        await connect(Client(transport, mode="auto"))

    assert a.steps == old.steps == []  # the first pass connected both
    assert membership(transport) is None


async def test_server_that_connects_but_fails_proxy_setup_is_skipped(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    server = FastMCP("clash")

    @server.tool
    def one() -> int:
        return 1

    @server.tool
    def two() -> int:
        return 2

    connections = []

    @asynccontextmanager
    async def connect_in_memory(
        self: StdioTransport, **kwargs: Any
    ) -> AsyncGenerator[ClientSession]:
        async with FastMCPTransport(server).connect_session(**kwargs) as session:
            connections.append(session)
            yield session

    monkeypatch.setattr(StdioTransport, "connect_session", connect_in_memory)
    # Renaming two tools to one name is rejected after the connection is made.
    clash = {
        "command": "unused",
        "tools": {"one": {"name": "same"}, "two": {"name": "same"}},
    }
    transport = MCPConfigTransport({"mcpServers": {"ok": backend(), "clash": clash}})

    async with Client(transport):
        assert membership(transport) == (("ok",), ("clash",))

    assert len(connections) == 1


@pytest.mark.parametrize("stage", ["discovery", "fallback"])
async def test_cancelled_reconnect_leaves_no_report(stage: str) -> None:
    hold = Hold()
    if stage == "discovery":
        transport = transport_for(a=backend(), b=backend("ok", hold))
    else:
        # Two passes per connection: hold the second pass of the reconnect.
        transport = transport_for(
            a=backend(), b=backend("ok", "ok", "ok", hold), old=backend(era="handshake")
        )
    client = Client(transport, mode="auto")
    await connect(client)
    assert membership(transport) is not None

    task = asyncio.create_task(connect(client))
    await hold.entered.wait()
    assert membership(transport) is None
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task

    assert membership(transport) is None


async def test_failure_to_open_the_router_session_leaves_no_report(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    transport = transport_for(a=backend(), b=backend())
    client = Client(transport)
    await connect(client)
    original = FastMCPTransport.connect_session

    @asynccontextmanager
    async def fail_for_router(
        self: FastMCPTransport, **kwargs: Any
    ) -> AsyncGenerator[ClientSession]:
        if self.server.name == "MCPRouter":
            raise ConnectionError("router failed to open")
        async with original(self, **kwargs) as session:
            yield session

    monkeypatch.setattr(FastMCPTransport, "connect_session", fail_for_router)
    with pytest.raises(RuntimeError, match="router failed to open"):
        await connect(client)

    assert membership(transport) is None


async def test_overlapping_connections_each_publish_a_whole_report() -> None:
    hold = Hold(then="fail")
    transport = transport_for(a=backend(), b=backend(hold, "ok"))
    first = Client(transport)
    second = first.new()
    release = asyncio.Event()
    connected = asyncio.Event()

    async def connect_first() -> None:
        async with first:
            connected.set()
            await release.wait()

    task = asyncio.create_task(connect_first())
    await hold.entered.wait()
    async with second:
        assert membership(transport) == (("a", "b"), ())
        hold.release.set()
        await connected.wait()
        assert membership(transport) == (("a",), ("b",))
    release.set()
    await task


async def test_cancelled_attempt_leaves_an_overlapping_report_in_place() -> None:
    hold = Hold()
    transport = transport_for(a=backend(), b=backend(hold, "fail"))
    first = Client(transport)
    second = first.new()
    task = asyncio.create_task(connect(first))
    await hold.entered.wait()

    async with second:
        task.cancel()
        with pytest.raises(asyncio.CancelledError):
            await task
        assert membership(transport) == (("a",), ("b",))


async def test_report_is_read_only() -> None:
    transport = transport_for(a=backend(), b=backend())
    await connect(Client(transport))
    report = transport.last_connection_report
    assert report is not None

    with pytest.raises(dataclasses.FrozenInstanceError):
        report.included = ()  # ty:ignore[invalid-assignment]
    with pytest.raises(AttributeError):
        transport.last_connection_report = None  # ty:ignore[invalid-assignment]


@pytest.mark.parametrize(
    "mode, sent",
    [
        ("auto", ["server/discover", "server/discover"]),
        (MODERN_PROTOCOL_VERSIONS[-1], []),
    ],
    ids=["auto-contacts", "pinned-does-not"],
)
async def test_included_means_mounted_not_contacted(mode: str, sent: list[str]) -> None:
    """A pinned modern mode probes no server, so membership does not imply reach."""
    requests: list[str | None] = []

    class Record(Middleware):
        async def on_message(self, context: MiddlewareContext, call_next: Any) -> Any:
            requests.append(context.method)
            return await call_next(context)

    a, b = backend(), backend()
    a.server.add_middleware(Record())
    b.server.add_middleware(Record())
    transport = transport_for(a=a, b=b)

    async with Client(transport, mode=mode):
        assert membership(transport) == (("a", "b"), ())
        assert requests == sent

import asyncio
from collections.abc import AsyncGenerator
from contextlib import asynccontextmanager
from typing import Any
from unittest.mock import patch

import anyio
import pytest
from mcp import MCPError
from pydantic import ConfigDict

from fastmcp import Client, ClientGroup, Context, FastMCP
from fastmcp.client.transports import FastMCPTransport
from fastmcp.mcp_config import MCPConfig, StdioMCPServer
from fastmcp.server.middleware import Middleware


class LegacyFastMCPTransport(FastMCPTransport):
    legacy_only = True


class FailingTransport(FastMCPTransport):
    def __init__(self, server: FastMCP, error: Exception) -> None:
        super().__init__(server)
        self.error = error

    @asynccontextmanager
    async def connect_session(self, **kwargs: Any) -> AsyncGenerator[Any]:
        raise self.error
        yield


class InMemoryServer(StdioMCPServer):
    model_config = ConfigDict(extra="allow", arbitrary_types_allowed=True)

    mcp: FastMCP
    command: str = "in-memory"

    def to_transport(self) -> FastMCPTransport:
        return FastMCPTransport(self.mcp)


class LegacyInMemoryServer(InMemoryServer):
    def to_transport(self) -> FastMCPTransport:
        return LegacyFastMCPTransport(self.mcp)


def make_server(name: str) -> FastMCP:
    server = FastMCP(name)

    @server.tool
    async def protocol_era(ctx: Context) -> str:
        request_context = ctx.request_context
        assert request_context is not None
        return request_context.protocol_version

    @server.tool
    def echo(value: str) -> str:
        return f"{name}: {value}"

    return server


async def test_clients_negotiate_independently():
    legacy = Client(LegacyFastMCPTransport(make_server("legacy")))
    modern = Client(FastMCPTransport(make_server("modern")))
    group = ClientGroup({"old": legacy, "new": modern})

    async with group:
        assert group.protocol_versions == {
            "old": "2025-11-25",
            "new": "2026-07-28",
        }

        tools = await group.list_tools()
        assert {tool.name for tool in tools} == {
            "old_protocol_era",
            "old_echo",
            "new_protocol_era",
            "new_echo",
        }
        route = await group.resolve_tool("new_echo")
        assert route.server_name == "new"
        assert route.client is modern
        assert route.upstream_name == "echo"

        old_era = await group.call_tool("old_protocol_era")
        new_era = await group.call_tool("new_protocol_era")
        echoed = await group.call_tool("new_echo", {"value": "hello"})

        assert old_era.data == "2025-11-25"
        assert new_era.data == "2026-07-28"
        assert echoed.data == "modern: hello"

    assert not legacy.is_connected()
    assert not modern.is_connected()


async def test_list_tools_propagates_child_cancellation():
    healthy = Client(make_server("healthy"))
    cancelled = Client(make_server("cancelled"))
    group = ClientGroup({"healthy": healthy, "cancelled": cancelled})

    async with group:
        original_tools = await group.list_tools()
        with patch.object(cancelled, "list_tools", side_effect=asyncio.CancelledError):
            with pytest.raises(asyncio.CancelledError):
                await group.list_tools()
        assert await group.list_tools() == original_tools


async def test_from_config_applies_mode_per_server():
    config = MCPConfig(
        mcpServers={
            "old": InMemoryServer(mcp=make_server("old"), mode="legacy"),
            "new": InMemoryServer(mcp=make_server("new"), mode="auto"),
        }
    )
    group = ClientGroup.from_config(config)

    async with group:
        assert group.protocol_versions == {
            "old": "2025-11-25",
            "new": "2026-07-28",
        }


async def test_call_tool_populates_routes_lazily():
    group = ClientGroup({"server": Client(make_server("server"))})

    async with group:
        result = await group.call_tool("server_echo", {"value": "hello"})

    assert result.data == "server: hello"


async def test_concurrent_cold_calls_share_tool_discovery():
    first = Client(make_server("first"))
    second = Client(make_server("second"))
    group = ClientGroup({"first": first, "second": second})

    with (
        patch.object(first, "list_tools", wraps=first.list_tools) as first_list,
        patch.object(second, "list_tools", wraps=second.list_tools) as second_list,
    ):
        async with group:
            results = await asyncio.gather(
                group.call_tool("first_echo", {"value": "one"}),
                group.call_tool("second_echo", {"value": "two"}),
                group.call_tool("first_protocol_era"),
            )

    assert [result.data for result in results] == [
        "first: one",
        "second: two",
        "2026-07-28",
    ]
    assert first_list.call_count == 1
    assert second_list.call_count == 1


async def test_unknown_tools_do_not_repeat_discovery():
    first = Client(make_server("first"))
    second = Client(make_server("second"))
    group = ClientGroup({"first": first, "second": second})

    with (
        patch.object(first, "list_tools", wraps=first.list_tools) as first_list,
        patch.object(second, "list_tools", wraps=second.list_tools) as second_list,
    ):
        async with group:
            for name in ("missing", "also_missing", "missing"):
                with pytest.raises(KeyError, match=f"Unknown tool: {name!r}"):
                    await group.call_tool(name)

    assert first_list.call_count == 1
    assert second_list.call_count == 1


async def test_callers_can_manage_connections():
    old = Client(LegacyFastMCPTransport(make_server("old")))
    new = Client(FastMCPTransport(make_server("new")))
    group = ClientGroup({"old": old, "new": new})

    async with old, new:
        tools = await group.list_tools()
        result = await group.call_tool("new_echo", {"value": "hello"})

        assert {tool.name for tool in tools} >= {"old_echo", "new_echo"}
        assert result.data == "new: hello"
        assert group.protocol_versions == {
            "old": "2025-11-25",
            "new": "2026-07-28",
        }

    assert not old.is_connected()
    assert not new.is_connected()


async def test_group_context_does_not_close_caller_owned_client():
    client = Client(make_server("server"))
    group = ClientGroup({"server": client})

    async with client:
        async with group:
            result = await group.call_tool("server_echo", {"value": "hello"})
            assert result.data == "server: hello"

        assert client.is_connected()

    assert not client.is_connected()


async def test_group_requires_each_client_to_be_connected():
    connected = Client(make_server("connected"))
    disconnected = Client(make_server("disconnected"))
    group = ClientGroup({"connected": connected, "disconnected": disconnected})

    async with connected:
        try:
            await group.list_tools()
        except RuntimeError as exc:
            assert str(exc) == "ClientGroup clients are not connected: 'disconnected'"
        else:
            raise AssertionError("Expected a disconnected-client error")


async def test_group_keeps_one_connection_per_server():
    lifecycles = {"entered": 0, "exited": 0}

    @asynccontextmanager
    async def lifespan(_server: FastMCP) -> AsyncGenerator[dict[str, Any], None]:
        lifecycles["entered"] += 1
        try:
            yield {}
        finally:
            lifecycles["exited"] += 1

    server = FastMCP("stateful", lifespan=lifespan)

    @server.tool
    def echo(value: str) -> str:
        return value

    group = ClientGroup({"stateful": Client(server)})
    async with group:
        await group.list_tools()
        await group.call_tool("stateful_echo", {"value": "one"})
        await group.call_tool("stateful_echo", {"value": "two"})
        assert lifecycles == {"entered": 1, "exited": 0}

    assert lifecycles == {"entered": 1, "exited": 1}


async def test_tool_name_collisions_are_rejected():
    first = FastMCP("first")
    second = FastMCP("second")

    @first.tool(name="b_echo")
    def first_echo() -> str:
        return "first"

    @second.tool(name="echo")
    def second_echo() -> str:
        return "second"

    group = ClientGroup(
        {
            "a": Client(first),
            "a_b": Client(second),
        }
    )

    async with group:
        try:
            await group.list_tools()
        except ValueError as exc:
            assert str(exc) == "Tool name collision: 'a_b_echo'"
        else:
            raise AssertionError("Expected a tool name collision")


async def test_single_client_group_provides_namespacing_alone():
    group = ClientGroup({"solo": Client(FastMCPTransport(make_server("solo")))})

    async with group:
        tools = await group.list_tools()
        assert sorted(tool.name for tool in tools) == ["solo_echo", "solo_protocol_era"]

        result = await group.call_tool("solo_echo", {"value": "hi"})
        assert result.data == "solo: hi"


async def test_client_membership_is_immutable():
    group = ClientGroup({"solo": Client(FastMCPTransport(make_server("solo")))})

    with pytest.raises(TypeError):
        group.clients["other"] = Client(  # ty: ignore[invalid-assignment]
            FastMCPTransport(make_server("other"))
        )


async def test_concurrent_group_entry_does_not_double_connect():
    client = Client(FastMCPTransport(make_server("solo")))
    group = ClientGroup({"solo": client})

    with patch.object(Client, "_connect", wraps=client._connect) as connect:
        await asyncio.gather(group.__aenter__(), group.__aenter__())

    assert connect.call_count == 1
    assert client.is_connected()

    await group.__aexit__(None, None, None)
    assert client.is_connected()
    await group.__aexit__(None, None, None)
    assert not client.is_connected()


async def test_known_route_survives_an_unrelated_dead_client():
    healthy = Client(FastMCPTransport(make_server("healthy")))
    doomed = Client(FastMCPTransport(make_server("doomed")))
    group = ClientGroup({"healthy": healthy, "doomed": doomed})

    async with healthy:
        async with doomed:
            await group.list_tools()
        assert not doomed.is_connected()

        result = await group.call_tool("healthy_echo", {"value": "hi"})
        assert result.data == "healthy: hi"

        with pytest.raises(RuntimeError, match="doomed"):
            await group.call_tool("doomed_echo", {"value": "hi"})


async def test_known_route_survives_the_group_context():
    """An adapter that resolved a route inside the group can call it later
    with only the owning client connected."""
    calc = Client(make_server("calc"))
    greet = Client(make_server("greet"))
    group = ClientGroup({"calc": calc, "greet": greet})

    async with group:
        await group.list_tools()
        route = await group.resolve_tool("calc_echo")
    assert not calc.is_connected()

    with (
        patch.object(calc, "list_tools", wraps=calc.list_tools) as calc_list,
        patch.object(greet, "list_tools", wraps=greet.list_tools) as greet_list,
    ):
        async with route.client:
            assert await group.resolve_tool("calc_echo") is route
            result = await group.call_tool("calc_echo", {"value": "hi"})
            assert result.data == "calc: hi"

            with pytest.raises(RuntimeError, match="'greet' is not connected"):
                await group.call_tool("greet_echo", {"value": "hi"})

    assert calc_list.call_count == 0
    assert greet_list.call_count == 0


async def test_unknown_tool_after_reconnect_rediscovers_lazily():
    server = make_server("server")
    client = Client(server)
    group = ClientGroup({"server": client})

    async with group:
        await group.list_tools()

    @server.tool
    def added() -> str:
        return "new"

    async with group:
        result = await group.call_tool("server_added")
        assert result.data == "new"
        assert (await group.call_tool("server_echo", {"value": "x"})).data == (
            "server: x"
        )


async def test_unknown_tool_after_exit_needs_every_client_for_discovery():
    calc = Client(make_server("calc"))
    greet = Client(make_server("greet"))
    group = ClientGroup({"calc": calc, "greet": greet})

    async with group:
        await group.list_tools()

    async with calc:
        with pytest.raises(RuntimeError, match="not connected: 'greet'"):
            await group.call_tool("calc_missing")


async def test_partial_connect_failure_unwinds_connected_clients():
    ok = Client(FastMCPTransport(make_server("ok")))
    bad = Client(FastMCPTransport(make_server("bad")))
    group = ClientGroup({"ok": ok, "bad": bad})

    from unittest.mock import AsyncMock

    with patch.object(bad, "__aenter__", AsyncMock(side_effect=RuntimeError("boom"))):
        with pytest.raises(RuntimeError, match="boom"):
            async with group:
                pass

    assert not ok.is_connected()
    assert group._exit_stack is None


async def test_explicit_list_tools_refreshes_past_client_response_cache():
    """A cache-hinted server must not leave group.list_tools() serving a stale
    catalog: the explicit call is the documented refresh mechanism."""
    server = FastMCP("hinted", cache_ttl=60000)

    @server.tool
    def original() -> str:
        return "original"

    client = Client(FastMCPTransport(server), cache=True)
    group = ClientGroup({"hinted": client})

    async with group:
        tools = await group.list_tools()
        assert [tool.name for tool in tools] == ["hinted_original"]

        @server.tool
        def added() -> str:
            return "added"

        refreshed = await group.list_tools()
        assert {tool.name for tool in refreshed} == {"hinted_original", "hinted_added"}

        result = await group.call_tool("hinted_added")
        assert result.data == "added"


async def test_group_context_is_reentrant():
    client = Client(make_server("server"))
    group = ClientGroup({"server": client})

    async with group:
        async with group:
            result = await group.call_tool("server_echo", {"value": "inner"})
            assert result.data == "server: inner"

        assert client.is_connected()
        result = await group.call_tool("server_echo", {"value": "outer"})
        assert result.data == "server: outer"

    assert not client.is_connected()


async def test_concurrent_group_entries_share_one_connection():
    client = Client(make_server("server"))
    group = ClientGroup({"server": client})
    started = asyncio.Event()

    async def hold_open() -> None:
        async with group:
            started.set()
            await asyncio.sleep(0.05)

    async def use_while_held() -> str:
        await started.wait()
        async with group:
            result = await group.call_tool("server_echo", {"value": "shared"})
            return result.data

    with patch.object(Client, "_connect", wraps=client._connect) as connect:
        _, data = await asyncio.gather(hold_open(), use_while_held())

    assert data == "server: shared"
    assert connect.call_count == 1
    assert not client.is_connected()


async def test_group_reconnects_after_last_exit():
    client = Client(make_server("server"))
    group = ClientGroup({"server": client})

    async with group:
        assert client.is_connected()
    assert not client.is_connected()

    async with group:
        result = await group.call_tool("server_echo", {"value": "again"})
        assert result.data == "server: again"
    assert not client.is_connected()


@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_stale_group_context_does_not_disconnect_reconnected_session(
    fastmcp_server, mode
):
    client = Client(fastmcp_server, mode=mode)
    group = ClientGroup({"server": client})
    entered = asyncio.Event()
    release = asyncio.Event()
    exited = asyncio.Event()

    async def old_group_context() -> None:
        async with group:
            entered.set()
            await release.wait()
        exited.set()

    old_task = asyncio.create_task(old_group_context())
    await entered.wait()
    await client.close()

    try:
        async with client:
            first = await client.call_tool("greet", {"name": "World"})
            assert first.data == "Hello, World!"

            release.set()
            await exited.wait()

            second = await client.call_tool("greet", {"name": "World"})
            assert second.data == "Hello, World!"
    finally:
        release.set()
        await old_task


async def test_failed_entry_names_every_failed_server():
    first_error = MCPError(code=-32603, message="down")
    group = ClientGroup(
        {
            "docs": Client(make_server("docs")),
            "jira": Client(FailingTransport(make_server("jira"), first_error)),
            "github": Client(
                FailingTransport(make_server("github"), OSError("refused"))
            ),
        }
    )

    with pytest.raises(MCPError) as raised:
        await group.__aenter__()

    # Callers branch on the error's own type, code and message, so those stay.
    assert raised.value.code == -32603
    assert str(raised.value) == "down"
    assert raised.value.__notes__ == [
        "ClientGroup could not connect:\n"
        "  'jira': MCPError: down\n"
        "  'github': RuntimeError: Client failed to connect: refused"
    ]


async def test_failed_entry_leaves_group_reenterable():
    good = Client(make_server("good"))
    bad = Client(FastMCPTransport(make_server("bad")))
    group = ClientGroup({"good": good, "bad": bad})

    with patch.object(bad, "_connect", side_effect=ConnectionError("down")):
        with pytest.raises(ConnectionError):
            async with group:
                raise AssertionError("group entry should have failed")

    assert not good.is_connected()

    async with group:
        result = await group.call_tool("good_echo", {"value": "recovered"})
        assert result.data == "good: recovered"


async def test_cancelled_entry_disconnects_connected_members():
    """Cancelling group entry while one member is still connecting must
    disconnect the members that already connected."""
    a = Client(make_server("a"))
    b = Client(make_server("b"))
    group = ClientGroup({"a": a, "b": b})
    b_entering = anyio.Event()

    async def held_entry() -> Client[Any]:
        b_entering.set()
        await anyio.sleep_forever()
        raise AssertionError("unreachable")

    with patch.object(b, "__aenter__", held_entry):
        entry = asyncio.create_task(group.__aenter__())
        with anyio.fail_after(3):
            await b_entering.wait()
            while not a.is_connected():
                await anyio.sleep(0.01)
        entry.cancel()
        with pytest.raises(asyncio.CancelledError):
            await entry

    assert not a.is_connected()
    assert group._exit_stack is None
    assert group._nesting_counter == 0

    async with group:
        result = await group.call_tool("b_echo", {"value": "recovered"})
        assert result.data == "b: recovered"
    assert not a.is_connected()
    assert not b.is_connected()


async def test_exit_under_cancelled_scope_disconnects_members():
    """A group exited by a cancelled scope must release its hold and disconnect
    its members, as Client does."""
    servers = {name: FastMCP(name) for name in ("a", "b")}
    group = ClientGroup({name: Client(server) for name, server in servers.items()})

    with anyio.move_on_after(0.2):
        async with group:
            await anyio.sleep(10)

    with anyio.fail_after(3):
        while any(client.is_connected() for client in group.clients.values()):
            await anyio.sleep(0.01)
    assert group._nesting_counter == 0
    assert group._exit_stack is None


@pytest.mark.parametrize("mode", ["legacy", "auto"])
@pytest.mark.parametrize("timeout", [None, 0, 500])
async def test_from_config_applies_entry_timeout(
    mode: str, timeout: int | None
) -> None:
    server = FastMCP("Timeout")

    @server.tool
    async def slow() -> str:
        await asyncio.sleep(0.7)
        return "completed"

    group = ClientGroup.from_config(
        MCPConfig(mcpServers={"backend": InMemoryServer(mcp=server, timeout=timeout)}),
        default_mode=mode,
    )
    async with group:
        await group.list_tools()
        if timeout:
            with pytest.raises(MCPError, match="timed out"):
                await group.call_tool("backend_slow")
        else:
            assert (await group.call_tool("backend_slow")).data == "completed"


class RejectListing(Middleware):
    def __init__(self, message: str) -> None:
        self.message = message

    async def on_list_tools(self, context, call_next):
        raise MCPError(code=-32000, message=self.message)


class HangListing(Middleware):
    async def on_list_tools(self, context, call_next):
        await anyio.sleep_forever()


def make_hanging_server(name: str) -> FastMCP:
    server = make_server(name)
    server.add_middleware(HangListing())
    return server


def make_rejecting_server(name: str, message: str) -> FastMCP:
    server = make_server(name)
    server.add_middleware(RejectListing(message))
    return server


async def test_failed_listing_raises_the_server_error():
    group = ClientGroup(
        {
            "healthy": Client(make_server("healthy")),
            "broken": Client(make_rejecting_server("broken", "Rate limit exceeded")),
        }
    )

    async with group:
        with pytest.raises(MCPError, match="Rate limit exceeded") as raised:
            await group.list_tools()

    assert raised.value.__notes__ == ["ClientGroup could not list tools from 'broken'"]


async def test_failed_listing_does_not_wait_for_a_hung_server():
    group = ClientGroup(
        {
            "broken": Client(make_rejecting_server("broken", "Rate limit exceeded")),
            "hung": Client(make_hanging_server("hung")),
        }
    )

    async with group:
        with anyio.fail_after(5):
            with pytest.raises(MCPError, match="Rate limit exceeded"):
                await group.list_tools()


async def test_repeated_listing_error_is_noted_once():
    broken = Client(make_server("broken"))
    group = ClientGroup({"broken": broken})
    error = MCPError(code=-32000, message="session died")

    async with group:
        with patch.object(broken, "list_tools", side_effect=error):
            for _ in range(3):
                with pytest.raises(MCPError):
                    await group.list_tools()

    assert error.__notes__ == ["ClientGroup could not list tools from 'broken'"]


async def test_first_tool_call_raises_the_listing_error():
    group = ClientGroup(
        {
            "healthy": Client(make_server("healthy")),
            "broken": Client(make_rejecting_server("broken", "Rate limit exceeded")),
        }
    )

    async with group:
        with pytest.raises(MCPError, match="Rate limit exceeded"):
            await group.call_tool("healthy_echo", {"value": "hi"})

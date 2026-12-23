import asyncio
import gc
import sys
from pathlib import Path

import pytest

from fastmcp import Client, FastMCP
from fastmcp.client.elicitation import ElicitResult
from fastmcp.client.logging import LogMessage
from fastmcp.client.transports import ClientTransport, StdioTransport
from fastmcp.exceptions import ToolError
from fastmcp.server import create_proxy
from fastmcp.server.providers.proxy import (
    FastMCPProxy,
    ProxyClient,
    StatefulProxyClient,
)

pytestmark = [pytest.mark.client_process, pytest.mark.timeout(30)]

SERVER_SCRIPT = """
import asyncio
import sys
from fastmcp import Context, FastMCP
from fastmcp.server import create_proxy

server = FastMCP("logging-backend")
waiting = []

@server.tool
async def chatty(ctx: Context) -> str:
    for i in range(5):
        await ctx.log(f"message {i}", level="info")
    return "done"

@server.tool
async def ask(ctx: Context) -> str:
    result = await ctx.elicit("Name?", response_type=str)
    return result.data

@server.tool
async def ask_together(ctx: Context) -> str:
    waiting.append(ctx)
    while len(waiting) < 2:
        await asyncio.sleep(0.01)
    return await ask(ctx)

@server.tool
async def report_together(ctx: Context) -> str:
    waiting.append(ctx)
    while len(waiting) < 2:
        await asyncio.sleep(0.01)
    await ctx.log("private")
    await ctx.report_progress(1, 1)
    return "done"

if sys.argv[1] == "proxy":
    server = create_proxy(server)
server.run(show_banner=False)
"""

EXPECTED = [{"msg": f"message {i}", "extra": None} for i in range(5)]


@pytest.fixture
def server_script(tmp_path: Path) -> Path:
    script = tmp_path / "logging_server.py"
    script.write_text(SERVER_SCRIPT, encoding="utf-8")
    return script


async def collect_logs(target: ClientTransport | FastMCP) -> list:
    received = []
    complete = asyncio.Event()

    async def on_log(message: LogMessage) -> None:
        received.append(message.data)
        if len(received) == len(EXPECTED):
            complete.set()

    async with Client(target, log_handler=on_log) as client:
        assert (await client.call_tool("chatty")).data == "done"
        try:
            await asyncio.wait_for(complete.wait(), timeout=2)
        except TimeoutError:
            pass
    return received


@pytest.mark.subprocess_heavy
async def test_proxy_served_over_stdio_forwards_every_log(server_script: Path):
    transport = StdioTransport(sys.executable, [str(server_script), "proxy"])
    assert await collect_logs(transport) == EXPECTED


@pytest.fixture
async def stdio_backed_proxy(server_script: Path):
    backend = StdioTransport(sys.executable, [str(server_script), "backend"])
    try:
        yield create_proxy(backend)
    finally:
        await backend.close()


@pytest.mark.subprocess_heavy
async def test_proxy_of_a_kept_alive_backend_forwards_every_log(
    stdio_backed_proxy: FastMCP,
):
    # The second connection reuses the session the first one opened.
    assert await collect_logs(stdio_backed_proxy) == EXPECTED
    assert await collect_logs(stdio_backed_proxy) == EXPECTED


def answering(name: str, asked: list[str]):
    async def on_elicit(message, response_type, params, context) -> ElicitResult:
        asked.append(name)
        return ElicitResult(action="accept", content={"value": name})

    return on_elicit


@pytest.mark.subprocess_heavy
async def test_elicitations_from_a_kept_alive_backend_reach_the_current_caller(
    stdio_backed_proxy: FastMCP,
):
    asked: list[str] = []
    for name in ("first", "second"):
        async with Client(
            stdio_backed_proxy,
            mode="legacy",
            elicitation_handler=answering(name, asked),
        ) as client:
            assert (await client.call_tool("ask")).data == name
    assert asked == ["first", "second"]


@pytest.mark.subprocess_heavy
async def test_elicitations_that_could_belong_to_either_caller_reach_neither(
    stdio_backed_proxy: FastMCP,
):
    asked: list[str] = []
    async with (
        Client(
            stdio_backed_proxy,
            mode="legacy",
            elicitation_handler=answering("first", asked),
        ) as first,
        Client(
            stdio_backed_proxy,
            mode="legacy",
            elicitation_handler=answering("second", asked),
        ) as second,
    ):
        results = await asyncio.gather(
            first.call_tool("ask_together"),
            second.call_tool("ask_together"),
            return_exceptions=True,
        )
    assert any(isinstance(r, ToolError) for r in results)
    # A lone remaining caller is unambiguous, so it may still be asked.
    for name, result in zip(("first", "second"), results, strict=True):
        if not isinstance(result, BaseException):
            assert result.data == name


@pytest.mark.subprocess_heavy
async def test_overlapping_callers_get_their_own_progress_and_no_foreign_logs(
    stdio_backed_proxy: FastMCP,
):
    async def report() -> tuple[list[float], list]:
        progress: list[float] = []
        logs = []

        async def on_progress(value, total, message) -> None:
            progress.append(value)

        async def on_log(message: LogMessage) -> None:
            logs.append(message.data)

        async with Client(stdio_backed_proxy, log_handler=on_log) as client:
            result = await client.call_tool(
                "report_together", progress_handler=on_progress
            )
            assert result.data == "done"
        return progress, logs

    for progress, logs in await asyncio.gather(report(), report()):
        assert progress == [1]
        assert len(logs) <= 1


@pytest.mark.subprocess_heavy
async def test_an_idle_connection_does_not_make_a_callback_ambiguous(
    server_script: Path,
):
    backend = StdioTransport(sys.executable, [str(server_script), "backend"])
    stateful = StatefulProxyClient(backend)
    proxy = FastMCPProxy(client_factory=stateful.new_stateful)
    asked: list[str] = []
    try:
        async with (
            Client(
                proxy, mode="legacy", elicitation_handler=answering("first", asked)
            ) as first,
            Client(
                proxy, mode="legacy", elicitation_handler=answering("second", asked)
            ) as second,
        ):
            assert (await first.call_tool("chatty")).data == "done"
            assert (await second.call_tool("chatty")).data == "done"
            assert (await first.call_tool("ask")).data == "first"
            assert (await second.call_tool("ask")).data == "second"
    finally:
        await backend.close()
    assert asked == ["first", "second"]


@pytest.mark.subprocess_heavy
async def test_dropping_a_proxy_client_stops_its_backend(server_script: Path):
    transport = StdioTransport(sys.executable, [str(server_script), "backend"])
    client = ProxyClient(transport)
    async with client:
        await client.ping()
    backend = transport._connect_task
    assert backend is not None and not backend.done()

    del client, transport
    gc.collect()
    await asyncio.wait_for(asyncio.wait({backend}), timeout=10)

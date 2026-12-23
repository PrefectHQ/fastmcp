"""Each `generate_ui` call runs in its own sandbox process."""

import asyncio
from typing import Any

import pytest

pytest.importorskip("prefab_ui")

import prefab_ui.generative
import prefab_ui.sandbox
from prefab_ui.app import PrefabApp

from fastmcp import Client, FastMCP
from fastmcp.apps import generative
from fastmcp.apps.generative import GenerativeUI
from fastmcp.exceptions import ToolError


class FakeSandbox:
    created: list["FakeSandbox"]
    ready = True

    def __init__(self) -> None:
        self._process = None
        self.stopped = False
        self.start_gate = asyncio.Event()
        if type(self).ready:
            self.start_gate.set()
        type(self).created.append(self)

    async def _start(self) -> None:
        await self.start_gate.wait()

    def _stop(self) -> None:
        self.stopped = True


@pytest.fixture
def server(monkeypatch: pytest.MonkeyPatch) -> FastMCP:
    FakeSandbox.created = []
    monkeypatch.setattr(prefab_ui.sandbox, "Sandbox", FakeSandbox)

    async def execute(code: str, *, data: Any, sandbox: FakeSandbox) -> PrefabApp:
        if code == "hang":
            await asyncio.Event().wait()
        return PrefabApp()

    monkeypatch.setattr(prefab_ui.generative, "execute", execute)
    mcp = FastMCP("generative")
    mcp.add_provider(GenerativeUI())
    return mcp


async def test_calls_do_not_share_a_sandbox(server: FastMCP):
    async with Client(server) as client:
        for _ in range(2):
            await client.call_tool("generate_prefab_ui", {"code": "ok"})

    assert len(FakeSandbox.created) == 2
    assert all(sandbox.stopped for sandbox in FakeSandbox.created)


async def test_code_that_never_returns_is_stopped(
    server: FastMCP, monkeypatch: pytest.MonkeyPatch
):
    monkeypatch.setattr(generative, "EXECUTION_TIMEOUT", 0.05)

    async with Client(server) as client:
        with pytest.raises(ToolError, match="did not finish"):
            await client.call_tool("generate_prefab_ui", {"code": "hang"})
        await client.call_tool("generate_prefab_ui", {"code": "ok"})

    assert all(sandbox.stopped for sandbox in FakeSandbox.created)


async def test_sandbox_that_is_still_starting_is_stopped_once_it_has_started(
    server: FastMCP, monkeypatch: pytest.MonkeyPatch
):
    monkeypatch.setattr(generative, "EXECUTION_TIMEOUT", 0.05)
    monkeypatch.setattr(FakeSandbox, "ready", False)

    async with Client(server) as client:
        with pytest.raises(ToolError, match="did not finish"):
            await client.call_tool("generate_prefab_ui", {"code": "ok"})

    [sandbox] = FakeSandbox.created
    sandbox.start_gate.set()
    await asyncio.sleep(0.01)
    assert sandbox.stopped


async def test_overridden_sandbox_is_used_and_left_running(
    monkeypatch: pytest.MonkeyPatch,
):
    used: list[Any] = []

    async def execute(code: str, *, data: Any, sandbox: Any) -> PrefabApp:
        used.append(sandbox)
        return PrefabApp()

    monkeypatch.setattr(prefab_ui.generative, "execute", execute)
    own = object()

    class Hardened(GenerativeUI):
        def _get_sandbox(self) -> Any:
            return own

    mcp = FastMCP("generative")
    mcp.add_provider(Hardened())
    async with Client(mcp) as client:
        await client.call_tool("generate_prefab_ui", {"code": "ok"})
    assert used == [own]

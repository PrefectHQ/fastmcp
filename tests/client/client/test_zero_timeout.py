import asyncio
from datetime import timedelta
from typing import Literal

import pytest
from mcp import MCPError

from fastmcp import Client, FastMCP


def slow_server() -> FastMCP:
    server = FastMCP("zero-timeout")

    @server.tool
    async def slow() -> str:
        await asyncio.sleep(0.2)
        return "done"

    return server


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize("raw", [False, True])
@pytest.mark.parametrize("timeout", [0, timedelta(0)], ids=["seconds", "timedelta"])
async def test_zero_timeout_disables_default_for_one_call(
    mode: Literal["auto", "legacy"], raw: bool, timeout: int | timedelta
) -> None:
    async with Client(slow_server(), mode=mode, timeout=0.1) as client:
        await client.list_tools()
        if raw:
            result = await client.call_tool_mcp("slow", {}, timeout=timeout)
        else:
            result = await client.call_tool("slow", timeout=timeout)
        assert result.structured_content == {"result": "done"}
        with pytest.raises(MCPError, match="timed out"):
            await client.call_tool("slow")


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize("omit", [False, True])
async def test_omitted_or_none_timeout_keeps_client_default(
    mode: Literal["auto", "legacy"], omit: bool
) -> None:
    async with Client(slow_server(), mode=mode, timeout=0.1) as client:
        await client.list_tools()
        with pytest.raises(MCPError, match="timed out"):
            if omit:
                await client.call_tool("slow")
            else:
                await client.call_tool("slow", timeout=None)


@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_positive_timeout_still_overrides_client_default(
    mode: Literal["auto", "legacy"],
) -> None:
    async with Client(slow_server(), mode=mode, timeout=0.1) as client:
        await client.list_tools()
        assert (await client.call_tool("slow", timeout=1)).data == "done"

"""Calling a tool the server doesn't have is a protocol error, not a tool result."""

from typing import Literal

import pytest
from mcp import MCPError
from mcp_types import INVALID_PARAMS

from fastmcp import Client, Context, FastMCP


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize("name", ["missing", "disabled"])
async def test_unknown_or_disabled_tool_is_an_invalid_params_error(
    name: str, mode: Literal["auto", "legacy"]
):
    mcp = FastMCP()

    @mcp.tool
    def disabled() -> str:
        return "never"

    mcp.disable(names={"disabled"})

    async with Client(mcp, mode=mode) as client:
        with pytest.raises(MCPError, match=f"Unknown tool: '{name}'") as error:
            # `raise_on_error` covers failures the tool reports, and no tool ran.
            await client.call_tool(name, raise_on_error=False)

    assert error.value.error.code == INVALID_PARAMS


async def test_tool_that_looks_up_a_missing_component_reports_a_tool_error():
    mcp = FastMCP()

    @mcp.tool
    async def report(ctx: Context) -> str:
        return str(await ctx.read_resource("data://missing"))

    async with Client(mcp) as client:
        result = await client.call_tool("report", raise_on_error=False)

    assert result.is_error
    assert "Unknown resource: 'data://missing'" in result.content[0].text

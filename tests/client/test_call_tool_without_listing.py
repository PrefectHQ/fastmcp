"""A tool's result survives a server that fails to list its tools.

To check a result against the tool's output schema, the client lists the
server's tools after the call when it hasn't seen the tool yet.
"""

from __future__ import annotations

from collections.abc import Sequence

import pytest
from mcp.shared.exceptions import MCPError
from mcp_types import INTERNAL_ERROR, ListToolsRequest

from fastmcp import Client, FastMCP
from fastmcp.server.middleware import CallNext, Middleware, MiddlewareContext
from fastmcp.tools import Tool, ToolResult


class ListingFails(Middleware):
    async def on_list_tools(
        self,
        context: MiddlewareContext[ListToolsRequest],
        call_next: CallNext[ListToolsRequest, Sequence[Tool]],
    ) -> Sequence[Tool]:
        raise MCPError(code=INTERNAL_ERROR, message="no list today")


def _server(*, listing_fails: bool) -> FastMCP:
    mcp = FastMCP("no-list", middleware=[ListingFails()] if listing_fails else [])

    @mcp.tool(version="1.0")
    def add(a: int, b: int) -> int:
        return a + b

    @mcp.tool(output_schema={"type": "object", "required": ["total"]})
    def broken() -> ToolResult:
        return ToolResult(structured_content={"wrong": 1})

    return mcp


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize("version", [None, "1.0"])
async def test_result_is_kept_when_listing_fails(mode: str, version: str | None):
    async with Client(_server(listing_fails=True), mode=mode) as client:
        result = await client.call_tool("add", {"a": 1, "b": 2}, version=version)

        assert result.structured_content == {"result": 3}
        with pytest.raises(MCPError, match="no list today"):
            await client.list_tools()


async def test_result_that_breaks_its_schema_still_raises():
    async with Client(_server(listing_fails=False)) as client:
        with pytest.raises(RuntimeError, match="Invalid structured content"):
            await client.call_tool("broken")

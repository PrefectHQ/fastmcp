"""A tool's result survives a server that fails to list its tools.

To check a result against the tool's output schema, the client lists the
server's tools after the call when it hasn't seen the tool yet.
"""

from __future__ import annotations

import logging
from collections.abc import Sequence
from datetime import date
from typing import Any

import mcp_types
import pytest
from mcp.shared.exceptions import MCPError
from mcp_types import INTERNAL_ERROR, ListToolsRequest

from fastmcp import Client, FastMCP
from fastmcp.client.mixins.tools import _parse_call_tool_result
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

    @mcp.tool
    def info() -> dict[str, str]:
        return {"city": "NYC"}

    @mcp.tool
    def empty() -> dict[str, Any]:
        return {}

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
        assert result.data == 3
        with pytest.raises(MCPError, match="no list today"):
            await client.list_tools()


@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_unwrapped_structured_data_is_kept_when_listing_fails(mode: str):
    async with Client(_server(listing_fails=True), mode=mode) as client:
        info_result = await client.call_tool("info", {})
        assert info_result.structured_content == {"city": "NYC"}
        assert info_result.data == {"city": "NYC"}

        empty_result = await client.call_tool("empty", {})
        assert empty_result.structured_content == {}
        assert empty_result.data == {}


async def test_parse_call_tool_result_keeps_data_and_warns_when_listing_fails(
    caplog: pytest.LogCaptureFixture,
):
    async def failing_list_tools() -> None:
        raise MCPError(code=INTERNAL_ERROR, message="no list today")

    with caplog.at_level(logging.WARNING):
        wrapped = await _parse_call_tool_result(
            name="add",
            result=mcp_types.CallToolResult(
                content=[],
                structured_content={"result": 42},
                meta={"fastmcp": {"wrap_result": True}},
            ),
            tool_output_schemas={},
            list_tools_fn=failing_list_tools,
            client_name="test-client",
        )
        unwrapped = await _parse_call_tool_result(
            name="info",
            result=mcp_types.CallToolResult(
                content=[],
                structured_content={"city": "NYC"},
            ),
            tool_output_schemas={},
            list_tools_fn=failing_list_tools,
            client_name="test-client",
        )

    assert wrapped.data == 42
    assert unwrapped.data == {"city": "NYC"}
    assert any(
        record.levelno == logging.WARNING and "no list today" in record.getMessage()
        for record in caplog.records
    )
    assert not any(record.levelno >= logging.ERROR for record in caplog.records)


async def test_result_that_breaks_its_schema_still_raises():
    async with Client(_server(listing_fails=False)) as client:
        with pytest.raises(RuntimeError, match="Invalid structured content"):
            await client.call_tool("broken")


@pytest.mark.parametrize("version", [None, "1.0"])
async def test_first_call_validates_a_later_page_before_hydration(
    version: str | None,
) -> None:
    server = FastMCP(list_page_size=1)

    @server.tool
    def first() -> int:
        return 1

    @server.tool(
        version="1.0",
        output_schema={
            "type": "object",
            "properties": {"quantity": {"type": "integer"}},
        },
    )
    def stock() -> ToolResult:
        return ToolResult(structured_content={"quantity": "007"})

    async with Client(server) as client:
        with pytest.raises(RuntimeError, match="Invalid structured content"):
            await client.call_tool("stock", version=version)


@pytest.mark.parametrize(
    ("name", "fail_first", "pages"),
    [("second", False, 2), ("second", True, 3), ("unlisted", False, 3)],
)
async def test_schema_lookup_stops_at_the_match_or_end(
    name: str, fail_first: bool, pages: int
) -> None:
    class CountPages(Middleware):
        pages = 0

        async def on_list_tools(
            self,
            context: MiddlewareContext[ListToolsRequest],
            call_next: CallNext[ListToolsRequest, Sequence[Tool]],
        ) -> Sequence[Tool]:
            self.pages += 1
            if fail_first and self.pages == 1:
                raise MCPError(code=INTERNAL_ERROR, message="listing unavailable")
            tools = await call_next(context)
            return [tool for tool in tools if tool.name != "unlisted"]

    counter = CountPages()
    server = FastMCP(list_page_size=1, middleware=[counter])

    calls = 0

    def arrival() -> date:
        nonlocal calls
        calls += 1
        return date(2026, 12, 24)

    for tool_name in ("first", "second", "third", "unlisted"):
        server.tool(name=tool_name)(arrival)

    async with Client(server) as client:
        result = await client.call_tool(name)
        assert calls == 1
        assert counter.pages == pages
        if name == "unlisted":
            assert result.data == "2026-12-24"
        else:
            assert result.data == date(2026, 12, 24)
            assert (await client.call_tool(name)).data == result.data
            assert counter.pages == pages

from typing import Any, Literal

import pytest
from mcp_types import CallToolResult, TextContent

from fastmcp import Client, FastMCP
from fastmcp.tools import Tool


class CustomResult(CallToolResult):
    pass


def original(value: int) -> int:
    return value


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize("result_type", [CallToolResult, CustomResult])
@pytest.mark.parametrize("is_error", [False, True])
async def test_raw_result_transform_keeps_wire_result(
    mode: Literal["auto", "legacy"], result_type: type[CallToolResult], is_error: bool
) -> None:
    def raw(value: int) -> Any:
        return result_type(
            content=[TextContent(type="text", text=f"value={value}")],
            is_error=is_error,
            meta={"source": "raw"},
        )

    raw.__annotations__["return"] = result_type
    direct = Tool.from_function(raw, name="direct")
    copied = Tool.from_tool(original, name="copied", transform_fn=raw)
    server = FastMCP("raw-results")
    server.add_tool(direct)
    server.add_tool(copied)

    async with Client(server, mode=mode) as client:
        listed = {tool.name: tool for tool in await client.list_tools()}
        assert listed["direct"].output_schema is None
        assert listed["copied"].output_schema is None
        original_result = await client.call_tool(
            "direct", {"value": 3}, raise_on_error=False
        )
        copied_result = await client.call_tool(
            "copied", {"value": 3}, raise_on_error=False
        )

    assert copied_result.content == original_result.content
    assert copied_result.structured_content is None
    assert copied_result.is_error is is_error
    assert copied_result.meta is not None
    assert copied_result.meta["source"] == "raw"


async def test_raw_result_transform_explicit_schema_is_preserved() -> None:
    def raw(value: int) -> CallToolResult:
        return CallToolResult(
            content=[TextContent(type="text", text=f"value={value}")],
            structured_content={"value": value},
        )

    schema = {
        "type": "object",
        "properties": {"value": {"type": "integer"}},
        "required": ["value"],
    }
    copied = Tool.from_tool(original, transform_fn=raw, output_schema=schema)
    server = FastMCP("explicit-raw-schema")
    server.add_tool(copied)
    async with Client(server) as client:
        (listed,) = await client.list_tools()
        assert listed.output_schema == schema
        result = await client.call_tool("original", {"value": 3})
    assert result.structured_content == {"value": 3}


async def test_unannotated_transform_still_inherits_schema() -> None:
    def unannotated(value: int):
        return value * 2

    parent = Tool.from_function(original)
    copied = Tool.from_tool(parent, transform_fn=unannotated)
    server = FastMCP("unannotated-transform")
    server.add_tool(copied)
    async with Client(server) as client:
        (listed,) = await client.list_tools()
        assert listed.output_schema == parent.output_schema
        result = await client.call_tool("original", {"value": 3})
    assert result.data == 6

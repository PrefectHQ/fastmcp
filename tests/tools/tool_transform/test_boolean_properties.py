import json
from typing import Any, Literal

import jsonschema
import pytest
from mcp_types import TextContent

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError
from fastmcp.tools import Tool
from fastmcp.tools.base import ToolResult
from fastmcp.tools.tool_transform import ArgTransform


class SchemaTool(Tool):
    async def run(self, arguments: dict[str, Any]) -> ToolResult:
        jsonschema.validate(arguments, self.parameters)
        return ToolResult(
            content=[TextContent(type="text", text=json.dumps(arguments))]
        )


@pytest.mark.parametrize("schema", [True, False])
@pytest.mark.parametrize("required", [True, False])
@pytest.mark.parametrize("change", ["copy", "rename", "description"])
async def test_transform_boolean_property(
    schema: bool, required: bool, change: Literal["copy", "rename", "description"]
) -> None:
    parent = SchemaTool(
        name="parent",
        parameters={
            "type": "object",
            "properties": {"value": schema},
            "required": ["value"] if required else [],
        },
    )
    transforms = {}
    if change == "rename":
        transforms["value"] = ArgTransform(name="input")
    elif change == "description":
        transforms["value"] = ArgTransform(description="A value")
    copied = Tool.from_tool(parent, name="copied", transform_args=transforms)
    name = "input" if change == "rename" else "value"
    property_schema = copied.parameters["properties"][name]
    if change != "description":
        assert property_schema is schema
    else:
        assert property_schema["description"] == "A value"
    assert jsonschema.Draft202012Validator(property_schema).is_valid(42) is schema
    assert parent.parameters["properties"]["value"] is schema

    server = FastMCP("boolean-properties")
    server.add_tool(parent)
    server.add_tool(copied)
    async with Client(server) as client:
        listed = {tool.name: tool for tool in await client.list_tools()}
        assert listed["copied"].input_schema["properties"][name] == property_schema
        if schema:
            original = await client.call_tool("parent", {"value": 42})
            result = await client.call_tool("copied", {name: 42})
            assert result.content == original.content
        else:
            with pytest.raises(ToolError):
                await client.call_tool("copied", {name: 42})
        if not required:
            assert (await client.call_tool("copied", {})).content == [
                TextContent(type="text", text="{}")
            ]


@pytest.mark.parametrize("schema", [True, False])
async def test_custom_function_merges_boolean_property(schema: bool) -> None:
    parent = SchemaTool(
        name="parent",
        parameters={
            "type": "object",
            "properties": {"value": schema},
            "required": ["value"],
        },
    )

    def custom(value: Any) -> str:
        return f"custom:{value}"

    copied = Tool.from_tool(parent, name="copied", transform_fn=custom)
    property_schema = copied.parameters["properties"]["value"]
    assert jsonschema.Draft202012Validator(property_schema).is_valid(42) is schema
    server = FastMCP("custom-boolean-property")
    server.add_tool(copied)
    async with Client(server) as client:
        assert len(await client.list_tools()) == 1
        if schema:
            assert (await client.call_tool("copied", {"value": 42})).data == "custom:42"

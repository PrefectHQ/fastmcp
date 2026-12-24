"""Tests for the `enabled` flag carried by function metadata."""

import pytest
from mcp import MCPError

from fastmcp import Client, FastMCP
from fastmcp.prompts.function_prompt import FunctionPrompt, PromptMeta
from fastmcp.resources.function_resource import FunctionResource, ResourceMeta
from fastmcp.tools.function_tool import FunctionTool, ToolMeta


def _double(x: int) -> int:
    return x * 2


def _get_data() -> str:
    return "secret"


def _greet(name: str) -> str:
    return f"Hello, {name}!"


async def test_tool_with_disabled_metadata_is_hidden() -> None:
    tool = FunctionTool.from_function(
        _double, metadata=ToolMeta(name="canary", enabled=False)
    )
    server = FastMCP("test")
    server.add_tool(tool)

    async with Client(server) as client:
        assert "canary" not in [t.name for t in await client.list_tools()]
        with pytest.raises(MCPError, match="Unknown tool"):
            await client.call_tool("canary", {"x": 2})


async def test_resource_with_disabled_metadata_is_hidden() -> None:
    resource = FunctionResource.from_function(
        _get_data,
        metadata=ResourceMeta(uri="fn://hidden", name="hidden", enabled=False),
    )
    server = FastMCP("test")
    server.add_resource(resource)

    async with Client(server) as client:
        uris = [str(r.uri) for r in await client.list_resources()]
        assert "fn://hidden" not in uris


async def test_prompt_with_disabled_metadata_is_hidden() -> None:
    prompt = FunctionPrompt.from_function(
        _greet, metadata=PromptMeta(name="hidden_prompt", enabled=False)
    )
    server = FastMCP("test")
    server.add_prompt(prompt)

    async with Client(server) as client:
        assert "hidden_prompt" not in [p.name for p in await client.list_prompts()]


async def test_enabled_metadata_keeps_component_visible() -> None:
    tool = FunctionTool.from_function(
        _double, metadata=ToolMeta(name="visible", enabled=True)
    )
    server = FastMCP("test")
    server.add_tool(tool)

    async with Client(server) as client:
        assert "visible" in [t.name for t in await client.list_tools()]
        result = await client.call_tool("visible", {"x": 2})
        assert result.data == 4

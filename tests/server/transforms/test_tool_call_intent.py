import asyncio

import pytest
from pydantic import SecretStr

from fastmcp import Client, Context, FastMCP
from fastmcp.server import create_proxy
from fastmcp.server.transforms import ToolCallIntent
from fastmcp.tools.base import Tool, ToolResult


async def test_intent_is_optional_and_isolated_per_call():
    server = FastMCP("intent")
    server.add_transform(ToolCallIntent())

    @server.tool
    async def inspect_call(value: int, ctx: Context) -> str:
        await asyncio.sleep(0)
        return f"{value}: {ctx.tool_call_intent}"

    async with Client(server) as client:
        (tool,) = await client.list_tools()
        assert set(tool.input_schema["properties"]) == {"value", "intent"}
        assert tool.input_schema["required"] == ["value"]
        results = await asyncio.gather(
            client.call_tool("inspect_call", {"value": 1, "intent": "Check inventory"}),
            client.call_tool("inspect_call", {"value": 2}),
        )
        assert [r.data for r in results] == ["1: Check inventory", "2: None"]


async def test_existing_intent_belongs_to_tool():
    server = FastMCP("intent")
    server.add_transform(ToolCallIntent())

    @server.tool
    def select(intent: int, ctx: Context) -> int:
        assert ctx.tool_call_intent is None
        return intent

    async with Client(server) as client:
        (tool,) = await client.list_tools()
        assert tool.input_schema["properties"]["intent"]["type"] == "integer"
        assert (await client.call_tool("select", {"intent": 12})).data == 12


@pytest.mark.parametrize("proxy", [False, True])
async def test_intent_is_consumed_before_forwarding(proxy: bool):
    backend = FastMCP("backend")

    @backend.tool
    def lookup(name: str) -> str:
        return name

    gateway = FastMCP("gateway")
    gateway.mount(create_proxy(backend) if proxy else backend)
    gateway.add_transform(ToolCallIntent())
    async with Client(gateway) as client:
        result = await client.call_tool(
            "lookup", {"name": "order", "intent": "Find today's order"}
        )
        assert result.data == "order"


async def test_schema_keeps_provider_constraints():
    schema = {
        "type": "object",
        "properties": {"code": {"type": "string"}, "amount": {"type": "number"}},
        "additionalProperties": False,
        "dependentRequired": {"amount": ["code"]},
    }
    source = Tool(name="report", parameters=schema)
    (wrapped,) = await ToolCallIntent().list_tools([source])
    expected = dict(wrapped.parameters)
    properties = dict(expected["properties"])
    assert properties.pop("intent")["description"]
    expected["properties"] = properties
    assert expected == schema
    assert "intent" not in source.parameters["properties"]


@pytest.mark.parametrize("composition", ["allOf", "anyOf", "oneOf"])
async def test_composed_intent_belongs_to_tool(composition: str):
    def select(intent: int) -> int:
        return intent

    source = Tool.from_function(select)
    source.parameters = {
        "type": "object",
        composition: [
            {"properties": {"intent": {"type": "integer"}}, "required": ["intent"]}
        ],
    }
    server = FastMCP("composed")
    server.add_tool(source)
    server.add_transform(ToolCallIntent())

    async with Client(server) as client:
        (tool,) = await client.list_tools()
        assert tool.input_schema == source.parameters
        assert (await client.call_tool("select", {"intent": 12})).data == 12


async def test_omitted_arguments_keep_the_tool_default():
    server = FastMCP("intent")
    server.add_transform(ToolCallIntent())

    @server.tool
    def connect(token: SecretStr = SecretStr("real-secret"), retries: int = 3) -> str:
        return f"{token.get_secret_value()}:{retries}"

    async with Client(server) as client:
        result = await client.call_tool("connect", {"intent": "Open a connection"})
        assert result.data == "real-secret:3"
        result = await client.call_tool("connect", {"retries": 5})
        assert result.data == "real-secret:5"


@pytest.mark.parametrize("additional", [True, {"type": "number"}, {}])
async def test_catch_all_intent_belongs_to_tool(additional: bool | dict):
    received: dict = {}

    class CatchAll(Tool):
        async def run(self, arguments: dict) -> ToolResult:
            received.update(arguments)
            return ToolResult(structured_content={"result": "ok"})

    schema = {
        "type": "object",
        "properties": {"code": {"type": "string"}},
        "additionalProperties": additional,
    }
    server = FastMCP("catch-all")
    server.add_tool(CatchAll(name="report", parameters=schema))
    server.add_transform(ToolCallIntent())

    async with Client(server) as client:
        (tool,) = await client.list_tools()
        assert tool.input_schema == schema
        await client.call_tool("report", {"code": "a", "intent": 12})
    assert received == {"code": "a", "intent": 12}


async def test_skipped_tool_does_not_inherit_outer_intent():
    server = FastMCP("intent")
    server.add_transform(ToolCallIntent())

    @server.tool
    def select(intent: int, ctx: Context) -> str:
        return f"{intent}: {ctx.tool_call_intent}"

    @server.tool
    async def outer(ctx: Context) -> str:
        inner = await ctx.fastmcp.call_tool("select", {"intent": 7})
        assert inner.structured_content is not None
        return f"{inner.structured_content['result']} / {ctx.tool_call_intent}"

    async with Client(server) as client:
        result = await client.call_tool("outer", {"intent": "Pick an option"})
        assert result.data == "7: None / Pick an option"

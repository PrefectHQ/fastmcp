"""The server decorators accept `functools.partial` objects, like `add_tool` does."""

from datetime import date
from functools import partial

from fastmcp import Client, FastMCP


def add(x: int, y: int) -> int:
    """Add two numbers."""
    return x + y


def greet(greeting: str, name: str) -> str:
    return f"{greeting}, {name}!"


def read_data(prefix: str) -> str:
    return f"{prefix}data"


def read_item(prefix: str, item_id: str) -> str:
    return f"{prefix}{item_id}"


async def test_tool_decorator_accepts_partial():
    mcp = FastMCP()
    mcp.tool(partial(add, y=10), name="add_ten")
    mcp.tool(name="add_twenty")(partial(add, y=20))
    mcp.tool(partial(add, y=1))

    async with Client(mcp) as client:
        tools = {tool.name: tool for tool in await client.list_tools()}
        ten = await client.call_tool("add_ten", {"x": 1})
        twenty = await client.call_tool("add_twenty", {"x": 1})

    assert set(tools) == {"add_ten", "add_twenty", "add"}
    assert tools["add_ten"].description == "Add two numbers."
    assert tools["add_ten"].input_schema["required"] == ["x"]
    assert ten.data == 11
    assert twenty.data == 21


async def test_prompt_decorator_accepts_partial():
    mcp = FastMCP()
    mcp.prompt(partial(greet, "Hi"), name="hi")
    mcp.prompt(name="hello")(partial(greet, "Hello"))

    async with Client(mcp) as client:
        hi = await client.get_prompt("hi", {"name": "Ada"})
        hello = await client.get_prompt("hello", {"name": "Ada"})

    assert hi.messages[0].content.text == "Hi, Ada!"
    assert hello.messages[0].content.text == "Hello, Ada!"


async def test_resource_decorator_accepts_partial():
    mcp = FastMCP()
    mcp.resource("data://static")(partial(read_data, "p-"))
    mcp.resource("data://items/{item_id}")(partial(read_item, "item-"))

    async with Client(mcp) as client:
        static = await client.read_resource("data://static")
        item = await client.read_resource("data://items/5")

    assert static[0].text == "p-data"
    assert item[0].text == "item-5"


def report(team: str, day: "date") -> str:
    return f"{team} report for {day.isoformat()}"


async def test_partial_tool_with_postponed_annotation() -> None:
    mcp = FastMCP()
    mcp.tool(partial(report, "Sales"), name="report")

    async with Client(mcp) as client:
        [tool] = await client.list_tools()
        assert tool.input_schema["required"] == ["day"]
        assert tool.input_schema["properties"]["day"]["format"] == "date"
        result = await client.call_tool("report", {"day": "2026-12-21"})

    assert result.data == "Sales report for 2026-12-21"


async def test_partial_prompt_with_postponed_annotation() -> None:
    mcp = FastMCP()

    async def summary(day: "date", team: str) -> str:
        return report(team, day)

    mcp.prompt(partial(summary, team="Sales"), name="report")

    async with Client(mcp) as client:
        default = await client.get_prompt("report", {"day": "2026-12-21"})
        override = await client.get_prompt(
            "report", {"day": "2026-12-21", "team": "Support"}
        )

    assert default.messages[0].content.text == "Sales report for 2026-12-21"
    assert override.messages[0].content.text == "Support report for 2026-12-21"


async def test_partial_template_with_postponed_annotation() -> None:
    mcp = FastMCP()
    mcp.resource("reports://sales/{day}")(partial(report, "Sales"))

    async with Client(mcp) as client:
        [result] = await client.read_resource("reports://sales/2026-12-21")

    assert result.text == "Sales report for 2026-12-21"

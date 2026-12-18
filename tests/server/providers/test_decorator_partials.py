"""The server decorators accept `functools.partial` objects, like `add_tool` does."""

from functools import partial

from fastmcp import Client, FastMCP


def add(x: int, y: int) -> int:
    """Add two numbers."""
    return x + y


def greet(greeting: str, name: str) -> str:
    """Greet someone."""
    return f"{greeting}, {name}!"


def read_data(prefix: str) -> str:
    """Read data."""
    return f"{prefix}data"


def read_item(prefix: str, item_id: str) -> str:
    """Read an item."""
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


async def test_partial_components_use_wrapped_name_and_docstring():
    """A partial inherits the wrapped callable's name and docstring."""
    mcp = FastMCP()
    mcp.prompt(partial(greet, "Hi"))
    mcp.resource("data://static")(partial(read_data, "p-"))
    mcp.resource("data://items/{item_id}")(partial(read_item, "item-"))

    async with Client(mcp) as client:
        prompts = await client.list_prompts()
        resources = await client.list_resources()
        templates = await client.list_resource_templates()

        assert [(p.name, p.description) for p in prompts] == [
            ("greet", "Greet someone.")
        ]
        assert [(r.name, r.description) for r in resources] == [
            ("read_data", "Read data.")
        ]
        assert [(t.name, t.description) for t in templates] == [
            ("read_item", "Read an item.")
        ]


async def test_partial_explicit_docstring_wins():
    """An explicit __doc__ on the partial overrides the wrapped docstring."""
    from functools import partial as make_partial

    decorated = make_partial(greet, "Hi")
    decorated.__doc__ = "Custom partial docs."

    mcp = FastMCP()
    mcp.prompt(decorated)

    async with Client(mcp) as client:
        prompts = await client.list_prompts()

    assert [(p.name, p.description) for p in prompts] == [
        ("greet", "Custom partial docs.")
    ]

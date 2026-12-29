"""Tests for argument transformation in tool transforms."""

import re
from dataclasses import dataclass
from typing import Annotated, Any

import pytest
from mcp_types import TextContent
from pydantic import BaseModel, Field, model_validator
from typing_extensions import TypedDict

from fastmcp import FastMCP
from fastmcp.client.client import Client
from fastmcp.exceptions import ToolError, ValidationError
from fastmcp.tools import Tool, forward, forward_raw
from fastmcp.tools.function_tool import FunctionTool
from fastmcp.tools.tool_transform import (
    ArgTransform,
)


def get_property(tool: Tool, name: str) -> dict[str, Any]:
    return tool.parameters["properties"][name]


@pytest.fixture
def add_tool() -> FunctionTool:
    def add(
        old_x: Annotated[int, Field(description="old_x description")], old_y: int = 10
    ) -> int:
        print("running!")
        return old_x + old_y

    return Tool.from_function(add)


async def test_tool_transform_chaining(add_tool):
    """Test that transformed tools can be transformed again."""
    # First transformation: a -> x
    tool1 = Tool.from_tool(add_tool, transform_args={"old_x": ArgTransform(name="x")})

    # Second transformation: x -> final_x, using tool1
    tool2 = Tool.from_tool(tool1, transform_args={"x": ArgTransform(name="final_x")})

    result = await tool2.run(arguments={"final_x": 5})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "15"

    # Transform tool1 with custom function that handles all parameters
    async def custom(final_x: int, **kwargs) -> str:
        result = await forward(final_x=final_x, **kwargs)
        assert isinstance(result.content[0], TextContent)
        return f"custom {result.content[0].text}"  # Extract text from content

    tool3 = Tool.from_tool(
        tool1, transform_fn=custom, transform_args={"x": ArgTransform(name="final_x")}
    )
    result = await tool3.run(arguments={"final_x": 3, "old_y": 5})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "custom 8"


@pytest.mark.parametrize("rename", [False, True])
@pytest.mark.parametrize("override_default", [False, True])
async def test_mutable_schema_default_is_isolated_between_calls(
    rename: bool, override_default: bool
) -> None:
    def append_event(
        config: dict[str, Any] = Field(default={"events": []}),
    ) -> int:
        config["events"].append("call")
        return len(config["events"])

    parent = Tool.from_function(append_event)
    arg_name = "settings" if rename else "config"
    transform = (
        ArgTransform(name=arg_name, default={"events": []})
        if override_default
        else ArgTransform(name=arg_name)
    )
    transformed = Tool.from_tool(parent, transform_args={"config": transform})
    server = FastMCP()
    server.add_tool(transformed)

    async with Client(server) as client:
        for _ in range(2):
            result = await client.call_tool("append_event", {})
            assert result.data == 1
            tools = await client.list_tools()
            assert tools[0].input_schema["properties"][arg_name]["default"] == {
                "events": []
            }
            assert get_property(parent, "config")["default"] == {"events": []}


async def test_custom_transform_does_not_mutate_schema_default() -> None:
    def append_event(config: dict[str, Any]) -> int:
        config["events"].append("call")
        return len(config["events"])

    transformed = Tool.from_tool(
        Tool.from_function(append_event),
        transform_fn=append_event,
        transform_args={"config": ArgTransform(default={"events": []})},
    )

    for _ in range(2):
        result = await transformed.run({})
        assert result.structured_content == {"result": 1}
        assert get_property(transformed, "config")["default"] == {"events": []}

    supplied = {"events": ["existing"]}
    result = await transformed.run({"config": supplied})
    assert result.structured_content == {"result": 2}
    assert supplied == {"events": ["existing", "call"]}
    assert get_property(transformed, "config")["default"] == {"events": []}


class MyModel(BaseModel):
    x: int
    y: str


@dataclass
class MyDataclass:
    x: int
    y: str


class MyTypedDict(TypedDict):
    x: int
    y: str


@pytest.mark.parametrize(
    "py_type, json_type",
    [
        (int, "integer"),
        (str, "string"),
        (float, "number"),
        (bool, "boolean"),
        (MyModel, "object"),
        (MyDataclass, "object"),
        (MyTypedDict, "object"),
    ],
)
def test_arg_transform_type_handling(add_tool, py_type, json_type):
    new_tool = Tool.from_tool(
        add_tool, transform_args={"old_x": ArgTransform(type=py_type)}
    )
    prop = get_property(new_tool, "old_x")
    assert prop["type"] == json_type


def test_arg_transform_annotated_types(add_tool):
    new_tool = Tool.from_tool(
        add_tool,
        transform_args={
            "old_x": ArgTransform(
                type=Annotated[int, Field(ge=0, le=100)], description="A number 0-100"
            )
        },
    )
    prop = get_property(new_tool, "old_x")
    assert prop["type"] == "integer"
    assert prop["description"] == "A number 0-100"
    assert prop["minimum"] == 0
    assert prop["maximum"] == 100


def test_arg_transform_precedence_over_function_without_kwargs():
    def base(x: int) -> int:
        return x

    tool = Tool.from_function(base)
    new_tool = Tool.from_tool(
        tool, transform_args={"x": ArgTransform(type=str, description="String input")}
    )

    prop = get_property(new_tool, "x")
    assert prop["type"] == "string"
    assert prop["description"] == "String input"


async def test_arg_transform_precedence_over_function_with_kwargs():
    """Test that ArgTransform attributes take precedence over function signature (with **kwargs)."""

    @Tool.from_function
    def base(x: int, y: str = "base_default") -> str:
        return f"{x}: {y}"

    # Function signature has different types/defaults than ArgTransform
    async def custom_fn(x: str = "function_default", **kwargs) -> str:
        result = await forward(x=x, **kwargs)
        assert isinstance(result.content[0], TextContent)
        return f"custom: {result.content[0].text}"

    tool = Tool.from_tool(
        base,
        transform_fn=custom_fn,
        transform_args={
            "x": ArgTransform(type=int, default=42),  # Different type and default
            "y": ArgTransform(description="ArgTransform description"),
        },
    )

    # ArgTransform should take precedence
    x_prop = get_property(tool, "x")
    y_prop = get_property(tool, "y")

    assert x_prop["type"] == "integer"  # ArgTransform type wins over function's str
    assert x_prop["default"] == 42  # ArgTransform default wins over function's default
    assert (
        y_prop["description"] == "ArgTransform description"
    )  # ArgTransform description

    # x should not be required due to ArgTransform default
    assert "x" not in tool.parameters["required"]

    # Test it works at runtime
    result = await tool.run(arguments={"y": "test"})
    # Should use ArgTransform default of 42
    assert isinstance(result.content[0], TextContent)
    assert "42: test" in result.content[0].text


def test_arg_transform_combined_attributes(add_tool):
    new_tool = Tool.from_tool(
        add_tool,
        transform_args={
            "old_x": ArgTransform(
                name="new_x",
                description="New description",
                type=str,
            )
        },
    )

    prop = get_property(new_tool, "new_x")
    assert prop["type"] == "string"
    assert prop["description"] == "New description"
    assert "old_x" not in new_tool.parameters["properties"]


async def test_arg_transform_type_precedence_runtime():
    """Test that ArgTransform type changes work correctly at runtime."""

    @Tool.from_function
    def base(x: int, y: int = 10) -> int:
        return x + y

    # Transform x to string type but keep same logic
    async def custom_fn(x: str, y: int = 10) -> str:
        # Convert string back to int for the original function
        result = await forward_raw(x=int(x), y=y)
        # Extract the text from the result
        assert isinstance(result.content[0], TextContent)
        result_text = result.content[0].text
        return f"String input '{x}' converted to result: {result_text}"

    tool = Tool.from_tool(
        base, transform_fn=custom_fn, transform_args={"x": ArgTransform(type=str)}
    )

    # Verify schema shows string type
    assert get_property(tool, "x")["type"] == "string"

    # Test it works with string input
    result = await tool.run(arguments={"x": "5", "y": 3})
    assert isinstance(result.content[0], TextContent)
    assert "String input '5'" in result.content[0].text
    assert "result: 8" in result.content[0].text


async def test_hidden_rename_does_not_leak_factory_into_visible_sibling():
    """A hidden parameter renamed to a visible sibling's name must not
    override that sibling's schema default with its factory value."""

    @Tool.from_function
    def base_tool(x: str = "x-default", y: str = "y-default") -> str:
        return f"{x}|{y}"

    new_tool = Tool.from_tool(
        base_tool,
        transform_args={
            "x": ArgTransform(name="y", hide=True, default_factory=lambda: "factory")
        },
    )

    result = await new_tool.run(arguments={})
    assert isinstance(result.content[0], TextContent)
    # x is forwarded its factory value; y must keep its schema default
    assert result.content[0].text == "factory|y-default"


async def test_arg_transform_default_factory():
    """Test ArgTransform with default_factory for hidden parameters."""
    import asyncio
    import time

    @Tool.from_function
    def base_tool(x: int, timestamp: float) -> str:
        return f"{x}_{timestamp}"

    new_tool = Tool.from_tool(
        base_tool,
        transform_args={
            "timestamp": ArgTransform(hide=True, default_factory=time.time)
        },
    )

    result1 = await new_tool.run(arguments={"x": 1})
    await asyncio.sleep(0.01)
    result2 = await new_tool.run(arguments={"x": 2})

    # Each call should get a different timestamp
    assert isinstance(result1.content[0], TextContent)
    assert isinstance(result2.content[0], TextContent)
    assert result1.content[0].text != result2.content[0].text
    assert "1_" in result1.content[0].text
    assert "2_" in result2.content[0].text


async def test_arg_transform_default_factory_called_each_time():
    """Test that default_factory is called for each tool execution."""

    call_count = {"count": 0}

    def get_counter():
        call_count["count"] += 1
        return call_count["count"]

    @Tool.from_function
    def base_tool(x: int, counter: int) -> str:
        return f"{x}_{counter}"

    new_tool = Tool.from_tool(
        base_tool,
        transform_args={
            "counter": ArgTransform(hide=True, default_factory=get_counter)
        },
    )

    result1 = await new_tool.run(arguments={"x": 1})
    result2 = await new_tool.run(arguments={"x": 2})
    result3 = await new_tool.run(arguments={"x": 3})

    # Each call should increment the counter
    assert isinstance(result1.content[0], TextContent)
    assert isinstance(result2.content[0], TextContent)
    assert isinstance(result3.content[0], TextContent)
    assert "1_1" in result1.content[0].text
    assert "2_2" in result2.content[0].text
    assert "3_3" in result3.content[0].text


async def test_arg_transform_hidden_with_default_factory():
    """Test that hidden parameters with default_factory work correctly."""

    @Tool.from_function
    def base_tool(x: int, session_id: str) -> str:
        return f"{x}_{session_id}"

    import uuid

    new_tool = Tool.from_tool(
        base_tool,
        transform_args={
            "session_id": ArgTransform(
                hide=True, default_factory=lambda: str(uuid.uuid4())
            )
        },
    )

    result = await new_tool.run(arguments={"x": 1})
    # Should have a UUID in the result
    assert isinstance(result.content[0], TextContent)
    assert "1_" in result.content[0].text
    assert len(result.content[0].text.split("_")[1]) > 10


async def test_arg_transform_default_and_factory_raises_error():
    """Test that providing both default and default_factory raises an error."""
    with pytest.raises(
        ValueError, match="Cannot specify both 'default' and 'default_factory'"
    ):
        ArgTransform(default=10, default_factory=lambda: 20)


async def test_arg_transform_default_factory_requires_hide():
    """Test that default_factory requires hide=True."""
    with pytest.raises(
        ValueError, match="default_factory can only be used with hide=True"
    ):
        ArgTransform(default_factory=lambda: 10)


async def test_arg_transform_required_true(add_tool):
    """Test ArgTransform with required=True."""
    new_tool = Tool.from_tool(
        add_tool,
        transform_args={"old_y": ArgTransform(required=True)},
    )

    # old_y should now be required (even though it had a default)
    assert "old_y" in new_tool.parameters["required"]


async def test_arg_transform_required_false():
    """Test ArgTransform with required=False by setting a default."""

    def func(x: int, y: int) -> int:
        return x + y

    tool = Tool.from_function(func)
    # Setting a default makes it not required
    new_tool = Tool.from_tool(tool, transform_args={"y": ArgTransform(default=0)})

    # y should not be required since it has a default
    assert "y" not in new_tool.parameters.get("required", [])


async def test_arg_transform_required_with_rename(add_tool):
    """Test ArgTransform with required and rename."""
    new_tool = Tool.from_tool(
        add_tool,
        transform_args={"old_y": ArgTransform(name="new_y", required=True)},
    )

    # new_y should be required
    assert "new_y" in new_tool.parameters["required"]
    assert "old_y" not in new_tool.parameters["properties"]


async def test_arg_transform_required_true_with_default_raises_error():
    """Test that required=True with default raises an error."""
    with pytest.raises(
        ValueError, match="Cannot specify 'required=True' with 'default'"
    ):
        ArgTransform(required=True, default=42)


async def test_arg_transform_required_true_with_factory_raises_error():
    """Test that required=True with default_factory raises an error."""
    with pytest.raises(
        ValueError, match="default_factory can only be used with hide=True"
    ):
        ArgTransform(required=True, default_factory=lambda: 42)


async def test_arg_transform_required_no_change():
    """Test that not specifying required doesn't change existing required status."""

    def func(x: int, y: int) -> int:
        return x + y

    tool = Tool.from_function(func)
    # Both x and y are required in original
    assert "x" in tool.parameters["required"]
    assert "y" in tool.parameters["required"]

    # Not specifying required should keep x required
    new_tool = Tool.from_tool(
        tool, transform_args={"x": ArgTransform(description="Updated x")}
    )

    # x should still be required, and y should still be
    assert "x" in new_tool.parameters.get("required", [])
    assert "y" in new_tool.parameters["required"]


async def test_arg_transform_hide_and_required_raises_error():
    """Test that hide=True and required=True together raises an error."""
    with pytest.raises(
        ValueError, match="Cannot specify both 'hide=True' and 'required=True'"
    ):
        ArgTransform(hide=True, required=True)


class TestEnableDisable:
    async def test_transform_disabled_tool(self):
        """
        Tests that a transformed tool can run even if the parent tool is disabled via server.
        """
        mcp = FastMCP()

        @mcp.tool
        def add(x: int, y: int = 10) -> int:
            return x + y

        # Get the registered Tool object from the server
        add_tool = await mcp._local_provider.get_tool("add")
        assert isinstance(add_tool, Tool)
        new_add = Tool.from_tool(add_tool, name="new_add")
        mcp.add_tool(new_add)

        # Disable original tool, but new_add should still work
        mcp.disable(names={"add"}, components={"tool"})

        async with Client(mcp) as client:
            tools = await client.list_tools()
            assert {tool.name for tool in tools} == {"new_add"}

            result = await client.call_tool("new_add", {"x": 1, "y": 2})
            assert isinstance(result.content[0], TextContent)
            assert result.content[0].text == "3"

            with pytest.raises(ToolError):
                await client.call_tool("add", {"x": 1, "y": 2})

    async def test_disable_transformed_tool(self):
        mcp = FastMCP()

        @mcp.tool
        def add(x: int, y: int = 10) -> int:
            return x + y

        # Get the registered Tool object from the server
        add_tool = await mcp._local_provider.get_tool("add")
        assert isinstance(add_tool, Tool)
        new_add = Tool.from_tool(add_tool, name="new_add")
        mcp.add_tool(new_add)

        # Disable both tools via server
        mcp.disable(names={"add"}, components={"tool"}).disable(
            names={"new_add"}, components={"tool"}
        )

        async with Client(mcp) as client:
            tools = await client.list_tools()
            assert len(tools) == 0

            with pytest.raises(ToolError):
                await client.call_tool("new_add", {"x": 1, "y": 2})


class SearchFilters(BaseModel):
    limit: Annotated[int, Field(le=100)]


def search(
    q: str, n: Annotated[int, Field(le=10)] = 5, f: SearchFilters | None = None
) -> str:
    return q


async def call_tool_error(tool: Tool, arguments: dict[str, Any]) -> str:
    mcp = FastMCP()
    mcp.add_tool(tool)
    async with Client(mcp) as client:
        result = await client.call_tool(tool.name, arguments, raise_on_error=False)
    assert result.is_error
    assert isinstance(result.content[0], TextContent)
    return result.content[0].text


class TestRenamedArgValidationErrors:
    """Validation errors name the arguments the transformed tool exposes."""

    @pytest.fixture
    def find_tool(self) -> Tool:
        return Tool.from_tool(
            Tool.from_function(search),
            name="find",
            transform_args={
                "q": ArgTransform(name="query"),
                "n": ArgTransform(name="max_results"),
                "f": ArgTransform(name="filters"),
            },
        )

    @pytest.mark.parametrize(
        ("arguments", "location"),
        [
            ({"query": "x", "max_results": 50}, "max_results"),
            ({"query": "x", "filters": {"limit": 500}}, "filters.limit"),
        ],
    )
    async def test_error_uses_renamed_arg(
        self, find_tool: Tool, arguments: dict[str, Any], location: str
    ):
        error = await call_tool_error(find_tool, arguments)
        assert error.splitlines()[1] == location

    async def test_error_uses_outermost_name_when_chained(self, find_tool: Tool):
        lookup_tool = Tool.from_tool(
            find_tool,
            name="lookup",
            transform_args={"max_results": ArgTransform(name="limit")},
        )
        error = await call_tool_error(lookup_tool, {"query": "x", "limit": 50})
        assert error.splitlines()[1] == "limit"

    async def test_error_unchanged_without_renames(self):
        search_tool = Tool.from_function(search)
        find_tool = Tool.from_tool(search_tool, name="find")
        arguments = {"q": "x", "n": 50}
        assert await call_tool_error(find_tool, arguments) == await call_tool_error(
            search_tool, arguments
        )


class TestInvalidArgumentErrors:
    """A missing or unknown argument is the caller's mistake, not a server fault."""

    @pytest.fixture
    def find_tool(self) -> Tool:
        return Tool.from_tool(
            Tool.from_function(search),
            name="find",
            transform_args={"q": ArgTransform(name="query")},
        )

    @pytest.mark.parametrize(
        ("arguments", "message"),
        [
            ({}, "Missing required argument(s): query"),
            ({"query": "x", "zz": 1}, "Got unexpected keyword argument(s): zz"),
        ],
    )
    async def test_reported_as_validation_error(
        self, find_tool: Tool, arguments: dict[str, Any], message: str
    ):
        with pytest.raises(ValidationError, match=re.escape(message)):
            await find_tool.run(arguments)

    async def test_not_masked(self, find_tool: Tool):
        mcp = FastMCP(mask_error_details=True)
        mcp.add_tool(find_tool)
        async with Client(mcp) as client:
            result = await client.call_tool("find", {}, raise_on_error=False)
        assert isinstance(result.content[0], TextContent)
        assert result.content[0].text == "Missing required argument(s): query"


class TestArgTransformTypeIsEnforced:
    """A call must fit the type `ArgTransform(type=...)` advertises."""

    Limit = Annotated[int, Field(ge=1, le=50)]

    @pytest.mark.parametrize("with_fn", [False, True])
    @pytest.mark.parametrize("strict", [False, True])
    async def test_tightened_argument(self, with_fn: bool, strict: bool):
        received: list[int] = []

        def search(query: str, limit: int = 10) -> str:
            received.append(limit)
            return query

        async def custom(**kwargs: Any):
            return await forward(**kwargs)

        mcp = FastMCP(strict_input_validation=strict)
        mcp.add_tool(
            Tool.from_tool(
                search,
                name="find",
                transform_fn=custom if with_fn else None,
                transform_args={
                    "limit": ArgTransform(name="max_results", type=self.Limit)
                },
            )
        )

        async with Client(mcp) as client:
            for refused in (0, 51):
                with pytest.raises(
                    ToolError, match=r"(?s)call\[find\]\nmax_results\n.*equal to"
                ):
                    await client.call_tool(
                        "find", {"query": "q", "max_results": refused}
                    )
            assert received == []

            await client.call_tool("find", {"query": "q", "max_results": 50})
            await client.call_tool("find", {"query": "q"})
            assert received == [50, 10]

    async def test_every_bad_argument_is_reported(self):
        def add(a: int, b: int) -> int:
            return a + b

        tool = Tool.from_tool(
            add,
            transform_args={
                "a": ArgTransform(type=self.Limit),
                "b": ArgTransform(type=self.Limit),
            },
        )
        with pytest.raises(
            ValidationError, match=r"(?s)2 validation errors.*\na\n.*\nb\n"
        ):
            await tool.run({"a": 0, "b": 0})

    async def test_parent_receives_the_arguments_as_sent(self):
        """Checking an argument neither converts it nor lets a validator change it."""

        class Filter(BaseModel):
            tag: str

            @model_validator(mode="before")
            @classmethod
            def drop_legacy_key(cls, data: Any) -> Any:
                data.pop("legacy", None)
                return data

        def search(filters: dict[str, Any]) -> dict[str, Any]:
            return filters

        tool = Tool.from_tool(
            search, transform_args={"filters": ArgTransform(type=Filter)}
        )
        sent = {"tag": "news", "legacy": 1}
        result = await tool.run({"filters": sent})
        assert result.structured_content == {"tag": "news", "legacy": 1}

        with pytest.raises(ValidationError, match=r"filters\.tag"):
            await tool.run({"filters": {}})

    async def test_transform_fn_may_forward_the_parent_type(self):
        """The advertised type binds the caller, not what `forward()` is given."""

        def double(x: int) -> int:
            return x * 2

        async def from_text(x: str):
            return await forward(x=len(x))

        tool = Tool.from_tool(
            double,
            transform_fn=from_text,
            transform_args={"x": ArgTransform(type=str)},
        )
        result = await tool.run({"x": "abc"})
        assert result.structured_content == {"result": 6}

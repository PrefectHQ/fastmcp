"""Core tool transform functionality."""

import asyncio
import inspect
import json
import re
import time
from dataclasses import dataclass
from typing import Annotated, Any, Literal

import jsonschema
import pytest
from mcp_types import Icon, TextContent
from pydantic import BaseModel, ConfigDict, Field, SecretStr, with_config

from fastmcp import FastMCP
from fastmcp.client.client import Client
from fastmcp.dependencies import CurrentContext, Depends
from fastmcp.exceptions import ValidationError
from fastmcp.server.context import Context
from fastmcp.tools import Tool, forward, forward_raw, tool
from fastmcp.tools.base import ToolResult
from fastmcp.tools.function_tool import FunctionTool
from fastmcp.tools.tool_transform import (
    ArgTransform,
    ArgTransformConfig,
    TransformedTool,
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


def test_tool_from_tool_no_change(add_tool):
    new_tool = Tool.from_tool(add_tool)
    assert isinstance(new_tool, TransformedTool)
    assert new_tool.parameters == add_tool.parameters
    assert new_tool.name == add_tool.name
    assert new_tool.description == add_tool.description


def test_transformed_tool_required_order_is_deterministic():
    """`required` must follow property order, not set iteration order.

    Set iteration order varies with PYTHONHASHSEED, which broke snapshot
    tests of tools/list output across processes.
    """

    def fn(alpha: int, beta: str, gamma: float, delta: bool, epsilon: int) -> str:
        return "x"

    base = Tool.from_function(fn)
    transformed = Tool.from_tool(base, transform_args={"alpha": ArgTransform(name="a")})
    props = list(transformed.parameters["properties"])
    assert transformed.parameters["required"] == props
    assert props == ["a", "beta", "gamma", "delta", "epsilon"]


def test_from_tool_accepts_decorated_function():
    @tool
    def search(q: str, limit: int = 10) -> list[str]:
        """Search for items."""
        return [f"Result {i} for {q}" for i in range(limit)]

    transformed = Tool.from_tool(
        search,
        name="find_items",
        transform_args={"q": ArgTransform(name="query")},
    )
    assert isinstance(transformed, TransformedTool)
    assert transformed.name == "find_items"
    assert "query" in transformed.parameters["properties"]
    assert "q" not in transformed.parameters["properties"]


def test_from_tool_accepts_plain_function():
    def search(q: str, limit: int = 10) -> list[str]:
        return [f"Result {i} for {q}" for i in range(limit)]

    transformed = Tool.from_tool(
        search,
        name="find_items",
        transform_args={"q": ArgTransform(name="query")},
    )
    assert isinstance(transformed, TransformedTool)
    assert transformed.name == "find_items"
    assert "query" in transformed.parameters["properties"]


def test_from_tool_decorated_function_preserves_metadata():
    @tool(description="Custom description")
    def search(q: str) -> list[str]:
        """Original description."""
        return []

    transformed = Tool.from_tool(search)
    assert transformed.parent_tool.description == "Custom description"


def test_from_tool_preserves_icons():
    icons = [Icon(src="https://example.com/search.png")]

    @tool(icons=icons)
    def search(q: str) -> list[str]:
        return []

    transformed = Tool.from_tool(search, name="find_items")
    assert transformed.icons == icons
    assert transformed.to_mcp_tool().icons == icons


async def test_from_tool_decorated_function_runs(add_tool):
    @tool
    def add(x: int, y: int = 10) -> int:
        return x + y

    transformed = Tool.from_tool(
        add,
        transform_args={"x": ArgTransform(name="a")},
    )
    result = await transformed.run(arguments={"a": 3, "y": 5})
    assert result.structured_content == {"result": 8}


async def test_renamed_arg_description_is_maintained(add_tool):
    new_tool = Tool.from_tool(
        add_tool, transform_args={"old_x": ArgTransform(name="new_x")}
    )
    assert (
        new_tool.parameters["properties"]["new_x"]["description"] == "old_x description"
    )


async def test_tool_defaults_are_maintained_on_unmapped_args(add_tool):
    new_tool = Tool.from_tool(
        add_tool, transform_args={"old_x": ArgTransform(name="new_x")}
    )
    result = await new_tool.run(arguments={"new_x": 1})
    # The parent tool returns int which gets wrapped as structured output
    assert result.structured_content == {"result": 11}


async def test_tool_defaults_are_maintained_on_mapped_args(add_tool):
    new_tool = Tool.from_tool(
        add_tool, transform_args={"old_y": ArgTransform(name="new_y")}
    )
    result = await new_tool.run(arguments={"old_x": 1})
    # The parent tool returns int which gets wrapped as structured output
    assert result.structured_content == {"result": 11}


async def test_omitted_arg_uses_parent_python_default():
    @Tool.from_function
    def connect(token: SecretStr = SecretStr("s3cr3t")) -> str:
        return token.get_secret_value()

    renamed = Tool.from_tool(connect, name="connect_renamed")
    result = await renamed.run(arguments={})
    assert result.structured_content == {"result": "s3cr3t"}


async def test_omitted_arg_uses_transform_fn_python_default():
    @Tool.from_function
    def parent(token: str) -> str:
        return token

    async def child(token: SecretStr = SecretStr("s3cr3t")) -> ToolResult:
        return await forward(token=token.get_secret_value())

    tool = Tool.from_tool(parent, transform_fn=child)
    result = await tool.run(arguments={})
    assert result.structured_content == {"result": "s3cr3t"}


async def test_arg_transform_default_applies_when_name_is_none():
    @Tool.from_function
    def parent(x: int) -> int:
        return x

    config = ArgTransformConfig(name=None, default=5)
    tool = Tool.from_tool(parent, transform_args={"x": config.to_arg_transform()})
    result = await tool.run(arguments={})
    assert result.structured_content == {"result": 5}


async def test_omitted_arg_gets_parent_default_advertised_over_transform_fn():
    @Tool.from_function
    def parent(x: int = 1) -> int:
        return x

    async def child(x: int = 2) -> ToolResult:
        return await forward(x=x)

    tool = Tool.from_tool(parent, transform_fn=child)
    assert tool.parameters["properties"]["x"]["default"] == 1
    result = await tool.run(arguments={})
    assert result.structured_content == {"result": 1}


async def test_omitted_arg_gets_parent_default_when_transform_fn_has_none():
    @Tool.from_function
    def parent(x: int = 1) -> int:
        return x

    async def child(x: int) -> ToolResult:
        return await forward(x=x)

    tool = Tool.from_tool(parent, transform_fn=child)
    assert tool.parameters["properties"]["x"]["default"] == 1
    result = await tool.run(arguments={})
    assert result.structured_content == {"result": 1}


async def test_omitted_arg_default_reaches_kwargs_transform_fn():
    @Tool.from_function
    def parent(x: int = 1) -> int:
        return x

    async def child(**kwargs: Any) -> int:
        return kwargs["x"]

    tool = Tool.from_tool(parent, transform_fn=child)
    result = await tool.run(arguments={})
    assert result.structured_content == {"result": 1}


async def test_renamed_arg_uses_arg_transform_default():
    @Tool.from_function
    def parent(x: int = 1) -> int:
        return x

    tool = Tool.from_tool(
        parent, transform_args={"x": ArgTransform(name="y", default=5)}
    )
    result = await tool.run(arguments={})
    assert result.structured_content == {"result": 5}


async def test_omitted_arg_uses_python_default_through_client():
    mcp = FastMCP("demo")

    @mcp.tool
    def connect(token: SecretStr = SecretStr("s3cr3t")) -> str:
        return token.get_secret_value()

    parent = await mcp.get_tool("connect")
    assert parent is not None
    mcp.add_tool(Tool.from_tool(parent, name="connect_renamed"))

    async with Client(mcp) as client:
        result = await client.call_tool("connect_renamed", {})
    assert result.data == "s3cr3t"


async def test_inherited_mutable_default_is_fresh_on_each_call():
    def tag(tags: list[str] = []) -> list[str]:  # noqa: B006
        return tags

    async def append_tag(tags: list[str]) -> ToolResult:
        tags.append("seen")
        return await forward(tags=tags)

    mcp = FastMCP("demo")
    mcp.add_tool(Tool.from_tool(Tool.from_function(tag), transform_fn=append_tag))

    async with Client(mcp) as client:
        first = await client.call_tool("tag", {})
        second = await client.call_tool("tag", {})
    assert first.data == second.data == ["seen"]
    assert inspect.signature(tag).parameters["tags"].default == []


async def test_transform_fn_mutable_default_is_fresh_on_each_call():
    def tag(tags: list[str]) -> list[str]:
        return tags

    async def append_tag(tags: list[str] = []) -> ToolResult:  # noqa: B006
        tags.append("seen")
        return await forward(tags=tags)

    mcp = FastMCP("demo")
    mcp.add_tool(Tool.from_tool(Tool.from_function(tag), transform_fn=append_tag))

    async with Client(mcp) as client:
        first = await client.call_tool("tag", {})
        second = await client.call_tool("tag", {})
    assert first.data == second.data == ["seen"]
    assert inspect.signature(append_tag).parameters["tags"].default == []


async def test_omitted_arg_with_field_default_on_transform_fn():
    @Tool.from_function
    def parent(limit: int = 10) -> int:
        return limit

    async def child(limit: int = Field(10, description="Max results")) -> ToolResult:
        return await forward(limit=limit)

    async def annotated_child(
        limit: Annotated[int, Field(default=10, description="Max results")],
    ) -> ToolResult:
        return await forward(limit=limit)

    for fn in (child, annotated_child):
        tool = Tool.from_tool(parent, transform_fn=fn)
        result = await tool.run(arguments={})
        assert result.structured_content == {"result": 10}


async def _secret_field_child(
    token: SecretStr = Field(default=SecretStr("s3cr3t")),
) -> ToolResult:
    return await forward(token=token.get_secret_value())


async def _secret_annotated_child(
    token: Annotated[SecretStr, Field(default=SecretStr("s3cr3t"))],
) -> ToolResult:
    return await forward(token=token.get_secret_value())


async def _secret_factory_child(
    token: SecretStr = Field(default_factory=lambda: SecretStr("s3cr3t")),
) -> ToolResult:
    return await forward(token=token.get_secret_value())


@pytest.mark.parametrize(
    "child", [_secret_field_child, _secret_annotated_child, _secret_factory_child]
)
async def test_omitted_arg_uses_transform_fn_field_default_through_client(child):
    mcp = FastMCP("demo")

    @mcp.tool
    def connect(token: str) -> str:
        return token

    parent = await mcp.get_tool("connect")
    assert parent is not None
    mcp.add_tool(Tool.from_tool(parent, name="connect_child", transform_fn=child))

    async with Client(mcp) as client:
        result = await client.call_tool("connect_child", {})
    assert result.data == "s3cr3t"


async def test_omitted_arg_gets_parent_default_advertised_over_field_default():
    @Tool.from_function
    def parent(x: int = 1) -> int:
        return x

    async def child(x: int = Field(default=2)) -> ToolResult:
        return await forward(x=x)

    tool = Tool.from_tool(parent, transform_fn=child)
    assert tool.parameters["properties"]["x"]["default"] == 1
    result = await tool.run(arguments={})
    assert result.structured_content == {"result": 1}


async def _call_through_client(*tools: Tool, name: str) -> Any:
    mcp = FastMCP("demo")
    for t in tools:
        mcp.add_tool(t)
    async with Client(mcp) as client:
        result = await client.call_tool(name, {})
    return result.data


def _secret_parent(default: str = "parent") -> FunctionTool:
    def connect(token: SecretStr = SecretStr(default)) -> str:
        return token.get_secret_value()

    return Tool.from_function(connect)


async def _forward_secret_plain(token: SecretStr = SecretStr("child")) -> ToolResult:
    return await forward(token=token)


async def _forward_secret_field(
    token: SecretStr = Field(default=SecretStr("child")),
) -> ToolResult:
    return await forward(token=token)


@pytest.mark.parametrize(
    "transform_fn", [None, _forward_secret_plain, _forward_secret_field]
)
async def test_secret_arg_transform_default_wins_through_client(transform_fn):
    """An ArgTransform's non-JSON default is passed as its Python value."""
    transformed = Tool.from_tool(
        _secret_parent(),
        name="override",
        transform_fn=transform_fn,
        transform_args={"token": ArgTransform(default=SecretStr("override"))},
    )

    assert await _call_through_client(transformed, name="override") == "override"


@pytest.mark.parametrize("transform_fn", [_forward_secret_plain, _forward_secret_field])
async def test_parent_secret_default_wins_over_transform_fn_secret_default(
    transform_fn,
):
    """The parent's default is the advertised one, so an omitted argument gets
    the parent's secret, not the transform_fn's, even though both show the
    same masked value in the schema."""
    transformed = Tool.from_tool(
        _secret_parent(), name="child", transform_fn=transform_fn
    )

    assert transformed.parameters["properties"]["token"]["default"] == "**********"
    assert await _call_through_client(transformed, name="child") == "parent"


async def test_required_transform_fn_param_gets_parent_secret_default():
    async def child(token: SecretStr) -> ToolResult:
        return await forward(token=token)

    transformed = Tool.from_tool(_secret_parent(), name="child", transform_fn=child)

    assert await _call_through_client(transformed, name="child") == "parent"


async def test_kwargs_transform_fn_gets_parent_secret_default():
    seen: dict[str, Any] = {}

    async def child(**kwargs: Any) -> ToolResult:
        seen.update(kwargs)
        return await forward(**kwargs)

    transformed = Tool.from_tool(_secret_parent(), name="child", transform_fn=child)

    assert await _call_through_client(transformed, name="child") == "parent"
    assert isinstance(seen["token"], SecretStr)


async def test_chained_transform_keeps_python_default():
    """A transform of a transform gets the inner transform's Python default."""
    inner = Tool.from_tool(
        _secret_parent(),
        name="inner",
        transform_args={"token": ArgTransform(default=SecretStr("inner"))},
    )

    async def child(**kwargs: Any) -> ToolResult:
        return await forward(**kwargs)

    outer = Tool.from_tool(inner, name="outer", transform_fn=child)
    renamed = Tool.from_tool(inner, name="renamed")

    assert await _call_through_client(outer, name="outer") == "inner"
    assert await _call_through_client(renamed, name="renamed") == "inner"


def test_tool_change_arg_name(add_tool):
    new_tool = Tool.from_tool(
        add_tool, transform_args={"old_x": ArgTransform(name="new_x")}
    )

    assert sorted(new_tool.parameters["properties"]) == ["new_x", "old_y"]
    assert get_property(new_tool, "new_x") == get_property(add_tool, "old_x")
    assert get_property(new_tool, "old_y") == get_property(add_tool, "old_y")
    assert new_tool.parameters["required"] == ["new_x"]


def test_tool_change_arg_description(add_tool):
    new_tool = Tool.from_tool(
        add_tool, transform_args={"old_x": ArgTransform(description="new description")}
    )
    assert get_property(new_tool, "old_x")["description"] == "new description"


async def test_tool_drop_arg(add_tool):
    new_tool = Tool.from_tool(
        add_tool, transform_args={"old_y": ArgTransform(hide=True)}
    )
    assert sorted(new_tool.parameters["properties"]) == ["old_x"]
    result = await new_tool.run(arguments={"old_x": 1})
    assert result.structured_content == {"result": 11}


async def test_dropped_args_error_if_provided(add_tool):
    new_tool = Tool.from_tool(
        add_tool, transform_args={"old_y": ArgTransform(hide=True)}
    )
    with pytest.raises(
        ValidationError, match="Got unexpected keyword argument\\(s\\): old_y"
    ):
        await new_tool.run(arguments={"old_x": 1, "old_y": 2})


async def test_hidden_arg_with_constant_default(add_tool):
    new_tool = Tool.from_tool(
        add_tool, transform_args={"old_y": ArgTransform(hide=True)}
    )
    result = await new_tool.run(arguments={"old_x": 1})
    # old_y should use its default value of 10
    assert result.structured_content == {"result": 11}


async def test_hidden_arg_without_default_uses_parent_default(add_tool):
    """Test that hidden argument without default uses parent's default."""
    new_tool = Tool.from_tool(
        add_tool, transform_args={"old_y": ArgTransform(hide=True)}
    )
    # Only old_x should be exposed
    assert sorted(new_tool.parameters["properties"]) == ["old_x"]
    # Should pass old_x=3 and let parent use its default old_y=10
    result = await new_tool.run(arguments={"old_x": 3})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "13"
    assert result.structured_content == {"result": 13}


async def test_mixed_hidden_args_with_custom_function(add_tool):
    async def custom_fn(new_x: int, **kwargs) -> str:
        result = await forward(new_x=new_x, **kwargs)
        assert isinstance(result.content[0], TextContent)
        return f"Custom: {result.content[0].text}"

    new_tool = Tool.from_tool(
        add_tool,
        transform_fn=custom_fn,
        transform_args={
            "old_x": ArgTransform(name="new_x"),
            "old_y": ArgTransform(hide=True),
        },
    )

    result = await new_tool.run(arguments={"new_x": 5})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "Custom: 15"


async def test_hide_required_param_without_default_raises_error():
    """Test that hiding a required parameter without providing default raises error."""

    @Tool.from_function
    def tool_with_required_param(required_param: int, optional_param: int = 10) -> int:
        return required_param + optional_param

    # This should raise an error because required_param has no default and we're not providing one
    with pytest.raises(
        ValueError,
        match=r"Hidden parameter 'required_param' has no default value in parent tool",
    ):
        Tool.from_tool(
            tool_with_required_param,
            transform_args={"required_param": ArgTransform(hide=True)},
        )


async def test_hide_required_param_with_user_default_works():
    """Test that hiding a required parameter works when user provides a default."""

    @Tool.from_function
    def tool_with_required_param(required_param: int, optional_param: int = 10) -> int:
        return required_param + optional_param

    # This should work because we're providing a default for the hidden required param
    new_tool = Tool.from_tool(
        tool_with_required_param,
        transform_args={"required_param": ArgTransform(hide=True, default=5)},
    )

    # Only optional_param should be exposed
    assert sorted(new_tool.parameters["properties"]) == ["optional_param"]
    # Should pass required_param=5 and optional_param=20 to parent
    result = await new_tool.run(arguments={"optional_param": 20})
    assert result.structured_content == {"result": 25}


async def test_hidden_param_prunes_defs():
    class VisibleType(BaseModel):
        x: int

    class HiddenType(BaseModel):
        y: int

    @Tool.from_function
    def tool_with_refs(a: VisibleType, b: HiddenType | None = None) -> int:
        return a.x + (b.y if b else 0)

    # Hide parameter 'b'
    new_tool = Tool.from_tool(
        tool_with_refs, transform_args={"b": ArgTransform(hide=True)}
    )

    schema = new_tool.parameters
    # Only 'a' should be visible
    assert list(schema["properties"].keys()) == ["a"]
    # HiddenType should be pruned from $defs
    assert "HiddenType" not in schema.get("$defs", {})
    # VisibleType should remain in $defs and be referenced via $ref
    assert schema["properties"]["a"] == {"$ref": "#/$defs/VisibleType"}
    assert schema["$defs"]["VisibleType"] == {
        "properties": {"x": {"type": "integer"}},
        "required": ["x"],
        "type": "object",
    }


async def test_arg_transform_type_hoists_defs_to_root():
    """Regression test for #4093: ArgTransform(type=...) must hoist any $defs
    introduced by the new type to the schema root, not leave them nested
    inside the property where $ref values like '#/$defs/...' would dangle.
    """

    class Filter(BaseModel):
        value: str

    @Tool.from_function
    def search(query: str, filters: dict | None = None) -> str:
        return ""

    new_tool = Tool.from_tool(
        search, transform_args={"filters": ArgTransform(type=list[Filter])}
    )

    schema = new_tool.parameters
    assert "$defs" in schema
    assert "Filter" in schema["$defs"]
    assert "$defs" not in schema["properties"]["filters"]
    assert schema["properties"]["filters"]["items"] == {"$ref": "#/$defs/Filter"}


async def test_arg_transform_type_merges_with_parent_defs():
    """When the parent tool already has $defs, ArgTransform(type=...) defs
    should be merged into the existing root $defs alongside them."""

    class Existing(BaseModel):
        a: int

    class Added(BaseModel):
        b: int

    @Tool.from_function
    def tool_fn(x: Existing, y: dict | None = None) -> int:
        return x.a + (y["b"] if y else 0)

    new_tool = Tool.from_tool(
        tool_fn, transform_args={"y": ArgTransform(type=list[Added])}
    )

    schema = new_tool.parameters
    assert "Existing" in schema["$defs"]
    assert "Added" in schema["$defs"]
    assert "$defs" not in schema["properties"]["y"]


async def test_arg_transform_type_raises_on_defs_name_collision():
    """ArgTransform must not silently overwrite a parent's $defs entry when
    the colliding name maps to a different schema; refs already copied from
    the parent would then resolve to the wrong type."""

    class Foo(BaseModel):
        a: int

    @Tool.from_function
    def tool_fn(foo: Foo, other: dict | None = None) -> int:
        return foo.a

    # Parent already defines `Foo`; introduce a transform whose new type is
    # also exposed under the `Foo` key in $defs but with a different schema.
    # We do this by mutating the parent tool's parameters in place to plant a
    # colliding definition, then applying a transform that re-introduces it.
    tool_fn.parameters["$defs"]["Foo"] = {
        "type": "object",
        "properties": {"different": {"type": "string"}},
        "required": ["different"],
        "title": "Foo",
    }

    with pytest.raises(ValueError, match=r"\$defs collision for 'Foo'"):
        Tool.from_tool(tool_fn, transform_args={"other": ArgTransform(type=list[Foo])})


async def test_arg_transform_type_replaces_parent_type_keywords():
    """Regression for #5369: ArgTransform(type=...) must replace, not merge, parent types."""

    @Tool.from_function
    def parent(x: str) -> str:
        return x

    tool = Tool.from_tool(parent, transform_args={"x": ArgTransform(type=int | None)})

    prop = tool.parameters["properties"]["x"]
    validator = jsonschema.Draft202012Validator(tool.parameters)
    assert prop == {
        "anyOf": [{"type": "integer"}, {"type": "null"}],
    }
    assert validator.is_valid({"x": 5})
    assert validator.is_valid({"x": None})
    assert not validator.is_valid({"x": "hello"})


async def test_transform_fn_type_replaces_forwarded_parent_schema():
    """Regression for #5369: transform_fn signatures must not inherit parent type keywords."""

    @Tool.from_function
    def parent(x: str) -> str:
        return x

    async def child(x: int | None) -> ToolResult:
        return await forward(x=str(x))

    tool = Tool.from_tool(parent, transform_fn=child, name="g")

    prop = tool.parameters["properties"]["x"]
    validator = jsonschema.Draft202012Validator(tool.parameters)
    assert "type" not in prop or prop.get("type") != "string"
    assert validator.is_valid({"x": 5})
    assert validator.is_valid({"x": None})
    assert not validator.is_valid({"x": "hello"})

    async with Client(FastMCP(tools=[tool])) as client:
        result = await client.call_tool("g", {"x": 5})
        assert result.data == "5"


async def test_arg_transform_type_keeps_transform_fn_default():
    """ArgTransform(type=...) must not drop defaults declared on transform_fn."""

    @Tool.from_function
    def parent(x: str) -> str:
        return x

    async def child(x: int | None = 7) -> ToolResult:
        return await forward(x=str(x) if x is not None else "")

    tool = Tool.from_tool(
        parent,
        transform_fn=child,
        name="with_default",
        transform_args={"x": ArgTransform(type=int | None)},
    )

    prop = tool.parameters["properties"]["x"]
    assert prop.get("default") == 7
    assert "x" not in tool.parameters.get("required", [])

    validator = jsonschema.Draft202012Validator(tool.parameters)
    assert validator.is_valid({})
    assert validator.is_valid({"x": 5})


async def test_transform_fn_reannotation_preserves_parent_validation_keywords():
    """transform_fn re-annotations must keep parent validation when the type kind is unchanged."""

    @Tool.from_function
    def parent(
        mode: Literal["fast", "slow"],
        n: Annotated[int, Field(ge=1, le=10)],
        s: Annotated[str, Field(pattern=r"^[a-z]+$", min_length=3)],
    ) -> str:
        return f"{mode}:{n}:{s}"

    async def child(mode: str, n: int, s: str) -> ToolResult:
        return await forward(mode=mode, n=n, s=s)

    tool = Tool.from_tool(
        parent,
        transform_fn=child,
        transform_args={"mode": ArgTransform(description="how fast")},
    )

    props = tool.parameters["properties"]
    assert props["mode"] == {
        "description": "how fast",
        "enum": ["fast", "slow"],
        "type": "string",
    }
    assert props["n"] == {"maximum": 10, "minimum": 1, "type": "integer"}
    assert props["s"] == {
        "minLength": 3,
        "pattern": "^[a-z]+$",
        "type": "string",
    }


async def test_forward_with_argument_mapping(add_tool):
    async def custom_fn(new_x: int, **kwargs) -> str:
        result = await forward(new_x=new_x, **kwargs)
        assert isinstance(result.content[0], TextContent)
        return f"Mapped: {result.content[0].text}"

    new_tool = Tool.from_tool(
        add_tool,
        transform_fn=custom_fn,
        transform_args={"old_x": ArgTransform(name="new_x")},
    )

    result = await new_tool.run(arguments={"new_x": 3, "old_y": 7})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "Mapped: 10"


async def test_forward_with_incorrect_args_raises_error(add_tool):
    async def custom_fn(new_x: int, new_y: int = 5) -> ToolResult:
        # the forward should use the new args, not the old ones
        return await forward(old_x=new_x, old_y=new_y)

    new_tool = Tool.from_tool(
        add_tool,
        transform_fn=custom_fn,
        transform_args={
            "old_x": ArgTransform(name="new_x"),
            "old_y": ArgTransform(name="new_y"),
        },
    )
    with pytest.raises(
        ValidationError,
        match=re.escape("Got unexpected keyword argument(s): old_x, old_y"),
    ):
        await new_tool.run(arguments={"new_x": 2, "new_y": 3})


async def test_forward_raw_without_argument_mapping(add_tool):
    async def custom_fn(**kwargs) -> str:
        # forward_raw passes through kwargs as-is
        result = await forward_raw(**kwargs)
        assert isinstance(result.content[0], TextContent)
        return f"Raw: {result.content[0].text}"

    new_tool = Tool.from_tool(add_tool, transform_fn=custom_fn)

    result = await new_tool.run(arguments={"old_x": 2, "old_y": 8})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "Raw: 10"


async def test_custom_fn_with_kwargs_and_no_transform_args(add_tool):
    async def custom_fn(**kwargs) -> str:
        result = await forward(**kwargs)
        assert isinstance(result.content[0], TextContent)
        return f"Custom: {result.content[0].text}"

    new_tool = Tool.from_tool(add_tool, transform_fn=custom_fn)

    result = await new_tool.run(arguments={"old_x": 4, "old_y": 6})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "Custom: 10"


async def test_fn_with_kwargs_passes_through_original_args(add_tool):
    async def custom_fn(**kwargs) -> str:
        # Should receive original arg names
        assert "old_x" in kwargs
        assert "old_y" in kwargs
        result = await forward(**kwargs)
        assert isinstance(result.content[0], TextContent)
        return result.content[0].text

    new_tool = Tool.from_tool(add_tool, transform_fn=custom_fn)

    result = await new_tool.run(arguments={"old_x": 1, "old_y": 2})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "3"


async def test_fn_with_kwargs_receives_transformed_arg_names(add_tool):
    """Test that **kwargs receives arguments with their transformed names from transform_args."""

    async def custom_fn(new_x: int, **kwargs) -> ToolResult:
        # kwargs should contain 'old_y': 3 (transformed name), not 'old_y': 3 (original name)
        assert kwargs == {"old_y": 3}
        result = await forward(new_x=new_x, **kwargs)
        return result

    new_tool = Tool.from_tool(
        add_tool,
        transform_fn=custom_fn,
        transform_args={"old_x": ArgTransform(name="new_x")},
    )
    result = await new_tool.run(arguments={"new_x": 2, "old_y": 3})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "5"
    assert result.structured_content == {"result": 5}


async def test_fn_with_kwargs_handles_partial_explicit_args(add_tool):
    async def custom_fn(new_x: int, **kwargs) -> str:
        result = await forward(new_x=new_x, **kwargs)
        assert isinstance(result.content[0], TextContent)
        return result.content[0].text

    new_tool = Tool.from_tool(
        add_tool,
        transform_fn=custom_fn,
        transform_args={"old_x": ArgTransform(name="new_x")},
    )

    # Only provide new_x, old_y should use default
    result = await new_tool.run(arguments={"new_x": 7})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "17"  # 7 + 10 (default)


async def test_fn_with_kwargs_mixed_mapped_and_unmapped_args(add_tool):
    async def custom_fn(new_x: int, old_y: int, **kwargs) -> str:
        result = await forward(new_x=new_x, old_y=old_y, **kwargs)
        assert isinstance(result.content[0], TextContent)
        return result.content[0].text

    new_tool = Tool.from_tool(
        add_tool,
        transform_fn=custom_fn,
        transform_args={"old_x": ArgTransform(name="new_x")},
    )

    result = await new_tool.run(arguments={"new_x": 2, "old_y": 8})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "10"


async def test_fn_with_kwargs_dropped_args_not_in_kwargs(add_tool):
    async def custom_fn(new_x: int, **kwargs) -> str:
        # old_y is dropped, so it shouldn't be in kwargs
        assert "old_y" not in kwargs
        result = await forward(new_x=new_x, **kwargs)
        assert isinstance(result.content[0], TextContent)
        return result.content[0].text

    new_tool = Tool.from_tool(
        add_tool,
        transform_fn=custom_fn,
        transform_args={
            "old_x": ArgTransform(name="new_x"),
            "old_y": ArgTransform(hide=True),
        },
    )

    result = await new_tool.run(arguments={"new_x": 3})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "13"  # 3 + 10 (default for hidden old_y)


async def test_forward_outside_context_raises_error():
    """Test that forward() raises error when called outside transform context."""
    with pytest.raises(RuntimeError, match=r"forward\(\) can only be called"):
        await forward(x=1)


async def test_forward_raw_outside_context_raises_error():
    """Test that forward_raw() raises error when called outside transform context."""
    with pytest.raises(RuntimeError, match=r"forward_raw\(\) can only be called"):
        await forward_raw(x=1)


def test_transform_args_with_parent_defaults():
    """Test that transform_args with parent defaults works."""

    class CoolModel(BaseModel):
        x: int = 10

    def parent_tool(cool_model: CoolModel) -> int:
        return cool_model.x

    tool = Tool.from_function(parent_tool)

    new_tool = Tool.from_tool(tool)

    # Both tools should have the same schema (with $ref/$defs preserved)
    assert new_tool.parameters == tool.parameters


def test_transform_args_validation_unknown_arg(add_tool):
    """Test that transform_args with unknown arguments raises ValueError."""
    with pytest.raises(
        ValueError, match="Unknown arguments in transform_args: unknown_param"
    ) as exc_info:
        Tool.from_tool(
            add_tool, transform_args={"unknown_param": ArgTransform(name="new_name")}
        )

    assert "`add`" in str(exc_info.value)


def test_transform_args_creates_duplicate_names(add_tool):
    """Test that transform_args creating duplicate parameter names raises ValueError."""
    with pytest.raises(
        ValueError,
        match="Multiple arguments would be mapped to the same names: same_name",
    ):
        Tool.from_tool(
            add_tool,
            transform_args={
                "old_x": ArgTransform(name="same_name"),
                "old_y": ArgTransform(name="same_name"),
            },
        )


def test_transform_args_collision_with_passthrough_name(add_tool):
    """Test that renaming to a passthrough parameter name raises ValueError."""
    with pytest.raises(
        ValueError,
        match="Multiple arguments would be mapped to the same names: old_y",
    ):
        Tool.from_tool(
            add_tool,
            transform_args={
                "old_x": ArgTransform(name="old_y"),
            },
        )


def test_function_without_kwargs_missing_params(add_tool):
    """Test that function missing required transformed parameters raises ValueError."""

    def invalid_fn(new_x: int, non_existent: str) -> str:
        return f"{new_x}_{non_existent}"

    with pytest.raises(
        ValueError,
        match="Function missing parameters required after transformation: new_y",
    ):
        Tool.from_tool(
            add_tool,
            transform_fn=invalid_fn,
            transform_args={
                "old_x": ArgTransform(name="new_x"),
                "old_y": ArgTransform(name="new_y"),
            },
        )


def test_function_without_kwargs_can_have_extra_params(add_tool):
    """Test that function can have extra parameters not in parent tool."""

    def valid_fn(new_x: int, new_y: int, extra_param: str = "default") -> str:
        return f"{new_x}_{new_y}_{extra_param}"

    # Should work - extra_param is fine as long as it has a default
    new_tool = Tool.from_tool(
        add_tool,
        transform_fn=valid_fn,
        transform_args={
            "old_x": ArgTransform(name="new_x"),
            "old_y": ArgTransform(name="new_y"),
        },
    )

    # The final schema should include all function parameters
    assert "new_x" in new_tool.parameters["properties"]
    assert "new_y" in new_tool.parameters["properties"]
    assert "extra_param" in new_tool.parameters["properties"]


def test_function_with_kwargs_can_add_params(add_tool):
    """Test that function with **kwargs can add new parameters."""

    async def valid_fn(extra_param: str, **kwargs) -> str:
        result = await forward(**kwargs)
        return f"{extra_param}: {result}"

    # This should work fine - kwargs allows access to all transformed params
    tool = Tool.from_tool(
        add_tool,
        transform_fn=valid_fn,
        transform_args={
            "old_x": ArgTransform(name="new_x"),
            "old_y": ArgTransform(name="new_y"),
        },
    )

    # extra_param is added, new_x and new_y are available
    assert "extra_param" in tool.parameters["properties"]
    assert "new_x" in tool.parameters["properties"]


async def test_from_tool_decorated_function_via_client():
    @tool
    def search(q: str, limit: int = 10) -> list[str]:
        """Search for items."""
        return [f"Result {i} for {q}" for i in range(limit)]

    better_search = Tool.from_tool(
        search,
        name="find_items",
        transform_args={
            "q": ArgTransform(name="query", description="The search terms"),
        },
    )

    mcp = FastMCP("Server")
    mcp.add_tool(better_search)

    async with Client(mcp) as client:
        result = await client.call_tool("find_items", {"query": "hello", "limit": 3})
        assert isinstance(result.content[0], TextContent)
        assert "Result 0 for hello" in result.content[0].text


async def test_transform_fn_result_respects_serialize_by_alias():
    """A model returned by a transform_fn honors serialize_by_alias when no schema."""
    from pydantic import ConfigDict

    class Item(BaseModel):
        model_config = ConfigDict(serialize_by_alias=False)
        id: str = Field(alias="_id")

    def base() -> None:
        pass

    async def transform() -> Any:
        return Item(_id="42")

    transformed = Tool.from_tool(base, transform_fn=transform, output_schema=None)
    result = await transformed.run({})

    assert result.structured_content == {"id": "42"}


async def test_transform_fn_wrapped_result_respects_serialize_by_alias():
    """A wrapped transform result serializes the inner model before nesting.

    Optional model returns get a wrap-result schema; the inner model must be
    serialized with its own config before being placed under "result", or the
    wrapped dict masks the config and the data no longer matches the schema.
    """
    from pydantic import ConfigDict

    class Item(BaseModel):
        model_config = ConfigDict(serialize_by_alias=False)
        id: str = Field(alias="_id")

    def base() -> None:
        pass

    async def transform() -> Item | None:
        return Item(_id="42")

    transformed = Tool.from_tool(base, transform_fn=transform)
    assert transformed.output_schema is not None
    assert transformed.output_schema.get("x-fastmcp-wrap-result")
    result = await transformed.run({})

    assert result.structured_content == {"result": {"id": "42"}}


async def test_transform_fn_configured_dataclass_respects_serialize_by_alias():
    """A transform uses its return annotation for nested dataclass serialization."""

    @with_config(ConfigDict(serialize_by_alias=True))
    @dataclass
    class Item:
        id: Annotated[str, Field(serialization_alias="itemId")]

    def base() -> None:
        pass

    async def transform() -> list[Item]:
        return [Item(id="42")]

    transformed = Tool.from_tool(base, transform_fn=transform)
    result = await transformed.run({})

    assert result.structured_content == {"result": [{"itemId": "42"}]}
    assert isinstance(result.content[0], TextContent)
    assert json.loads(result.content[0].text) == [{"itemId": "42"}]


class TestProxy:
    @pytest.fixture
    def mcp_server(self) -> FastMCP:
        mcp = FastMCP()

        @mcp.tool
        def add(old_x: int, old_y: int = 10) -> int:
            return old_x + old_y

        return mcp

    @pytest.fixture
    def proxy_server(self, mcp_server: FastMCP) -> FastMCP:
        from fastmcp.client.transports import FastMCPTransport
        from fastmcp.server import create_proxy

        proxy = create_proxy(FastMCPTransport(mcp_server))
        return proxy

    async def test_transform_proxy(self, proxy_server: FastMCP):
        # when adding transformed tools to proxy servers. Needs separate investigation.

        add_tool = await proxy_server.get_tool("add")
        assert add_tool is not None
        new_add_tool = Tool.from_tool(
            add_tool,
            name="add_transformed",
            transform_args={"old_x": ArgTransform(name="new_x")},
        )
        proxy_server.add_tool(new_add_tool)

        async with Client(proxy_server) as client:
            # The tool should be registered with its transformed name
            result = await client.call_tool("add_transformed", {"new_x": 1, "old_y": 2})
            assert isinstance(result.content[0], TextContent)
            assert result.content[0].text == "3"


async def test_sync_transform_fn():
    """Sync transform_fn should not crash when called (was unconditionally awaited)."""

    @Tool.from_function
    def parent(x: int, y: int = 10) -> int:
        return x + y

    def sync_transform(x: int, **kwargs) -> str:
        return f"transformed: {x}"

    transformed = Tool.from_tool(parent, transform_fn=sync_transform)
    result = await transformed.run(arguments={"x": 7})
    assert isinstance(result.content[0], TextContent)
    assert result.content[0].text == "transformed: 7"


async def test_transform_args_do_not_mutate_parent_schema():
    """Mutating a transformed tool's schema must not corrupt the parent's schema."""

    @Tool.from_function
    def parent(x: int, y: int = 10) -> int:
        return x + y

    parent_props_before = {
        k: dict(v) for k, v in parent.parameters["properties"].items()
    }

    transformed = Tool.from_tool(
        parent,
        transform_args={"x": ArgTransform(name="a")},
    )

    transformed.parameters["properties"]["a"]["description"] = "INJECTED"

    parent_props_after = parent.parameters["properties"]
    assert parent_props_after == parent_props_before


async def test_transform_fn_injected_context_is_resolved():
    """A transform_fn's `ctx: Context` is injected at call time (#5368)."""
    mcp = FastMCP()

    @mcp.tool
    def base(x: int) -> int:
        return x

    async def custom(x: int, ctx: Context) -> int:
        assert isinstance(ctx, Context)
        return x * 2

    parent = await mcp.get_tool("base")
    assert parent is not None
    mcp.add_tool(Tool.from_tool(parent, name="transformed", transform_fn=custom))

    transformed = await mcp.get_tool("transformed")
    assert transformed is not None
    assert "ctx" not in transformed.parameters["properties"]

    async with Client(mcp) as client:
        result = await client.call_tool("transformed", {"x": 3})
    assert result.data == 6


async def test_transform_fn_current_context_default_is_resolved():
    """`ctx: Context = CurrentContext()` resolves to a Context, not the marker (#5368)."""
    mcp = FastMCP()

    @mcp.tool
    def base(x: int) -> int:
        return x

    async def custom(x: int, ctx: Context = CurrentContext()) -> int:
        assert isinstance(ctx, Context)
        return x + 1

    parent = await mcp.get_tool("base")
    assert parent is not None
    mcp.add_tool(Tool.from_tool(parent, name="transformed", transform_fn=custom))

    async with Client(mcp) as client:
        result = await client.call_tool("transformed", {"x": 3})
    assert result.data == 4


async def test_transform_fn_depends_is_resolved():
    """A transform_fn's `Depends()` parameter is resolved at call time (#5368)."""
    mcp = FastMCP()

    @mcp.tool
    def base(x: int) -> int:
        return x

    async def multiplier() -> int:
        return 21

    async def custom(x: int, k: int = Depends(multiplier)) -> int:
        return x * k

    parent = await mcp.get_tool("base")
    assert parent is not None
    mcp.add_tool(Tool.from_tool(parent, name="transformed", transform_fn=custom))

    transformed = await mcp.get_tool("transformed")
    assert transformed is not None
    assert "k" not in transformed.parameters["properties"]

    async with Client(mcp) as client:
        result = await client.call_tool("transformed", {"x": 3})
    assert result.data == 63


async def test_transform_fn_sync_generator_yields_values():
    """A sync generator transform_fn's yielded values reach the client.

    A generator body runs during iteration, not creation. FunctionTool
    materializes generator bodies inside the invocation; TransformedTool's
    direct dispatch must do the same or every yielded value is silently
    lost (empty content, empty structured output).
    """
    mcp = FastMCP()

    @mcp.tool
    def base() -> list[str]:
        return []

    def gen_fn():
        yield "a1"
        yield "b1"

    parent = await mcp.get_tool("base")
    assert parent is not None
    mcp.add_tool(Tool.from_tool(parent, name="gen_sync", transform_fn=gen_fn))

    async with Client(mcp) as client:
        result = await client.call_tool("gen_sync", {})
    assert result.data == ["a1", "b1"]
    assert result.structured_content == {"result": ["a1", "b1"]}


async def test_transform_fn_async_generator_yields_values():
    """An async generator transform_fn's yielded values reach the client.

    Async generator functions are not coroutine functions, so without
    materialization the async generator object is serialized as its repr
    and the structured-content check fails outright.
    """
    mcp = FastMCP()

    @mcp.tool
    def base() -> list[str]:
        return []

    async def gen_fn():
        yield "a1"
        yield "b1"

    parent = await mcp.get_tool("base")
    assert parent is not None
    mcp.add_tool(Tool.from_tool(parent, name="gen_async", transform_fn=gen_fn))

    async with Client(mcp) as client:
        result = await client.call_tool("gen_async", {})
    assert result.data == ["a1", "b1"]
    assert result.structured_content == {"result": ["a1", "b1"]}


async def test_transform_fn_blocking_sync_generator_does_not_stall_event_loop():
    """A blocking sync generator transform_fn body runs on a worker thread.

    A generator body runs during iteration, not creation, so materializing it
    on the event loop would freeze every concurrent request for the full body
    duration. Like a plain FunctionTool body, it must be consumed inside the
    same threadpool call that created it.
    """
    loop = asyncio.get_running_loop()
    per_item_block = 0.06
    item_count = 5
    total_block = per_item_block * item_count

    def gen_fn():
        for i in range(item_count):
            time.sleep(per_item_block)
            yield f"s{i}"

    mcp = FastMCP()

    @mcp.tool
    def base() -> list[str]:
        return []

    parent = await mcp.get_tool("base")
    assert parent is not None
    mcp.add_tool(Tool.from_tool(parent, name="gen_blocking", transform_fn=gen_fn))

    max_gap = 0.0

    async def heartbeat() -> None:
        nonlocal max_gap
        while True:
            tick = loop.time()
            await asyncio.sleep(0.005)
            max_gap = max(max_gap, loop.time() - tick)

    async with Client(mcp) as client:
        await client.call_tool("gen_blocking", {})  # warm up call machinery
        heartbeat_task = asyncio.create_task(heartbeat())
        try:
            # perf_counter, not loop.time(): on Windows the loop clock ticks
            # every ~15.6ms and can read the full blocking duration as short.
            started = time.perf_counter()
            result = await client.call_tool("gen_blocking", {})
            elapsed = time.perf_counter() - started
        finally:
            heartbeat_task.cancel()

    assert result.data == [f"s{i}" for i in range(item_count)]
    # The body really ran to completion for its full blocking duration...
    assert elapsed >= total_block
    # ...but the event loop kept servicing concurrent tasks throughout. With
    # materialization on the event loop the heartbeat stalls for ~total_block;
    # the 1/4 threshold keeps plenty of headroom on a loaded CI runner.
    assert max_gap < total_block / 4


async def test_transform_fn_generators_are_materialized():
    """Generator transform_fn bodies are consumed like plain tool bodies (#5668)."""

    def gen_sync(**kwargs) -> list[str]:  # ty: ignore[invalid-generator-return-type]
        yield "a1"
        yield "a2"

    async def gen_async(**kwargs) -> list[str]:  # ty: ignore[invalid-generator-return-type]
        yield "a1"
        yield "a2"

    def parent() -> str:
        return "p"

    parent_tool = Tool.from_function(parent)
    mcp = FastMCP()
    mcp.add_tool(Tool.from_tool(parent_tool, transform_fn=gen_sync, name="t_sync"))
    mcp.add_tool(Tool.from_tool(parent_tool, transform_fn=gen_async, name="t_async"))

    async with Client(mcp) as client:
        # Non-empty generators are materialized to lists
        sync_res = await client.call_tool("t_sync", {})
        assert sync_res.structured_content == {"result": ["a1", "a2"]}
        assert isinstance(sync_res.content[0], TextContent)
        assert sync_res.content[0].text == '["a1","a2"]'

        async_res = await client.call_tool("t_async", {})
        assert async_res.structured_content == {"result": ["a1", "a2"]}
        assert isinstance(async_res.content[0], TextContent)
        assert async_res.content[0].text == '["a1","a2"]'


async def test_transform_fn_empty_generators():
    """Empty generators are materialized to empty lists (#5668)."""

    def gen_empty(**kwargs) -> list[str]:  # ty: ignore[invalid-generator-return-type]
        # Empty generator - no yields, just return
        if False:  # type: ignore[unreachable]
            yield

    async def gen_empty_async(**kwargs) -> list[str]:  # ty: ignore[invalid-generator-return-type]
        # Empty async generator - no yields, just return
        if False:  # type: ignore[unreachable]
            yield

    def parent() -> str:
        return "p"

    parent_tool = Tool.from_function(parent)
    mcp = FastMCP()
    mcp.add_tool(Tool.from_tool(parent_tool, transform_fn=gen_empty, name="t_empty"))
    mcp.add_tool(
        Tool.from_tool(parent_tool, transform_fn=gen_empty_async, name="t_empty_async")
    )

    async with Client(mcp) as client:
        # Empty generators are materialized to empty lists
        empty_res = await client.call_tool("t_empty", {})
        assert empty_res.structured_content == {"result": []}

        empty_async_res = await client.call_tool("t_empty_async", {})
        assert empty_async_res.structured_content == {"result": []}


async def test_transform_fn_generators_with_context_injection():
    """Generator transform_fn with context injection still materializes (#5668)."""
    mcp = FastMCP()

    @mcp.tool
    def base(x: int) -> int:
        return x

    def gen_with_ctx(x: int, ctx: Context) -> list[int]:  # ty: ignore[invalid-generator-return-type]
        assert isinstance(ctx, Context)
        yield x * 2
        yield x * 3

    async def gen_async_with_ctx(x: int, ctx: Context) -> list[int]:  # ty: ignore[invalid-generator-return-type]
        assert isinstance(ctx, Context)
        yield x * 2
        yield x * 3

    parent = await mcp.get_tool("base")
    assert parent is not None

    mcp.add_tool(Tool.from_tool(parent, name="t_sync_ctx", transform_fn=gen_with_ctx))
    mcp.add_tool(
        Tool.from_tool(parent, name="t_async_ctx", transform_fn=gen_async_with_ctx)
    )

    async with Client(mcp) as client:
        sync_res = await client.call_tool("t_sync_ctx", {"x": 5})
        assert sync_res.structured_content == {"result": [10, 15]}
        assert isinstance(sync_res.content[0], TextContent)
        assert sync_res.content[0].text == "[10,15]"

        async_res = await client.call_tool("t_async_ctx", {"x": 5})
        assert async_res.structured_content == {"result": [10, 15]}
        assert isinstance(async_res.content[0], TextContent)
        assert async_res.content[0].text == "[10,15]"

"""Tests for enum-based elicitation, multi-select, and default values."""

from dataclasses import dataclass
from enum import Enum
from typing import Annotated, Literal

import pytest
from pydantic import BaseModel, Field, ValidationError

from fastmcp import Context, FastMCP
from fastmcp.client.client import Client
from fastmcp.client.elicitation import ElicitResult
from fastmcp.exceptions import ToolError
from fastmcp.server.elicitation import (
    AcceptedElicitation,
    get_elicitation_schema,
    handle_elicit_accept,
    parse_elicit_response_type,
    validate_elicitation_json_schema,
)


@pytest.fixture
def fastmcp_server():
    mcp = FastMCP("TestServer")

    @dataclass
    class Person:
        name: str

    @mcp.tool
    async def ask_for_name(context: Context) -> str:
        result = await context.elicit(
            message="What is your name?",
            response_type=Person,
        )
        if result.action == "accept":
            assert isinstance(result, AcceptedElicitation)
            assert isinstance(result.data, Person)
            return f"Hello, {result.data.name}!"
        else:
            return "No name provided."

    @mcp.tool
    def simple_test() -> str:
        return "Hello!"

    return mcp


async def test_elicitation_implicit_acceptance(fastmcp_server):
    """Test that elicitation handler can return data directly without ElicitResult wrapper."""

    async def elicitation_handler(message, response_type, params, ctx):
        # Return data directly without wrapping in ElicitResult
        # This should be treated as implicit acceptance
        return response_type(name="Bob")

    async with Client(
        fastmcp_server, mode="legacy", elicitation_handler=elicitation_handler
    ) as client:
        result = await client.call_tool("ask_for_name")
        assert result.data == "Hello, Bob!"


async def test_elicitation_implicit_acceptance_must_be_dict(fastmcp_server):
    """Test that elicitation handler can return data directly without ElicitResult wrapper."""

    async def elicitation_handler(message, response_type, params, ctx):
        # Return data directly without wrapping in ElicitResult
        # This should be treated as implicit acceptance
        return "Bob"

    async with Client(
        fastmcp_server, mode="legacy", elicitation_handler=elicitation_handler
    ) as client:
        with pytest.raises(
            ToolError,
            match="Elicitation responses must be serializable as a JSON object",
        ):
            await client.call_tool("ask_for_name")


def test_enum_elicitation_schema_inline():
    """Test that enum schemas are generated inline without $ref/$defs for MCP compatibility."""

    class Priority(Enum):
        LOW = "low"
        MEDIUM = "medium"
        HIGH = "high"

    @dataclass
    class TaskRequest:
        title: str
        priority: Priority

    # Generate elicitation schema
    schema = get_elicitation_schema(TaskRequest)

    # Verify no $defs section exists (enums should be inlined)
    assert "$defs" not in schema, (
        "Schema should not contain $defs - enums must be inline"
    )

    # Verify no $ref in properties
    for prop_name, prop_schema in schema.get("properties", {}).items():
        assert "$ref" not in prop_schema, (
            f"Property {prop_name} contains $ref - should be inline"
        )

    # Verify the priority field has inline enum values
    priority_schema = schema["properties"]["priority"]
    assert "enum" in priority_schema, "Priority should have enum values inline"
    assert priority_schema["enum"] == ["low", "medium", "high"]
    assert priority_schema.get("type") == "string"

    # Verify title field is a simple string
    assert schema["properties"]["title"]["type"] == "string"


def test_enum_elicitation_schema_inline_untitled():
    """Test that enum schemas generate simple enum pattern (no automatic titles)."""

    class TaskStatus(Enum):
        NOT_STARTED = "not_started"
        IN_PROGRESS = "in_progress"
        COMPLETED = "completed"
        ON_HOLD = "on_hold"

    @dataclass
    class TaskUpdate:
        task_id: str
        status: TaskStatus

    # Generate elicitation schema
    schema = get_elicitation_schema(TaskUpdate)

    # Verify enum is inline
    assert "$defs" not in schema
    assert "$ref" not in str(schema)

    status_schema = schema["properties"]["status"]
    # Should generate simple enum pattern (no automatic title generation)
    assert "enum" in status_schema
    assert "oneOf" not in status_schema
    assert "enumNames" not in status_schema
    assert status_schema["enum"] == [
        "not_started",
        "in_progress",
        "completed",
        "on_hold",
    ]


def test_enum_elicitation_schema_inline_when_enum_reused():
    """An enum shared by several fields is inlined in each of them."""

    class Currency(Enum):
        USD = "usd"
        EUR = "eur"

    class Conversion(BaseModel):
        source: Currency
        target: Currency = Field(default=Currency.EUR, description="Target")
        accepted: list[Currency]

    schema = get_elicitation_schema(Conversion)

    assert "$defs" not in schema
    assert "$ref" not in str(schema)
    assert schema["properties"] == {
        "source": {"enum": ["usd", "eur"], "title": "Currency", "type": "string"},
        "target": {
            "default": "eur",
            "description": "Target",
            "enum": ["usd", "eur"],
            "title": "Currency",
            "type": "string",
        },
        "accepted": {
            "items": {"enum": ["usd", "eur"], "title": "Currency", "type": "string"},
            "title": "Accepted",
            "type": "array",
        },
    }


async def test_elicit_model_with_reused_enum():
    """ctx.elicit() accepts a response type whose fields share an enum."""

    class Currency(Enum):
        USD = "usd"
        EUR = "eur"

    @dataclass
    class Conversion:
        source: Currency
        target: Currency

    mcp = FastMCP("TestServer")

    @mcp.tool
    async def convert(ctx: Context) -> str:
        result = await ctx.elicit("Pick currencies", response_type=Conversion)
        assert isinstance(result, AcceptedElicitation)
        assert result.data == Conversion(source=Currency.USD, target=Currency.EUR)
        return f"{result.data.source.value} -> {result.data.target.value}"

    async def elicitation_handler(message, response_type, params, ctx):
        return ElicitResult(action="accept", content={"source": "usd", "target": "eur"})

    async with Client(
        mcp, mode="legacy", elicitation_handler=elicitation_handler
    ) as client:
        result = await client.call_tool("convert", {})
        assert result.data == "usd -> eur"


async def test_dict_based_titled_single_select():
    """Test dict-based titled single-select enum."""
    mcp = FastMCP("TestServer")

    @mcp.tool
    async def my_tool(ctx: Context) -> str:
        result = await ctx.elicit(
            "Choose priority",
            response_type={
                "low": {"title": "Low Priority"},
                "high": {"title": "High Priority"},
            },
        )
        if result.action == "accept":
            assert isinstance(result, AcceptedElicitation)
            assert isinstance(result.data, str)
            return result.data
        return "declined"

    async def elicitation_handler(message, response_type, params, ctx):
        # Verify schema follows SEP-1330 pattern with type: "string"
        schema = params.requested_schema
        assert schema["type"] == "object"
        assert "value" in schema["properties"]
        value_schema = schema["properties"]["value"]
        assert value_schema["type"] == "string"
        assert "oneOf" in value_schema
        one_of = value_schema["oneOf"]
        assert {"const": "low", "title": "Low Priority"} in one_of
        assert {"const": "high", "title": "High Priority"} in one_of

        return ElicitResult(action="accept", content={"value": "low"})

    async with Client(
        mcp, mode="legacy", elicitation_handler=elicitation_handler
    ) as client:
        result = await client.call_tool("my_tool", {})
        assert result.data == "low"


async def test_list_list_multi_select_untitled():
    """Test list[list[str]] for multi-select untitled shorthand."""
    mcp = FastMCP("TestServer")

    @mcp.tool
    async def my_tool(ctx: Context) -> str:
        result = await ctx.elicit(
            "Choose tags",
            response_type=[["bug", "feature", "documentation"]],
        )
        if result.action == "accept":
            assert isinstance(result, AcceptedElicitation)
            assert isinstance(result.data, list)
            return ",".join(result.data)  # type: ignore[no-matching-overload]
        return "declined"

    async def elicitation_handler(message, response_type, params, ctx):
        # Verify schema has array with enum pattern
        schema = params.requested_schema
        assert schema["type"] == "object"
        assert "value" in schema["properties"]
        value_schema = schema["properties"]["value"]
        assert value_schema["type"] == "array"
        assert "enum" in value_schema["items"]
        assert value_schema["items"]["enum"] == ["bug", "feature", "documentation"]
        # Required by the 2025-11-25 multi-select schema; validating clients reject it otherwise
        assert value_schema["items"]["type"] == "string"

        return ElicitResult(action="accept", content={"value": ["bug", "feature"]})

    async with Client(
        mcp, mode="legacy", elicitation_handler=elicitation_handler
    ) as client:
        result = await client.call_tool("my_tool", {})
        assert result.data == "bug,feature"


async def test_list_dict_multi_select_titled():
    """Test list[dict] for multi-select titled."""
    mcp = FastMCP("TestServer")

    @mcp.tool
    async def my_tool(ctx: Context) -> str:
        result = await ctx.elicit(
            "Choose priorities",
            response_type=[
                {
                    "low": {"title": "Low Priority"},
                    "high": {"title": "High Priority"},
                }
            ],
        )
        if result.action == "accept":
            assert isinstance(result, AcceptedElicitation)
            assert isinstance(result.data, list)
            return ",".join(result.data)  # type: ignore[no-matching-overload]
        return "declined"

    async def elicitation_handler(message, response_type, params, ctx):
        # Verify schema has array with SEP-1330 compliant items (anyOf pattern)
        schema = params.requested_schema
        assert schema["type"] == "object"
        assert "value" in schema["properties"]
        value_schema = schema["properties"]["value"]
        assert value_schema["type"] == "array"
        items_schema = value_schema["items"]
        assert "anyOf" in items_schema
        any_of = items_schema["anyOf"]
        assert {"const": "low", "title": "Low Priority"} in any_of
        assert {"const": "high", "title": "High Priority"} in any_of

        return ElicitResult(action="accept", content={"value": ["low", "high"]})

    async with Client(
        mcp, mode="legacy", elicitation_handler=elicitation_handler
    ) as client:
        result = await client.call_tool("my_tool", {})
        assert result.data == "low,high"


async def test_list_enum_multi_select():
    """Test list[Enum] for multi-select with enum in dataclass field."""

    class Priority(Enum):
        LOW = "low"
        MEDIUM = "medium"
        HIGH = "high"

    @dataclass
    class TaskRequest:
        priorities: list[Priority]

    schema = get_elicitation_schema(TaskRequest)

    priorities_schema = schema["properties"]["priorities"]
    assert priorities_schema["type"] == "array"
    assert "items" in priorities_schema
    items_schema = priorities_schema["items"]
    # Should have enum pattern for untitled enums
    assert "enum" in items_schema
    assert items_schema["enum"] == ["low", "medium", "high"]


async def test_list_enum_multi_select_direct():
    """Test list[Enum] type annotation passed directly to ctx.elicit()."""
    mcp = FastMCP("TestServer")

    class Priority(Enum):
        LOW = "low"
        MEDIUM = "medium"
        HIGH = "high"

    @mcp.tool
    async def my_tool(ctx: Context) -> str:
        result = await ctx.elicit(
            "Choose priorities",
            response_type=list[Priority],  # Type annotation for multi-select
        )
        if result.action == "accept":
            assert isinstance(result, AcceptedElicitation)
            assert isinstance(result.data, list)
            priorities = result.data
            return ",".join(
                [p.value if isinstance(p, Priority) else str(p) for p in priorities]
            )
        return "declined"

    async def elicitation_handler(message, response_type, params, ctx):
        # Verify schema has array with enum pattern
        schema = params.requested_schema
        assert schema["type"] == "object"
        assert "value" in schema["properties"]
        value_schema = schema["properties"]["value"]
        assert value_schema["type"] == "array"
        assert "enum" in value_schema["items"]
        assert value_schema["items"]["enum"] == ["low", "medium", "high"]

        return ElicitResult(action="accept", content={"value": ["low", "high"]})

    async with Client(
        mcp, mode="legacy", elicitation_handler=elicitation_handler
    ) as client:
        result = await client.call_tool("my_tool", {})
        assert result.data == "low,high"


def test_list_enum_preserves_min_and_max_items():
    """Multi-select list[Enum] fields keep minItems and maxItems constraints."""

    class Color(Enum):
        RED = "red"
        GREEN = "green"
        BLUE = "blue"

    class Selection(BaseModel):
        primary: Color
        colors: list[Color] = Field(min_length=1, max_length=2)
        optional_colors: list[Color] | None = Field(
            default=None, min_length=1, max_length=2
        )
        default_colors: list[Color] = Field(
            default=[Color.RED], min_length=1, max_length=2
        )

    schema = get_elicitation_schema(Selection)

    assert "$defs" not in schema
    assert "$ref" not in str(schema)
    for field_name in ("colors", "optional_colors", "default_colors"):
        prop = schema["properties"][field_name]
        assert prop["type"] == "array"
        assert prop["minItems"] == 1
        assert prop["maxItems"] == 2
        assert prop["items"]["enum"] == ["red", "green", "blue"]
    assert schema["properties"]["default_colors"]["default"] == ["red"]


def test_list_literal_preserves_min_and_max_items():
    """Multi-select list[Literal[...]] fields keep minItems and maxItems constraints."""

    class TagSelection(BaseModel):
        tags: list[Literal["a", "b", "c"]] = Field(min_length=1, max_length=2)
        single: list[Literal["only"]] = Field(min_length=1, max_length=1)

    schema = get_elicitation_schema(TagSelection)

    tags = schema["properties"]["tags"]
    assert tags["minItems"] == 1
    assert tags["maxItems"] == 2
    assert tags["items"] == {"type": "string", "enum": ["a", "b", "c"]}

    single = schema["properties"]["single"]
    assert single["minItems"] == 1
    assert single["maxItems"] == 1
    assert single["items"] == {"type": "string", "enum": ["only"]}


def test_dataclass_annotated_list_enum_preserves_min_and_max_items():
    """Dataclass Annotated list[Enum] fields keep minItems, maxItems, and metadata."""

    class Color(Enum):
        RED = "red"
        GREEN = "green"
        BLUE = "blue"

    @dataclass
    class ColorChoice:
        colors: Annotated[
            list[Color],
            Field(min_length=1, max_length=2, description="Pick colors"),
        ]

    schema = get_elicitation_schema(ColorChoice)

    prop = schema["properties"]["colors"]
    assert prop["minItems"] == 1
    assert prop["maxItems"] == 2
    assert prop["description"] == "Pick colors"
    assert prop["items"]["enum"] == ["red", "green", "blue"]


async def test_elicit_multi_select_sends_min_and_max_items_on_wire():
    """ctx.elicit() sends minItems and maxItems in requested_schema."""

    class Color(Enum):
        RED = "red"
        GREEN = "green"
        BLUE = "blue"

    class Selection(BaseModel):
        colors: list[Color] = Field(min_length=1, max_length=2)

    mcp = FastMCP("TestServer")

    @mcp.tool
    async def pick_colors(ctx: Context) -> str:
        result = await ctx.elicit("Pick colors", response_type=Selection)
        assert isinstance(result, AcceptedElicitation)
        assert isinstance(result.data, Selection)
        return ",".join(c.value for c in result.data.colors)

    async def elicitation_handler(message, response_type, params, ctx):
        prop = params.requested_schema["properties"]["colors"]
        assert prop["minItems"] == 1
        assert prop["maxItems"] == 2
        assert prop["items"]["enum"] == ["red", "green", "blue"]
        return ElicitResult(action="accept", content={"colors": ["red"]})

    async with Client(
        mcp, mode="legacy", elicitation_handler=elicitation_handler
    ) as client:
        result = await client.call_tool("pick_colors", {})
        assert result.data == "red"


CHOICE_SHORTHANDS = [
    pytest.param(["low", "high"], "high", "urgent", id="single-select"),
    pytest.param(
        {"low": {"title": "Low"}, "high": {"title": "High"}},
        "high",
        "urgent",
        id="titled-single-select",
    ),
    pytest.param([["bug", "feature"]], ["feature"], ["urgent"], id="multi-select"),
    pytest.param([["bug", "feature"]], ["feature"], "feature", id="multi-select-str"),
    pytest.param(
        [{"bug": {"title": "Bug"}, "feature": {"title": "Feature"}}],
        ["bug", "feature"],
        ["bug", "urgent"],
        id="titled-multi-select",
    ),
]


@pytest.mark.parametrize("response_type, valid, invalid", CHOICE_SHORTHANDS)
def test_choice_shorthand_accepts_offered_choices(response_type, valid, invalid):
    config = parse_elicit_response_type(response_type)

    result = handle_elicit_accept(config, {"value": valid})

    assert result.data == valid


@pytest.mark.parametrize("response_type, valid, invalid", CHOICE_SHORTHANDS)
def test_choice_shorthand_rejects_values_not_offered(response_type, valid, invalid):
    config = parse_elicit_response_type(response_type)

    with pytest.raises(ValidationError):
        handle_elicit_accept(config, {"value": invalid})


@pytest.mark.parametrize(
    "response_type, expected",
    [
        pytest.param(["a"], {"type": "string", "enum": ["a"]}, id="list-shorthand"),
        pytest.param(Literal["a"], {"type": "string", "enum": ["a"]}, id="literal"),
        pytest.param(
            list[Literal["a"]],
            {"type": "array", "items": {"type": "string", "enum": ["a"]}},
            id="multi-select",
        ),
    ],
)
def test_one_option_choice_is_a_one_item_enum(response_type, expected):
    """A single choice uses the enum shape, not `const`, which is no spec shape."""
    value = parse_elicit_response_type(response_type).schema["properties"]["value"]

    assert "const" not in value
    assert {k: value[k] for k in expected} == expected


async def test_one_option_multi_select_round_trip():
    mcp = FastMCP("TestServer")

    @mcp.tool
    async def pick(ctx: Context) -> list[Literal["a"]]:
        result = await ctx.elicit("Pick", response_type=list[Literal["a"]])
        assert result.action == "accept"
        return result.data

    async def elicitation_handler(message, response_type, params, ctx):
        assert params.requestedSchema["properties"]["value"]["items"]["enum"] == ["a"]
        return ElicitResult(action="accept", content={"value": ["a"]})

    async with Client(
        mcp, mode="legacy", elicitation_handler=elicitation_handler
    ) as client:
        result = await client.call_tool("pick", {})
        assert result.data == ["a"]


async def test_validation_allows_enum_arrays():
    """Test validation accepts arrays with enum items."""
    schema = {
        "type": "object",
        "properties": {
            "priorities": {
                "type": "array",
                "items": {"enum": ["low", "medium", "high"]},
            }
        },
    }
    validate_elicitation_json_schema(schema)  # Should not raise


async def test_validation_allows_enum_arrays_with_anyof():
    """Test validation accepts arrays with anyOf enum pattern (SEP-1330 compliant)."""
    schema = {
        "type": "object",
        "properties": {
            "priorities": {
                "type": "array",
                "items": {
                    "anyOf": [
                        {"const": "low", "title": "Low Priority"},
                        {"const": "high", "title": "High Priority"},
                    ]
                },
            }
        },
    }
    validate_elicitation_json_schema(schema)  # Should not raise


async def test_validation_rejects_non_enum_arrays():
    """Test validation still rejects arrays of objects."""
    schema = {
        "type": "object",
        "properties": {
            "users": {
                "type": "array",
                "items": {"type": "object", "properties": {"name": {"type": "string"}}},
            }
        },
    }
    with pytest.raises(TypeError, match="array of objects"):
        validate_elicitation_json_schema(schema)


async def test_validation_rejects_primitive_arrays():
    """Test validation rejects arrays of primitives without enum pattern."""
    schema = {
        "type": "object",
        "properties": {
            "names": {"type": "array", "items": {"type": "string"}},
        },
    }
    with pytest.raises(TypeError, match="arrays are only allowed"):
        validate_elicitation_json_schema(schema)


class TestElicitationDefaults:
    """Test suite for default values in elicitation schemas."""

    def test_string_default_preserved(self):
        """Test that string defaults are preserved in the schema."""

        class Model(BaseModel):
            email: str = Field(default="[email protected]")

        schema = get_elicitation_schema(Model)
        props = schema.get("properties", {})

        assert "email" in props
        assert "default" in props["email"]
        assert props["email"]["default"] == "[email protected]"
        assert props["email"]["type"] == "string"

    def test_integer_default_preserved(self):
        """Test that integer defaults are preserved in the schema."""

        class Model(BaseModel):
            count: int = Field(default=50)

        schema = get_elicitation_schema(Model)
        props = schema.get("properties", {})

        assert "count" in props
        assert "default" in props["count"]
        assert props["count"]["default"] == 50
        assert props["count"]["type"] == "integer"

    def test_number_default_preserved(self):
        """Test that number defaults are preserved in the schema."""

        class Model(BaseModel):
            price: float = Field(default=3.14)

        schema = get_elicitation_schema(Model)
        props = schema.get("properties", {})

        assert "price" in props
        assert "default" in props["price"]
        assert props["price"]["default"] == 3.14
        assert props["price"]["type"] == "number"

    def test_boolean_default_preserved(self):
        """Test that boolean defaults are preserved in the schema."""

        class Model(BaseModel):
            enabled: bool = Field(default=False)

        schema = get_elicitation_schema(Model)
        props = schema.get("properties", {})

        assert "enabled" in props
        assert "default" in props["enabled"]
        assert props["enabled"]["default"] is False
        assert props["enabled"]["type"] == "boolean"

    def test_enum_default_preserved(self):
        """Test that enum defaults are preserved in the schema."""

        class Priority(Enum):
            LOW = "low"
            MEDIUM = "medium"
            HIGH = "high"

        class Model(BaseModel):
            choice: Priority = Field(default=Priority.MEDIUM)

        schema = get_elicitation_schema(Model)
        props = schema.get("properties", {})

        assert "choice" in props
        assert "default" in props["choice"]
        assert props["choice"]["default"] == "medium"
        assert "enum" in props["choice"]
        assert props["choice"]["type"] == "string"

    def test_all_defaults_preserved_together(self):
        """Test that all default types are preserved when used together."""

        class Priority(Enum):
            A = "A"
            B = "B"

        class Model(BaseModel):
            string_field: str = Field(default="[email protected]")
            integer_field: int = Field(default=50)
            number_field: float = Field(default=3.14)
            boolean_field: bool = Field(default=False)
            enum_field: Priority = Field(default=Priority.A)

        schema = get_elicitation_schema(Model)
        props = schema.get("properties", {})

        assert props["string_field"]["default"] == "[email protected]"
        assert props["integer_field"]["default"] == 50
        assert props["number_field"]["default"] == 3.14
        assert props["boolean_field"]["default"] is False
        assert props["enum_field"]["default"] == "A"

    def test_mixed_defaults_and_required(self):
        """Test that fields with defaults are not in required list."""

        class Model(BaseModel):
            required_field: str = Field(description="Required field")
            optional_with_default: int = Field(default=42)

        schema = get_elicitation_schema(Model)
        props = schema.get("properties", {})
        required = schema.get("required", [])

        assert "required_field" in required
        assert "optional_with_default" not in required
        assert props["optional_with_default"]["default"] == 42

    def test_compress_schema_preserves_defaults(self):
        """Test that compress_schema() doesn't strip default values."""

        class Model(BaseModel):
            string_field: str = Field(default="test")
            integer_field: int = Field(default=42)

        schema = get_elicitation_schema(Model)
        props = schema.get("properties", {})

        assert "default" in props["string_field"]
        assert "default" in props["integer_field"]


def test_scalar_elicitation_schema_omits_wrapper_title() -> None:
    """Scalar/list wrappers must not leak the internal class name on the wire."""
    from fastmcp.server.elicitation import parse_elicit_response_type

    schema = parse_elicit_response_type(["yes", "no"]).schema

    assert "title" not in schema
    assert schema["properties"]["value"]["enum"] == ["yes", "no"]

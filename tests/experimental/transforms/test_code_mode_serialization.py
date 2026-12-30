import datetime
from enum import IntEnum, StrEnum
from typing import Any

import pytest
from pydantic import BaseModel

from fastmcp import FastMCP
from fastmcp.server.transforms.search.base import (
    _schema_section,
    _schema_type,
    serialize_tools_for_output_markdown,
)

# ---------------------------------------------------------------------------
# _schema_type unit tests
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    "schema,expected",
    [
        ({"type": "string"}, "string"),
        ({"type": "integer"}, "integer"),
        ({"type": "boolean"}, "boolean"),
        ({"type": "null"}, "null"),
        ({"type": "array", "items": {"type": "string"}}, "string[]"),
        ({"type": "array", "items": {"type": "integer"}}, "integer[]"),
        ({"type": "array"}, "any[]"),
        ({"$ref": "#/$defs/Foo"}, "object"),
        ({"properties": {"x": {"type": "int"}}}, "object"),
        ({}, "any"),
        (None, "any"),
        ("not a dict", "any"),
    ],
)
def test_schema_type_basic(schema: Any, expected: str) -> None:
    assert _schema_type(schema) == expected


@pytest.mark.parametrize(
    "schema,expected",
    [
        ({"anyOf": [{"type": "string"}, {"type": "null"}]}, "string?"),
        ({"anyOf": [{"type": "string"}, {"type": "integer"}]}, "string | integer"),
        (
            {"anyOf": [{"type": "string"}, {"type": "integer"}, {"type": "null"}]},
            "string | integer?",
        ),
        ({"anyOf": [{"type": "null"}]}, "null"),
        ({"anyOf": []}, "any"),
        ({"oneOf": [{"type": "string"}, {"type": "null"}]}, "string?"),
        ({"oneOf": [{"type": "string"}, {"type": "integer"}]}, "string | integer"),
        ({"allOf": [{"type": "object"}]}, "object"),
        ({"allOf": [{"$ref": "#/$defs/Foo"}, {"$ref": "#/$defs/Bar"}]}, "object"),
    ],
)
def test_schema_type_unions(schema: Any, expected: str) -> None:
    assert _schema_type(schema) == expected


# ---------------------------------------------------------------------------
# _schema_section unit tests
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    "schema,expected_lines",
    [
        (None, ["**Parameters**", "- `value` (any)"]),
        ("string", ["**Parameters**", "- `value` (any)"]),
        ({"type": "string"}, ["**Parameters**", "- `value` (string)"]),
        (
            {"type": "object", "properties": {}},
            ["**Parameters**", "*(no parameters)*"],
        ),
    ],
)
def test_schema_section_fallbacks(schema: Any, expected_lines: list[str]) -> None:
    assert _schema_section(schema, "Parameters") == expected_lines


def test_schema_section_lists_fields_with_required_marker() -> None:
    schema = {
        "type": "object",
        "properties": {
            "name": {"type": "string"},
            "age": {"type": "integer"},
        },
        "required": ["name"],
    }
    lines = _schema_section(schema, "Parameters")
    assert lines[0] == "**Parameters**"
    assert "- `name` (string, required)" in lines
    assert "- `age` (integer)" in lines


def test_schema_section_lists_nested_field_names_through_defs() -> None:
    """Object-valued fields show their own field names one level down."""
    schema = {
        "type": "object",
        "$defs": {
            "Card": {
                "type": "object",
                "properties": {"id": {}, "url": {}, "note": {"$ref": "#/$defs/Note"}},
            },
            "Note": {"type": "object", "properties": {"text": {}}},
            "Page": {
                "type": "object",
                "properties": {"current_page": {}, "has_more": {}},
            },
        },
        "properties": {
            "items": {"type": "array", "items": {"$ref": "#/$defs/Card"}},
            "pagination": {
                "anyOf": [{"$ref": "#/$defs/Page"}, {"type": "null"}],
                "default": None,
            },
            "count": {"type": "integer"},
            "inline": {"type": "object", "properties": {"a": {}, "b": {}}},
        },
    }
    lines = _schema_section(schema, "Returns")
    assert "- `items` (object[]): `id`, `url`, `note`" in lines
    assert "- `pagination` (object?): `current_page`, `has_more`" in lines
    assert "- `count` (integer)" in lines
    assert "- `inline` (object): `a`, `b`" in lines


def test_schema_section_unions_fields_across_object_branches() -> None:
    """A | B lists the fields of both models; allOf merges inherited and inline fields."""
    schema = {
        "type": "object",
        "$defs": {
            "A": {"type": "object", "properties": {"nested": {}, "shared": {}}},
            "B": {"type": "object", "properties": {"value": {}, "shared": {}}},
            "Base": {"type": "object", "properties": {"id": {}}},
        },
        "properties": {
            "data": {"anyOf": [{"$ref": "#/$defs/A"}, {"$ref": "#/$defs/B"}]},
            "composed": {
                "allOf": [
                    {"$ref": "#/$defs/Base"},
                    {"type": "object", "properties": {"extra": {}}},
                ]
            },
        },
    }
    lines = _schema_section(schema, "Returns")
    assert "- `data` (object): `nested`, `shared`, `value`" in lines
    assert "- `composed` (object): `id`, `extra`" in lines


def test_schema_section_stops_on_recursive_refs() -> None:
    """`Json = list[Json] | int` refers to itself through anyOf and items and must not loop."""
    schema = {
        "type": "object",
        "$defs": {
            "Json": {
                "anyOf": [
                    {"type": "array", "items": {"$ref": "#/$defs/Json"}},
                    {"type": "integer"},
                ]
            },
            "Node": {
                "type": "object",
                "properties": {
                    "value": {},
                    "children": {"type": "array", "items": {"$ref": "#/$defs/Node"}},
                },
            },
        },
        "properties": {
            "payload": {"$ref": "#/$defs/Json"},
            "tree": {"$ref": "#/$defs/Node"},
        },
        "required": ["payload"],
    }
    lines = _schema_section(schema, "Parameters")
    assert "- `payload` (object, required)" in lines
    assert "- `tree` (object): `value`, `children`" in lines


@pytest.mark.parametrize("union", ["anyOf", "oneOf", "allOf"])
def test_schema_section_visits_shared_definitions_once(union: str) -> None:
    class TrackedSchema(dict[str, Any]):
        visits = 0

        def get(self, key: object, default: Any = None, /) -> Any:
            if key == "properties":
                self.visits += 1
            return super().get(key, default)

    defs = {"N0": TrackedSchema(properties={"value": {}, "shared": {}})}
    for i in range(1, 13):
        defs[f"N{i}"] = TrackedSchema(
            {
                union: [
                    {"$ref": f"#/$defs/N{i - 1}"},
                    {"$ref": f"#/$defs/N{i - 1}"},
                ],
                "properties": {"shared": {}, f"level{i}": {}},
            }
        )
    schema = {
        "$defs": defs,
        "properties": {"payload": {"$ref": "#/$defs/N12"}},
    }

    lines = _schema_section(schema, "Parameters")

    names = ["value", "shared", *(f"level{i}" for i in range(1, 13))]
    assert lines == [
        "**Parameters**",
        "- `payload` (object): " + ", ".join(f"`{name}`" for name in names),
    ]
    assert all(definition.visits == 1 for definition in defs.values())


def test_schema_section_preserves_order_through_mutually_recursive_refs() -> None:
    schema = {
        "$defs": {
            "A": {
                "anyOf": [{"$ref": "#/$defs/B"}],
                "properties": {"shared": {}, "a": {}},
            },
            "B": {
                "type": "array",
                "items": {
                    "allOf": [{"$ref": "#/$defs/A"}],
                    "properties": {"shared": {}, "b": {}},
                },
            },
        },
        "properties": {
            "first": {"$ref": "#/$defs/A"},
            "second": {"$ref": "#/$defs/B"},
        },
    }

    assert _schema_section(schema, "Parameters") == [
        "**Parameters**",
        "- `first` (object): `shared`, `b`, `a`",
        "- `second` (object): `shared`, `a`, `b`",
    ]


def test_schema_section_handles_deep_shared_definitions() -> None:
    defs = {"N0": {"properties": {"value": {}}}}
    for i in range(1, 1501):
        defs[f"N{i}"] = {
            "anyOf": [
                {"$ref": f"#/$defs/N{i - 1}"},
                {"$ref": f"#/$defs/N{i - 1}"},
            ]
        }

    assert _schema_section(
        {"$defs": defs, "properties": {"payload": {"$ref": "#/$defs/N1500"}}},
        "Parameters",
    ) == ["**Parameters**", "- `payload` (object): `value`"]


def test_schema_section_truncates_long_nested_objects() -> None:
    fields = {f"f{i}": {} for i in range(20)}
    schema = {
        "type": "object",
        "properties": {"row": {"type": "object", "properties": fields}},
    }
    [_, line] = _schema_section(schema, "Returns")
    assert line.endswith("`f15`, +4 more")


def test_schema_section_ignores_unresolvable_refs() -> None:
    schema = {
        "type": "object",
        "properties": {
            "x": {"$ref": "#/$defs/Missing"},
            "y": {"$ref": "https://example.com/schema.json"},
        },
    }
    assert _schema_section(schema, "Parameters") == [
        "**Parameters**",
        "- `x` (object)",
        "- `y` (object)",
    ]


# ---------------------------------------------------------------------------
# serialize_tools_for_output_markdown unit tests
# ---------------------------------------------------------------------------


def test_serialize_tools_for_output_markdown_empty_list() -> None:
    assert serialize_tools_for_output_markdown([]) == "No tools matched the query."


async def test_serialize_tools_for_output_markdown_basic_tool() -> None:
    mcp = FastMCP("MD Basic")

    @mcp.tool
    def square(x: int) -> int:
        """Compute the square of a number."""
        return x * x

    tools = await mcp.list_tools()
    result = serialize_tools_for_output_markdown(tools)

    assert "### square" in result
    assert "Compute the square of a number." in result
    assert "**Parameters**" in result
    assert "`x` (integer, required)" in result


async def test_serialize_tools_for_output_markdown_omits_output_section_when_no_schema() -> (
    None
):
    mcp = FastMCP("MD No Output")

    @mcp.tool
    def ping() -> None:
        pass

    tools = await mcp.list_tools()
    result = serialize_tools_for_output_markdown(tools)

    assert "**Returns**" not in result


async def test_serialize_tools_for_output_markdown_includes_output_section_when_schema_present() -> (
    None
):
    mcp = FastMCP("MD With Output")

    @mcp.tool
    def double(x: int) -> int:
        return x * 2

    tools = await mcp.list_tools()
    result = serialize_tools_for_output_markdown(tools)

    assert "**Returns**" in result


async def test_serialize_tools_for_output_markdown_omits_description_when_absent() -> (
    None
):
    mcp = FastMCP("MD No Desc")

    @mcp.tool
    def ping() -> None:
        pass

    tools = await mcp.list_tools()
    result = serialize_tools_for_output_markdown(tools)

    assert "### ping" in result


async def test_serialize_tools_for_output_markdown_optional_field_uses_question_mark() -> (
    None
):
    mcp = FastMCP("MD Optional")

    @mcp.tool
    def greet(name: str, greeting: str | None = None) -> str:
        return f"{greeting or 'Hello'}, {name}!"

    tools = await mcp.list_tools()
    result = serialize_tools_for_output_markdown(tools)

    assert "`greeting` (string?)" in result


async def test_serialize_tools_for_output_markdown_multiple_tools_separated() -> None:
    mcp = FastMCP("MD Multi")

    @mcp.tool
    def add(a: int, b: int) -> int:
        return a + b

    @mcp.tool
    def subtract(a: int, b: int) -> int:
        return a - b

    tools = await mcp.list_tools()
    result = serialize_tools_for_output_markdown(tools)

    assert "### add" in result
    assert "### subtract" in result
    assert "\n\n" in result


async def test_markdown_renders_non_json_defaults_and_enums() -> None:
    """Regression: a YAML-loaded OpenAPI spec turns `default: 2024-01-01` into a
    `datetime.date`, and one such parameter made the whole detailed render fail."""
    since = datetime.date(2024, 1, 1)
    mcp = FastMCP("test")

    @mcp.tool
    def events(since: str = "") -> str:
        """List events."""
        return since

    tool = await mcp.get_tool("events")
    assert tool is not None
    tool = tool.model_copy(
        update={
            "parameters": {
                "type": "object",
                "properties": {
                    "since": {"type": "string", "default": since, "enum": [since]}
                },
            }
        }
    )

    rendered = serialize_tools_for_output_markdown([tool])

    assert 'one of "2024-01-01"' in rendered
    assert 'default "2024-01-01"' in rendered


async def test_markdown_resolves_ref_enums_to_match_dereferenced_output() -> None:
    class Status(StrEnum):
        OPEN = "open"
        CLOSED = "closed"

    class Priority(IntEnum):
        LOW = 1
        HIGH = 2

    def register(mcp: FastMCP) -> None:
        @mcp.tool
        def list_issues(
            status: Status,
            statuses: list[Status],
            fallback: Status | None = None,
            defaulted: Status = Status.OPEN,
            either: Status | Priority = Status.OPEN,
            mixed: Status | int = 1,
        ) -> Status:
            """List issues filtered by status."""
            return status

    deref = FastMCP("deref", dereference_schemas=True)
    ref = FastMCP("ref", dereference_schemas=False)
    register(deref)
    register(ref)

    deref_md = serialize_tools_for_output_markdown(await deref.list_tools())
    ref_md = serialize_tools_for_output_markdown(await ref.list_tools())

    assert ref_md == deref_md
    assert '- `status` (string, one of "open"/"closed", required)' in ref_md
    assert "- `statuses` (string[], required)" in ref_md
    assert '- `fallback` (string?, one of "open"/"closed")' in ref_md
    assert '- `defaulted` (string, one of "open"/"closed", default "open")' in ref_md
    assert (
        '- `either` (string | integer, one of "open"/"closed"/1/2, default "open")'
        in ref_md
    )
    assert "- `mixed` (string | integer, default 1)" in ref_md
    assert '- `result` (string, one of "open"/"closed", required)' in ref_md


async def test_markdown_resolves_ref_enum_alongside_recursive_model() -> None:
    class Status(StrEnum):
        OPEN = "open"
        CLOSED = "closed"

    class Node(BaseModel):
        value: int
        next: "Node | None" = None

    mcp = FastMCP("recursive")

    @mcp.tool
    def walk(node: Node, status: Status) -> Status:
        return status

    rendered = serialize_tools_for_output_markdown(await mcp.list_tools())

    assert "- `node` (object, required): `value`, `next`" in rendered
    assert '- `status` (string, one of "open"/"closed", required)' in rendered
    assert '- `result` (string, one of "open"/"closed", required)' in rendered


def test_schema_section_ref_enum_edge_cases() -> None:
    schema = {
        "type": "object",
        "$defs": {
            "Status": {"type": "string", "enum": ["open", "closed"]},
            "Alias": {"$ref": "#/$defs/Status"},
            "Flag": {"type": "boolean", "const": False},
            "LoopA": {"$ref": "#/$defs/LoopB"},
            "LoopB": {"$ref": "#/$defs/LoopA"},
            "WeirdArray": {
                "type": "array",
                "enum": [["a"]],
                "items": {"$ref": "#/$defs/WeirdArray"},
            },
            "NonDict": "invalid",
            "Mixed": {"enum": ["a", 1]},
            "Model": {"type": "object", "properties": {"id": {"type": "string"}}},
        },
        "properties": {
            "aliased": {"$ref": "#/$defs/Alias"},
            "flag": {"$ref": "#/$defs/Flag"},
            "sibling_enum": {"$ref": "#/$defs/Status", "enum": ["open"]},
            "loop": {"$ref": "#/$defs/LoopA"},
            "weird_array": {"$ref": "#/$defs/WeirdArray"},
            "non_dict": {"$ref": "#/$defs/NonDict"},
            "mixed": {"$ref": "#/$defs/Mixed"},
            "model": {"$ref": "#/$defs/Model"},
            "missing": {"$ref": "#/$defs/Missing"},
            "external": {"$ref": "https://example.com/status.json"},
            "oneof_opt": {"oneOf": [{"$ref": "#/$defs/Status"}, {"type": "null"}]},
        },
    }

    lines = _schema_section(schema, "Parameters")

    assert '- `aliased` (string, one of "open"/"closed")' in lines
    assert "- `flag` (boolean, one of false)" in lines
    assert '- `sibling_enum` (object, one of "open")' in lines
    assert "- `loop` (object)" in lines
    assert '- `weird_array` (object[], one of ["a"])' in lines
    assert "- `non_dict` (object)" in lines
    assert '- `mixed` (any, one of "a"/1)' in lines
    assert "- `model` (object): `id`" in lines
    assert "- `missing` (object)" in lines
    assert "- `external` (object)" in lines
    assert "- `oneof_opt` (string?)" in lines


def test_schema_section_top_level_enum_ref() -> None:
    schema = {
        "$defs": {"Status": {"type": "string", "enum": ["open", "closed"]}},
        "$ref": "#/$defs/Status",
    }

    assert _schema_section(schema, "Returns") == ["**Returns**", "- `value` (string)"]

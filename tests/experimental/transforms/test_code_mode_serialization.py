import datetime
from enum import IntEnum, StrEnum
from typing import Any

import pytest
from pydantic import BaseModel

from fastmcp import Client, FastMCP
from fastmcp.experimental.transforms.code_mode import CodeMode
from fastmcp.server.transforms.search import BM25SearchTransform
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
    assert "- `payload` (any[] | integer, required)" in lines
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
        "- `first` (object[]): `shared`, `b`, `a`",
        "- `second` (object[]): `shared`, `a`, `b`",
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


# ---------------------------------------------------------------------------
# $defs / $ref resolution for enums, aliases, and dereference_schemas=False
# ---------------------------------------------------------------------------


def test_schema_section_resolves_ref_enums_unions_and_aliases() -> None:
    schema = {
        "type": "object",
        "$defs": {
            "Status": {"type": "string", "enum": ["open", "closed"]},
            "StatusAlias": {"$ref": "#/$defs/Status"},
            "Priority": {"type": "integer", "enum": [1, 2]},
            "Bare": {"enum": ["a", 2]},
            "NullableStatus": {"anyOf": [{"$ref": "#/$defs/Status"}, {"type": "null"}]},
            "StatusWithDefault": {
                "type": "string",
                "enum": ["open", "closed"],
                "default": "open",
            },
            "UserId": {"type": "string"},
            "Tags": {"type": "array", "items": {"type": "string"}},
            "BoolOrInt": {"enum": [True]},
            "My/Status 1": {"type": "string", "enum": ["ready"]},
        },
        "properties": {
            "status": {"$ref": "#/$defs/Status"},
            "aliased": {"$ref": "#/$defs/StatusAlias"},
            "nullable_any": {"anyOf": [{"$ref": "#/$defs/Status"}, {"type": "null"}]},
            "nullable_one": {"oneOf": [{"$ref": "#/$defs/Status"}, {"type": "null"}]},
            "nullable_ref": {"$ref": "#/$defs/NullableStatus"},
            "mixed_enums": {
                "anyOf": [{"$ref": "#/$defs/Status"}, {"$ref": "#/$defs/Priority"}]
            },
            "open_union": {"anyOf": [{"$ref": "#/$defs/Status"}, {"type": "integer"}]},
            "bare": {"$ref": "#/$defs/Bare"},
            "statuses": {"type": "array", "items": {"$ref": "#/$defs/Status"}},
            "defaulted_outer": {"$ref": "#/$defs/Status", "default": "closed"},
            "defaulted_inner": {"$ref": "#/$defs/StatusWithDefault"},
            "defaulted_null_override": {
                "$ref": "#/$defs/StatusWithDefault",
                "default": None,
            },
            "narrowed": {"$ref": "#/$defs/Status", "const": "open"},
            "user_id": {"$ref": "#/$defs/UserId"},
            "tags": {"$ref": "#/$defs/Tags"},
            "bool_int": {
                "anyOf": [
                    {"$ref": "#/$defs/BoolOrInt"},
                    {"const": 1, "type": "integer"},
                ]
            },
            "escaped": {"$ref": "#/$defs/My~1Status%201"},
        },
        "required": ["status"],
    }

    lines = _schema_section(schema, "Parameters")
    assert lines == [
        "**Parameters**",
        '- `status` (string, one of "open"/"closed", required)',
        '- `aliased` (string, one of "open"/"closed")',
        '- `nullable_any` (string?, one of "open"/"closed")',
        '- `nullable_one` (string?, one of "open"/"closed")',
        '- `nullable_ref` (string?, one of "open"/"closed")',
        '- `mixed_enums` (string | integer, one of "open"/"closed"/1/2)',
        "- `open_union` (string | integer)",
        '- `bare` (any, one of "a"/2)',
        "- `statuses` (string[])",
        '- `defaulted_outer` (string, one of "open"/"closed", default "closed")',
        '- `defaulted_inner` (string, one of "open"/"closed", default "open")',
        '- `defaulted_null_override` (string, one of "open"/"closed")',
        '- `narrowed` (string, one of "open")',
        "- `user_id` (string)",
        "- `tags` (string[])",
        "- `bool_int` (any | integer, one of true/1)",
        '- `escaped` (string, one of "ready")',
    ]


def test_schema_section_handles_ref_cycles_and_deep_enum_dags() -> None:
    cycle_schema = {
        "type": "object",
        "$defs": {
            "Self": {"$ref": "#/$defs/Self"},
            "A": {"$ref": "#/$defs/B"},
            "B": {"$ref": "#/$defs/A"},
            "Lasso": {"$ref": "#/$defs/A"},
            "CyclicUnion": {"anyOf": [{"$ref": "#/$defs/CyclicUnion"}, {"const": "a"}]},
        },
        "properties": {
            "self_ref": {"$ref": "#/$defs/Self"},
            "mutual": {"$ref": "#/$defs/A"},
            "lasso": {"$ref": "#/$defs/Lasso"},
            "cyclic_union": {"$ref": "#/$defs/CyclicUnion"},
        },
    }
    assert _schema_section(cycle_schema, "Parameters") == [
        "**Parameters**",
        "- `self_ref` (any)",
        "- `mutual` (any)",
        "- `lasso` (any)",
        "- `cyclic_union` (any)",
    ]


def test_schema_section_preserves_intermediate_ref_sibling_keywords() -> None:
    schema = {
        "type": "object",
        "$defs": {
            "Status": {"type": "string", "enum": ["open", "closed"]},
            "NarrowStatus": {
                "$ref": "#/$defs/Status",
                "const": "open",
                "default": "open",
            },
            "BareEnum": {"enum": ["a", 2]},
            "TypedEnum": {"$ref": "#/$defs/BareEnum", "type": "string"},
            "BaseObj": {"type": "object", "properties": {"id": {"type": "integer"}}},
            "ExtendedObj": {
                "$ref": "#/$defs/BaseObj",
                "properties": {"extra": {"type": "string"}},
            },
        },
        "properties": {
            "narrow": {"$ref": "#/$defs/NarrowStatus"},
            "typed": {"$ref": "#/$defs/TypedEnum"},
            "extended": {"$ref": "#/$defs/ExtendedObj"},
        },
    }
    assert _schema_section(schema, "Parameters") == [
        "**Parameters**",
        '- `narrow` (string, one of "open", default "open")',
        '- `typed` (string, one of "a"/2)',
        "- `extended` (object): `id`, `extra`",
    ]

    defs: dict[str, Any] = {"E0": {"type": "string", "enum": ["a", "b"]}}
    for i in range(1, 1501):
        defs[f"E{i}"] = {
            "anyOf": [{"$ref": f"#/$defs/E{i - 1}"}, {"$ref": f"#/$defs/E{i - 1}"}]
        }
    assert _schema_section(
        {"$defs": defs, "properties": {"choice": {"$ref": "#/$defs/E1500"}}},
        "Parameters",
    ) == ["**Parameters**", '- `choice` (string, one of "a"/"b")']


def test_schema_section_resolves_top_level_ref() -> None:
    enum_root = {
        "$defs": {"Status": {"type": "string", "enum": ["open", "closed"]}},
        "$ref": "#/$defs/Status",
    }
    assert _schema_section(enum_root, "Returns") == [
        "**Returns**",
        '- `value` (string, one of "open"/"closed")',
    ]

    obj_root = {
        "$defs": {
            "Status": {"type": "string", "enum": ["open", "closed"]},
            "Issue": {
                "type": "object",
                "properties": {"status": {"$ref": "#/$defs/Status"}},
                "required": ["status"],
            },
        },
        "$ref": "#/$defs/Issue",
    }
    assert _schema_section(obj_root, "Returns") == [
        "**Returns**",
        '- `status` (string, one of "open"/"closed", required)',
    ]


async def test_markdown_serializer_enum_parity_with_dereference_schemas_false() -> None:
    class Status(StrEnum):
        OPEN = "open"
        CLOSED = "closed"

    class Priority(IntEnum):
        LOW = 1
        HIGH = 2

    class Issue(BaseModel):
        id: int
        status: Status

    outputs: dict[bool, str] = {}
    for deref in (True, False):
        mcp = FastMCP("demo", dereference_schemas=deref)

        @mcp.tool
        def list_issues(
            status: Status,
            fallback: Status | None = None,
            defaulted: Status = Status.OPEN,
            statuses: list[Status] | None = None,
            priority: Priority = Priority.LOW,
            mixed: Status | Priority = Status.OPEN,
        ) -> Status:
            """List issues filtered by status."""
            return status

        @mcp.tool
        def get_issue() -> Issue:
            """Get a single issue."""
            return Issue(id=1, status=Status.OPEN)

        mcp.add_transform(
            BM25SearchTransform(
                search_result_serializer=serialize_tools_for_output_markdown
            )
        )

        async with Client(mcp) as client:
            result = await client.call_tool("search_tools", {"query": "issue status"})
            outputs[deref] = result.data

    assert outputs[False] == outputs[True]
    assert '- `status` (string, one of "open"/"closed", required)' in outputs[False]
    assert '- `fallback` (string?, one of "open"/"closed")' in outputs[False]
    assert (
        '- `defaulted` (string, one of "open"/"closed", default "open")'
        in outputs[False]
    )
    assert "- `statuses` (string[]?)" in outputs[False]
    assert "- `priority` (integer, one of 1/2, default 1)" in outputs[False]
    assert (
        '- `mixed` (string | integer, one of "open"/"closed"/1/2, default "open")'
        in outputs[False]
    )
    assert '- `result` (string, one of "open"/"closed", required)' in outputs[False]


async def test_code_mode_get_schema_renders_enums_with_dereference_schemas_false() -> (
    None
):
    class Status(StrEnum):
        OPEN = "open"
        CLOSED = "closed"

    mcp = FastMCP("demo", dereference_schemas=False)

    @mcp.tool
    def list_issues(status: Status, fallback: Status | None = None) -> Status:
        """List issues filtered by status."""
        return status

    mcp.add_transform(CodeMode())

    async with Client(mcp) as client:
        result = await client.call_tool("get_schema", {"tools": ["list_issues"]})
        rendered = result.data

    assert '- `status` (string, one of "open"/"closed", required)' in rendered
    assert '- `fallback` (string?, one of "open"/"closed")' in rendered
    assert '- `result` (string, one of "open"/"closed", required)' in rendered


async def test_markdown_serializer_renders_enum_alongside_recursive_model() -> None:
    """Even with default dereference_schemas=True, a recursive model keeps $defs."""

    class Status(StrEnum):
        OPEN = "open"
        CLOSED = "closed"

    class TreeNode(BaseModel):
        value: int
        children: list["TreeNode"] = []

    mcp = FastMCP("demo")

    @mcp.tool
    def filter_tree(node: TreeNode, status: Status) -> Status:
        return status

    tools = await mcp.list_tools()
    rendered = serialize_tools_for_output_markdown(tools)

    assert '- `status` (string, one of "open"/"closed", required)' in rendered
    assert "- `node` (object, required): `value`, `children`" in rendered
    assert '- `result` (string, one of "open"/"closed", required)' in rendered

"""A `"$ref": "#"` resolves to a generated class, whatever the schema's title is."""

from typing import Any

import pytest
from pydantic import TypeAdapter

from fastmcp import Client, Context, FastMCP
from fastmcp.client.elicitation import ElicitResult
from fastmcp.tools import ToolResult
from fastmcp.utilities import json_schema_type
from fastmcp.utilities.json_schema_type import (
    json_schema_to_type,
    json_schema_to_type_adapter,
)

ROOT: dict[str, Any] = {"$ref": "#"}
TITLED_ROOT: dict[str, Any] = {**ROOT, "title": "module_function"}
VALUE = {"value": 1}

MODULE_NAMES = sorted(
    name
    for name in vars(json_schema_type)
    if json_schema_type._sanitize_name(name) == name
)


@pytest.fixture(autouse=True)
def isolated_caches(monkeypatch: pytest.MonkeyPatch) -> None:
    for cache in ("_classes", "_adapters"):
        monkeypatch.setattr(
            json_schema_type,
            cache,
            json_schema_type._LRUCache(max_entries=1000, max_weight=4_000_000),
        )


@pytest.fixture
def calls(monkeypatch: pytest.MonkeyPatch) -> list[Any]:
    """Calls made to a module function that shares its name with a schema title."""
    recorded: list[Any] = []

    def module_function(value: Any = None) -> bool:
        recorded.append(value)
        return True

    monkeypatch.setattr(
        json_schema_type, "module_function", module_function, raising=False
    )
    return recorded


def nested(
    reference: dict[str, Any],
    title: str = "module_function",
    *,
    model: bool = False,
) -> dict[str, Any]:
    """An object whose nested object has a property that refers to the root."""
    extra = {"additionalProperties": True} if model else {}
    return {
        "type": "object",
        "title": title,
        "properties": {
            "a": {"type": "object", "properties": {"b": reference}, **extra}
        },
        **extra,
    }


REFERENCES: dict[str, tuple[dict[str, Any], Any]] = {
    "direct": (ROOT, VALUE),
    "titled": ({"type": "array", "items": TITLED_ROOT}, [VALUE]),
    "array": ({"type": "array", "items": ROOT}, [VALUE]),
    "union": ({"anyOf": [ROOT, {"type": "null"}]}, VALUE),
    "map": ({"type": "object", "additionalProperties": ROOT}, {"k": VALUE}),
    "positional": ({"type": "array", "prefixItems": [ROOT]}, [VALUE]),
}


@pytest.mark.parametrize("model", [False, True], ids=["dataclass", "pydantic"])
@pytest.mark.parametrize("default", [False, True], ids=["value", "default"])
@pytest.mark.parametrize("reference,value", REFERENCES.values(), ids=REFERENCES.keys())
def test_nested_root_reference_never_calls_a_module_function(
    calls: list[Any],
    reference: dict[str, Any],
    value: Any,
    default: bool,
    model: bool,
) -> None:
    if default:
        reference = {**reference, "default": value}
    adapter = json_schema_to_type_adapter(nested(reference, model=model))
    adapter.validate_python({"a": {} if default else {"b": value}})

    assert calls == []


@pytest.mark.parametrize("model", [False, True], ids=["dataclass", "pydantic"])
def test_own_default_never_calls_a_module_function(
    calls: list[Any], model: bool
) -> None:
    schema = {
        "type": "object",
        "title": "module_function",
        "properties": {"b": {**ROOT, "default": {"b": None}}},
        "additionalProperties": model,
    }
    json_schema_to_type_adapter(schema).validate_python({})

    assert calls == []


@pytest.mark.parametrize(
    "schema,value",
    [
        ({"type": "array", "items": ROOT}, [VALUE]),
        ({"type": "object", "additionalProperties": ROOT}, {"k": VALUE}),
        ({"title": "Doc", "type": "array", "items": TITLED_ROOT}, [VALUE]),
        ({"anyOf": [ROOT, {"type": "null"}]}, VALUE),
        (
            {"type": ["object", "array"], "items": ROOT, "properties": {"a": {}}},
            [VALUE],
        ),
        (
            {"anyOf": [{"type": "object", "properties": {"b": ROOT}}]},
            {"b": VALUE},
        ),
        (
            {
                "type": "array",
                "items": {
                    "type": "object",
                    "title": "module_function",
                    "properties": {"b": {**ROOT, "default": VALUE}},
                },
            },
            [{}],
        ),
        (
            {
                "type": "object",
                "properties": {"a": {"type": "integer"}},
                "anyOf": [{"properties": {"b": {**ROOT, "default": VALUE}}}],
            },
            {"b": VALUE},
        ),
        (
            {
                "type": "object",
                "properties": {"a": {"properties": {"b": {}}, **ROOT}},
            },
            {"a": VALUE},
        ),
    ],
    ids=[
        "array",
        "map",
        "titled_reference",
        "union",
        "type_list",
        "union_branch",
        "nested_title",
        "union_with_properties",
        "reference_beside_properties",
    ],
)
def test_other_root_shapes_never_call_a_module_function(
    calls: list[Any], schema: dict[str, Any], value: Any
) -> None:
    adapter = json_schema_to_type_adapter({"title": "module_function", **schema})
    try:
        adapter.validate_python(value)
    except Exception:
        pass

    assert calls == []


@pytest.mark.parametrize("model", [False, True], ids=["dataclass", "pydantic"])
@pytest.mark.parametrize("title", [*MODULE_NAMES, "int", "print", "Root"])
def test_root_reference_hydrates_root_class_for_any_title(
    title: str, model: bool
) -> None:
    generated = json_schema_to_type(nested(ROOT, title, model=model))
    result = TypeAdapter[Any](generated).validate_python({"a": {"b": {"a": None}}})

    assert generated.__name__ == title
    assert type(result.a.b) is generated
    assert result.a.b.a is None


def test_root_reference_default_hydrates_root_class() -> None:
    reference = {**ROOT, "default": {"a": None}}
    generated = json_schema_to_type(nested(reference, "Doc"))
    result = TypeAdapter[Any](generated).validate_python({"a": {}})

    assert type(result.a.b) is generated


@pytest.mark.parametrize(
    "schema,value",
    [
        ({"type": "array", "items": ROOT}, [[], [[]]]),
        ({"type": "object", "additionalProperties": ROOT}, {"k": {}}),
    ],
    ids=["array", "map"],
)
def test_root_without_a_class_accepts_recursive_values(
    schema: dict[str, Any], value: Any
) -> None:
    assert json_schema_to_type_adapter(schema).validate_python(value) == value


async def test_client_tool_result_with_module_function_title(calls: list[Any]) -> None:
    server = FastMCP()

    @server.tool(output_schema=nested(ROOT))
    def tree() -> ToolResult:
        return ToolResult(structured_content={"a": {"b": {}}})

    async with Client(server) as client:
        result = await client.call_tool("tree", {})

    assert calls == []
    assert type(result.data.a.b) is type(result.data)


async def test_client_elicitation_with_module_function_title(calls: list[Any]) -> None:
    server = FastMCP()
    handled: list[Any] = []

    @server.tool
    async def ask(ctx: Context) -> str:
        response = await ctx.session.elicit_form(
            message="Provide data",
            requested_schema=nested({**ROOT, "default": VALUE}),
            related_request_id=ctx.request_id,
        )
        return response.action

    async def handler(
        message: str, response_type: Any, params: Any, context: Any
    ) -> ElicitResult[dict[str, Any]]:
        handled.append(response_type)
        return ElicitResult(action="decline")

    async with Client(server, mode="legacy", elicitation_handler=handler) as client:
        result = await client.call_tool("ask", {})

    assert result.data == "decline"
    assert len(handled) == 1
    assert calls == []

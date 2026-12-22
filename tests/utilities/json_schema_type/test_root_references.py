"""Recursive references resolve to generated classes, whatever the titles are."""

from contextlib import suppress
from typing import Any

import pytest
from pydantic import TypeAdapter, ValidationError

from fastmcp import Client, FastMCP
from fastmcp.tools import ToolResult
from fastmcp.utilities import json_schema_type
from fastmcp.utilities.json_schema_type import (
    json_schema_to_type,
    json_schema_to_type_adapter,
)

TITLE = "module_function"
ROOT: dict[str, Any] = {"$ref": "#"}
TITLED_ROOT: dict[str, Any] = {"$ref": "#", "title": TITLE}
VALUE = {"value": 1}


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

    monkeypatch.setattr(json_schema_type, TITLE, module_function, raising=False)
    return recorded


def obj(properties: dict[str, Any], *, model: bool, **extra: Any) -> dict[str, Any]:
    if model:
        extra["additionalProperties"] = True
    return {"type": "object", "properties": properties, **extra}


REFERENCES: dict[str, Any] = {
    "direct": (lambda ref: ref, VALUE),
    "array": (lambda ref: {"type": "array", "items": ref}, [VALUE]),
    "union": (lambda ref: {"anyOf": [ref, {"type": "null"}]}, VALUE),
    "map": (
        lambda ref: {"type": "object", "additionalProperties": ref},
        {"k": VALUE},
    ),
}


@pytest.mark.parametrize("model", [False, True], ids=["dataclass", "pydantic"])
@pytest.mark.parametrize("default", [False, True], ids=["value", "default"])
@pytest.mark.parametrize("nested", [False, True], ids=["own", "nested"])
@pytest.mark.parametrize(
    "reference,title",
    [(TITLED_ROOT, "Doc"), (ROOT, TITLE)],
    ids=["reference-title", "root-title"],
)
@pytest.mark.parametrize("wrap,value", REFERENCES.values(), ids=REFERENCES.keys())
def test_root_reference_never_calls_a_module_function(
    calls: list[Any],
    wrap: Any,
    value: Any,
    reference: dict[str, Any],
    title: str,
    nested: bool,
    default: bool,
    model: bool,
) -> None:
    prop = wrap(reference)
    if default:
        prop = {**prop, "default": value}
    data: dict[str, Any] = {} if default else {"b": value}
    properties: dict[str, Any] = {"b": prop}
    if nested:
        properties = {"a": obj(properties, model=model)}
        data = {"a": data}
    adapter = json_schema_to_type_adapter(obj(properties, model=model, title=title))
    # A default that omits its own property fills itself in without end.
    with suppress(ValidationError):
        adapter.validate_python(data)

    assert calls == []


@pytest.mark.parametrize("model", [False, True], ids=["dataclass", "pydantic"])
def test_mutual_recursion_never_calls_a_module_function(
    calls: list[Any], model: bool
) -> None:
    a = obj({"b": {"$ref": "#/$defs/B"}}, model=model, title=TITLE)
    b = obj({"a": {"$ref": "#/$defs/A"}}, model=model, title="B")
    schema = obj(
        {"first": {"$ref": "#/$defs/A"}}, model=model, **{"$defs": {"A": a, "B": b}}
    )
    result = json_schema_to_type_adapter(schema).validate_python(
        {"first": {"b": {"a": {"b": None}}}}
    )

    assert calls == []
    assert type(result.first.b.a) is type(result.first)


@pytest.mark.parametrize("reference", [ROOT, TITLED_ROOT], ids=["plain", "titled"])
@pytest.mark.parametrize(
    "schema,value",
    [
        (lambda ref: {"type": "array", "items": ref}, [[], [[]]]),
        (lambda ref: {"type": "object", "additionalProperties": ref}, {"k": {}}),
    ],
    ids=["array", "map"],
)
def test_root_without_a_class_accepts_recursive_values(
    calls: list[Any], schema: Any, value: Any, reference: dict[str, Any]
) -> None:
    adapter = json_schema_to_type_adapter(schema(reference))

    assert adapter.validate_python(value) == value
    assert calls == []


@pytest.mark.parametrize("model", [False, True], ids=["dataclass", "pydantic"])
@pytest.mark.parametrize("title", [None, "Doc", "TypeAdapter", "int"])
def test_array_of_root_references_hydrates_root_class(
    title: str | None, model: bool
) -> None:
    extra = {} if title is None else {"title": title}
    generated = json_schema_to_type(
        obj({"b": {"type": "array", "items": ROOT}}, model=model, **extra)
    )
    result = TypeAdapter[Any](generated).validate_python({"b": [{"b": []}]})

    assert type(result.b[0]) is generated
    assert result.b[0].b == []


async def test_client_tool_result_with_module_function_title(calls: list[Any]) -> None:
    server = FastMCP()
    schema = obj({"b": {"type": "array", "items": TITLED_ROOT}}, model=False)

    @server.tool(output_schema=schema)
    def tree() -> ToolResult:
        return ToolResult(structured_content={"b": [{"b": []}]})

    async with Client(server) as client:
        result = await client.call_tool("tree", {})

    assert calls == []
    assert type(result.data.b[0]) is type(result.data)


@pytest.mark.parametrize("model", [False, True], ids=["dataclass", "pydantic"])
def test_nested_direct_reference_resolves_to_the_root(model: bool) -> None:
    child = obj({"parent": ROOT}, model=model, title="Child")
    schema = obj(
        {"id": {"type": "integer"}, "child": child}, model=model, title="Parent"
    )
    result = json_schema_to_type_adapter(schema).validate_python(
        {"id": 1, "child": {"parent": {"id": 2}}}
    )

    assert type(result.child.parent) is type(result)
    assert result.child.parent.id == 2

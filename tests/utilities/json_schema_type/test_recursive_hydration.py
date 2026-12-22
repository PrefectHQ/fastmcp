"""Recursive schemas must hydrate nested values instead of dropping result data."""

from __future__ import annotations

from copy import deepcopy
from typing import Any

import pytest
from pydantic import BaseModel, TypeAdapter, ValidationError
from typing_extensions import TypeAliasType

from fastmcp import Client, FastMCP
from fastmcp.tools import ToolResult
from fastmcp.utilities import json_schema_type
from fastmcp.utilities.json_schema_type import json_schema_to_type


@pytest.fixture(autouse=True)
def isolated_class_cache(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(
        json_schema_type,
        "_classes",
        json_schema_type._LRUCache(max_entries=5000, max_weight=4_000_000),
    )
    monkeypatch.setattr(
        json_schema_type,
        "_adapters",
        json_schema_type._LRUCache(max_entries=1000, max_weight=4_000_000),
    )


@pytest.mark.parametrize("model", [False, True], ids=["dataclass", "pydantic"])
@pytest.mark.parametrize("titles", [False, True], ids=["untitled", "same-title"])
def test_mutual_recursion_keeps_distinct_types(model: bool, titles: bool) -> None:
    person: dict[str, Any] = {
        "type": "object",
        "properties": {
            "name": {"type": "string"},
            "pet": {"anyOf": [{"$ref": "#/$defs/Pet"}, {"type": "null"}]},
        },
        "required": ["name"],
    }
    pet: dict[str, Any] = {
        "type": "object",
        "properties": {
            "name": {"type": "string"},
            "owner": {"anyOf": [{"$ref": "#/$defs/Person"}, {"type": "null"}]},
        },
        "required": ["name"],
    }
    for definition in (person, pet):
        if model:
            definition["additionalProperties"] = True
        if titles:
            definition["title"] = "Record"
    schema = {
        "type": "object",
        "properties": {"person": {"$ref": "#/$defs/Person"}},
        "$defs": {"Person": person, "Pet": pet},
    }
    original = deepcopy(schema)
    generated = json_schema_type.json_schema_to_type(schema)
    result = TypeAdapter[Any](generated).validate_python(
        {
            "person": {
                "name": "Ann",
                "pet": {
                    "name": "Rex",
                    "owner": {"name": "Bob", "pet": {"name": "Max"}},
                },
            }
        }
    )

    assert result.person.pet.owner.pet.name == "Max"
    assert result.person.pet.owner.pet.owner is None
    assert type(result.person.pet.owner) is type(result.person)
    assert type(result.person.pet.owner.pet) is type(result.person.pet)
    assert type(result.person).__name__ == ("Record" if titles else "Root_2")
    assert schema == original
    assert json_schema_type.json_schema_to_type(schema) is generated


@pytest.mark.parametrize("model", [False, True], ids=["dataclass", "pydantic"])
def test_mutual_recursion_with_root_reference(model: bool) -> None:
    definitions: dict[str, Any] = {
        "A": {
            "type": "object",
            "properties": {
                "b": {"$ref": "#/$defs/B"},
                "doc": {"$ref": "#"},
            },
        },
        "B": {
            "type": "object",
            "properties": {"a": {"$ref": "#/$defs/A"}},
        },
    }
    if model:
        for definition in definitions.values():
            definition["additionalProperties"] = True
    generated = json_schema_type.json_schema_to_type(
        {
            "type": "object",
            "title": "Doc",
            "properties": {"first": {"$ref": "#/$defs/A"}},
            "$defs": definitions,
        }
    )
    result = TypeAdapter[Any](generated).validate_python(
        {"first": {"b": {"a": {"doc": {}}}}}
    )
    assert type(result.first.b.a) is type(result.first)
    assert type(result.first.b.a.doc) is generated
    assert result.first.b.a.doc.first is None


def test_recursive_default_hydrates_after_resolution() -> None:
    generated = json_schema_type.json_schema_to_type(
        {
            "type": "object",
            "additionalProperties": True,
            "properties": {"node": {"$ref": "#/$defs/Node", "default": {"name": "x"}}},
            "$defs": {
                "Node": {
                    "type": "object",
                    "properties": {
                        "name": {"type": "string"},
                        "child": {"$ref": "#/$defs/Node"},
                    },
                }
            },
        }
    )
    result = TypeAdapter[Any](generated).validate_python({})
    assert not isinstance(result.node, dict)
    assert result.node.name == "x"
    assert result.node.child is None


def test_recursive_default_on_a_reserved_property_name() -> None:
    generated = json_schema_type.json_schema_to_type(
        {
            "type": "object",
            "properties": {"node": {"$ref": "#/$defs/Node"}},
            "$defs": {
                "Node": {
                    "type": "object",
                    "additionalProperties": True,
                    "properties": {
                        "name": {"type": "string"},
                        "_children": {
                            "type": "array",
                            "items": {"$ref": "#/$defs/Node"},
                            "default": [],
                        },
                    },
                }
            },
        }
    )
    result = TypeAdapter[Any](generated).validate_python({"node": {"name": "x"}})
    assert result.node.field_children == []


class HydrationPerson(BaseModel):
    name: str
    pet: HydrationPet | None = None


class HydrationPet(BaseModel):
    name: str
    owner: HydrationPerson | None = None


HydrationPerson.model_rebuild()
HydrationPet.model_rebuild()


async def test_client_hydrates_mutually_recursive_models() -> None:
    server = FastMCP()

    @server.tool
    def get_person() -> HydrationPerson:
        return HydrationPerson(
            name="Ann",
            pet=HydrationPet(
                name="Rex",
                owner=HydrationPerson(name="Bob", pet=HydrationPet(name="Max")),
            ),
        )

    async with Client(server) as client:
        first = await client.call_tool("get_person", {})
        second = await client.call_tool("get_person", {})

    for result in (first, second):
        assert result.structured_content == {
            "name": "Ann",
            "pet": {
                "name": "Rex",
                "owner": {"name": "Bob", "pet": {"name": "Max", "owner": None}},
            },
        }
        assert result.data.pet.owner.pet.name == "Max"
        assert result.data.pet.owner.pet.owner is None
        assert type(result.data.pet.owner.pet) is type(result.data.pet)
    assert type(first.data) is type(second.data)


Tree = TypeAliasType("Tree", "dict[str, Tree]")
TreeOrInt = TypeAliasType("TreeOrInt", "dict[str, TreeOrInt | int]")
TreeList = TypeAliasType("TreeList", "list[TreeList]")


class Listing(BaseModel):
    name: str
    tree: Tree


TREE_SCHEMA: dict[str, Any] = {
    "type": "object",
    "additionalProperties": {"$ref": "#/$defs/Tree"},
    "$defs": {
        "Tree": {
            "type": "object",
            "additionalProperties": {"$ref": "#/$defs/Tree"},
        }
    },
}


def test_recursive_dict_schema_converts_and_validates() -> None:
    generated = json_schema_to_type(TREE_SCHEMA)
    value = {"pkg": {"module": {}}}
    result = TypeAdapter[Any](generated).validate_python(value)
    assert result == value
    with pytest.raises(ValidationError):
        TypeAdapter[Any](generated).validate_python({"pkg": 1})


def test_root_self_reference_map_validates() -> None:
    generated = json_schema_to_type(
        {"type": "object", "additionalProperties": {"$ref": "#"}}
    )
    value = {"pkg": {"module": {}}}
    assert TypeAdapter[Any](generated).validate_python(value) == value
    with pytest.raises(ValidationError):
        TypeAdapter[Any](generated).validate_python({"pkg": 1})


def test_nested_dicts_keep_plain_dict_types() -> None:
    generated = json_schema_to_type(
        {
            "type": "object",
            "additionalProperties": {
                "type": "object",
                "additionalProperties": {"type": "integer"},
            },
        }
    )
    assert generated == dict[str, dict[str, int]]
    assert TypeAdapter[Any](generated).validate_python({"a": {"b": 1}}) == {
        "a": {"b": 1}
    }


def test_union_containing_recursive_dict_validates() -> None:
    generated = json_schema_to_type(
        {
            "anyOf": [{"$ref": "#/$defs/Tree"}, {"type": "null"}],
            "$defs": TREE_SCHEMA["$defs"],
        }
    )
    adapter = TypeAdapter[Any](generated)
    assert adapter.validate_python(None) is None
    assert adapter.validate_python({"pkg": {"module": {}}}) == {"pkg": {"module": {}}}


@pytest.mark.parametrize("dereference_schemas", [True, False])
async def test_client_hydrates_recursive_dict_nested_in_model(
    dereference_schemas: bool,
) -> None:
    server = FastMCP(dereference_schemas=dereference_schemas)

    @server.tool
    def listing() -> Listing:
        return Listing(name="src", tree={"pkg": {"module": {}}})

    async with Client(server) as client:
        result = await client.call_tool("listing", {})

    assert result.structured_content == {
        "name": "src",
        "tree": {"pkg": {"module": {}}},
    }
    assert result.data is not None
    assert result.data.name == "src"
    assert result.data.tree == {"pkg": {"module": {}}}
    assert result.data.tree["pkg"]["module"] == {}


@pytest.mark.parametrize("dereference_schemas", [True, False])
async def test_client_hydrates_recursive_dict_result(
    dereference_schemas: bool,
) -> None:
    server = FastMCP(dereference_schemas=dereference_schemas)

    @server.tool
    def tree() -> Tree:
        return {"pkg": {"module": {}}}

    async with Client(server) as client:
        result = await client.call_tool("tree", {})

    assert result.structured_content == {"pkg": {"module": {}}}
    assert result.data == {"pkg": {"module": {}}}
    assert result.data["pkg"]["module"] == {}


async def test_client_hydrates_recursive_dict_union_values() -> None:
    server = FastMCP()

    @server.tool
    def tree() -> TreeOrInt:
        return {"a": 1, "b": {"c": 2}}

    async with Client(server) as client:
        result = await client.call_tool("tree", {})

    assert result.data == {"a": 1, "b": {"c": 2}}
    assert type(result.data["a"]) is int


class TreeNode(BaseModel):
    value: int
    children: list[TreeNode] = []


async def test_client_hydrates_recursive_model_and_list_results() -> None:
    server = FastMCP()

    @server.tool
    def node() -> TreeNode:
        return TreeNode(value=1, children=[TreeNode(value=2)])

    @server.tool
    def nodes() -> list[TreeNode]:
        return [TreeNode(value=1, children=[TreeNode(value=2)])]

    @server.tool
    def tree_list() -> TreeList:
        return [[[]]]

    async with Client(server) as client:
        model = await client.call_tool("node", {})
        models = await client.call_tool("nodes", {})
        nested = await client.call_tool("tree_list", {})

    assert model.data.value == 1
    assert model.data.children[0].value == 2
    assert models.data[0].children[0].value == 2
    assert nested.data == [[[]]]


async def test_client_hydrates_explicit_recursive_dict_output_schema() -> None:
    server = FastMCP()
    payload = {"pkg": {"module": {}}}

    @server.tool(output_schema=TREE_SCHEMA)
    def tree() -> ToolResult:
        return ToolResult(content=[], structured_content=payload)

    async with Client(server) as client:
        result = await client.call_tool("tree", {})

    assert result.structured_content == payload
    assert result.data == payload

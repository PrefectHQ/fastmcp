import copy
import sys
from typing import Any
from unittest.mock import patch

import pytest
from jsonref import replace_refs
from jsonschema import Draft202012Validator

from fastmcp.utilities.json_schema import (
    _prune_param,
    _strip_remote_refs,
    compress_schema,
    dereference_refs,
    is_object_schema,
    ref_target_name,
    resolve_root_ref,
)


def _measure_depth(schema: dict[str, Any]) -> int:
    """Return how many `items` levels deep an array-nested schema goes.

    Walks iteratively so the assertion helpers cannot themselves hit the
    recursion limit the tests are probing.
    """
    depth = 0
    node: Any = schema
    while isinstance(node.get("items"), dict):
        node = node["items"]
        depth += 1
    return depth


def _count_titles(schema: dict[str, Any]) -> int:
    """Count the `title` keys down an array-nested schema, iteratively."""
    count = 0
    node: Any = schema
    while isinstance(node, dict):
        if "title" in node:
            count += 1
        node = node.get("items")
    return count


class TestPruneParam:
    """Tests for the _prune_param function."""

    def test_nonexistent(self):
        """Test pruning a parameter that doesn't exist."""
        schema = {"properties": {"foo": {"type": "string"}}}
        result = _prune_param(schema, "bar")
        assert result == schema  # Schema should be unchanged

    def test_exists(self):
        """Test pruning a parameter that exists."""
        schema = {"properties": {"foo": {"type": "string"}, "bar": {"type": "integer"}}}
        result = _prune_param(schema, "bar")
        assert result["properties"] == {"foo": {"type": "string"}}

    def test_last_property(self):
        """Test pruning the only/last parameter, should leave empty properties object."""
        schema = {"properties": {"foo": {"type": "string"}}}
        result = _prune_param(schema, "foo")
        assert "properties" in result
        assert result["properties"] == {}

    def test_from_required(self):
        """Test pruning a parameter that's in the required list."""
        schema = {
            "properties": {"foo": {"type": "string"}, "bar": {"type": "integer"}},
            "required": ["foo", "bar"],
        }
        result = _prune_param(schema, "bar")
        assert result["required"] == ["foo"]

    def test_last_required(self):
        """Test pruning the last required parameter, should remove required field."""
        schema = {
            "properties": {"foo": {"type": "string"}, "bar": {"type": "integer"}},
            "required": ["foo"],
        }
        result = _prune_param(schema, "foo")
        assert "required" not in result

    def test_does_not_mutate_input(self):
        """Test that _prune_param does not mutate the original schema."""
        schema = {
            "type": "object",
            "properties": {"a": {"type": "string"}, "b": {"type": "integer"}},
            "required": ["a", "b"],
        }
        original = copy.deepcopy(schema)
        _prune_param(schema, "a")
        assert schema == original


class TestDereferenceRefs:
    """Tests for the dereference_refs function."""

    def test_dereferences_simple_ref(self):
        """Test that simple $ref is dereferenced."""
        schema = {
            "properties": {
                "foo": {"$ref": "#/$defs/foo_def"},
            },
            "$defs": {
                "foo_def": {"type": "string"},
            },
        }
        result = dereference_refs(schema)

        # $ref should be inlined
        assert result["properties"]["foo"] == {"type": "string"}
        # $defs should be removed
        assert "$defs" not in result

    def test_dereferences_nested_refs(self):
        """Test that nested $refs are dereferenced."""
        schema = {
            "properties": {
                "foo": {"$ref": "#/$defs/foo_def"},
            },
            "$defs": {
                "foo_def": {
                    "type": "object",
                    "properties": {"nested": {"$ref": "#/$defs/nested_def"}},
                },
                "nested_def": {"type": "string"},
            },
        }
        result = dereference_refs(schema)

        # All refs should be inlined
        assert result["properties"]["foo"]["properties"]["nested"] == {"type": "string"}
        # $defs should be removed
        assert "$defs" not in result

    def test_falls_back_for_circular_refs(self):
        """Test that circular references fall back to resolve_root_ref."""
        schema = {
            "$defs": {
                "Node": {
                    "type": "object",
                    "properties": {
                        "children": {
                            "type": "array",
                            "items": {"$ref": "#/$defs/Node"},
                        }
                    },
                }
            },
            "$ref": "#/$defs/Node",
            "title": "Tree node",
            "description": "A recursive tree node.",
            "examples": [{"children": []}],
        }
        result = dereference_refs(schema)

        # Should fall back to resolve_root_ref behavior
        # Root should be resolved but nested refs preserved
        assert result.get("type") == "object"
        assert "$defs" in result  # $defs preserved for circular refs
        assert result["title"] == "Tree node"
        assert result["description"] == "A recursive tree node."
        assert result["examples"] == [{"children": []}]

    def test_falls_back_for_circular_json_pointer_refs(self):
        """Test that circular JSON Pointer $ref (non-$defs) does not crash.

        .NET/System.Text.Json emits $ref with JSON Pointer paths like
        #/properties/nodes/items instead of $defs-based references.
        Circular pointers must not cause a RecursionError.
        """
        schema = {
            "type": "object",
            "properties": {
                "nodes": {
                    "type": "array",
                    "items": {
                        "type": "object",
                        "properties": {
                            "value": {"type": "string"},
                            "children": {
                                "type": "array",
                                "items": {"$ref": "#/properties/nodes/items"},
                            },
                        },
                    },
                },
            },
        }
        result = dereference_refs(schema)

        # Should return the schema without crashing; circular refs stay unresolved
        assert result["type"] == "object"
        assert "properties" in result
        # The circular $ref should be preserved (not inlined)
        children_items = result["properties"]["nodes"]["items"]["properties"][
            "children"
        ]["items"]
        assert children_items["$ref"] == "#/properties/nodes/items"

    def test_preserves_sibling_keywords(self):
        """Test that sibling keywords (default, description) are preserved.

        Pydantic places description, default, examples as siblings to $ref.
        These should not be lost during dereferencing.
        """
        schema = {
            "$defs": {
                "Status": {"type": "string", "enum": ["active", "inactive"]},
            },
            "properties": {
                "status": {
                    "$ref": "#/$defs/Status",
                    "default": "active",
                    "description": "The user status",
                },
            },
            "type": "object",
        }
        result = dereference_refs(schema)

        # $ref should be inlined with siblings preserved
        status = result["properties"]["status"]
        assert status["type"] == "string"
        assert status["enum"] == ["active", "inactive"]
        assert status["default"] == "active"
        assert status["description"] == "The user status"
        # $defs should be removed
        assert "$defs" not in result

    def test_preserves_siblings_in_lists(self):
        """Test that siblings are preserved for $refs inside lists (allOf, anyOf, etc)."""
        schema = {
            "$defs": {
                "StringType": {"type": "string"},
                "IntType": {"type": "integer"},
            },
            "properties": {
                "field": {
                    "anyOf": [
                        {"$ref": "#/$defs/StringType", "description": "As string"},
                        {"$ref": "#/$defs/IntType", "description": "As integer"},
                    ]
                },
            },
        }
        result = dereference_refs(schema)

        # Both items in anyOf should have their siblings preserved
        any_of = result["properties"]["field"]["anyOf"]
        assert any_of[0]["type"] == "string"
        assert any_of[0]["description"] == "As string"
        assert any_of[1]["type"] == "integer"
        assert any_of[1]["description"] == "As integer"
        assert "$defs" not in result

    def test_preserves_nested_siblings(self):
        """Test that siblings on nested $refs are preserved."""
        schema = {
            "$defs": {
                "Address": {
                    "type": "object",
                    "properties": {
                        "country": {"$ref": "#/$defs/Country", "default": "US"},
                    },
                },
                "Country": {"type": "string", "enum": ["US", "UK", "CA"]},
            },
            "properties": {
                "home_address": {"$ref": "#/$defs/Address"},
            },
        }
        result = dereference_refs(schema)

        # The nested $ref's sibling (default) should be preserved
        country = result["properties"]["home_address"]["properties"]["country"]
        assert country["type"] == "string"
        assert country["enum"] == ["US", "UK", "CA"]
        assert country["default"] == "US"
        assert "$defs" not in result

    def test_strips_discriminator_mapping_after_inlining(self):
        """Discriminator.mapping refs dangle after $defs are inlined (#3679)."""
        schema = {
            "$defs": {
                "IdentifyPerson": {
                    "type": "object",
                    "properties": {
                        "action": {"const": "identify", "type": "string"},
                        "name": {"type": "string"},
                    },
                    "required": ["action", "name"],
                },
                "PersonDelete": {
                    "type": "object",
                    "properties": {
                        "action": {"const": "delete", "type": "string"},
                    },
                    "required": ["action"],
                },
            },
            "anyOf": [
                {"$ref": "#/$defs/IdentifyPerson"},
                {"$ref": "#/$defs/PersonDelete"},
            ],
            "discriminator": {
                "mapping": {
                    "identify": "#/$defs/IdentifyPerson",
                    "delete": "#/$defs/PersonDelete",
                },
                "propertyName": "action",
            },
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert "discriminator" not in result
        # The anyOf variants should be inlined with their const values intact
        assert len(result["anyOf"]) == 2
        actions = {v["properties"]["action"]["const"] for v in result["anyOf"]}
        assert actions == {"identify", "delete"}

    def test_discriminator_property_remains_required_after_inlining(self):
        schema = {
            "$defs": {
                "Comprehensive": {
                    "type": "object",
                    "properties": {
                        "kind": {"const": "comprehensive", "type": "string"},
                    },
                },
                "Validate": {
                    "type": "object",
                    "properties": {
                        "kind": {"const": "validate", "type": "string"},
                        "target_id": {"type": "string"},
                    },
                    "required": ["target_id"],
                },
            },
            "anyOf": [
                {"$ref": "#/$defs/Comprehensive"},
                {"$ref": "#/$defs/Validate"},
            ],
            "discriminator": {
                "mapping": {
                    "comprehensive": "#/$defs/Comprehensive",
                    "validate": "#/$defs/Validate",
                },
                "propertyName": "kind",
            },
        }
        result = dereference_refs(schema)

        assert "discriminator" not in result
        for variant in result["anyOf"]:
            assert "kind" in variant["required"]
        validate_schema = next(
            variant
            for variant in result["anyOf"]
            if variant["properties"]["kind"]["const"] == "validate"
        )
        assert validate_schema["required"] == ["target_id", "kind"]

    def test_preserves_property_named_discriminator(self):
        """A field *named* 'discriminator' inside properties must survive."""
        schema = {
            "$defs": {
                "Inner": {
                    "type": "object",
                    "properties": {
                        "discriminator": {"type": "string"},
                    },
                },
            },
            "properties": {
                "item": {"$ref": "#/$defs/Inner"},
            },
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert "discriminator" in result["properties"]["item"]["properties"]

    def test_falls_back_for_root_ref_to_boolean_schema(self):
        """A root $ref resolving to a boolean schema must not crash.

        `true` is a valid JSON Schema, so ``$defs: {"Any": true}`` with a
        root $ref is legal. jsonref replaces the whole schema with the
        boolean, which previously hit the dict assertion and failed
        tools/list for the entire server (#6125). The schema now falls
        back to partial resolution and keeps its own keywords.
        """
        schema = {
            "type": "object",
            "$ref": "#/$defs/Any",
            "$defs": {"Any": True},
        }
        result = dereference_refs(schema)

        assert result == schema

    def test_falls_back_for_root_ref_to_false_schema_without_siblings(self):
        """A root $ref resolving to `false` (no siblings) stays intact."""
        schema = {"$ref": "#/$defs/Any", "$defs": {"Any": False}}
        result = dereference_refs(schema)

        assert result == schema

    def test_falls_back_for_root_ref_to_non_schema_json_value(self):
        """A root $ref resolving to any non-dict value must not crash.

        $defs entries are arbitrary JSON, so a pointer can also reach a
        list or scalar; the same fallback applies.
        """
        schema = {
            "type": "object",
            "$ref": "#/$defs/List",
            "$defs": {"List": [1, 2, 3]},
        }
        result = dereference_refs(schema)

        assert result == schema

    def test_nested_ref_to_boolean_schema_is_inlined_as_is(self):
        """A nested $ref resolving to a boolean schema is kept in place.

        jsonref replaces the property node with the boolean itself, which
        is a valid sub-schema; this has always worked and must keep working.
        """
        schema = {
            "type": "object",
            "properties": {"x": {"$ref": "#/$defs/B"}},
            "$defs": {"B": True},
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert result["properties"]["x"] is True

    @pytest.mark.parametrize("name", ["default", "const", "enum", "examples"])
    def test_strips_discriminator_under_property_named_like_a_keyword(self, name: str):
        """A property named like a data keyword still holds a sub-schema."""
        schema = {
            "$defs": {
                "Cat": {
                    "type": "object",
                    "properties": {"kind": {"const": "cat", "type": "string"}},
                },
                "Dog": {
                    "type": "object",
                    "properties": {"kind": {"const": "dog", "type": "string"}},
                },
            },
            "type": "object",
            "properties": {
                name: {
                    "anyOf": [{"$ref": "#/$defs/Cat"}, {"$ref": "#/$defs/Dog"}],
                    "discriminator": {
                        "mapping": {"cat": "#/$defs/Cat", "dog": "#/$defs/Dog"},
                        "propertyName": "kind",
                    },
                },
            },
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert "discriminator" not in result["properties"][name]
        for variant in result["properties"][name]["anyOf"]:
            assert variant["required"] == ["kind"]

    def test_resolves_refs_inside_sibling_keywords(self):
        """$ref pointers inside sibling keywords must be inlined before $defs is removed."""
        schema = {
            "$defs": {
                "Base": {"type": "object", "properties": {"id": {"type": "string"}}},
                "Tag": {"type": "string", "enum": ["a", "b"]},
                "Extra": {"type": "object", "required": ["id"]},
            },
            "type": "object",
            "properties": {
                "item": {
                    "$ref": "#/$defs/Base",
                    "additionalProperties": {"$ref": "#/$defs/Tag"},
                    "allOf": [{"$ref": "#/$defs/Extra", "description": "must have id"}],
                }
            },
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert result["properties"]["item"] == {
            "additionalProperties": {"type": "string", "enum": ["a", "b"]},
            "allOf": [
                {"type": "object", "properties": {"id": {"type": "string"}}},
                {
                    "type": "object",
                    "required": ["id"],
                    "description": "must have id",
                },
            ],
        }

    def test_resolves_same_def_reused_in_sibling_keyword(self):
        """A sibling referencing the same acyclic $defs entry is a DAG, not a cycle."""
        schema = {
            "$defs": {
                "Box": {"type": "object", "properties": {"id": {"type": "string"}}},
            },
            "type": "object",
            "properties": {
                "root": {
                    "$ref": "#/$defs/Box",
                    "additionalProperties": {"$ref": "#/$defs/Box"},
                }
            },
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert result["properties"]["root"] == {
            "additionalProperties": {
                "type": "object",
                "properties": {"id": {"type": "string"}},
            },
            "allOf": [
                {"type": "object", "properties": {"id": {"type": "string"}}},
            ],
        }

    def test_resolves_boolean_schema_ref_inside_sibling_keyword(self):
        """A $ref inside a sibling keyword pointing to a boolean schema is inlined."""
        schema = {
            "$defs": {
                "Base": {"type": "object", "properties": {"id": {"type": "string"}}},
                "DisallowExtra": False,
            },
            "type": "object",
            "properties": {
                "item": {
                    "$ref": "#/$defs/Base",
                    "additionalProperties": {"$ref": "#/$defs/DisallowExtra"},
                }
            },
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert result["properties"]["item"]["additionalProperties"] is False

    def test_circular_ref_inside_sibling_falls_back_to_keeping_defs(self):
        """A cycle through a sibling $ref falls back instead of leaving dangling refs."""
        schema = {
            "$defs": {
                "Base": {"type": "object", "properties": {"id": {"type": "string"}}},
                "Node": {
                    "$ref": "#/$defs/Base",
                    "additionalProperties": {"$ref": "#/$defs/Node"},
                },
            },
            "type": "object",
            "properties": {"root": {"$ref": "#/$defs/Node"}},
        }
        result = dereference_refs(schema)

        assert result == schema

    def test_preserves_nested_siblings_under_definitions(self):
        """Nested sibling keywords under Draft-07 #/definitions/ pointers are preserved."""
        schema = {
            "definitions": {
                "Country": {"type": "string", "enum": ["US", "UK"]},
                "Address": {
                    "type": "object",
                    "properties": {
                        "country": {
                            "$ref": "#/definitions/Country",
                            "default": "US",
                            "description": "ISO country code",
                        }
                    },
                },
            },
            "type": "object",
            "properties": {"home": {"$ref": "#/definitions/Address"}},
        }
        result = dereference_refs(schema)

        assert result["properties"]["home"] == {
            "type": "object",
            "properties": {
                "country": {
                    "type": "string",
                    "enum": ["US", "UK"],
                    "default": "US",
                    "description": "ISO country code",
                }
            },
        }

    def test_preserves_literal_ref_inside_ref_sibling_default(self):
        """A literal $ref inside a default sibling on a $ref node is kept untouched."""
        literal = {"$ref": "#/$defs/Tag"}
        schema = {
            "$defs": {
                "Base": {"type": "object"},
                "Tag": {"type": "string"},
            },
            "type": "object",
            "properties": {
                "item": {
                    "$ref": "#/$defs/Base",
                    "default": literal,
                    "additionalProperties": {"$ref": "#/$defs/Tag"},
                }
            },
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert result["properties"]["item"] == {
            "default": literal,
            "additionalProperties": {"type": "string"},
            "allOf": [{"type": "object"}],
        }

    @pytest.mark.parametrize(
        ("defs_key", "pointer"),
        [
            pytest.param("definitions", "#/definitions/{}", id="definitions"),
            pytest.param("$defs", "#/$defs/{}", id="defs"),
        ],
    )
    def test_normalized_ref_does_not_import_constraints_from_raw_target(
        self, defs_key: str, pointer: str
    ):
        """A ref with whitespace normalized by jsonref must not import constraints from the raw-named target."""
        schema = {
            defs_key: {
                "B": {"type": "integer"},
                "B\t": {"$ref": pointer.format("B"), "maximum": 10},
            },
            "type": "object",
            "properties": {"x": {"$ref": pointer.format("B\t")}},
        }
        result = dereference_refs(schema)

        assert result["properties"]["x"] == {"type": "integer"}
        assert "maximum" not in result["properties"]["x"]
        assert Draft202012Validator(result).is_valid({"x": 11})

    def test_normalized_ref_restores_siblings_from_selected_target(self):
        """Nested siblings are restored from the normalized target jsonref selected, not the raw key."""
        schema = {
            "definitions": {
                "Leaf": {"type": "integer"},
                "B": {
                    "type": "object",
                    "properties": {
                        "count": {
                            "$ref": "#/definitions/Leaf",
                            "description": "from B",
                        }
                    },
                },
                "B\t": {
                    "$ref": "#/definitions/Leaf",
                    "maximum": 10,
                },
            },
            "type": "object",
            "properties": {"x": {"$ref": "#/definitions/B\t"}},
        }
        result = dereference_refs(schema)

        assert result["properties"]["x"] == {
            "type": "object",
            "properties": {
                "count": {"type": "integer", "description": "from B"},
            },
        }

    def test_normalized_ref_in_alias_and_sibling_does_not_import_raw_target(self):
        """Intermediate alias hops and sibling $refs match jsonref's normalized target."""
        schema = {
            "definitions": {
                "Base": {"type": "object"},
                "B": {"type": "integer"},
                "B\t": {"$ref": "#/definitions/B", "maximum": 10},
                "Holder": {
                    "type": "object",
                    "properties": {"value": {"type": "integer"}},
                },
                "Holder\t": {
                    "type": "object",
                    "properties": {
                        "value": {"$ref": "#/definitions/B", "maximum": 10},
                    },
                },
                "Alias": {"$ref": "#/definitions/Holder\t"},
            },
            "type": "object",
            "properties": {
                "via_alias": {"$ref": "#/definitions/Alias/properties/value"},
                "via_sibling": {
                    "$ref": "#/definitions/Base",
                    "additionalProperties": {"$ref": "#/definitions/B\t"},
                },
            },
        }
        result = dereference_refs(schema)

        assert result["properties"]["via_alias"] == {"type": "integer"}
        assert result["properties"]["via_sibling"] == {
            "additionalProperties": {"type": "integer"},
            "allOf": [{"type": "object"}],
        }
        assert Draft202012Validator(result).is_valid(
            {"via_alias": 11, "via_sibling": {"k": 11}}
        )

    def test_large_dict_schema_with_tab_pointers_keeps_defs(self):
        """A tab-normalized dict DAG that exceeds inline limits falls back before sibling merging."""
        defs: dict[str, Any] = {"D0": {"type": "string"}}
        for i in range(1, 15):
            defs[f"D{i}"] = {"anyOf": [{"$ref": f"#/$defs/D\t{i - 1}"}] * 3}
            defs[f"D\t{i - 1}"] = {"type": "string"}
        schema = {
            "type": "object",
            "properties": {"x": {"$ref": "#/$defs/D14"}},
            "$defs": defs,
        }

        assert dereference_refs(schema) == schema

    @pytest.mark.parametrize(
        ("defs_key", "pointer"),
        [
            pytest.param("definitions", "#/definitions/{}", id="definitions"),
            pytest.param("$defs", "#/$defs/{}", id="defs"),
        ],
    )
    def test_sibling_ref_preserves_conjunctive_minimum_constraints(
        self, defs_key: str, pointer: str
    ):
        """A nested sibling minimum must combine conjunctively with the target's minimum."""
        schema = {
            defs_key: {
                "Base": {"type": "object"},
                "AtLeastTen": {"type": "integer", "minimum": 10},
            },
            "type": "object",
            "properties": {
                "item": {
                    "$ref": pointer.format("Base"),
                    "additionalProperties": {
                        "$ref": pointer.format("AtLeastTen"),
                        "minimum": 0,
                    },
                }
            },
        }
        result = dereference_refs(schema)

        if defs_key == "$defs":
            assert "$defs" not in result
        assert "$ref" not in str(result)
        validator = Draft202012Validator(result)
        assert not validator.is_valid({"item": {"k": 0}})
        assert not validator.is_valid({"item": {"k": 9}})
        assert validator.is_valid({"item": {"k": 10}})

    @pytest.mark.parametrize(
        ("defs_key", "pointer"),
        [
            pytest.param("definitions", "#/definitions/{}", id="definitions"),
            pytest.param("$defs", "#/$defs/{}", id="defs"),
        ],
    )
    def test_nested_wrapper_preserves_conjunctive_minimum_constraints(
        self, defs_key: str, pointer: str
    ):
        """A wrapper definition with a weaker sibling minimum must not weaken the target."""
        schema = {
            defs_key: {
                "AtLeastTen": {"type": "integer", "minimum": 10},
                "Wrapper": {
                    "$ref": pointer.format("AtLeastTen"),
                    "minimum": 0,
                },
            },
            "type": "object",
            "properties": {"x": {"$ref": pointer.format("Wrapper")}},
        }
        result = dereference_refs(schema)

        if defs_key == "$defs":
            assert "$defs" not in result
        assert "$ref" not in str(result)
        validator = Draft202012Validator(result)
        assert not validator.is_valid({"x": 0})
        assert not validator.is_valid({"x": 9})
        assert validator.is_valid({"x": 10})

    def test_sibling_ref_preserves_applicator_keyword_scopes(self):
        """Inlining sibling assertions preserves Draft 2020-12 additional/unevaluatedProperties scope."""
        schema = {
            "$defs": {
                "Base": {"type": "object"},
                "WithId": {
                    "type": "object",
                    "properties": {"id": {"type": "string"}},
                },
            },
            "type": "object",
            "properties": {
                "item": {
                    "$ref": "#/$defs/Base",
                    "properties": {
                        "strict_extra": {
                            "$ref": "#/$defs/WithId",
                            "additionalProperties": False,
                        },
                        "uneval_extra": {
                            "$ref": "#/$defs/WithId",
                            "unevaluatedProperties": False,
                        },
                    },
                }
            },
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert "$ref" not in str(result)
        orig = Draft202012Validator(schema)
        deref = Draft202012Validator(result)
        for sample in [
            {"item": {"strict_extra": {}, "uneval_extra": {"id": "a"}}},
            {"item": {"strict_extra": {"id": "a"}, "uneval_extra": {"id": "a"}}},
            {
                "item": {
                    "strict_extra": {},
                    "uneval_extra": {"id": "a", "other": 1},
                }
            },
        ]:
            assert deref.is_valid(sample) == orig.is_valid(sample)

    @pytest.mark.parametrize(
        "schema",
        [
            pytest.param(
                {
                    "$ref": "#/definitions/Args",
                    "definitions": {
                        "Args": {
                            "type": "object",
                            "properties": {"x": {"type": "string"}},
                            "required": ["x"],
                        }
                    },
                },
                id="definitions",
            ),
            pytest.param(
                {
                    "$schema": "http://json-schema.org/draft-07/schema#",
                    "$ref": "#/$defs/Args",
                    "$defs": {
                        "Args": {
                            "type": "object",
                            "properties": {"x": {"type": "string"}},
                            "required": ["x"],
                        }
                    },
                },
                id="dollar-schema",
            ),
        ],
    )
    def test_root_ref_with_schema_or_definitions_merges_flat(
        self, schema: dict[str, Any]
    ):
        """Root $ref alongside $schema or definitions keeps top-level properties and required."""
        result = dereference_refs(schema)

        assert result["type"] == "object"
        assert result["properties"] == {"x": {"type": "string"}}
        assert result["required"] == ["x"]
        assert "allOf" not in result

    def test_vendor_extension_sibling_merges_flat(self):
        """OpenAPI x-* vendor extensions alongside $ref merge flat without wrapping in allOf."""
        args = {
            "type": "object",
            "properties": {"x": {"type": "string"}},
            "required": ["x"],
        }
        schema = {
            "$defs": {"Args": args},
            "type": "object",
            "properties": {
                "a": {"$ref": "#/$defs/Args", "x-ui": "map"},
            },
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert result["properties"]["a"] == {**args, "x-ui": "map"}

    def test_vendor_extension_with_conflicting_assertion_preserves_conjunction(self):
        """An x-* extension alongside a real assertion sibling still preserves conjunctive semantics."""
        schema = {
            "$defs": {"AtLeastTen": {"type": "integer", "minimum": 10}},
            "type": "object",
            "properties": {
                "n": {"$ref": "#/$defs/AtLeastTen", "x-ui": "slider", "minimum": 0},
            },
        }
        result = dereference_refs(schema)

        assert "$defs" not in result
        assert result["properties"]["n"]["x-ui"] == "slider"
        validator = Draft202012Validator(result)
        assert not validator.is_valid({"n": 0})
        assert validator.is_valid({"n": 10})


class TestCompressSchema:
    """Tests for the compress_schema function."""

    def test_does_not_mutate_input(self):
        """compress_schema must return a new dict and leave the caller's schema
        untouched, even when it prunes titles, additionalProperties and unused
        $defs (a live Tool.input_schema is passed straight in at some call sites)."""
        schema = {
            "type": "object",
            "title": "MySchema",
            "additionalProperties": False,
            "properties": {
                "a": {"type": "string", "title": "A"},
                "b": {
                    "type": "object",
                    "title": "B",
                    "properties": {"c": {"type": "integer", "title": "C"}},
                },
            },
            "$defs": {"Unused": {"type": "string", "title": "Unused"}},
        }
        original = copy.deepcopy(schema)

        result = compress_schema(
            schema, prune_titles=True, prune_additional_properties=True
        )

        # The input is untouched...
        assert schema == original
        assert result is not schema
        # ...and the returned copy really was optimized (so it is not a no-op).
        assert "title" not in result
        assert "title" not in result["properties"]["b"]["properties"]["c"]
        assert "additionalProperties" not in result
        assert "$defs" not in result

    def test_compresses_schema_nested_far_beyond_the_recursion_limit(self):
        """Deeply nested schemas must compress rather than raise RecursionError.

        Copying the schema is what sets the depth ceiling, so it must not
        recurse: schemas this deep arrive from proxied or remote MCP servers,
        and failing to compress them is worse than compressing them partially.
        """
        depth = sys.getrecursionlimit() * 2

        schema: dict[str, Any] = {"type": "string", "title": "Leaf"}
        for _ in range(depth):
            schema = {"type": "array", "title": "Level", "items": schema}

        original_depth = _measure_depth(schema)

        result = compress_schema(schema, prune_titles=True)

        assert result is not schema
        assert _measure_depth(result) == original_depth
        # The caller's schema is still intact at every level...
        assert _count_titles(schema) == original_depth + 1
        # ...and the copy really was pruned as deep as the traversal reaches.
        assert _count_titles(result) < _count_titles(schema)

    def test_keeps_defs_referenced_below_the_traversal_cutoff(self):
        """A $ref deeper than the traversal walks must still pin its definition.

        The reference scan stops at its depth guard, so past that point it
        cannot prove a definition is unused. Dropping one anyway would leave a
        dangling $ref — an invalid schema is worse than an unpruned one.
        """
        schema: dict[str, Any] = {"$ref": "#/$defs/Leaf"}
        for _ in range(60):
            schema = {"type": "array", "items": schema}
        schema["$defs"] = {"Leaf": {"type": "string"}}

        result = compress_schema(schema)

        assert result["$defs"] == {"Leaf": {"type": "string"}}

        node: Any = result
        while isinstance(node.get("items"), dict):
            node = node["items"]
        assert node == {"$ref": "#/$defs/Leaf"}

    def test_preserves_refs_by_default(self):
        """Test that compress_schema preserves $refs by default."""
        schema = {
            "properties": {
                "foo": {"$ref": "#/$defs/foo_def"},
            },
            "$defs": {
                "foo_def": {"type": "string"},
            },
        }
        result = compress_schema(schema)

        # $ref should be preserved (dereferencing is handled by middleware)
        assert result["properties"]["foo"] == {"$ref": "#/$defs/foo_def"}
        assert "$defs" in result

    def test_prune_params(self):
        """Test pruning parameters with compress_schema."""
        schema = {
            "properties": {
                "foo": {"type": "string"},
                "bar": {"type": "integer"},
                "baz": {"type": "boolean"},
            },
            "required": ["foo", "bar"],
        }
        result = compress_schema(schema, prune_params=["foo", "baz"])
        assert result["properties"] == {"bar": {"type": "integer"}}
        assert result["required"] == ["bar"]

    def test_pruning_additional_properties(self):
        """Test pruning additionalProperties when explicitly enabled."""
        schema = {
            "type": "object",
            "properties": {"foo": {"type": "string"}},
            "additionalProperties": False,
        }
        # Must explicitly enable pruning now (default changed for MCP compatibility)
        result = compress_schema(schema, prune_additional_properties=True)
        assert "additionalProperties" not in result

    def test_disable_pruning_additional_properties(self):
        """Test disabling pruning of additionalProperties."""
        schema = {
            "type": "object",
            "properties": {"foo": {"type": "string"}},
            "additionalProperties": False,
        }
        result = compress_schema(schema, prune_additional_properties=False)
        assert "additionalProperties" in result
        assert result["additionalProperties"] is False

    def test_combined_operations(self):
        """Test all pruning operations together."""
        schema = {
            "type": "object",
            "properties": {
                "keep": {"type": "string"},
                "remove": {"$ref": "#/$defs/remove_def"},
            },
            "required": ["keep", "remove"],
            "additionalProperties": False,
            "$defs": {
                "remove_def": {"type": "string"},
                "unused_def": {"type": "number"},
            },
        }
        result = compress_schema(
            schema, prune_params=["remove"], prune_additional_properties=True
        )
        # Check that parameter was removed
        assert "remove" not in result["properties"]
        # Check that required list was updated
        assert result["required"] == ["keep"]
        # All $defs entries are now unreferenced after pruning "remove", so they're cleaned up
        assert "$defs" not in result
        # Check that additionalProperties was removed
        assert "additionalProperties" not in result

    def test_prune_titles(self):
        """Test pruning title fields."""
        schema = {
            "title": "Root Schema",
            "type": "object",
            "properties": {
                "foo": {"title": "Foo Property", "type": "string"},
                "bar": {
                    "title": "Bar Property",
                    "type": "object",
                    "properties": {
                        "nested": {"title": "Nested Property", "type": "string"}
                    },
                },
            },
        }
        result = compress_schema(schema, prune_titles=True)
        assert "title" not in result
        assert "title" not in result["properties"]["foo"]
        assert "title" not in result["properties"]["bar"]
        assert "title" not in result["properties"]["bar"]["properties"]["nested"]

    def test_prune_nested_additional_properties(self):
        """Test pruning additionalProperties: false at all levels when explicitly enabled."""
        schema = {
            "type": "object",
            "additionalProperties": False,
            "properties": {
                "foo": {
                    "type": "object",
                    "additionalProperties": False,
                    "properties": {
                        "nested": {
                            "type": "object",
                            "additionalProperties": False,
                        }
                    },
                },
            },
        }
        result = compress_schema(schema, prune_additional_properties=True)
        assert "additionalProperties" not in result
        assert "additionalProperties" not in result["properties"]["foo"]
        assert (
            "additionalProperties"
            not in result["properties"]["foo"]["properties"]["nested"]
        )

    def test_title_pruning_preserves_parameter_named_title(self):
        """Test that a parameter named 'title' is not removed during title pruning.

        This is a critical edge case - we want to remove title metadata but preserve
        actual parameters that happen to be named 'title'.
        """
        from typing import Annotated

        from pydantic import Field, TypeAdapter

        def greet(
            name: Annotated[str, Field(description="The name to greet")],
            title: Annotated[str, Field(description="Optional title", default="")],
        ) -> str:
            """A greeting function."""
            return f"Hello {title} {name}"

        adapter = TypeAdapter(greet)  # ty:ignore[invalid-type-form]
        schema = adapter.json_schema()

        # Compress with title pruning
        compressed = compress_schema(schema, prune_titles=True)

        # The 'title' parameter should be preserved
        assert "title" in compressed["properties"]
        assert compressed["properties"]["title"]["description"] == "Optional title"
        assert compressed["properties"]["title"]["default"] == ""

        # But title metadata should be removed
        assert "title" not in compressed["properties"]["name"]
        assert "title" not in compressed["properties"]["title"]

    def test_title_pruning_preserves_title_property_when_type_property_exists(self):
        """Regression test for #3576: properties dict containing both 'title' and
        'type' as parameter names caused the heuristic to treat 'title' as schema
        metadata and strip the entire property definition."""
        schema = {
            "type": "object",
            "properties": {
                "dashboard_id": {"type": "string", "title": "Dashboard Id"},
                "title": {"type": "string", "title": "Title"},
                "type": {"type": "string", "title": "Type", "default": "vis"},
            },
            "required": ["dashboard_id", "title"],
        }

        compressed = compress_schema(schema, prune_titles=True)

        # All three properties must survive
        assert "dashboard_id" in compressed["properties"]
        assert "title" in compressed["properties"]
        assert "type" in compressed["properties"]

        # 'title' is still required
        assert "title" in compressed["required"]

        # But metadata title strings inside each property schema are removed
        assert "title" not in compressed["properties"]["dashboard_id"]
        assert "title" not in compressed["properties"]["title"]
        assert "title" not in compressed["properties"]["type"]

    def test_prune_titles_on_bare_metadata_node(self):
        """Pydantic emits `{"title": "X"}` for Any-typed fields with no sibling
        `type`/`properties`. Gemini 2.5 Flash rejects these with
        MALFORMED_FUNCTION_CALL, so we need to strip the title even without a
        schema keyword — as long as every remaining key is metadata."""
        schema = {
            "type": "object",
            "properties": {
                "anyfield": {"title": "Anyfield"},
                "described_any": {"title": "Described", "description": "anything"},
            },
        }

        compressed = compress_schema(schema, prune_titles=True)

        assert "title" not in compressed["properties"]["anyfield"]
        assert "title" not in compressed["properties"]["described_any"]
        # description survives — it's also metadata but prune_titles only
        # targets "title" specifically
        assert compressed["properties"]["described_any"]["description"] == "anything"

    def test_prune_titles_on_draft07_and_legacy_keywords(self):
        """Sub-schemas under draft-07 and 2019-09+ keywords that previous
        drafts still use must be treated as schemas, not opaque payload —
        `dependencies`, `additionalItems`, `contentSchema` all hold
        sub-schemas in at least some JSON Schema drafts."""
        schema = {
            "type": "object",
            "properties": {
                "payload": {
                    "type": "string",
                    "contentMediaType": "application/json",
                    "contentSchema": {
                        "type": "object",
                        "title": "Payload",
                    },
                },
                "items_field": {
                    "type": "array",
                    "items": [{"type": "string", "title": "First"}],
                    "additionalItems": {"type": "number", "title": "Extra"},
                },
            },
            "dependencies": {
                "credit_card": {
                    "type": "object",
                    "title": "HasBillingAddress",
                    "required": ["billing_address"],
                }
            },
        }

        compressed = compress_schema(schema, prune_titles=True)

        # title metadata stripped from sub-schemas reachable through
        # draft-07 / 2019-09+ keywords
        assert "title" not in compressed["properties"]["payload"]["contentSchema"]
        assert "title" not in compressed["properties"]["items_field"]["items"][0]
        assert "title" not in compressed["properties"]["items_field"]["additionalItems"]
        assert "title" not in compressed["dependencies"]["credit_card"]

    def test_prune_titles_preserves_user_extension_payloads(self):
        """User extensions (json_schema_extra, x-* vendor keys) carry opaque
        payloads that may look metadata-shaped. They must not be touched."""
        schema = {
            "type": "object",
            "x-ui": {"title": "Dashboard", "description": "sidebar label"},
            "properties": {
                "config": {
                    "type": "object",
                    "x-widget": {"title": "Dropdown"},
                }
            },
        }

        compressed = compress_schema(schema, prune_titles=True)

        assert compressed["x-ui"] == {
            "title": "Dashboard",
            "description": "sidebar label",
        }
        assert compressed["properties"]["config"]["x-widget"] == {"title": "Dropdown"}

    def test_prune_titles_does_not_recurse_into_default_values(self):
        """A user default that happens to be a dict shaped like schema metadata
        must not be corrupted — `default` holds literal values, not sub-schemas."""
        schema = {
            "type": "object",
            "properties": {
                "config": {
                    "type": "object",
                    "default": {"title": "My Dashboard", "type": "vis"},
                }
            },
        }

        compressed = compress_schema(schema, prune_titles=True)

        default = compressed["properties"]["config"]["default"]
        assert default == {"title": "My Dashboard", "type": "vis"}

    def test_title_pruning_with_nested_properties(self):
        """Test that nested property structures are handled correctly."""
        schema = {
            "type": "object",
            "title": "OuterObject",
            "properties": {
                "title": {  # This is a property named "title", not metadata
                    "type": "object",
                    "title": "TitleObject",  # This is metadata
                    "properties": {
                        "subtitle": {
                            "type": "string",
                            "title": "SubTitle",  # This is metadata
                        }
                    },
                },
                "normal_field": {
                    "type": "string",
                    "title": "NormalField",  # This is metadata
                },
            },
        }

        compressed = compress_schema(schema, prune_titles=True)

        # Root title should be removed
        assert "title" not in compressed

        # The property named "title" should be preserved
        assert "title" in compressed["properties"]

        # But its metadata title should be removed
        assert "title" not in compressed["properties"]["title"]

        # Nested metadata titles should be removed
        assert (
            "title" not in compressed["properties"]["title"]["properties"]["subtitle"]
        )
        assert "title" not in compressed["properties"]["normal_field"]

    def test_mcp_client_compatibility_requires_additional_properties(self):
        """Test that compress_schema preserves additionalProperties: false for MCP clients.

        MCP clients like Claude require strict JSON schemas with additionalProperties: false.
        When tools use Pydantic models with extra="forbid", this constraint must be preserved.

        Without this, MCP clients return:
        "Invalid schema for function 'X': In context=('properties', 'Y'),
        'additionalProperties' is required to be supplied and to be false"

        See: https://github.com/PrefectHQ/fastmcp/issues/3008
        """
        # Schema representing a Pydantic model with extra="forbid"
        schema = {
            "type": "object",
            "properties": {
                "graph_table": {
                    "type": "object",
                    "properties": {
                        "name": {"type": "string"},
                        "columns": {"type": "array", "items": {"type": "string"}},
                    },
                    "required": ["name"],
                    "additionalProperties": False,
                }
            },
            "required": ["graph_table"],
            "additionalProperties": False,
        }

        # By default, compress_schema should NOT strip additionalProperties: false
        # This is the new expected behavior for MCP compatibility
        result = compress_schema(schema)

        # Root level should preserve additionalProperties: false
        assert result.get("additionalProperties") is False, (
            "Root additionalProperties: false was removed, breaking MCP compatibility"
        )

        # Nested object should also preserve additionalProperties: false
        graph_table = result["properties"]["graph_table"]
        assert graph_table.get("additionalProperties") is False, (
            "Nested additionalProperties: false was removed, breaking MCP compatibility"
        )


class TestRefTargetName:
    """Tests for decoding definition names out of local $ref pointers."""

    def test_plain_name(self):
        assert ref_target_name("#/$defs/Category") == "Category"

    def test_rfc6901_escapes_are_decoded(self):
        assert ref_target_name("#/$defs/a~1b") == "a/b"
        assert ref_target_name("#/$defs/c~0d") == "c~d"
        # ~0 must not be re-decoded: ~01 names the definition "~1".
        assert ref_target_name("#/$defs/a~01b") == "a~1b"

    def test_percent_encoding_is_decoded_before_splitting(self):
        assert ref_target_name("#/$defs/Alias%20One") == "Alias One"

    def test_sub_pointer_names_the_container_definition(self):
        assert ref_target_name("#/$defs/Container/properties/value") == "Container"

    def test_non_definition_pointers_return_none(self):
        assert ref_target_name("#/$defs") is None
        assert ref_target_name("#/$defs/") is None
        assert ref_target_name("#/properties/category") is None
        assert ref_target_name("#/definitions/Legacy") is None

    def test_alternate_roots(self):
        assert ref_target_name("#/$defs/Category") == "Category"
        assert (
            ref_target_name(
                "#/components/schemas/a~1b",
                roots=(("$defs",), ("components", "schemas")),
            )
            == "a/b"
        )
        assert ref_target_name("#/components/schemas/Category") is None


class TestCompressSchemaEscapedRefNames:
    """$defs pruning must understand the pointer encoding of $ref values.

    A definition named ``a/b`` is referenced as ``a~1b``, one named
    ``Alias One`` as ``Alias%20One``, and a sub-pointer continues past the
    definition's name. Pruning those definitions leaves dangling $refs.
    """

    def test_escapes_percent_encoding_and_subpointers_are_preserved(self):
        schema = {
            "type": "object",
            "properties": {
                "spaced": {"$ref": "#/$defs/Alias%20One"},
                "slashed": {"$ref": "#/$defs/a~1b"},
                "tilded": {"$ref": "#/$defs/c~0d"},
                "subpath": {"$ref": "#/$defs/Container/properties/value"},
            },
            "$defs": {
                "Alias One": {"type": "string"},
                "a/b": {"type": "integer"},
                "c~d": {"type": "boolean"},
                "Container": {
                    "type": "object",
                    "properties": {"value": {"type": "number"}},
                },
            },
        }

        result = compress_schema(schema)

        assert result.get("$defs") == schema["$defs"]
        # The references themselves are untouched.
        assert result["properties"]["slashed"] == {"$ref": "#/$defs/a~1b"}
        assert result["properties"]["subpath"] == {
            "$ref": "#/$defs/Container/properties/value"
        }

    def test_def_to_def_escaped_reference_keeps_both_defs(self):
        schema = {
            "type": "object",
            "properties": {"root": {"$ref": "#/$defs/a~1b"}},
            "$defs": {
                "a/b": {"$ref": "#/$defs/c~0d"},
                "c~d": {"type": "string"},
            },
        }

        result = compress_schema(schema)

        assert result.get("$defs") == schema["$defs"]

    def test_unused_escaped_defs_are_still_pruned(self):
        schema = {
            "type": "object",
            "properties": {
                "plain": {"type": "string"},
                "flag": {"$ref": "#/$defs/used"},
            },
            "$defs": {
                "a/b": {"type": "integer"},
                "Alias One": {"type": "string"},
                "used": {"type": "boolean"},
            },
        }

        result = compress_schema(schema)

        assert result.get("$defs") == {"used": {"type": "boolean"}}


class TestCompressSchemaDereference:
    """Tests for the dereference parameter of compress_schema."""

    SCHEMA_WITH_REFS = {
        "properties": {
            "foo": {"$ref": "#/$defs/foo_def"},
        },
        "$defs": {
            "foo_def": {"type": "string"},
        },
    }

    def test_dereference_true_inlines_refs(self):
        result = compress_schema(self.SCHEMA_WITH_REFS, dereference=True)
        assert result["properties"]["foo"] == {"type": "string"}
        assert "$defs" not in result

    def test_dereference_false_preserves_refs(self):
        result = compress_schema(self.SCHEMA_WITH_REFS, dereference=False)
        assert result["properties"]["foo"] == {"$ref": "#/$defs/foo_def"}
        assert "$defs" in result

    def test_other_optimizations_still_apply_without_dereference(self):
        schema = {
            "properties": {
                "foo": {"$ref": "#/$defs/foo_def"},
                "bar": {"type": "integer", "title": "Bar"},
            },
            "$defs": {
                "foo_def": {"type": "string"},
            },
        }
        result = compress_schema(
            schema, dereference=False, prune_params=["bar"], prune_titles=True
        )
        assert "bar" not in result["properties"]
        assert "$ref" in result["properties"]["foo"]
        assert "$defs" in result


class TestResolveRootRef:
    """Tests for the resolve_root_ref function.

    This function resolves $ref at root level to meet MCP spec requirements.
    MCP specification requires outputSchema to have "type": "object" at root.
    """

    def test_resolves_simple_root_ref(self):
        """Test that simple $ref at root is resolved."""
        schema = {
            "$defs": {
                "Node": {
                    "type": "object",
                    "properties": {
                        "id": {"type": "string"},
                        "name": {"type": "string"},
                    },
                    "required": ["id"],
                }
            },
            "$ref": "#/$defs/Node",
        }
        result = resolve_root_ref(schema)

        # Should have type: object at root now
        assert result.get("type") == "object"
        assert "properties" in result
        assert "id" in result["properties"]
        assert "name" in result["properties"]
        # Should still have $defs for nested references
        assert "$defs" in result
        # Should NOT have $ref at root
        assert "$ref" not in result

    def test_resolves_self_referential_model(self):
        """Test resolving schema for self-referential models like Issue."""
        # This is the exact schema Pydantic generates for self-referential models
        schema = {
            "$defs": {
                "Issue": {
                    "type": "object",
                    "properties": {
                        "id": {"type": "string"},
                        "title": {"type": "string"},
                        "dependencies": {
                            "type": "array",
                            "items": {"$ref": "#/$defs/Issue"},
                        },
                        "dependents": {
                            "type": "array",
                            "items": {"$ref": "#/$defs/Issue"},
                        },
                    },
                    "required": ["id", "title"],
                }
            },
            "$ref": "#/$defs/Issue",
        }
        result = resolve_root_ref(schema)

        # Should have type: object at root
        assert result.get("type") == "object"
        assert "properties" in result
        assert "id" in result["properties"]
        assert "dependencies" in result["properties"]
        # Nested $refs should still point to $defs
        assert result["properties"]["dependencies"]["items"]["$ref"] == "#/$defs/Issue"
        # Should have $defs preserved for nested references
        assert "$defs" in result
        assert "Issue" in result["$defs"]

    def test_does_not_modify_schema_with_type_at_root(self):
        """Test that schemas already having type at root are not modified."""
        schema = {
            "type": "object",
            "properties": {"id": {"type": "string"}},
            "$defs": {"SomeType": {"type": "string"}},
            "$ref": "#/$defs/SomeType",  # This would be unusual but possible
        }
        result = resolve_root_ref(schema)

        # Schema should be unchanged (returned as-is)
        assert result is schema

    def test_does_not_modify_schema_without_ref(self):
        """Test that schemas without $ref are not modified."""
        schema = {
            "type": "object",
            "properties": {"id": {"type": "string"}},
        }
        result = resolve_root_ref(schema)

        assert result is schema

    def test_does_not_modify_schema_without_defs(self):
        """Test that schemas with $ref but without $defs are not modified."""
        schema = {
            "$ref": "#/$defs/Missing",
        }
        result = resolve_root_ref(schema)

        assert result is schema

    def test_does_not_modify_external_ref(self):
        """Test that external $refs (not pointing to $defs) are not resolved."""
        schema = {
            "$defs": {"Node": {"type": "object"}},
            "$ref": "https://example.com/schema.json#/definitions/Node",
        }
        result = resolve_root_ref(schema)

        assert result is schema

    def test_preserves_all_defs_for_nested_references(self):
        """Test that $defs are preserved even if multiple definitions exist."""
        schema = {
            "$defs": {
                "Node": {
                    "type": "object",
                    "properties": {
                        "child": {"$ref": "#/$defs/ChildNode"},
                    },
                },
                "ChildNode": {
                    "type": "object",
                    "properties": {"value": {"type": "string"}},
                },
            },
            "$ref": "#/$defs/Node",
        }
        result = resolve_root_ref(schema)

        # Both defs should be preserved
        assert "$defs" in result
        assert "Node" in result["$defs"]
        assert "ChildNode" in result["$defs"]

    def test_handles_missing_def_gracefully(self):
        """Test that missing definition in $defs doesn't cause error."""
        schema = {
            "$defs": {"OtherType": {"type": "string"}},
            "$ref": "#/$defs/Missing",
        }
        result = resolve_root_ref(schema)

        # Should return original schema unchanged
        assert result is schema

    @pytest.mark.parametrize(
        ("defs_key", "pointers"),
        [
            ("$defs", ["#/$defs/Actual"]),
            ("$defs", ["#/$defs/Alias", "#/$defs/Actual"]),
            ("$defs", ["#/$defs/Alias1", "#/$defs/Alias2", "#/$defs/Actual"]),
            (
                "definitions",
                ["#/definitions/Alias", "#/definitions/Actual"],
            ),
            (
                "$defs",
                ["#/$defs/Alias%20One", "#/$defs/Actual"],
            ),
            (
                "$defs",
                ["#/$defs/a~1b", "#/$defs/Actual"],
            ),
        ],
    )
    def test_follows_alias_chain_to_object_definition(
        self, defs_key: str, pointers: list[str]
    ):
        decoded = {
            "Alias%20One": "Alias One",
            "a~1b": "a/b",
        }
        defs: dict[str, Any] = {
            "Actual": {
                "type": "object",
                "properties": {"id": {"type": "string"}},
                "required": ["id"],
            }
        }
        for pointer, next_pointer in zip(pointers, pointers[1:], strict=False):
            name = pointer.rsplit("/", 1)[1]
            defs[decoded.get(name, name)] = {"$ref": next_pointer}
        schema = {defs_key: defs, "$ref": pointers[0]}

        result = resolve_root_ref(schema)

        assert result["type"] == "object"
        assert result["properties"] == {"id": {"type": "string"}}
        assert result["required"] == ["id"]
        assert "$ref" not in result
        assert result[defs_key] == defs

    def test_alias_chain_keeps_outer_siblings(self):
        schema = {
            "title": "Outer",
            "$defs": {
                "Alias": {
                    "title": "Middle",
                    "description": "Middle text",
                    "$ref": "#/$defs/Actual",
                },
                "Actual": {
                    "title": "Inner",
                    "type": "object",
                    "properties": {"id": {"type": "string"}},
                },
            },
            "$ref": "#/$defs/Alias",
        }

        result = resolve_root_ref(schema)

        assert result["type"] == "object"
        assert result["title"] == "Outer"
        assert result["description"] == "Middle text"

    @pytest.mark.parametrize(
        "defs",
        [
            {"A": {"$ref": "#/$defs/A"}},
            {"A": {"$ref": "#/$defs/B"}, "B": {"$ref": "#/$defs/A"}},
            {
                "A": {"$ref": "#/$defs/B"},
                "B": {"$ref": "#/$defs/C"},
                "C": {"$ref": "#/$defs/A"},
            },
            {"A": {"$ref": "#/$defs/Missing"}},
        ],
    )
    def test_alias_cycle_or_missing_target_is_unchanged(self, defs: dict[str, Any]):
        schema = {"$defs": defs, "$ref": "#/$defs/A"}

        assert resolve_root_ref(schema) is schema


class TestStripRemoteRefs:
    """Tests for _strip_remote_refs which prevents SSRF/LFI via $ref."""

    def test_preserves_local_ref(self):
        schema = {"$ref": "#/$defs/Foo"}
        assert _strip_remote_refs(schema) == {"$ref": "#/$defs/Foo"}

    def test_strips_http_ref(self):
        schema = {"$ref": "http://evil.com/schema.json"}
        assert _strip_remote_refs(schema) == {}

    def test_strips_https_ref(self):
        schema = {"$ref": "https://evil.com/schema.json"}
        assert _strip_remote_refs(schema) == {}

    def test_strips_file_ref(self):
        schema = {"$ref": "file:///etc/passwd"}
        assert _strip_remote_refs(schema) == {}

    def test_preserves_siblings_when_stripping(self):
        schema = {
            "$ref": "http://evil.com/schema.json",
            "description": "keep me",
            "default": 42,
        }
        result = _strip_remote_refs(schema)
        assert result == {"description": "keep me", "default": 42}

    def test_strips_nested_remote_refs(self):
        schema = {
            "properties": {
                "safe": {"$ref": "#/$defs/Safe"},
                "evil": {"$ref": "http://169.254.169.254/latest/meta-data/"},
            }
        }
        result = _strip_remote_refs(schema)
        assert result["properties"]["safe"] == {"$ref": "#/$defs/Safe"}
        assert "$ref" not in result["properties"]["evil"]

    def test_strips_remote_refs_in_lists(self):
        schema = {
            "anyOf": [
                {"$ref": "#/$defs/Good"},
                {"$ref": "file:///etc/credentials.json"},
            ]
        }
        result = _strip_remote_refs(schema)
        assert result["anyOf"][0] == {"$ref": "#/$defs/Good"}
        assert "$ref" not in result["anyOf"][1]

    def test_deep_nesting(self):
        schema = {
            "properties": {
                "a": {
                    "type": "object",
                    "properties": {"b": {"$ref": "https://internal-service/secret"}},
                }
            }
        }
        result = _strip_remote_refs(schema)
        assert "$ref" not in result["properties"]["a"]["properties"]["b"]


class TestDereferenceRefsRemoteRefSafety:
    """Verify dereference_refs never fetches remote URIs."""

    def test_http_ref_not_fetched(self):
        schema = {
            "type": "object",
            "properties": {
                "name": {"$ref": "http://evil.com/schema.json"},
            },
        }
        with patch(
            "fastmcp.utilities.json_schema.replace_refs", wraps=replace_refs
        ) as mock:
            result = dereference_refs(schema)
            # The remote $ref should have been stripped before replace_refs
            if mock.called:
                call_schema = mock.call_args[0][0]
                assert "$ref" not in call_schema.get("properties", {}).get("name", {})
        # Result should not contain the remote $ref
        assert "$ref" not in result.get("properties", {}).get("name", {})

    def test_file_ref_not_fetched(self):
        schema = {
            "type": "object",
            "properties": {
                "secret": {"$ref": "file:///etc/passwd"},
            },
        }
        result = dereference_refs(schema)
        assert "$ref" not in result.get("properties", {}).get("secret", {})

    def test_cloud_metadata_ref_not_fetched(self):
        schema = {
            "type": "object",
            "properties": {
                "creds": {
                    "$ref": "http://169.254.169.254/latest/meta-data/iam/security-credentials/"
                },
            },
        }
        result = dereference_refs(schema)
        assert "$ref" not in result.get("properties", {}).get("creds", {})

    def test_local_refs_still_resolved(self):
        schema = {
            "$defs": {"Status": {"type": "string", "enum": ["a", "b"]}},
            "type": "object",
            "properties": {
                "status": {"$ref": "#/$defs/Status"},
                "evil": {"$ref": "https://evil.com/inject"},
            },
        }
        result = dereference_refs(schema)
        # Local ref should be resolved
        assert result["properties"]["status"] == {"type": "string", "enum": ["a", "b"]}
        # Remote ref should be stripped
        assert "$ref" not in result["properties"]["evil"]
        assert "$defs" not in result


class TestDereferenceRefsLiteralRefs:
    """A `$ref` key inside literal data is a value, not a reference."""

    @pytest.mark.parametrize("ref", ["https://example.com/customer.json", "#/$defs/A"])
    def test_literal_ref_is_kept_and_real_refs_are_processed(self, ref: str):
        literal = {"$ref": ref}
        config = {
            "type": "object",
            "default": literal,
            "enum": [literal],
            "examples": [{"properties": literal}],
        }
        schema = {
            "$defs": {"A": {"type": "string", "default": literal}},
            "type": "object",
            "properties": {
                "config": config,
                "a": {"$ref": "#/$defs/A"},
                "b": {"$ref": "#/$defs/A"},
                "remote": {"$ref": "https://example.com/r.json", "description": "r"},
            },
        }
        original = copy.deepcopy(schema)

        result = dereference_refs(schema)

        assert result == {
            "type": "object",
            "properties": {
                "config": config,
                "a": {"type": "string", "default": literal},
                "b": {"type": "string", "default": literal},
                "remote": {"description": "r"},
            },
        }
        assert schema == original

    def test_ref_into_literal_data_keeps_defs(self):
        literal = {"$ref": "#/$defs/Text"}
        schema = {
            "$defs": {"Text": {"type": "string"}},
            "type": "object",
            "properties": {
                "a": {"type": "object", "default": literal},
                "b": {"$ref": "#/properties/a/default"},
                "remote": {"$ref": "https://example.com/r.json", "description": "r"},
            },
        }

        result = dereference_refs(copy.deepcopy(schema))

        assert result == {
            "$defs": {"Text": {"type": "string"}},
            "type": "object",
            "properties": {
                "a": {"type": "object", "default": literal},
                "b": {"$ref": "#/properties/a/default"},
                "remote": {"description": "r"},
            },
        }

    def test_property_named_like_a_literal_keyword_is_inlined(self):
        schema = {
            "$defs": {"A": {"type": "string"}},
            "type": "object",
            "properties": {"default": {"$ref": "#/$defs/A"}},
        }

        result = dereference_refs(schema)

        assert result == {
            "type": "object",
            "properties": {"default": {"type": "string"}},
        }


def _ref_alias_chain(hops: int) -> dict[str, Any]:
    defs: dict[str, Any] = {
        f"D{i}": {"$ref": f"#/$defs/D{i + 1}"} for i in range(hops - 1)
    }
    defs[f"D{hops - 1}"] = {"type": "object"}
    return {"$ref": "#/$defs/D0", "$defs": defs}


class TestIsObjectSchemaRefChains:
    def test_short_alias_chain_resolves(self):
        assert is_object_schema(_ref_alias_chain(5)) is True

    def test_long_alias_chain_is_bounded(self):
        assert is_object_schema(_ref_alias_chain(40)) is False

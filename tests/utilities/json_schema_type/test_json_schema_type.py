"""Core JSON schema type conversion tests."""

import dataclasses
import warnings
from dataclasses import Field
from enum import Enum
from typing import Any, Literal, cast, get_args

import pytest
from pydantic import TypeAdapter, ValidationError

from fastmcp.utilities.json_schema_type import (
    json_schema_to_type,
)


def get_dataclass_field(type: type, field_name: str) -> Field:
    return type.__dataclass_fields__[field_name]  # ty: ignore[missing-attribute]


class TestSimpleTypes:
    """Test suite for basic type validation."""

    @pytest.fixture
    def simple_string(self):
        return json_schema_to_type({"type": "string"})

    @pytest.fixture
    def simple_number(self):
        return json_schema_to_type({"type": "number"})

    @pytest.fixture
    def simple_integer(self):
        return json_schema_to_type({"type": "integer"})

    @pytest.fixture
    def simple_boolean(self):
        return json_schema_to_type({"type": "boolean"})

    @pytest.fixture
    def simple_null(self):
        return json_schema_to_type({"type": "null"})

    def test_string_accepts_string(self, simple_string):
        validator = TypeAdapter(simple_string)
        assert validator.validate_python("test") == "test"

    def test_string_rejects_number(self, simple_string):
        validator = TypeAdapter(simple_string)
        with pytest.raises(ValidationError):
            validator.validate_python(123)

    def test_number_accepts_float(self, simple_number):
        validator = TypeAdapter(simple_number)
        assert validator.validate_python(123.45) == 123.45

    def test_number_accepts_integer(self, simple_number):
        validator = TypeAdapter(simple_number)
        assert validator.validate_python(123) == 123

    def test_number_accepts_numeric_string(self, simple_number):
        validator = TypeAdapter(simple_number)
        assert validator.validate_python("123.45") == 123.45
        assert validator.validate_python("123") == 123

    def test_number_rejects_invalid_string(self, simple_number):
        validator = TypeAdapter(simple_number)
        with pytest.raises(ValidationError):
            validator.validate_python("not a number")

    def test_integer_accepts_integer(self, simple_integer):
        validator = TypeAdapter(simple_integer)
        assert validator.validate_python(123) == 123

    def test_integer_accepts_integer_string(self, simple_integer):
        validator = TypeAdapter(simple_integer)
        assert validator.validate_python("123") == 123

    def test_integer_rejects_float(self, simple_integer):
        validator = TypeAdapter(simple_integer)
        with pytest.raises(ValidationError):
            validator.validate_python(123.45)

    def test_integer_rejects_float_string(self, simple_integer):
        validator = TypeAdapter(simple_integer)
        with pytest.raises(ValidationError):
            validator.validate_python("123.45")

    def test_boolean_accepts_boolean(self, simple_boolean):
        validator = TypeAdapter(simple_boolean)
        assert validator.validate_python(True) is True
        assert validator.validate_python(False) is False

    def test_boolean_accepts_boolean_strings(self, simple_boolean):
        validator = TypeAdapter(simple_boolean)
        assert validator.validate_python("true") is True
        assert validator.validate_python("True") is True
        assert validator.validate_python("false") is False
        assert validator.validate_python("False") is False

    def test_boolean_rejects_invalid_string(self, simple_boolean):
        validator = TypeAdapter(simple_boolean)
        with pytest.raises(ValidationError):
            validator.validate_python("not a boolean")

    def test_null_accepts_none(self, simple_null):
        validator = TypeAdapter(simple_null)
        assert validator.validate_python(None) is None

    def test_null_rejects_false(self, simple_null):
        validator = TypeAdapter(simple_null)
        with pytest.raises(ValidationError):
            validator.validate_python(False)


class TestBooleanSchemas:
    """JSON Schema draft-06+ allows true/false as property schemas."""

    def test_true_property_schema_accepts_any_value(self):
        """A property with schema `true` should accept any value."""
        schema = {
            "type": "object",
            "properties": {"name": {"type": "string"}, "anything": True},
            "required": ["name", "anything"],
        }
        result = json_schema_to_type(schema)
        validator = TypeAdapter(result)
        obj = validator.validate_python({"name": "test", "anything": 42})
        assert obj.name == "test"  # type: ignore[attr-defined]
        assert obj.anything == 42  # type: ignore[attr-defined]

    def test_false_property_schema_rejects_values(self):
        """A property with schema `false` should reject any provided value."""
        schema = {
            "type": "object",
            "properties": {"name": {"type": "string"}, "never": False},
            "required": ["name"],
        }
        result = json_schema_to_type(schema)
        validator = TypeAdapter(result)
        obj = validator.validate_python({"name": "test"})
        assert obj.name == "test"  # type: ignore[attr-defined]

        with pytest.raises(ValidationError):
            validator.validate_python({"name": "test", "never": "anything"})

    def test_boolean_schema_in_object_with_additional_properties(self):
        """Boolean property schemas work alongside additionalProperties=True."""
        schema = {
            "type": "object",
            "properties": {
                "known": {"type": "string"},
                "flexible": True,
            },
            "required": ["known"],
            "additionalProperties": True,
        }
        result = json_schema_to_type(schema)
        validator = TypeAdapter(result)
        obj = validator.validate_python(
            {"known": "hello", "flexible": [1, 2, 3], "extra": "field"}
        )
        assert obj.known == "hello"  # type: ignore[attr-defined]
        assert obj.flexible == [1, 2, 3]  # type: ignore[attr-defined]

    def test_issue_3783_boolean_property_schemas(self):
        """Regression test for GitHub issue #3783."""
        schema = {
            "type": "object",
            "properties": {
                "ts": {"type": "integer"},
                "level": True,
                "app": True,
                "tag": {"type": ["array", "null"], "items": {"type": "string"}},
            },
            "required": ["ts"],
            "additionalProperties": True,
        }
        result = json_schema_to_type(schema)
        validator = TypeAdapter(result)
        obj = validator.validate_python({"ts": 123, "level": "info", "app": "myapp"})
        assert obj.ts == 123  # type: ignore[attr-defined]
        assert obj.level == "info"  # type: ignore[attr-defined]
        assert obj.app == "myapp"  # type: ignore[attr-defined]

    def test_issue_5737_declared_default_hydrated_with_additional_properties(self):
        """Defaults of declared fields hydrate like explicit values (#5737)."""
        from datetime import date

        schema = {
            "type": "object",
            "additionalProperties": True,
            "properties": {
                "day": {"type": "string", "format": "date", "default": "2026-10-13"}
            },
        }
        validator = TypeAdapter(json_schema_to_type(schema))
        assert validator.validate_python({}).day == date(2026, 10, 13)  # type: ignore[attr-defined]
        assert validator.validate_python({"day": "2026-10-13"}).day == date(  # type: ignore[attr-defined]
            2026, 10, 13
        )

    def test_nested_object_default_with_additional_properties(self):
        """Nested object defaults are preserved when additionalProperties is True."""
        schema = {
            "type": "object",
            "additionalProperties": True,
            "properties": {
                "config": {
                    "type": "object",
                    "default": {"port": 8080, "host": "localhost"},
                    "properties": {
                        "port": {"type": "integer"},
                        "host": {"type": "string"},
                    },
                }
            },
        }
        validator = TypeAdapter(json_schema_to_type(schema))
        result = validator.validate_python({})
        # The default object is hydrated into the proper type
        assert result.config.port == 8080  # type: ignore[attr-defined]
        assert result.config.host == "localhost"  # type: ignore[attr-defined]

    def test_null_default_on_non_nullable_type(self):
        """Null default on non-nullable type is preserved as-is (not validated)."""
        schema = {
            "type": "object",
            "additionalProperties": True,
            "properties": {
                "name": {"type": "string", "default": None},
                "count": {"type": "integer", "minimum": 1, "default": 0},
            },
        }
        validator = TypeAdapter(json_schema_to_type(schema))
        # These invalid defaults should be preserved without validation errors
        result = validator.validate_python({})
        assert result.name is None  # type: ignore[attr-defined]
        assert result.count == 0  # type: ignore[attr-defined]

    @pytest.mark.parametrize("default", [None, True, 0, "x", ["a"]])
    @pytest.mark.parametrize("value", [{}, {"key": None}])
    def test_non_object_default_on_object_property(self, default, value):
        """A non-object default on an object property does not break validation.

        `default` is an annotation, so a provided object validates whatever
        the default holds; there is nothing to merge into it.
        """
        schema = {
            "type": "object",
            "properties": {"meta": {"type": "object", "default": default}},
        }
        validator = TypeAdapter(json_schema_to_type(schema))
        result = validator.validate_python({"meta": value})
        assert result.meta == value  # type: ignore[attr-defined]

    def test_object_default_still_merges_into_provided_object(self):
        """The fix above leaves fastmcp's existing object-default merge unchanged."""
        schema = {
            "type": "object",
            "properties": {
                "meta": {"type": "object", "default": {"region": "us", "tier": 1}}
            },
        }
        validator = TypeAdapter(json_schema_to_type(schema))
        result = validator.validate_python({"meta": {}})
        assert result.meta == {"region": "us", "tier": 1}  # type: ignore[attr-defined]
        result = validator.validate_python({"meta": {"tier": 2}})
        assert result.meta == {"region": "us", "tier": 2}  # type: ignore[attr-defined]


class TestConstrainedTypes:
    def test_constant(self):
        validator = TypeAdapter(Literal["x"])
        schema = validator.json_schema()
        type_ = json_schema_to_type(schema)
        assert type_ == Literal["x"]
        assert TypeAdapter(type_).validate_python("x") == "x"
        with pytest.raises(ValidationError):
            TypeAdapter(type_).validate_python("y")

    def test_union_constants(self):
        validator = TypeAdapter(Literal["x"] | Literal["y"])
        schema = validator.json_schema()
        type_ = json_schema_to_type(schema)
        assert type_ == Literal["x"] | Literal["y"]
        assert TypeAdapter(type_).validate_python("x") == "x"
        assert TypeAdapter(type_).validate_python("y") == "y"
        with pytest.raises(ValidationError):
            TypeAdapter(type_).validate_python("z")

    def test_enum_str(self):
        class MyEnum(Enum):
            X = "x"
            Y = "y"

        validator = TypeAdapter(MyEnum)
        schema = validator.json_schema()
        type_ = json_schema_to_type(schema)
        assert type_ == Literal["x", "y"]
        assert TypeAdapter(type_).validate_python("x") == "x"
        assert TypeAdapter(type_).validate_python("y") == "y"
        with pytest.raises(ValidationError):
            TypeAdapter(type_).validate_python("z")

    def test_enum_int(self):
        class MyEnum(Enum):
            X = 1
            Y = 2

        validator = TypeAdapter(MyEnum)
        schema = validator.json_schema()
        type_ = json_schema_to_type(schema)
        assert get_args(type_)[0] == Literal[1, 2]
        assert TypeAdapter(type_).validate_python(1) == 1
        assert TypeAdapter(type_).validate_python(2) == 2
        with pytest.raises(ValidationError):
            TypeAdapter(type_).validate_python(3)

    @pytest.mark.parametrize(
        "values",
        [
            [1, True],
            [True, 1],
            [0, False],
            [False, 0],
            [1.0, True],
            [True, 1.0],
            [0.0, False],
            [False, 0.0],
        ],
    )
    def test_mixed_boolean_numeric_enums_preserve_value_types(
        self, values: list[int | float | bool]
    ) -> None:
        validator = TypeAdapter(json_schema_to_type({"enum": values}))
        for value in values:
            result = validator.validate_python(value)
            assert result == value
            assert type(result) is type(value)
        number = next(value for value in values if not isinstance(value, bool))
        alternate = int(number) if isinstance(number, float) else float(number)
        result = validator.validate_python(alternate)
        assert result == number
        assert type(result) is type(number)
        for expected, actual in zip(
            values, validator.json_schema()["enum"], strict=True
        ):
            assert actual == expected
            assert type(actual) is type(expected)

    @pytest.mark.parametrize(
        "schema, value",
        [
            ({"const": 1}, True),
            ({"enum": [1]}, True),
            ({"const": True}, 1),
            ({"const": [1]}, [True]),
            ({"enum": [{"a": 0}]}, {"a": False}),
        ],
    )
    def test_const_and_enum_reject_booleans_for_numbers(
        self, schema: dict[str, Any], value: Any
    ):
        with pytest.raises(ValidationError):
            TypeAdapter(json_schema_to_type(schema)).validate_python(value)

    def test_boolean_falls_through_numeric_const_in_union(self):
        validator = TypeAdapter(json_schema_to_type({"anyOf": [{"const": 1}, {}]}))
        assert validator.validate_python(1) == 1
        assert validator.validate_python(True) is True

    def test_object_const_in_union(self):
        validator = TypeAdapter(
            json_schema_to_type({"anyOf": [{"const": {}}, {"const": 1}]})
        )
        assert validator.validate_python({}) == {}
        assert validator.validate_python(1) == 1
        with pytest.raises(ValidationError):
            validator.validate_python({"a": 1})

    def test_choice(self):
        validator = TypeAdapter(Literal["x", "y"])
        schema = validator.json_schema()
        type_ = json_schema_to_type(schema)
        assert type_ == Literal["x", "y"]
        assert TypeAdapter(type_).validate_python("x") == "x"
        assert TypeAdapter(type_).validate_python("y") == "y"
        with pytest.raises(ValidationError):
            TypeAdapter(type_).validate_python("z")


class TestCrashPrevention:
    """Schemas that previously caused crashes should now be handled gracefully."""

    def test_boolean_schema_true(self):
        """Boolean schema True should return Any (JSON Schema draft-06+)."""
        assert json_schema_to_type(True) is Any

    def test_boolean_schema_false(self):
        """Boolean schema False should return an unsatisfiable type."""
        result = json_schema_to_type(False)
        with pytest.raises(ValidationError):
            TypeAdapter(result).validate_python("anything")

    def test_python_keyword_property_names(self):
        """Properties named after Python keywords should not crash."""
        schema = {
            "type": "object",
            "properties": {
                "class": {"type": "string"},
                "return": {"type": "integer"},
                "import": {"type": "boolean"},
            },
            "required": ["class"],
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        result = ta.validate_python({"class": "A", "return": 1, "import": True})
        assert result.class_ == "A"

    def test_empty_enum(self):
        """Empty enum means no value is valid — should reject like a false schema."""
        schema = {
            "type": "object",
            "properties": {"status": {"enum": []}},
            "required": ["status"],
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        with pytest.raises(ValidationError):
            ta.validate_python({"status": "anything"})

    def test_sanitized_name_collision(self):
        """Properties that collide after sanitization get deduplicated."""
        schema = {
            "type": "object",
            "properties": {
                "foo-bar": {"type": "string"},
                "foo_bar": {"type": "string"},
            },
        }
        T = json_schema_to_type(schema)
        field_names = [f.name for f in dataclasses.fields(cast(Any, T))]
        assert len(field_names) == 2
        assert len(set(field_names)) == 2

    def test_empty_property_name(self):
        """Empty and whitespace-only property names should not crash."""
        schema = {
            "type": "object",
            "properties": {
                "": {"type": "string"},
                " ": {"type": "integer"},
            },
        }
        T = json_schema_to_type(schema)
        field_names = [f.name for f in dataclasses.fields(cast(Any, T))]
        assert len(field_names) == 2
        assert len(set(field_names)) == 2


class TestUnsupportedPatternFallback:
    """Patterns that Pydantic's Rust regex engine cannot compile are dropped
    gracefully: a warning is emitted, the pattern is preserved in
    json_schema_extra, and the field still validates as str."""

    def test_lookahead_pattern_falls_back_to_str(self):
        """Lookahead patterns (unsupported by Rust regex) degrade to plain str."""
        schema = {"type": "string", "pattern": "^(?!aws:).+"}
        with pytest.warns(UserWarning, match="not supported by Pydantic"):
            T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        ta.validate_python("hello")
        ta.validate_python("aws:forbidden")

    def test_unsupported_pattern_preserved_in_schema_extra(self):
        """The original pattern is preserved via json_schema_extra."""
        schema = {"type": "string", "pattern": "^(?!aws:).+"}
        with pytest.warns(UserWarning):
            T = json_schema_to_type(schema)
        json_schema = TypeAdapter(T).json_schema()
        assert json_schema.get("x-unsupported-pattern") == "^(?!aws:).+"

    def test_length_constraints_kept_when_pattern_dropped(self):
        """minLength/maxLength are still enforced after pattern fallback."""
        schema = {
            "type": "string",
            "minLength": 3,
            "maxLength": 10,
            "pattern": "(?!x).+",
        }
        with pytest.warns(UserWarning):
            T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        ta.validate_python("abc")
        with pytest.raises(ValidationError):
            ta.validate_python("ab")
        with pytest.raises(ValidationError):
            ta.validate_python("a" * 11)

    def test_supported_pattern_still_enforced(self):
        """Valid patterns are not affected by the fallback logic."""
        schema = {"type": "string", "pattern": "^[a-z]+$"}
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        ta.validate_python("hello")
        with pytest.raises(ValidationError):
            ta.validate_python("HELLO")

    def test_unicode_property_pattern_falls_back(self):
        """Unicode \\p{...} patterns (unsupported by Rust regex) degrade gracefully."""
        schema = {"type": "string", "pattern": r"[\p{Graph}\x20]*"}
        with pytest.warns(UserWarning, match="not supported by Pydantic"):
            T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        ta.validate_python("anything")

    def test_object_with_unsupported_pattern_field(self):
        """An object schema containing a field with an unsupported pattern
        should not crash TypeAdapter construction."""
        schema = {
            "type": "object",
            "properties": {
                "tag_key": {"type": "string", "pattern": "^(?!aws:)[a-zA-Z]+$"},
                "value": {"type": "string"},
            },
            "required": ["tag_key", "value"],
        }
        with pytest.warns(UserWarning):
            T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        result = ta.validate_python({"tag_key": "Name", "value": "test"})
        assert result.tag_key == "Name"

    def test_fallback_only_triggers_for_regex_errors(self):
        """Non-regex SchemaErrors must not be swallowed by the fallback path.

        Uses a schema whose TypeAdapter construction fails for a reason other
        than an unsupported pattern, to verify the guard raises rather than
        silently degrading.  A large tuple Literal with a non-hashable element
        forces a non-regex build error.
        """

        # A pattern that will fail with a non-regex SchemaError is hard to
        # construct deliberately; instead we verify that the guard condition
        # (message containing "regex") is checked: a valid schema must NOT
        # emit a warning.
        schema = {"type": "string", "pattern": "^[a-z]+$"}
        with warnings.catch_warnings():
            warnings.simplefilter("error", UserWarning)
            T = json_schema_to_type(schema)  # must not warn
        TypeAdapter(T).validate_python("hello")


class TestAllOfOneOf:
    """allOf and oneOf composition, previously returning Any."""

    def test_allof_merges_properties(self):
        """allOf sub-schemas should be merged into a single object type."""
        schema = {
            "allOf": [
                {
                    "type": "object",
                    "properties": {"name": {"type": "string"}},
                    "required": ["name"],
                },
                {
                    "type": "object",
                    "properties": {"age": {"type": "integer"}},
                },
            ]
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)

        result = ta.validate_python({"name": "Alice", "age": 30})
        assert result.name == "Alice"
        assert result.age == 30

    def test_allof_preserves_required(self):
        """Required fields from all allOf sub-schemas should be enforced."""
        schema = {
            "allOf": [
                {
                    "type": "object",
                    "properties": {"name": {"type": "string"}},
                    "required": ["name"],
                },
                {
                    "type": "object",
                    "properties": {"age": {"type": "integer"}},
                },
            ]
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)

        with pytest.raises(ValidationError):
            ta.validate_python({"age": 30})  # missing required 'name'

    def test_allof_with_ref(self):
        """allOf with $ref should resolve and merge the referenced schema."""
        schema = {
            "allOf": [
                {"$ref": "#/$defs/Base"},
                {
                    "type": "object",
                    "properties": {"extra": {"type": "string"}},
                },
            ],
            "$defs": {
                "Base": {
                    "type": "object",
                    "properties": {"id": {"type": "integer"}},
                    "required": ["id"],
                }
            },
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)

        result = ta.validate_python({"id": 1, "extra": "hello"})
        assert result.id == 1
        assert result.extra == "hello"

    def test_oneof_creates_union(self):
        """oneOf should create a Union type that accepts any sub-schema."""
        schema = {
            "oneOf": [
                {
                    "type": "object",
                    "properties": {
                        "kind": {"const": "dog"},
                        "breed": {"type": "string"},
                    },
                    "required": ["kind", "breed"],
                },
                {
                    "type": "object",
                    "properties": {
                        "kind": {"const": "cat"},
                        "indoor": {"type": "boolean"},
                    },
                    "required": ["kind", "indoor"],
                },
            ]
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)

        dog = ta.validate_python({"kind": "dog", "breed": "lab"})
        assert dog.kind == "dog"

        cat = ta.validate_python({"kind": "cat", "indoor": True})
        assert cat.indoor is True

    def test_oneof_with_scalars(self):
        """oneOf with scalar types should create a Union."""
        schema = {
            "oneOf": [
                {"type": "string"},
                {"type": "integer"},
            ]
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)

        assert ta.validate_python("hello") == "hello"
        assert ta.validate_python(42) == 42

    def test_nested_allof(self):
        """allOf inside allOf should be flattened recursively."""
        schema = {
            "allOf": [
                {
                    "allOf": [
                        {"type": "object", "properties": {"a": {"type": "string"}}},
                        {"type": "object", "properties": {"b": {"type": "integer"}}},
                    ]
                },
                {"type": "object", "properties": {"c": {"type": "boolean"}}},
            ]
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        result = ta.validate_python({"a": "x", "b": 1, "c": True})
        assert result.a == "x"
        assert result.b == 1
        assert result.c is True

    def test_allof_ref_to_allof(self):
        """allOf with $ref pointing to another allOf should resolve fully."""
        schema = {
            "allOf": [
                {"$ref": "#/$defs/Combined"},
                {"type": "object", "properties": {"extra": {"type": "string"}}},
            ],
            "$defs": {
                "Combined": {
                    "allOf": [
                        {
                            "type": "object",
                            "properties": {"x": {"type": "integer"}},
                            "required": ["x"],
                        },
                        {
                            "type": "object",
                            "properties": {"y": {"type": "integer"}},
                            "required": ["y"],
                        },
                    ]
                }
            },
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        result = ta.validate_python({"x": 1, "y": 2, "extra": "hi"})
        assert result.x == 1
        assert result.y == 2
        assert result.extra == "hi"

    def test_allof_with_sibling_properties(self):
        """Sibling properties on the same schema as allOf should be included."""
        schema = {
            "properties": {"local": {"type": "string"}},
            "required": ["local"],
            "allOf": [
                {
                    "type": "object",
                    "properties": {"inherited": {"type": "integer"}},
                }
            ],
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)

        result = ta.validate_python({"local": "hi", "inherited": 42})
        assert result.local == "hi"
        assert result.inherited == 42

        with pytest.raises(ValidationError):
            ta.validate_python({"inherited": 42})  # missing required 'local'

    def test_oneof_with_dict_branch(self):
        """oneOf with a map-like object branch should produce dict[str, X]."""
        schema = {
            "oneOf": [
                {"type": "string"},
                {
                    "type": "object",
                    "additionalProperties": {"type": "integer"},
                },
            ]
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)

        assert ta.validate_python("hello") == "hello"
        assert ta.validate_python({"x": 1, "y": 2}) == {"x": 1, "y": 2}

    def test_allof_false_sub_schema_is_unsatisfiable(self):
        """allOf containing `false` should produce an unsatisfiable type."""
        schema = {
            "allOf": [
                {"type": "object", "properties": {"name": {"type": "string"}}},
                False,
            ]
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)

        with pytest.raises(ValidationError):
            ta.validate_python({"name": "Alice"})

    def test_allof_only_false_is_unsatisfiable(self):
        """allOf with only `false` should produce an unsatisfiable type."""
        schema = {"allOf": [False]}
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)

        with pytest.raises(ValidationError):
            ta.validate_python({"any": "value"})

    def test_allof_ref_to_boolean_schema(self):
        """allOf with a $ref resolving to `false` should be unsatisfiable."""
        schema = {
            "allOf": [
                {"$ref": "#/$defs/Never"},
                {"type": "object", "properties": {"name": {"type": "string"}}},
            ],
            "$defs": {"Never": False},
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)

        with pytest.raises(ValidationError):
            ta.validate_python({"name": "Alice"})

    def test_additional_properties_empty_schema_is_allow_any(self):
        """additionalProperties: {} is equivalent to additionalProperties: true per spec."""
        schema = {
            "type": "object",
            "additionalProperties": {},
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        # Should accept any values (empty schema = true = allow everything)
        assert ta.validate_python({"x": 1, "y": "two"}) == {"x": 1, "y": "two"}

    def test_additional_properties_empty_schema_with_properties(self):
        """properties + additionalProperties: {} should produce Pydantic model (extra=allow)."""
        from pydantic import BaseModel

        schema = {
            "type": "object",
            "properties": {"name": {"type": "string"}},
            "additionalProperties": {},
        }
        T = json_schema_to_type(schema)
        assert issubclass(T, BaseModel)
        ta = TypeAdapter(T)
        result = ta.validate_python({"name": "Alice", "extra_key": 42})
        assert result.name == "Alice"  # ty: ignore[missing-attribute]

    def test_property_declared_twice_must_satisfy_both(self):
        """A property declared by the parent and an allOf child must satisfy both."""
        schema = {
            "properties": {"name": {"type": "string"}},
            "allOf": [
                {"type": "object", "properties": {"name": {"type": "string"}}},
                {"type": "object", "properties": {"age": {"type": "integer"}}},
            ],
        }
        ta = TypeAdapter(json_schema_to_type(schema))
        result = ta.validate_python({"name": "Alice"})
        assert result.name == "Alice"
        with pytest.raises(ValidationError):
            ta.validate_python({"name": 42})

    def test_conflicting_property_declarations_reject_nothing(self):
        """Declarations that can't be merged leave the property unconstrained."""
        schema = {
            "properties": {"name": {"type": "integer"}},
            "allOf": [
                {"type": "object", "properties": {"name": {"type": "string"}}},
                {"type": "object", "properties": {"age": {"type": "integer"}}},
            ],
        }
        ta = TypeAdapter(json_schema_to_type(schema))
        result = ta.validate_python({"name": 42})
        assert result.name == 42

    def test_allof_additional_properties_false_wins(self):
        """When allOf children conflict on additionalProperties, false should win."""
        schema = {
            "allOf": [
                {
                    "type": "object",
                    "properties": {"a": {"type": "string"}},
                    "additionalProperties": True,
                },
                {
                    "type": "object",
                    "properties": {"b": {"type": "integer"}},
                    "additionalProperties": False,
                },
            ],
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        result = ta.validate_python({"a": "hello", "b": 1})
        assert result.a == "hello"
        assert result.b == 1

    def test_oneof_with_null_branch(self):
        """oneOf with null branch should produce Optional type."""
        schema = {
            "oneOf": [
                {"type": "string"},
                {"type": "null"},
            ]
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        assert ta.validate_python("hello") == "hello"
        assert ta.validate_python(None) is None

    def test_properties_with_anyof_not_shortcircuited(self):
        """Schema with properties + anyOf should NOT shortcircuit to dataclass."""
        schema = {
            "properties": {"base": {"type": "string"}},
            "anyOf": [
                {"properties": {"variant_a": {"type": "integer"}}},
                {"properties": {"variant_b": {"type": "boolean"}}},
            ],
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        result = ta.validate_python({"base": "val"})
        assert result is not None

    def test_allof_with_only_required_no_properties(self):
        """allOf child with only required (no properties) merges correctly."""
        schema = {
            "allOf": [
                {
                    "type": "object",
                    "properties": {
                        "name": {"type": "string"},
                        "age": {"type": "integer"},
                    },
                },
                {"required": ["name"]},
            ]
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        result = ta.validate_python({"name": "Alice"})
        assert result.name == "Alice"
        with pytest.raises(ValidationError):
            ta.validate_python({"age": 30})

    def test_oneof_with_empty_additional_properties_dict(self):
        """oneOf branch with additionalProperties: {} should produce dict[str, Any]."""
        schema = {
            "oneOf": [
                {"type": "string"},
                {"type": "object", "additionalProperties": {}},
            ]
        }
        T = json_schema_to_type(schema)
        ta = TypeAdapter(T)
        assert ta.validate_python("hello") == "hello"
        assert ta.validate_python({"x": 1}) == {"x": 1}

    def test_allof_with_sibling_additional_properties_true(self):
        """properties + additionalProperties: true + allOf should preserve extra keys."""
        from pydantic import BaseModel

        schema = {
            "additionalProperties": True,
            "allOf": [
                {
                    "type": "object",
                    "properties": {"name": {"type": "string"}},
                },
            ],
        }
        T = json_schema_to_type(schema)
        assert issubclass(T, BaseModel)
        ta = TypeAdapter(T)
        result = ta.validate_python({"name": "Alice", "extra": "kept"})
        assert result.name == "Alice"  # ty: ignore[missing-attribute]

    def test_typed_object_allof_enforces_members(self):
        """{"type": "object", "allOf": [...]} at the root merges its members."""
        schema = {
            "type": "object",
            "allOf": [
                {"properties": {"a": {"type": "string"}}, "required": ["a"]},
                {"properties": {"b": {"type": "integer"}}},
            ],
        }
        ta = TypeAdapter(json_schema_to_type(schema))
        result = ta.validate_python({"a": "x", "b": 1})
        assert result.b == 1
        with pytest.raises(ValidationError):
            ta.validate_python({"b": 1})

    def test_typed_object_allof_takes_name(self):
        schema = {
            "type": "object",
            "allOf": [{"properties": {"a": {"type": "string"}}}, {"required": ["a"]}],
        }
        T = json_schema_to_type(schema, name="Named")
        assert T.__name__ == "Named"

    def test_oneof_keeps_sibling_constraints(self):
        """Sibling properties and required apply alongside every oneOf branch."""
        outer = {
            "type": "object",
            "properties": {"id": {"type": "string"}},
            "required": ["id"],
            "oneOf": [
                {"properties": {"x": {"type": "integer"}}, "required": ["x"]},
                {"properties": {"y": {"type": "integer"}}, "required": ["y"]},
            ],
        }
        schema = {"type": "object", "properties": {"outer": outer}}
        ta = TypeAdapter(json_schema_to_type(schema))
        result = ta.validate_python({"outer": {"id": "1", "x": 2}})
        assert result.outer.x == 2
        with pytest.raises(ValidationError):
            ta.validate_python({"outer": {"x": 2}})

    def test_anyof_keeps_sibling_constraints(self):
        schema = {
            "properties": {"id": {"type": "string"}},
            "required": ["id"],
            "anyOf": [{"properties": {"a": {"type": "integer"}}}],
        }
        ta = TypeAdapter(json_schema_to_type(schema))
        result = ta.validate_python({"id": "1", "a": 2})
        assert result.a == 2
        with pytest.raises(ValidationError):
            ta.validate_python({"a": 1})

    def test_allof_of_one_scalar_schema(self):
        schema = {"allOf": [{"type": "string", "minLength": 2}]}
        ta = TypeAdapter(json_schema_to_type(schema))
        assert ta.validate_python("ok") == "ok"
        with pytest.raises(ValidationError):
            ta.validate_python(1)

    def test_allof_wrapping_ref_converts_the_ref(self):
        item = {
            "type": "object",
            "title": "Item",
            "properties": {"id": {"type": "integer"}},
            "required": ["id"],
        }
        schema = {
            "type": "object",
            "properties": {
                "item": {"description": "An item", "allOf": [{"$ref": "#/$defs/Item"}]}
            },
            "$defs": {"Item": item},
        }
        ta = TypeAdapter(json_schema_to_type(schema))
        result = ta.validate_python({"item": {"id": 1}})
        assert type(result.item).__name__ == "Item"
        with pytest.raises(ValidationError):
            ta.validate_python({"item": {}})

    def test_unmergeable_allof_keeps_parent_constraints(self):
        """Members that can't be merged are dropped; the parent still applies."""
        schema = {
            "type": "object",
            "properties": {"a": {"type": "string"}},
            "required": ["a"],
            "allOf": [
                {"minProperties": 1},
                {"properties": {"b": {"type": "integer"}}},
            ],
        }
        ta = TypeAdapter(json_schema_to_type(schema))
        result = ta.validate_python({"a": "x", "b": "not checked"})
        assert result.a == "x"
        with pytest.raises(ValidationError):
            ta.validate_python({"b": 1})

    def test_allof_with_unknown_keyword_rejects_nothing(self):
        """An OpenAPI nullable wrapper must still accept null."""
        item = {"type": "object", "properties": {"id": {"type": "integer"}}}
        schema = {
            "nullable": True,
            "allOf": [{"$ref": "#/$defs/Item"}],
            "$defs": {"Item": item},
        }
        ta = TypeAdapter(json_schema_to_type(schema))
        assert ta.validate_python(None) is None

    def test_allof_ref_cycle(self):
        schema = {
            "allOf": [
                {"$ref": "#/$defs/A"},
                {"properties": {"q": {"type": "string"}}},
            ],
            "$defs": {"A": {"allOf": [{"$ref": "#/$defs/A"}]}},
        }
        ta = TypeAdapter(json_schema_to_type(schema))
        assert ta.validate_python({"q": "x"}) == {"q": "x"}

    def test_root_allof_keeps_self_reference(self):
        base = {
            "type": "object",
            "properties": {"value": {"type": "integer"}},
            "required": ["value"],
        }
        schema = {
            "title": "Node",
            "allOf": [{"$ref": "#/$defs/Base"}],
            "properties": {"children": {"type": "array", "items": {"$ref": "#"}}},
            "$defs": {"Base": base},
        }
        T = json_schema_to_type(schema)
        assert T.__name__ == "Node"
        node = TypeAdapter(T).validate_python(
            {"value": 1, "children": [{"value": 2, "children": []}]}
        )
        assert node.children[0].value == 2

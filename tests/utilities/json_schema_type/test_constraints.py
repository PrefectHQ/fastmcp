"""Tests for type constraints in JSON schema conversion."""

import sys
from dataclasses import Field
from datetime import UTC, datetime

import pytest
from pydantic import AnyUrl, TypeAdapter, ValidationError

from fastmcp.utilities.json_schema_type import (
    json_schema_to_type,
)


def get_dataclass_field(type: type, field_name: str) -> Field:
    return type.__dataclass_fields__[field_name]  # ty: ignore[missing-attribute]


class TestStringConstraints:
    """Test suite for string constraint validation."""

    @pytest.fixture
    def min_length_string(self):
        return json_schema_to_type({"type": "string", "minLength": 3})

    @pytest.fixture
    def max_length_string(self):
        return json_schema_to_type({"type": "string", "maxLength": 5})

    @pytest.fixture
    def pattern_string(self):
        return json_schema_to_type({"type": "string", "pattern": "^[A-Z][a-z]+$"})

    @pytest.fixture
    def email_string(self):
        return json_schema_to_type({"type": "string", "format": "email"})

    def test_min_length_accepts_valid(self, min_length_string):
        validator = TypeAdapter(min_length_string)
        assert validator.validate_python("test") == "test"

    def test_min_length_rejects_short(self, min_length_string):
        validator = TypeAdapter(min_length_string)
        with pytest.raises(ValidationError):
            validator.validate_python("ab")

    def test_max_length_accepts_valid(self, max_length_string):
        validator = TypeAdapter(max_length_string)
        assert validator.validate_python("test") == "test"

    def test_max_length_rejects_long(self, max_length_string):
        validator = TypeAdapter(max_length_string)
        with pytest.raises(ValidationError):
            validator.validate_python("toolong")

    def test_pattern_accepts_valid(self, pattern_string):
        validator = TypeAdapter(pattern_string)
        assert validator.validate_python("Hello") == "Hello"

    def test_pattern_rejects_invalid(self, pattern_string):
        validator = TypeAdapter(pattern_string)
        with pytest.raises(ValidationError):
            validator.validate_python("hello")

    def test_email_accepts_valid(self, email_string):
        validator = TypeAdapter(email_string)
        result = validator.validate_python("test@example.com")
        assert result == "test@example.com"

    def test_email_rejects_invalid(self, email_string):
        validator = TypeAdapter(email_string)
        with pytest.raises(ValidationError):
            validator.validate_python("not-an-email")

    @pytest.mark.parametrize(
        "address",
        ["bob@corp.local", "root@localhost", "qa@example.test", "Bob@Example.COM"],
    )
    def test_email_keeps_any_address_as_written(self, email_string, address):
        """Special-use and dot-less domains are valid under JSON Schema (#7834)."""
        assert TypeAdapter(email_string).validate_python(address) == address

    def test_email_keeps_format_in_generated_schema(self, email_string):
        assert TypeAdapter(email_string).json_schema() == {
            "type": "string",
            "format": "email",
        }

    def test_email_does_not_need_email_validator(self, monkeypatch):
        """email-validator is optional in fastmcp-slim core (#6503)."""
        monkeypatch.setitem(sys.modules, "email_validator", None)
        email_type = json_schema_to_type(
            {"type": "string", "format": "email", "description": "no validator"}
        )
        validator = TypeAdapter(email_type)
        assert validator.validate_python("root@localhost") == "root@localhost"
        with pytest.raises(ValidationError):
            validator.validate_python("not-an-email")


class TestNumberConstraints:
    """Test suite for numeric constraint validation."""

    @pytest.fixture
    def multiple_of_number(self):
        return json_schema_to_type({"type": "number", "multipleOf": 0.5})

    @pytest.fixture
    def min_number(self):
        return json_schema_to_type({"type": "number", "minimum": 0})

    @pytest.fixture
    def exclusive_min_number(self):
        return json_schema_to_type({"type": "number", "exclusiveMinimum": 0})

    @pytest.fixture
    def max_number(self):
        return json_schema_to_type({"type": "number", "maximum": 100})

    @pytest.fixture
    def exclusive_max_number(self):
        return json_schema_to_type({"type": "number", "exclusiveMaximum": 100})

    def test_multiple_of_accepts_valid(self, multiple_of_number):
        validator = TypeAdapter(multiple_of_number)
        assert validator.validate_python(2.5) == 2.5

    def test_multiple_of_rejects_invalid(self, multiple_of_number):
        validator = TypeAdapter(multiple_of_number)
        with pytest.raises(ValidationError):
            validator.validate_python(2.7)

    def test_minimum_accepts_equal(self, min_number):
        validator = TypeAdapter(min_number)
        assert validator.validate_python(0) == 0

    def test_minimum_rejects_less(self, min_number):
        validator = TypeAdapter(min_number)
        with pytest.raises(ValidationError):
            validator.validate_python(-1)

    def test_exclusive_minimum_rejects_equal(self, exclusive_min_number):
        validator = TypeAdapter(exclusive_min_number)
        with pytest.raises(ValidationError):
            validator.validate_python(0)

    def test_maximum_accepts_equal(self, max_number):
        validator = TypeAdapter(max_number)
        assert validator.validate_python(100) == 100

    def test_maximum_rejects_greater(self, max_number):
        validator = TypeAdapter(max_number)
        with pytest.raises(ValidationError):
            validator.validate_python(101)

    def test_exclusive_maximum_rejects_equal(self, exclusive_max_number):
        validator = TypeAdapter(exclusive_max_number)
        with pytest.raises(ValidationError):
            validator.validate_python(100)


class TestDraftFourExclusiveBounds:
    """A boolean exclusiveMinimum/exclusiveMaximum tightens its numeric sibling."""

    def test_boolean_exclusive_maximum_excludes_sibling(self):
        validator = TypeAdapter(
            json_schema_to_type(
                {
                    "type": "integer",
                    "minimum": 1,
                    "maximum": 5,
                    "exclusiveMaximum": True,
                }
            )
        )
        assert validator.validate_python(3) == 3
        with pytest.raises(ValidationError):
            validator.validate_python(5)

    def test_boolean_exclusive_minimum_excludes_sibling(self):
        validator = TypeAdapter(
            json_schema_to_type(
                {
                    "type": "integer",
                    "minimum": 5,
                    "maximum": 9,
                    "exclusiveMinimum": True,
                }
            )
        )
        assert validator.validate_python(6) == 6
        with pytest.raises(ValidationError):
            validator.validate_python(5)

    def test_boolean_false_keeps_sibling_inclusive(self):
        validator = TypeAdapter(
            json_schema_to_type(
                {"type": "integer", "maximum": 5, "exclusiveMaximum": False}
            )
        )
        assert validator.validate_python(5) == 5
        with pytest.raises(ValidationError):
            validator.validate_python(6)

    def test_boolean_exclusive_bound_without_sibling_constrains_nothing(self):
        validator = TypeAdapter(
            json_schema_to_type({"type": "integer", "exclusiveMaximum": True})
        )
        assert validator.validate_python(1000) == 1000


def _bound_kinds(schema: dict) -> set[str]:
    """Names of the pydantic constraints a numeric schema converts to."""
    kinds: set[str] = set()
    for item in getattr(json_schema_to_type(schema), "__metadata__", ()):
        for constraint in getattr(item, "metadata", (item,)):
            kinds.add(type(constraint).__name__)
    return kinds


class TestNumericExclusiveWithSibling:
    """A numeric exclusive bound replaces its sibling only when it is as strict."""

    def test_stricter_numeric_exclusive_drops_maximum(self):
        schema = {"type": "integer", "maximum": 10, "exclusiveMaximum": 5}
        assert _bound_kinds(schema) == {"Lt"}
        validator = TypeAdapter(json_schema_to_type(schema))
        assert validator.validate_python(4) == 4
        with pytest.raises(ValidationError):
            validator.validate_python(5)
        with pytest.raises(ValidationError):
            validator.validate_python(6)

    def test_stricter_numeric_exclusive_drops_minimum(self):
        schema = {"type": "integer", "minimum": 10, "exclusiveMinimum": 15}
        assert _bound_kinds(schema) == {"Gt"}
        validator = TypeAdapter(json_schema_to_type(schema))
        assert validator.validate_python(16) == 16
        with pytest.raises(ValidationError):
            validator.validate_python(15)
        with pytest.raises(ValidationError):
            validator.validate_python(14)

    def test_looser_numeric_exclusive_keeps_maximum(self):
        # `maximum: 10` still forbids 12, so dropping `le` would widen the range.
        schema = {"type": "integer", "maximum": 10, "exclusiveMaximum": 15}
        assert _bound_kinds(schema) == {"Lt", "Le"}
        validator = TypeAdapter(json_schema_to_type(schema))
        assert validator.validate_python(10) == 10
        with pytest.raises(ValidationError):
            validator.validate_python(12)

    def test_looser_numeric_exclusive_keeps_minimum(self):
        schema = {"type": "integer", "minimum": 10, "exclusiveMinimum": 5}
        assert _bound_kinds(schema) == {"Gt", "Ge"}
        validator = TypeAdapter(json_schema_to_type(schema))
        assert validator.validate_python(10) == 10
        with pytest.raises(ValidationError):
            validator.validate_python(7)


class TestStringFormatConstraints:
    """String keywords apply to the raw string whatever its `format` (#4404)."""

    @pytest.mark.parametrize(
        ("schema", "valid", "invalid"),
        [
            ({"format": "phone", "maxLength": 3}, "abc", "abcd"),
            ({"format": "phone", "minLength": 3}, "abc", "ab"),
            ({"format": "uri-reference", "maxLength": 5}, "a/b", "too/long/path"),
            ({"format": "uri-reference", "pattern": "^/"}, "/a", "a"),
            ({"format": "email", "maxLength": 10}, "a@b.co", "someone@example.com"),
            (
                {"format": "uri", "maxLength": 14},
                "https://a.co",
                "https://example.com/x",
            ),
            (
                {"format": "date-time", "maxLength": 20},
                "2026-09-22T00:00:00Z",
                "2026-09-22T00:00:00.000000+00:00",
            ),
            ({"format": "json", "maxLength": 5}, '"ab"', '"abcdef"'),
        ],
    )
    def test_constraints_survive_format(self, schema, valid, invalid):
        validator = TypeAdapter(json_schema_to_type({"type": "string", **schema}))
        validator.validate_python(valid)
        with pytest.raises(ValidationError):
            validator.validate_python(invalid)

    def test_constrained_format_still_parses(self):
        schema = {"type": "string", "format": "date-time", "maxLength": 20}
        parsed = TypeAdapter(json_schema_to_type(schema)).validate_python(
            "2026-09-22T00:00:00Z"
        )
        assert parsed == datetime(2026, 9, 22, tzinfo=UTC)

    def test_format_without_constraints_is_unchanged(self):
        assert (
            json_schema_to_type({"type": "string", "format": "date-time"}) is datetime
        )
        assert json_schema_to_type({"type": "string", "format": "uri"}) is AnyUrl

    def test_repeat_schema_maps_to_one_type(self):
        """The client converts a tool's output schema on every call, so repeats must hit its adapter cache."""
        schema = {"type": "string", "format": "email", "maxLength": 10}
        assert json_schema_to_type(schema) is json_schema_to_type(dict(schema))


class TestIntegralFloatCounts:
    """JSON allows counts like minLength to be written as 2.0, and they must still apply."""

    @pytest.mark.parametrize(
        ("schema", "valid", "invalid"),
        [
            ({"type": "string", "minLength": 2.0}, "ab", "a"),
            ({"type": "string", "maxLength": 2.0}, "ab", "abc"),
            (
                {"type": "string", "format": "date-time", "maxLength": 20.0},
                "2026-09-22T00:00:00Z",
                "2026-09-22T00:00:00.000000+00:00",
            ),
            (
                {"type": "array", "items": {"type": "string"}, "minItems": 1.0},
                ["a"],
                [],
            ),
        ],
    )
    def test_integral_float_counts_apply(self, schema, valid, invalid):
        validator = TypeAdapter(json_schema_to_type(schema))
        validator.validate_python(valid)
        with pytest.raises(ValidationError):
            validator.validate_python(invalid)

    def test_float_count_does_not_poison_a_later_int_count(self):
        json_schema_to_type({"type": "string", "format": "email", "maxLength": 30.0})
        validator = TypeAdapter(
            json_schema_to_type({"type": "string", "format": "email", "maxLength": 30})
        )
        validator.validate_python("a@b.co")


class TestHugeCounts:
    """Counts beyond any real length must not make a valid schema fail to convert."""

    @pytest.mark.parametrize(
        ("schema", "value"),
        [
            ({"type": "string", "maxLength": 10**20}, "abc"),
            ({"type": "string", "maxLength": 1e20}, "abc"),
            (
                {"type": "string", "format": "date-time", "maxLength": 1e20},
                "2026-09-22T00:00:00Z",
            ),
            ({"type": "array", "items": {"type": "integer"}, "maxItems": 10**20}, [1]),
        ],
    )
    def test_huge_maximum_constrains_nothing(self, schema, value):
        TypeAdapter(json_schema_to_type(schema)).validate_python(value)

    @pytest.mark.parametrize(
        ("schema", "value"),
        [
            ({"type": "string", "minLength": 10**20}, "abc"),
            ({"type": "array", "items": {"type": "integer"}, "minItems": 1e20}, [1]),
        ],
    )
    def test_huge_minimum_still_rejects(self, schema, value):
        with pytest.raises(ValidationError):
            TypeAdapter(json_schema_to_type(schema)).validate_python(value)


class TestFractionalIntegerConstraints:
    """JSON Schema permits non-integral bounds and multipleOf on integers."""

    @pytest.mark.parametrize(
        ("schema", "valid", "invalid"),
        [
            ({"type": "integer", "minimum": 0.5}, [1, 2], [0, -1]),
            ({"type": "integer", "minimum": -4.5}, [-4, 0], [-5]),
            ({"type": "integer", "maximum": 4.5}, [4, 0], [5]),
            ({"type": "integer", "maximum": -0.5}, [-1, -2], [0, 1]),
            ({"type": "integer", "exclusiveMinimum": 0.5}, [1, 2], [0, -1]),
            ({"type": "integer", "exclusiveMinimum": -0.5}, [0, 1], [-1, -2]),
            ({"type": "integer", "exclusiveMaximum": 2.5}, [2, 1], [3, 4]),
            ({"type": "integer", "exclusiveMaximum": -0.5}, [-1, -2], [0, 1]),
            (
                {"type": "integer", "minimum": 1.5, "exclusiveMinimum": True},
                [2, 3],
                [1],
            ),
            (
                {"type": "integer", "maximum": 2.5, "exclusiveMaximum": True},
                [2, 1],
                [3],
            ),
            ({"type": "integer", "multipleOf": 0.5}, [-1, 0, 1, 2], []),
            ({"type": "integer", "multipleOf": 1.5}, [-3, 0, 3, 6], [1, 2, 4, 5]),
        ],
    )
    def test_fractional_constraints_on_integer(self, schema, valid, invalid):
        validator = TypeAdapter(json_schema_to_type(schema))
        for item in valid:
            assert validator.validate_python(item) == item
        for item in invalid:
            with pytest.raises(ValidationError):
                validator.validate_python(item)

    @pytest.mark.parametrize(
        "bounds",
        [
            {},
            {"minimum": 1.000000000000001e18, "maximum": 1.000000000000001e18},
        ],
        ids=["divisor-alone", "with-equal-bounds"],
    )
    def test_integral_float_multiple_of_keeps_its_exact_value(self, bounds):
        """The divisor is the integer the float holds, not its shortest decimal form."""
        divisor = 1.000000000000001e18
        exact, shortest_decimal = 1000000000000001024, 1000000000000001000
        assert int(divisor) == exact

        validator = TypeAdapter(
            json_schema_to_type({"type": "integer", "multipleOf": divisor, **bounds})
        )
        assert validator.validate_python(exact) == exact
        with pytest.raises(ValidationError):
            validator.validate_python(shortest_decimal)

    async def test_client_call_tool_hydrates_fractional_integer_output_schema(self):
        from fastmcp import Client, FastMCP

        mcp = FastMCP("demo")

        @mcp.tool(
            output_schema={
                "type": "object",
                "properties": {
                    "name": {"type": "string"},
                    "rating": {"type": "integer", "minimum": 0, "maximum": 4.5},
                },
                "required": ["name", "rating"],
            }
        )
        def get_item() -> dict[str, object]:
            return {"name": "widget", "rating": 4}

        async with Client(mcp) as client:
            result = await client.call_tool("get_item", {})
            assert result.structured_content == {"name": "widget", "rating": 4}
            assert result.data is not None
            assert result.data.rating == 4

"""`type` constrains the values allowed by sibling `enum` and `const`."""

from typing import Any

import pytest
from pydantic import TypeAdapter, ValidationError

from fastmcp.utilities.json_schema_type import json_schema_to_type


@pytest.mark.parametrize(
    ("schema", "accepted", "rejected"),
    [
        ({"type": "integer", "enum": [1, "a", True]}, [1, 1.0], ["a", True]),
        ({"type": "string", "enum": [1, "a"]}, ["a"], [1, True]),
        ({"type": "number", "enum": [1, "a", True]}, [1, 1.0], ["a", True]),
        ({"type": "boolean", "enum": [True, 1, "true"]}, [True], [1, "true"]),
        ({"type": "null", "enum": [None, "null"]}, [None], ["null"]),
        (
            {"type": ["integer", "string"], "enum": [1, "a", True]},
            [1, "a"],
            [True],
        ),
    ],
)
def test_type_filters_enum_values(
    schema: dict[str, Any], accepted: list[Any], rejected: list[Any]
) -> None:
    adapter = TypeAdapter(json_schema_to_type(schema))
    for value in accepted:
        assert adapter.validate_python(value) == value
    for value in rejected:
        with pytest.raises(ValidationError):
            adapter.validate_python(value)


@pytest.mark.parametrize(
    ("schema", "accepted", "rejected"),
    [
        ({"type": "integer", "const": 1}, [1, 1.0], [True, "1"]),
        ({"type": "string", "const": "a"}, ["a"], [1, True]),
        ({"type": "boolean", "const": True}, [True], [1]),
        ({"type": "null", "const": None}, [None], ["null"]),
        ({"type": "integer", "const": "a"}, [], ["a", 1, True]),
    ],
)
def test_type_constrains_const_value(
    schema: dict[str, Any], accepted: list[Any], rejected: list[Any]
) -> None:
    adapter = TypeAdapter(json_schema_to_type(schema))
    for value in accepted:
        assert adapter.validate_python(value) == value
    for value in rejected:
        with pytest.raises(ValidationError):
            adapter.validate_python(value)


def test_union_prefers_number_over_coerced_enum_literal() -> None:
    adapter = TypeAdapter(
        json_schema_to_type(
            {
                "anyOf": [
                    {"type": "string", "enum": [1, "a"]},
                    {"type": "number"},
                ]
            }
        )
    )
    result = adapter.validate_python(1.0)
    assert result == 1.0
    assert type(result) is float

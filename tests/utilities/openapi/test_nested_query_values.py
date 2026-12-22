"""Objects and arrays nested inside OpenAPI query parameters are sent as JSON."""

from typing import Any

import pytest
from jsonschema_path import SchemaPath

from fastmcp.utilities.openapi.director import RequestDirector
from fastmcp.utilities.openapi.models import HTTPRoute, ParameterInfo


def route_with(param: ParameterInfo) -> HTTPRoute:
    return HTTPRoute(
        path="/items",
        method="GET",
        operation_id="list_items",
        parameters=[param],
        parameter_map={param.name: {"location": "query", "openapi_name": param.name}},
    )


def query_items(param: ParameterInfo, value: Any) -> list[tuple[str, str]]:
    director = RequestDirector(SchemaPath.from_dict({"openapi": "3.0.3"}))
    request = director.build(
        route_with(param), {param.name: value}, "https://example.com"
    )
    return request.url.params.multi_items()


OBJECT_SCHEMA = {"type": "object", "additionalProperties": True}
ARRAY_SCHEMA = {"type": "array", "items": {}}


@pytest.mark.parametrize(
    ("param", "value", "expected"),
    [
        pytest.param(
            ParameterInfo(
                name="filter",
                location="query",
                schema=OBJECT_SCHEMA,
                style="deepObject",
                explode=True,
            ),
            {"a": {"b": "x"}, "tags": ["x", "y"], "n": 1},
            [
                ("filter[a]", '{"b": "x"}'),
                ("filter[tags]", '["x", "y"]'),
                ("filter[n]", "1"),
            ],
            id="deep-object",
        ),
        pytest.param(
            ParameterInfo(name="o", location="query", schema=OBJECT_SCHEMA),
            {"k": ["x", "y"], "flag": True},
            [("k", '["x", "y"]'), ("flag", "true")],
            id="form-exploded-object",
        ),
        pytest.param(
            ParameterInfo(
                name="o", location="query", schema=OBJECT_SCHEMA, explode=False
            ),
            {"k": ["x", "y"], "n": 1},
            [("o", 'k,["x", "y"],n,1')],
            id="form-object",
        ),
        pytest.param(
            ParameterInfo(name="q", location="query", schema=ARRAY_SCHEMA),
            [{"a": "x"}, "plain", True],
            [("q", '{"a": "x"}'), ("q", "plain"), ("q", "true")],
            id="form-exploded-array",
        ),
        pytest.param(
            ParameterInfo(
                name="q",
                location="query",
                schema=ARRAY_SCHEMA,
                style="pipeDelimited",
            ),
            [["x", "y"], "plain"],
            [("q", '["x", "y"]|plain')],
            id="pipe-delimited-array",
        ),
    ],
)
def test_nested_query_values_are_json(
    param: ParameterInfo, value: Any, expected: list[tuple[str, str]]
):
    assert query_items(param, value) == expected


def test_non_finite_nested_query_values_are_rejected():
    param = ParameterInfo(
        name="filter",
        location="query",
        schema=OBJECT_SCHEMA,
        style="deepObject",
        explode=True,
    )
    with pytest.raises(ValueError):
        query_items(param, {"range": [0, float("nan")]})

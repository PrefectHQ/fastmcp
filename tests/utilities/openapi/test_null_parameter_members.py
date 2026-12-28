"""Null members of OpenAPI object and array parameters are left out."""

from typing import Any

import pytest
from jsonschema_path import SchemaPath

from fastmcp.utilities.openapi.director import RequestDirector
from fastmcp.utilities.openapi.models import HTTPRoute, ParameterInfo

OBJECT_SCHEMA = {"type": "object", "additionalProperties": True}
ARRAY_SCHEMA = {"type": "array", "items": {}}


def build(param: ParameterInfo, value: Any, path: str = "/items"):
    route = HTTPRoute(
        path=path,
        method="GET",
        operation_id="op",
        parameters=[param],
        parameter_map={
            param.name: {"location": param.location, "openapi_name": param.name}
        },
    )
    director = RequestDirector(SchemaPath.from_dict({"openapi": "3.1.0"}))
    return director.build(route, {param.name: value}, "https://example.com")


def query_items(param: ParameterInfo, value: Any) -> list[tuple[str, str]]:
    return build(param, value).url.params.multi_items()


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
            {"status": None, "limit": 5},
            [("filter[limit]", "5")],
            id="deep-object",
        ),
        pytest.param(
            ParameterInfo(name="filter", location="query", schema=OBJECT_SCHEMA),
            {"status": None, "limit": 5, "ok": False, "n": 0, "empty": ""},
            [("limit", "5"), ("ok", "false"), ("n", "0"), ("empty", "")],
            id="exploded-form-object",
        ),
        pytest.param(
            ParameterInfo(
                name="filter", location="query", schema=OBJECT_SCHEMA, explode=False
            ),
            {"status": None, "limit": 5},
            [("filter", "limit,5")],
            id="form-object",
        ),
        pytest.param(
            ParameterInfo(
                name="filter",
                location="query",
                schema=OBJECT_SCHEMA,
                style="deepObject",
                explode=True,
            ),
            {"status": None},
            [],
            id="deep-object-all-null",
        ),
        pytest.param(
            ParameterInfo(name="tags", location="query", schema=ARRAY_SCHEMA),
            ["a", None, "b"],
            [("tags", "a"), ("tags", "b")],
            id="exploded-array",
        ),
        pytest.param(
            ParameterInfo(
                name="tags", location="query", schema=ARRAY_SCHEMA, explode=False
            ),
            ["a", None, "b"],
            [("tags", "a,b")],
            id="form-array",
        ),
        pytest.param(
            ParameterInfo(
                name="tags",
                location="query",
                schema=ARRAY_SCHEMA,
                style="pipeDelimited",
                explode=False,
            ),
            ["a", None, "b"],
            [("tags", "a|b")],
            id="pipe-array",
        ),
        pytest.param(
            ParameterInfo(
                name="tags",
                location="query",
                schema=ARRAY_SCHEMA,
                style="spaceDelimited",
                explode=False,
            ),
            ["a", None, "b"],
            [("tags", "a b")],
            id="space-array",
        ),
        pytest.param(
            ParameterInfo(name="tags", location="query", schema=ARRAY_SCHEMA),
            [None],
            [],
            id="exploded-array-all-null",
        ),
        pytest.param(
            ParameterInfo(
                name="filter",
                location="query",
                schema=OBJECT_SCHEMA,
                style="deepObject",
                explode=True,
            ),
            {"inner": {"status": None}, "tags": ["a", None]},
            [("filter[inner]", '{"status": null}'), ("filter[tags]", '["a", null]')],
            id="nested-json-keeps-null",
        ),
        pytest.param(
            ParameterInfo(
                name="filter",
                location="query",
                schema=OBJECT_SCHEMA,
                content_type="application/json",
            ),
            {"status": None, "limit": 5},
            [("filter", '{"status": null, "limit": 5}')],
            id="json-query-keeps-null",
        ),
    ],
)
def test_query_null_members_are_omitted(
    param: ParameterInfo, value: Any, expected: list[tuple[str, str]]
) -> None:
    assert query_items(param, value) == expected


@pytest.mark.parametrize(
    ("param", "value", "expected"),
    [
        pytest.param(
            ParameterInfo(name="sid", location="cookie", schema=ARRAY_SCHEMA),
            ["a", None],
            "sid=a",
            id="exploded-array",
        ),
        pytest.param(
            ParameterInfo(
                name="sid", location="cookie", schema=ARRAY_SCHEMA, explode=False
            ),
            ["a", None],
            "sid=a",
            id="form-array",
        ),
        pytest.param(
            ParameterInfo(name="sid", location="cookie", schema=OBJECT_SCHEMA),
            {"status": None, "limit": "5"},
            "limit=5",
            id="exploded-object",
        ),
        pytest.param(
            ParameterInfo(
                name="sid", location="cookie", schema=OBJECT_SCHEMA, explode=False
            ),
            {"status": None, "limit": "5"},
            "sid=limit,5",
            id="form-object",
        ),
        pytest.param(
            ParameterInfo(name="sid", location="cookie", schema=ARRAY_SCHEMA),
            [None],
            None,
            id="all-null",
        ),
    ],
)
def test_cookie_null_members_are_omitted(
    param: ParameterInfo, value: Any, expected: str | None
) -> None:
    assert build(param, value).headers.get("cookie") == expected


@pytest.mark.parametrize(
    ("param", "value", "expected"),
    [
        pytest.param(
            ParameterInfo(name="X-Tags", location="header", schema=ARRAY_SCHEMA),
            ["a", None, "b"],
            "a,b",
            id="array",
        ),
        pytest.param(
            ParameterInfo(
                name="X-Tags", location="header", schema=ARRAY_SCHEMA, explode=True
            ),
            [["a", None], "b"],
            "a,b",
            id="nested-array",
        ),
        pytest.param(
            ParameterInfo(
                name="X-Filter", location="header", schema=OBJECT_SCHEMA, explode=True
            ),
            {"status": None, "limit": 5},
            "limit=5",
            id="exploded-object",
        ),
        pytest.param(
            ParameterInfo(name="X-Filter", location="header", schema=OBJECT_SCHEMA),
            {"status": None, "limit": 5},
            "limit,5",
            id="object",
        ),
    ],
)
def test_header_null_members_are_omitted(
    param: ParameterInfo, value: Any, expected: str
) -> None:
    assert build(param, value).headers[param.name.lower()] == expected


@pytest.mark.parametrize(
    ("param", "value", "expected"),
    [
        pytest.param(
            ParameterInfo(name="id", location="path", schema=ARRAY_SCHEMA),
            ["a", None, "b"],
            "/items/a,b",
            id="array",
        ),
        pytest.param(
            ParameterInfo(
                name="id", location="path", schema=OBJECT_SCHEMA, explode=True
            ),
            {"status": None, "limit": "5"},
            "/items/limit=5",
            id="exploded-object",
        ),
        pytest.param(
            ParameterInfo(name="id", location="path", schema=ARRAY_SCHEMA),
            [["a", None], "b"],
            "/items/a,b",
            id="nested-array",
        ),
        pytest.param(
            ParameterInfo(
                name="id",
                location="path",
                schema=ARRAY_SCHEMA,
                style="label",
                explode=False,
            ),
            ["a", None, "b"],
            "/items/.a,b",
            id="label",
        ),
        pytest.param(
            ParameterInfo(
                name="id",
                location="path",
                schema=ARRAY_SCHEMA,
                style="matrix",
                explode=True,
            ),
            ["a", None, "b"],
            "/items/;id=a;id=b",
            id="matrix",
        ),
    ],
)
def test_path_null_members_are_omitted(
    param: ParameterInfo, value: Any, expected: str
) -> None:
    assert build(param, value, path="/items/{id}").url.path == expected

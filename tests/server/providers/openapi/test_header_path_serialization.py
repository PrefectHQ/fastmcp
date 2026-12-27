"""Header and path parameter values follow their OpenAPI serialization style."""

import json
from typing import Any
from urllib.parse import unquote

import httpx2
import pytest
from jsonschema_path import SchemaPath

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError
from fastmcp.utilities.openapi.director import RequestDirector


def make_spec(parameters: list[dict[str, Any]], path: str = "/items") -> dict[str, Any]:
    return {
        "openapi": "3.1.0",
        "info": {"title": "Header/path scalars", "version": "1"},
        "paths": {
            path: {
                "get": {
                    "operationId": "get_items",
                    "parameters": parameters,
                    "responses": {"200": {"description": "OK"}},
                }
            }
        },
    }


async def call_and_capture(
    spec: dict[str, Any], args: dict[str, Any]
) -> list[httpx2.Request]:
    requests: list[httpx2.Request] = []

    def capture(request: httpx2.Request) -> httpx2.Response:
        requests.append(request)
        return httpx2.Response(200, json={"ok": True})

    async with httpx2.AsyncClient(
        base_url="https://example.test", transport=httpx2.MockTransport(capture)
    ) as http_client:
        server = FastMCP.from_openapi(openapi_spec=spec, client=http_client)
        async with Client(server) as client:
            await client.call_tool("get_items", args)

    assert len(requests) == 1
    return requests


@pytest.mark.parametrize(
    "value,expected",
    [
        (True, "true"),
        (False, "false"),
        (5, "5"),
        (1.5, "1.5"),
        ("plain", "plain"),
    ],
)
async def test_header_scalar_serialization(value: Any, expected: str) -> None:
    spec = make_spec(
        [
            {
                "name": "X-Flag",
                "in": "header",
                "required": True,
                "schema": {"type": "string"},
            }
        ]
    )
    requests = await call_and_capture(spec, {"X-Flag": value})
    assert requests[0].headers["x-flag"] == expected


async def test_header_array_serialization() -> None:
    spec = make_spec(
        [
            {
                "name": "X-Tags",
                "in": "header",
                "required": True,
                "schema": {"type": "array", "items": {"type": "string"}},
            }
        ]
    )
    requests = await call_and_capture(spec, {"X-Tags": ["a", "b"]})
    assert requests[0].headers["x-tags"] == "a,b"


@pytest.mark.parametrize(
    "explode,expected",
    [
        (None, "R,100,G,200"),
        (False, "R,100,G,200"),
        (True, "R=100,G=200"),
    ],
)
async def test_header_object_serialization(explode: bool | None, expected: str) -> None:
    parameter: dict[str, Any] = {
        "name": "X-Color",
        "in": "header",
        "required": True,
        "schema": {"type": "object"},
    }
    if explode is not None:
        parameter["explode"] = explode
    spec = make_spec([parameter])
    requests = await call_and_capture(spec, {"X-Color": {"R": 100, "G": 200}})
    assert requests[0].headers["x-color"] == expected


async def test_path_array_serialization() -> None:
    spec = make_spec(
        [
            {
                "name": "ids",
                "in": "path",
                "required": True,
                "schema": {"type": "array", "items": {"type": "string"}},
            }
        ],
        path="/items/{ids}",
    )
    requests = await call_and_capture(spec, {"ids": ["a", "b"]})
    assert requests[0].url.path == "/items/a,b"


@pytest.mark.parametrize(
    "value,expected",
    [
        (True, "/items/true"),
        (5, "/items/5"),
        ("a b", "/items/a b"),
    ],
)
async def test_path_scalar_serialization(value: Any, expected: str) -> None:
    spec = make_spec(
        [
            {
                "name": "id",
                "in": "path",
                "required": True,
                "schema": {"type": "string"},
            }
        ],
        path="/items/{id}",
    )
    requests = await call_and_capture(spec, {"id": value})
    assert requests[0].url.path == expected


@pytest.mark.parametrize(
    "explode,expected",
    [
        (None, "/items/R,100,G,200"),
        (True, "/items/R=100,G=200"),
    ],
)
async def test_path_object_serialization(explode: bool | None, expected: str) -> None:
    parameter: dict[str, Any] = {
        "name": "filter",
        "in": "path",
        "required": True,
        "schema": {"type": "object"},
    }
    if explode is not None:
        parameter["explode"] = explode
    spec = make_spec([parameter], path="/items/{filter}")
    requests = await call_and_capture(spec, {"filter": {"R": 100, "G": 200}})
    assert requests[0].url.path == expected


async def test_path_array_items_encode_separately_on_the_wire() -> None:
    """url.path decodes %2C, so the two forms only differ on the raw wire path."""
    spec = make_spec(
        [
            {
                "name": "ids",
                "in": "path",
                "required": True,
                "schema": {"type": "array", "items": {"type": "string"}},
            }
        ],
        path="/items/{ids}",
    )
    requests = await call_and_capture(spec, {"ids": ["a", "b"]})
    assert requests[0].url.raw_path == b"/items/a,b"

    requests = await call_and_capture(spec, {"ids": ["a,b"]})
    assert requests[0].url.raw_path == b"/items/a%2Cb"


async def test_path_object_pairs_encode_separately_on_the_wire() -> None:
    spec = make_spec(
        [
            {
                "name": "filter",
                "in": "path",
                "required": True,
                "schema": {"type": "object"},
            }
        ],
        path="/items/{filter}",
    )
    requests = await call_and_capture(spec, {"filter": {"R": "1,0", "G": 200}})
    assert requests[0].url.raw_path == b"/items/R,1%2C0,G,200"


async def test_header_nested_array_flattens_one_level() -> None:
    spec = make_spec(
        [
            {
                "name": "X-Tags",
                "in": "header",
                "required": True,
                "schema": {"type": "array", "items": {"type": "string"}},
            }
        ]
    )
    requests = await call_and_capture(spec, {"X-Tags": [["a", "b"], "c"]})
    assert requests[0].headers["x-tags"] == "a,b,c"


@pytest.mark.parametrize(
    "value",
    [
        [".."],
        ["a", ".."],
        ["%2e%2e"],
        {"lat": ".."},
        "..",
    ],
)
def test_path_serialized_items_reject_dot_segments(value: Any) -> None:
    with pytest.raises(ValueError, match="dot segments"):
        RequestDirector(SchemaPath.from_dict({}))._build_url(
            "/items/{ids}", {"ids": value}, "https://api.example.com"
        )


def test_path_missing_parameter_raises() -> None:
    with pytest.raises(ValueError, match="Missing required path parameters"):
        RequestDirector(SchemaPath.from_dict({}))._build_url(
            "/items/{ids}", {}, "https://api.example.com"
        )


async def test_path_nested_array_flattens_one_level() -> None:
    spec = make_spec(
        [
            {
                "name": "ids",
                "in": "path",
                "required": True,
                "schema": {"type": "array", "items": {"type": "string"}},
            }
        ],
        path="/items/{ids}",
    )
    requests = await call_and_capture(spec, {"ids": [["a", "b"], "c"]})
    assert requests[0].url.raw_path == b"/items/a,b,c"


@pytest.mark.parametrize(
    "style,explode,value,expected",
    [
        ("label", None, "abc", b"/items/.abc"),
        ("label", None, ["a", "b"], b"/items/.a,b"),
        ("label", True, ["a", "b"], b"/items/.a.b"),
        ("label", None, {"R": 100, "G": 200}, b"/items/.R,100,G,200"),
        ("label", True, {"R": 100, "G": 200}, b"/items/.R=100.G=200"),
        ("label", None, "a.b,c", b"/items/.a%2Eb%2Cc"),
        ("matrix", None, "abc", b"/items/;id=abc"),
        ("matrix", None, ["a", "b"], b"/items/;id=a,b"),
        ("matrix", True, ["a", "b"], b"/items/;id=a;id=b"),
        ("matrix", None, {"R": 100, "G": 200}, b"/items/;id=R,100,G,200"),
        ("matrix", True, {"R": 100, "G": 200}, b"/items/;R=100;G=200"),
        ("matrix", None, "a;b=c", b"/items/;id=a%3Bb%3Dc"),
        ("simple", None, "abc", b"/items/abc"),
    ],
)
async def test_path_label_and_matrix_styles(
    style: str, explode: bool | None, value: Any, expected: bytes
) -> None:
    parameter: dict[str, Any] = {
        "name": "id",
        "in": "path",
        "required": True,
        "style": style,
        "schema": {},
    }
    if explode is not None:
        parameter["explode"] = explode
    spec = make_spec([parameter], path="/items/{id}")
    requests = await call_and_capture(spec, {"id": value})
    assert requests[0].url.raw_path == expected


@pytest.mark.parametrize("value", ["", [""], ["", ""]])
def test_path_label_rejects_dot_segment(value: Any) -> None:
    with pytest.raises(ValueError, match="dot segment"):
        RequestDirector(SchemaPath.from_dict({}))._build_url(
            "/items/{id}",
            {"id": value},
            "https://api.example.com",
            path_explode={"id": True},
            path_style={"id": "label"},
        )


@pytest.mark.parametrize("version", ["3.0.3", "3.1.0"])
@pytest.mark.parametrize(
    "value",
    [
        "42",
        [2, 3],
        {"zone": "A", "bin": 3},
        42,
        True,
        False,
        {},
        [],
        None,
    ],
)
async def test_path_json_content_preserves_json_encoding(
    version: str, value: Any
) -> None:
    spec = make_spec(
        [
            {
                "name": "key",
                "in": "path",
                "required": True,
                "content": {"application/json": {"schema": {}}},
            }
        ],
        path="/stock/{key}",
    )
    spec["openapi"] = version
    requests = await call_and_capture(spec, {"key": value})
    raw_path = requests[0].url.raw_path.decode()
    assert raw_path.startswith("/stock/")
    segment = unquote(raw_path.removeprefix("/stock/"))
    decoded = json.loads(segment)
    assert decoded == value
    assert type(decoded) is type(value)


@pytest.mark.parametrize(
    "content_type", ["application/problem+json", "application/json; charset=utf-8"]
)
async def test_path_json_content_media_type_variants(content_type: str) -> None:
    spec = make_spec(
        [
            {
                "name": "key",
                "in": "path",
                "required": True,
                "content": {content_type: {"schema": {"type": "string"}}},
            }
        ],
        path="/stock/{key}",
    )
    requests = await call_and_capture(spec, {"key": "42"})
    assert unquote(requests[0].url.raw_path.decode()) == '/stock/"42"'


async def test_path_plain_text_content_is_unchanged() -> None:
    spec = make_spec(
        [
            {
                "name": "key",
                "in": "path",
                "required": True,
                "content": {"text/plain": {"schema": {"type": "string"}}},
            }
        ],
        path="/stock/{key}",
    )
    requests = await call_and_capture(spec, {"key": "42"})
    assert requests[0].url.raw_path == b"/stock/42"


async def test_path_json_content_ignores_style_and_explode() -> None:
    spec = make_spec(
        [
            {
                "name": "key",
                "in": "path",
                "required": True,
                "style": "label",
                "explode": True,
                "content": {"application/json": {"schema": {}}},
            }
        ],
        path="/stock/{key}",
    )
    requests = await call_and_capture(spec, {"key": {"zone": "A", "bin": 3}})
    segment = unquote(requests[0].url.raw_path.decode().removeprefix("/stock/"))
    assert json.loads(segment) == {"zone": "A", "bin": 3}


@pytest.mark.parametrize("value", ["../secret", {"path": "a/b"}])
async def test_path_json_content_rejects_slashes_by_default(value: Any) -> None:
    spec = make_spec(
        [
            {
                "name": "key",
                "in": "path",
                "required": True,
                "content": {"application/json": {"schema": {}}},
            }
        ],
        path="/stock/{key}",
    )
    with pytest.raises(ToolError, match="cannot contain slashes"):
        await call_and_capture(spec, {"key": value})


async def test_path_json_content_non_nullable_rejects_none() -> None:
    spec = make_spec(
        [
            {
                "name": "key",
                "in": "path",
                "required": True,
                "content": {"application/json": {"schema": {"type": "string"}}},
            }
        ],
        path="/stock/{key}",
    )
    with pytest.raises(ToolError):
        await call_and_capture(spec, {"key": None})


@pytest.mark.parametrize("version", ["3.0.3", "3.1.0"])
@pytest.mark.parametrize("nullable", [True, False])
async def test_path_json_content_referenced_schema_controls_explicit_null(
    version: str, nullable: bool
) -> None:
    schema: dict[str, Any] = {"type": "string"}
    if nullable:
        if version.startswith("3.0"):
            schema["nullable"] = True
        else:
            schema["type"] = ["string", "null"]
    spec = make_spec(
        [
            {
                "name": "key",
                "in": "path",
                "required": True,
                "content": {
                    "application/json": {
                        "schema": {"$ref": "#/components/schemas/Key"}
                    }
                },
            }
        ],
        path="/stock/{key}",
    )
    spec["openapi"] = version
    spec["components"] = {"schemas": {"Key": schema}}
    if nullable:
        requests = await call_and_capture(spec, {"key": None})
        assert unquote(requests[0].url.raw_path.decode()) == "/stock/null"
    else:
        with pytest.raises(ToolError):
            await call_and_capture(spec, {"key": None})


async def test_path_json_content_omitted_required_raises() -> None:
    spec = make_spec(
        [
            {
                "name": "key",
                "in": "path",
                "required": True,
                "content": {"application/json": {"schema": {}}},
            }
        ],
        path="/stock/{key}",
    )
    with pytest.raises(ToolError, match="Missing required arguments"):
        await call_and_capture(spec, {})


async def test_path_mixed_json_and_simple_parameters() -> None:
    spec = make_spec(
        [
            {
                "name": "key",
                "in": "path",
                "required": True,
                "content": {"application/json": {"schema": {"type": "string"}}},
            },
            {
                "name": "id",
                "in": "path",
                "required": True,
                "schema": {"type": "string"},
            },
        ],
        path="/stock/{key}/items/{id}",
    )
    requests = await call_and_capture(spec, {"key": "42", "id": "42"})
    assert unquote(requests[0].url.raw_path.decode()) == '/stock/"42"/items/42'

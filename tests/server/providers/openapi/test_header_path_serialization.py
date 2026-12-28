"""Header and path parameter values follow their OpenAPI serialization style."""

import json
from typing import Any
from urllib.parse import quote, unquote

import httpx2
import pytest
from jsonschema_path import SchemaPath

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError
from fastmcp.server.providers.openapi import MCPType, RouteMap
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
    spec: dict[str, Any], args: dict[str, Any], *, allow_path_slashes: bool = False
) -> list[httpx2.Request]:
    requests: list[httpx2.Request] = []

    def capture(request: httpx2.Request) -> httpx2.Response:
        requests.append(request)
        return httpx2.Response(200, json={"ok": True})

    async with httpx2.AsyncClient(
        base_url="https://example.test", transport=httpx2.MockTransport(capture)
    ) as http_client:
        server = FastMCP.from_openapi(
            openapi_spec=spec, client=http_client, allow_path_slashes=allow_path_slashes
        )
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


def path_content_spec(
    media_type: str, schema: dict[str, Any] | None = None
) -> dict[str, Any]:
    return make_spec(
        [
            {
                "name": "key",
                "in": "path",
                "required": True,
                "content": {media_type: {"schema": schema or {}}},
            }
        ],
        path="/items/{key}",
    )


@pytest.mark.parametrize(
    "value",
    [
        {"zone": "A", "bin": 3},
        [2, 3],
        "42",
        42,
        True,
        {},
        [],
        "東京 50% ?#%20",
        {"values": [False, None, "é"]},
        None,
    ],
)
async def test_json_path_preserves_value_and_type(value: Any) -> None:
    spec = path_content_spec("application/json")
    (request,) = await call_and_capture(spec, {"key": value})
    segment = request.url.raw_path.removeprefix(b"/items/")
    decoded = json.loads(unquote(segment))
    assert type(decoded) is type(value)
    assert decoded == value


@pytest.mark.parametrize(
    "value,encoded",
    [
        ("a/b 50%", b"/items/%22a%2Fb%2050%25%22"),
        ('a"b', b"/items/%22a%5C%22b%22"),
    ],
)
async def test_json_path_respects_slash_policy_and_encodes_once(
    value: str, encoded: bytes
) -> None:
    spec = path_content_spec("application/vnd.example+json; charset=utf-8")
    args = {"key": value}
    with pytest.raises(ToolError, match="cannot contain slashes"):
        await call_and_capture(spec, args)

    (request,) = await call_and_capture(spec, args, allow_path_slashes=True)
    assert request.url.raw_path == encoded


@pytest.mark.parametrize("value", ["..", ["%2e"], {"..": 1}, {"bin": "a/.."}])
async def test_json_path_rejects_dot_segments_before_serialization(value: Any) -> None:
    spec = path_content_spec("application/json")
    with pytest.raises(ToolError, match="dot segments"):
        await call_and_capture(spec, {"key": value}, allow_path_slashes=True)


@pytest.mark.parametrize(
    "version,schema",
    [
        ("3.0.3", {"type": "string", "nullable": True}),
        ("3.1.0", {"type": ["string", "null"]}),
    ],
)
async def test_json_path_nullable_ref_still_requires_an_argument(
    version: str, schema: dict[str, Any]
) -> None:
    spec = path_content_spec("application/json", {"$ref": "#/components/schemas/Key"})
    spec["openapi"] = version
    spec["components"] = {"schemas": {"Key": schema}}
    with pytest.raises(ToolError, match="Missing required arguments: key"):
        await call_and_capture(spec, {})
    (request,) = await call_and_capture(spec, {"key": None})
    assert request.url.raw_path == b"/items/null"


async def test_json_path_non_nullable_rejects_null() -> None:
    spec = path_content_spec("application/json", {"type": "string"})
    with pytest.raises(ToolError, match="Missing required arguments: key"):
        await call_and_capture(spec, {"key": None})


@pytest.mark.parametrize(
    "schema,capture,expected",
    [
        ({"type": "string"}, "42", "42"),
        ({"type": "integer"}, "42", 42),
        ({"type": "boolean"}, "true", True),
        ({"type": "array", "items": {"type": "integer"}}, "[2,3]", [2, 3]),
        ({"type": "object"}, '{"x":3}', {"x": 3}),
    ],
)
async def test_json_path_resource_template_preserves_type(
    schema: dict[str, Any], capture: str, expected: Any
) -> None:
    paths: list[bytes] = []

    def receive(request: httpx2.Request) -> httpx2.Response:
        paths.append(request.url.raw_path)
        return httpx2.Response(200, json={})

    async with httpx2.AsyncClient(
        base_url="https://example.test", transport=httpx2.MockTransport(receive)
    ) as http:
        server = FastMCP.from_openapi(
            path_content_spec("application/json", schema),
            client=http,
            route_maps=[RouteMap(methods=["GET"], mcp_type=MCPType.RESOURCE_TEMPLATE)],
        )
        async with Client(server) as client:
            (template,) = await client.list_resource_templates()
            await client.read_resource(
                str(template.uri_template).replace("{key}", quote(capture, safe=""))
            )

    (path,) = paths
    decoded = json.loads(unquote(path.removeprefix(b"/items/")))
    assert type(decoded) is type(expected)
    assert decoded == expected


async def test_non_json_path_content_keeps_simple_encoding() -> None:
    spec = path_content_spec("text/plain")
    (request,) = await call_and_capture(spec, {"key": "42"})
    assert request.url.raw_path == b"/items/42"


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

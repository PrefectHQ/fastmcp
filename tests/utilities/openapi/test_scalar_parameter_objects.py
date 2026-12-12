"""Object values are expanded only for parameters declared as objects.

Exploded form query and cookie objects send each property under its own
name, so an object passed for a scalar parameter would add names the
operation never declared.
"""

from typing import Any

import httpx2
import pytest
from jsonschema_path import SchemaPath

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError, ValidationError
from fastmcp.tools import Tool
from fastmcp.tools.tool_transform import ArgTransform
from fastmcp.utilities.openapi.director import RequestDirector
from fastmcp.utilities.openapi.models import HTTPRoute, ParameterInfo


def param(name: str, location: str = "query", **schema: Any) -> dict[str, Any]:
    return {
        "name": name,
        "in": location,
        "required": location == "path",
        "schema": schema or {"type": "string"},
    }


def make_spec(parameters: list[dict[str, Any]], path: str = "/items") -> dict[str, Any]:
    return {
        "openapi": "3.1.0",
        "info": {"title": "Scalar parameters", "version": "1"},
        "paths": {
            path: {
                "get": {
                    "operationId": "list_items",
                    "parameters": parameters,
                    "responses": {"200": {"description": "OK"}},
                }
            }
        },
        "components": {
            "schemas": {
                "Filter": {
                    "type": "object",
                    "properties": {"color": {"type": "string"}},
                }
            }
        },
    }


async def call(
    spec: dict[str, Any],
    arguments: dict[str, Any],
    pinned: dict[str, Any] | None = None,
    **server_kwargs: Any,
) -> list[httpx2.Request]:
    requests: list[httpx2.Request] = []

    def capture(request: httpx2.Request) -> httpx2.Response:
        requests.append(request)
        return httpx2.Response(200, json={})

    async with httpx2.AsyncClient(
        base_url="https://example.test", transport=httpx2.MockTransport(capture)
    ) as http_client:
        api = FastMCP.from_openapi(spec, client=http_client, **server_kwargs)
        tool = await api.get_tool("list_items")
        assert tool is not None
        if pinned:
            tool = Tool.from_tool(
                tool,
                name="list_items",
                transform_args={
                    name: ArgTransform(hide=True, default=value)
                    for name, value in pinned.items()
                },
            )
        server = FastMCP("outer", **server_kwargs)
        server.add_tool(tool)
        async with Client(server) as client:
            await client.call_tool("list_items", arguments)
    return requests


@pytest.mark.parametrize(
    "schema",
    [
        {"type": "string"},
        {"type": "string", "nullable": True},
        {"type": ["string", "null"]},
        {"anyOf": [{"type": "string"}, {"type": "integer"}]},
        {"allOf": [{"$ref": "#/components/schemas/Filter"}, {"type": "string"}]},
    ],
)
@pytest.mark.parametrize("strict", [False, True])
async def test_object_for_scalar_query_parameter_is_rejected(
    schema: dict[str, Any], strict: bool
) -> None:
    spec = make_spec([param("q", **schema)])
    with pytest.raises(ToolError, match="query parameter 'q' does not accept one"):
        await call(
            spec,
            {"q": {"as_user": "admin"}},
            strict_input_validation=strict,
        )


async def test_object_for_string_query_parameter_cannot_repeat_pinned_value() -> None:
    spec = make_spec([param("q"), {**param("tenant"), "required": True}])
    with pytest.raises(ToolError, match="query parameter 'q'"):
        await call(spec, {"q": {"tenant": "globex"}}, pinned={"tenant": "acme"})

    requests = await call(spec, {"q": "x"}, pinned={"tenant": "acme"})
    assert requests[0].url.params.multi_items() == [("q", "x"), ("tenant", "acme")]


async def test_object_for_string_cookie_parameter_is_rejected() -> None:
    spec = make_spec([param("theme", "cookie")])
    with pytest.raises(ToolError, match="cookie parameter 'theme'"):
        await call(spec, {"theme": {"session": "attacker"}})


async def test_object_for_string_cookie_parameter_cannot_repeat_pinned_cookie() -> None:
    spec = make_spec(
        [param("theme", "cookie"), {**param("session", "cookie"), "required": True}]
    )
    with pytest.raises(ToolError, match="cookie parameter 'theme'"):
        await call(
            spec, {"theme": {"session": "attacker"}}, pinned={"session": "pinned"}
        )

    requests = await call(spec, {"theme": "dark"}, pinned={"session": "pinned"})
    assert requests[0].headers["cookie"] == "theme=dark; session=pinned"


@pytest.mark.parametrize(
    "schema",
    [
        {"type": "object", "properties": {"color": {"type": "string"}}},
        {"$ref": "#/components/schemas/Filter"},
        {"anyOf": [{"type": "string"}, {"$ref": "#/components/schemas/Filter"}]},
        {"description": "untyped"},
    ],
)
@pytest.mark.parametrize("location", ["query", "cookie"])
async def test_object_parameter_still_explodes(
    schema: dict[str, Any], location: str
) -> None:
    spec = make_spec([param("filter", location, **schema)])
    requests = await call(spec, {"filter": {"color": "red"}})
    if location == "query":
        assert requests[0].url.params.multi_items() == [("color", "red")]
    else:
        assert requests[0].headers["cookie"] == "color=red"


@pytest.mark.parametrize(
    "location,path",
    [("header", "/items"), ("path", "/items/{target}")],
)
def test_object_for_string_header_or_path_parameter_is_rejected(
    location: str, path: str
) -> None:
    route = HTTPRoute(
        path=path,
        method="GET",
        operation_id="list_items",
        parameters=[
            ParameterInfo(
                name="target",
                location=location,  # ty: ignore[invalid-argument-type]
                required=location == "path",
                schema={"type": "string"},
            )
        ],
        parameter_map={"target": {"location": location, "openapi_name": "target"}},
    )
    director = RequestDirector(SchemaPath.from_dict(make_spec([])))
    with pytest.raises(ValidationError, match=f"{location} parameter 'target'"):
        director.build(route, {"target": {"a": "b"}}, "https://example.test")

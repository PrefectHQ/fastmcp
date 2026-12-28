"""OpenAPI resource listings have one MIME type, but a read can select another."""

import base64

import pytest
from fastapi import FastAPI, Response
from mcp_types import BlobResourceContents, TextResourceContents

from fastmcp import Client, FastMCP
from fastmcp.server.providers.openapi import (
    MCPType,
    OpenAPIResource,
    OpenAPIResourceTemplate,
    OpenAPITool,
    RouteMap,
)
from fastmcp.utilities.openapi import HTTPRoute


@pytest.mark.parametrize(
    ("status", "content_type", "expected"),
    [
        (200, "text/csv; charset=utf-8", "text/csv"),
        (200, "text/plain", "application/json"),
        (202, "text/plain", "text/plain"),
        (200, None, "application/json"),
    ],
)
async def test_resource_read_uses_only_declared_alternatives(
    status: int, content_type: str | None, expected: str
) -> None:
    app = FastAPI()

    @app.get(
        "/report",
        operation_id="report",
        response_model=dict,
        responses={
            200: {"content": {"text/csv": {}}},
            202: {"content": {"text/plain": {}}},
        },
    )
    def report() -> Response:
        return Response("total\n42\n", status_code=status, media_type=content_type)

    server = FastMCP.from_fastapi(app, route_maps=[RouteMap(mcp_type=MCPType.RESOURCE)])
    async with Client(server) as client:
        [resource] = await client.list_resources()
        [content] = await client.read_resource(resource.uri)

    assert resource.mime_type == "application/json"
    assert content.mime_type == expected
    if content_type is not None:
        assert isinstance(content, TextResourceContents)
        assert content.text == "total\n42\n"
    else:
        assert isinstance(content, BlobResourceContents)
        assert base64.b64decode(content.blob) == b"total\n42\n"


@pytest.mark.parametrize("override", [None, "application/json", "image/x-thumbnail"])
async def test_resource_template_uses_response_mime_type_unless_overridden(
    override: str | None,
) -> None:
    app = FastAPI()
    image = b"\x89PNG\r\n\x1a\n"

    @app.get(
        "/items/{item_id}",
        operation_id="item",
        response_model=dict,
        responses={200: {"content": {"image/png": {}}}},
    )
    def item(item_id: str) -> Response:
        return Response(image, media_type="image/png")

    def customize(
        route: HTTPRoute,
        component: OpenAPIResource | OpenAPIResourceTemplate | OpenAPITool,
    ) -> None:
        if override is not None and isinstance(component, OpenAPIResourceTemplate):
            component.mime_type = override

    server = FastMCP.from_fastapi(
        app,
        route_maps=[RouteMap(mcp_type=MCPType.RESOURCE_TEMPLATE)],
        mcp_component_fn=customize,
    )
    async with Client(server) as client:
        [template] = await client.list_resource_templates()
        [content] = await client.read_resource("resource://item/42")

    assert template.mime_type == (override or "application/json")
    assert isinstance(content, BlobResourceContents)
    assert base64.b64decode(content.blob) == image
    assert content.mime_type == (override or "image/png")

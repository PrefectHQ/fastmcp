"""OpenAPI tools return non-JSON success bodies as text or binary content."""

import base64
from typing import Any

import httpx2
import pytest
from fastapi import FastAPI, Response
from mcp_types import EmbeddedResource, ImageContent, TextContent

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError

ZIP_BYTES = b"PK\x03\x04\x14\x00\x00\x00\xff\xfe"
PNG_BYTES = b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\xff"
MARKDOWN = "# Title\n\nSome *text*.\n"


def _binary(media_type: str) -> dict[str, Any]:
    return {media_type: {"schema": {"type": "string", "format": "binary"}}}


def _spec(openapi_version: str) -> dict[str, Any]:
    def op(operation_id: str, content: dict[str, Any] | None) -> dict[str, Any]:
        response: dict[str, Any] = {"description": "OK"}
        if content is not None:
            response["content"] = content
        return {"get": {"operationId": operation_id, "responses": {"200": response}}}

    return {
        "openapi": openapi_version,
        "info": {"title": "Files", "version": "1"},
        "paths": {
            "/archive": op("get_archive", _binary("application/zip")),
            "/image": op("get_image", _binary("image/png")),
            "/readme": op(
                "get_readme", {"text/markdown": {"schema": {"type": "string"}}}
            ),
            # A common mismatch: the file is declared as a JSON binary string but
            # served with its own media type.
            "/document": op("get_document", _binary("application/json")),
            "/blob": op("get_blob", _binary("application/octet-stream")),
            "/item": op(
                "get_item",
                {
                    "application/json": {
                        "schema": {
                            "type": "object",
                            "properties": {"name": {"type": "string"}},
                        }
                    }
                },
            ),
            "/missing": op("get_missing", None),
        },
    }


def _app(blob: bytes) -> FastAPI:
    app = FastAPI()

    @app.get("/archive")
    async def archive():
        return Response(ZIP_BYTES, media_type="application/zip")

    @app.get("/image")
    async def image():
        return Response(PNG_BYTES, media_type="image/png")

    @app.get("/readme")
    async def readme():
        return Response(MARKDOWN, media_type="text/markdown")

    @app.get("/document")
    async def document():
        return Response(MARKDOWN, media_type="text/markdown")

    @app.get("/blob")
    async def blob_route():
        return Response(blob, media_type="application/octet-stream")

    @app.get("/item")
    async def item():
        return {"name": "a"}

    @app.get("/missing")
    async def missing():
        return Response(
            '{"detail": "gone"}', status_code=404, media_type="application/json"
        )

    return app


async def _call(
    openapi_version: str,
    tool: str,
    blob: bytes = b"",
    base_url: str = "http://test",
) -> tuple[Any, dict[str, Any]]:
    async with httpx2.AsyncClient(
        base_url=base_url, transport=httpx2.ASGITransport(app=_app(blob))
    ) as http:
        server = FastMCP.from_openapi(openapi_spec=_spec(openapi_version), client=http)
        async with Client(server) as client:
            tools = {t.name: t for t in await client.list_tools()}
            result = await client.call_tool(tool, {})
    return result, tools


@pytest.mark.parametrize("openapi_version", ["3.0.3", "3.1.0"])
async def test_binary_body_is_returned_as_blob_resource(openapi_version: str):
    result, tools = await _call(openapi_version, "get_archive")

    (resource,) = [c for c in result.content if isinstance(c, EmbeddedResource)]
    assert resource.resource.mime_type == "application/zip"
    assert base64.b64decode(resource.resource.blob) == ZIP_BYTES
    assert str(resource.resource.uri) == "http://test/archive"
    assert tools["get_archive"].output_schema is None


async def test_blob_resource_uri_omits_credentials():
    result, _ = await _call("3.1.0", "get_archive", base_url="http://user:secret@test")

    (resource,) = [c for c in result.content if isinstance(c, EmbeddedResource)]
    assert str(resource.resource.uri) == "http://test/archive"


@pytest.mark.parametrize("openapi_version", ["3.0.3", "3.1.0"])
async def test_image_body_is_returned_as_image_content(openapi_version: str):
    result, _ = await _call(openapi_version, "get_image")

    (image,) = [c for c in result.content if isinstance(c, ImageContent)]
    assert image.mime_type == "image/png"
    assert base64.b64decode(image.data) == PNG_BYTES


@pytest.mark.parametrize("openapi_version", ["3.0.3", "3.1.0"])
@pytest.mark.parametrize("tool", ["get_readme", "get_document"])
async def test_text_body_is_returned_as_text(openapi_version: str, tool: str):
    result, tools = await _call(openapi_version, tool)

    assert [c.text for c in result.content if isinstance(c, TextContent)] == [MARKDOWN]
    assert tools[tool].output_schema is None


@pytest.mark.parametrize("openapi_version", ["3.0.3", "3.1.0"])
async def test_untyped_utf8_body_is_returned_as_text(openapi_version: str):
    result, _ = await _call(openapi_version, "get_blob", blob=MARKDOWN.encode())

    assert [c.text for c in result.content if isinstance(c, TextContent)] == [MARKDOWN]


@pytest.mark.parametrize("openapi_version", ["3.0.3", "3.1.0"])
async def test_untyped_binary_body_stays_binary(openapi_version: str):
    data = b"\x00\x01\xffbinary"
    result, _ = await _call(openapi_version, "get_blob", blob=data)

    (resource,) = [c for c in result.content if isinstance(c, EmbeddedResource)]
    assert resource.resource.mime_type == "application/octet-stream"
    assert base64.b64decode(resource.resource.blob) == data


@pytest.mark.parametrize("openapi_version", ["3.0.3", "3.1.0"])
async def test_json_body_keeps_structured_content(openapi_version: str):
    result, tools = await _call(openapi_version, "get_item")

    assert result.structured_content == {"name": "a"}
    assert tools["get_item"].output_schema is not None


@pytest.mark.parametrize("openapi_version", ["3.0.3", "3.1.0"])
async def test_http_errors_still_raise(openapi_version: str):
    with pytest.raises(ToolError, match="404"):
        await _call(openapi_version, "get_missing")


ITEM_SCHEMA = {"type": "object", "properties": {"name": {"type": "string"}}}


def _alternatives_spec(responses: dict[str, Any]) -> dict[str, Any]:
    return {
        "openapi": "3.1.0",
        "info": {"title": "Exports", "version": "1"},
        "paths": {
            "/export": {
                "get": {
                    "operationId": "export",
                    "parameters": [
                        {
                            "name": "format",
                            "in": "query",
                            "required": True,
                            "schema": {"type": "string"},
                        }
                    ],
                    "responses": responses,
                }
            }
        },
    }


def _alternatives_app(file_status: int) -> FastAPI:
    app = FastAPI()

    @app.get("/export")
    async def export(format: str):
        if format == "zip":
            return Response(
                ZIP_BYTES, status_code=file_status, media_type="application/zip"
            )
        return {"name": "a"}

    return app


@pytest.mark.parametrize(
    "responses, file_status",
    [
        pytest.param(
            {
                "200": {
                    "description": "OK",
                    "content": {
                        "application/json": {"schema": ITEM_SCHEMA},
                        **_binary("application/zip"),
                    },
                }
            },
            200,
            id="same-status",
        ),
        pytest.param(
            {
                "200": {
                    "description": "OK",
                    "content": {"application/json": {"schema": ITEM_SCHEMA}},
                },
                "201": {"description": "File", "content": _binary("application/zip")},
            },
            201,
            id="201-file",
        ),
        pytest.param(
            {
                "200": {
                    "description": "OK",
                    "content": {"application/json": {"schema": ITEM_SCHEMA}},
                },
                "206": {"description": "Part", "content": _binary("application/zip")},
            },
            206,
            id="206-file",
        ),
    ],
)
async def test_json_or_file_alternatives_both_return(
    responses: dict[str, Any], file_status: int
):
    async with httpx2.AsyncClient(
        base_url="http://test",
        transport=httpx2.ASGITransport(app=_alternatives_app(file_status)),
    ) as http:
        server = FastMCP.from_openapi(
            openapi_spec=_alternatives_spec(responses), client=http
        )
        async with Client(server) as client:
            json_result = await client.call_tool("export", {"format": "json"})
            file_result = await client.call_tool("export", {"format": "zip"})

    assert json_result.structured_content == {"name": "a"}
    (resource,) = [c for c in file_result.content if isinstance(c, EmbeddedResource)]
    assert resource.resource.mime_type == "application/zip"
    assert base64.b64decode(resource.resource.blob) == ZIP_BYTES


async def test_bodiless_success_is_not_returned_as_a_blob():
    """FastAPI labels an empty 204 as JSON; the tool must not wrap it in a blob."""
    app = FastAPI()

    @app.delete("/items/{item_id}", status_code=204, operation_id="delete_item")
    def delete_item(item_id: int) -> None:
        return None

    async with Client(FastMCP.from_fastapi(app)) as client:
        result = await client.call_tool("delete_item", {"item_id": 1})

    assert not [c for c in result.content if isinstance(c, EmbeddedResource)]


@pytest.mark.parametrize(
    "body",
    ["1.10", "true", "null", "NaN", "Infinity", "v1", '{"a": 1}'],
)
@pytest.mark.parametrize("content_type", ["text/plain", "text/plain; charset=utf-8"])
async def test_text_plain_response_is_not_parsed_as_json(body: str, content_type: str):
    spec = {
        "openapi": "3.1.0",
        "info": {"title": "text api", "version": "1"},
        "paths": {
            "/value": {
                "get": {
                    "operationId": "get_value",
                    "responses": {
                        "200": {
                            "description": "ok",
                            "content": {"text/plain": {"schema": {"type": "string"}}},
                        }
                    },
                }
            }
        },
    }

    def handler(request: httpx2.Request) -> httpx2.Response:
        return httpx2.Response(
            200, content=body, headers={"content-type": content_type}
        )

    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(handler), base_url="http://api.test"
    ) as http:
        server = FastMCP.from_openapi(spec, client=http)
        async with Client(server) as client:
            result = await client.call_tool("get_value", {}, raise_on_error=False)

    assert not result.is_error
    assert result.structured_content is None
    assert [c.text for c in result.content if isinstance(c, TextContent)] == [body]


async def test_json_and_text_plain_alternatives_honor_response_content_type():
    spec = {
        "openapi": "3.1.0",
        "info": {"title": "mixed api", "version": "1"},
        "paths": {
            "/data": {
                "get": {
                    "operationId": "get_data",
                    "parameters": [
                        {
                            "name": "fmt",
                            "in": "query",
                            "required": True,
                            "schema": {"type": "string"},
                        }
                    ],
                    "responses": {
                        "200": {
                            "description": "ok",
                            "content": {
                                "application/json": {"schema": ITEM_SCHEMA},
                                "text/plain": {"schema": {"type": "string"}},
                            },
                        }
                    },
                }
            }
        },
    }

    def handler(request: httpx2.Request) -> httpx2.Response:
        fmt = request.url.params.get("fmt")
        if fmt == "json":
            return httpx2.Response(
                200,
                content='{"name": "a"}',
                headers={"content-type": "application/json"},
            )
        return httpx2.Response(
            200, content="1.10", headers={"content-type": "text/plain"}
        )

    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(handler), base_url="http://api.test"
    ) as http:
        server = FastMCP.from_openapi(spec, client=http)
        async with Client(server) as client:
            json_result = await client.call_tool("get_data", {"fmt": "json"})
            text_result = await client.call_tool("get_data", {"fmt": "text"})

    assert json_result.structured_content == {"name": "a"}
    assert text_result.structured_content is None
    assert [c.text for c in text_result.content if isinstance(c, TextContent)] == [
        "1.10"
    ]


@pytest.mark.parametrize("content_type", ["text/json", "application/problem+json"])
async def test_json_compatible_media_types_still_parse_as_json(content_type: str):
    spec = {
        "openapi": "3.1.0",
        "info": {"title": "json compat api", "version": "1"},
        "paths": {
            "/info": {
                "get": {
                    "operationId": "get_info",
                    "responses": {
                        "200": {
                            "description": "ok",
                            "content": {
                                content_type: {"schema": ITEM_SCHEMA},
                                "text/plain": {"schema": {"type": "string"}},
                            },
                        }
                    },
                }
            }
        },
    }

    def handler(request: httpx2.Request) -> httpx2.Response:
        return httpx2.Response(
            200, content='{"name": "ok"}', headers={"content-type": content_type}
        )

    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(handler), base_url="http://api.test"
    ) as http:
        server = FastMCP.from_openapi(spec, client=http)
        async with Client(server) as client:
            result = await client.call_tool("get_info", {})

    assert result.structured_content == {"name": "ok"}

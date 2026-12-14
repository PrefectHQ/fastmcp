"""Path values remain data within an operation's declared route."""

from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Thread
from urllib.parse import quote

import httpx
import pytest
from jsonschema_path import SchemaPath
from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import JSONResponse
from starlette.routing import Route

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError
from fastmcp.utilities.openapi.director import RequestDirector


@pytest.mark.parametrize(
    "value",
    [
        ".",
        "..",
        "../other",
        "other/../x",
        r"other\..\x",
        "%2e%2e",
        "%252e%252e",
        "..%2fother",
        "other%5c..%5cx",
    ],
)
def test_path_value_rejects_dot_segments(value: str):
    with pytest.raises(ValueError, match="dot segments"):
        RequestDirector(SchemaPath.from_dict({}))._build_url(
            "/items/{id}/record", {"id": value}, "https://api.example.com"
        )


@pytest.mark.parametrize("value", ["item.1", ".hidden", "..name", "100%", 42])
def test_path_value_preserves_ordinary_data(value: str | int):
    url = RequestDirector(SchemaPath.from_dict({}))._build_url(
        "/items/{id}/record", {"id": value}, "https://api.example.com"
    )
    assert url.startswith("https://api.example.com/items/")
    assert url.endswith("/record")


SLASHED_VALUES = ["a/b", "a\\b", "a%2Fb", "a%252fb", "a%5Cb", "/a", "a/"]


@pytest.mark.parametrize("value", SLASHED_VALUES)
def test_path_value_rejects_slashes(value: str):
    with pytest.raises(ValueError, match="allow_path_slashes=True"):
        RequestDirector(SchemaPath.from_dict({}))._build_url(
            "/items/{id}/record", {"id": value}, "https://api.example.com"
        )


@pytest.mark.parametrize("value", [["ok", "a/b"], {"key": "a/b"}, {"a/b": "value"}])
def test_structured_path_value_rejects_slashes(value: list[str] | dict[str, str]):
    with pytest.raises(ValueError, match="cannot contain slashes"):
        RequestDirector(SchemaPath.from_dict({}))._build_url(
            "/items/{id}/record", {"id": value}, "https://api.example.com"
        )


@pytest.mark.parametrize("value", SLASHED_VALUES)
def test_path_value_slashes_can_be_allowed(value: str):
    director = RequestDirector(SchemaPath.from_dict({}), allow_path_slashes=True)
    url = director._build_url(
        "/items/{id}/record", {"id": value}, "https://api.example.com"
    )
    assert url == f"https://api.example.com/items/{quote(value, safe='')}/record"
    with pytest.raises(ValueError, match="dot segments"):
        director._build_url(
            "/items/{id}/record", {"id": f"{value}/../x"}, "https://api.example.com"
        )


async def test_path_value_cannot_reach_undeclared_route():
    """The ASGI backend decodes %2F before routing, as uvicorn does."""

    async def item(request: Request) -> JSONResponse:
        return JSONResponse({"route": "item", "id": request.path_params["id"]})

    async def admin(request: Request) -> JSONResponse:
        return JSONResponse({"route": "admin"})

    backend = Starlette(
        routes=[Route("/items/{id}", item), Route("/items/{id}/admin", admin)]
    )
    spec = {
        "openapi": "3.0.0",
        "info": {"title": "API", "version": "1"},
        "paths": {
            "/items/{id}": {
                "get": {
                    "operationId": "get_item",
                    "parameters": [
                        {
                            "name": "id",
                            "in": "path",
                            "required": True,
                            "schema": {"type": "string"},
                        }
                    ],
                    "responses": {"200": {"description": "OK"}},
                }
            }
        },
    }
    async with httpx.AsyncClient(
        transport=httpx.ASGITransport(app=backend), base_url="http://backend"
    ) as api:
        async with Client(FastMCP.from_openapi(spec, client=api)) as client:
            result = await client.call_tool("get_item", {"id": "a"})
            assert result.structured_content == {"route": "item", "id": "a"}
            with pytest.raises(ToolError, match="cannot contain slashes"):
                await client.call_tool("get_item", {"id": "a/admin"})

        opted_in = FastMCP.from_openapi(spec, client=api, allow_path_slashes=True)
        async with Client(opted_in) as client:
            result = await client.call_tool("get_item", {"id": "a/admin"})
            assert result.structured_content == {"route": "admin"}


async def test_path_value_is_checked_before_backend_request(tmp_path: Path):
    (tmp_path / "api" / "users").mkdir(parents=True)
    (tmp_path / "api" / "admin.txt").write_text("private-record")
    handler = partial(SimpleHTTPRequestHandler, directory=str(tmp_path))
    backend = ThreadingHTTPServer(("127.0.0.1", 0), handler)
    worker = Thread(target=backend.serve_forever, daemon=True)
    worker.start()
    spec = {
        "openapi": "3.0.0",
        "info": {"title": "API", "version": "1"},
        "paths": {
            "/api/users/{id}/admin.txt": {
                "get": {
                    "operationId": "get_record",
                    "parameters": [
                        {
                            "name": "id",
                            "in": "path",
                            "required": True,
                            "schema": {"type": "string"},
                        }
                    ],
                    "responses": {"200": {"description": "OK"}},
                }
            }
        },
    }
    try:
        async with httpx.AsyncClient(
            base_url=f"http://127.0.0.1:{backend.server_port}"
        ) as http:
            server = FastMCP.from_openapi(spec, client=http)
            async with Client(server) as client:
                with pytest.raises(ToolError, match="dot segments"):
                    await client.call_tool("get_record", {"id": ".."})
    finally:
        backend.shutdown()
        backend.server_close()
        worker.join()


def test_path_value_rejects_excessive_encoding_layers():
    value = "%" + "25" * 40 + "2e"
    with pytest.raises(ValueError, match="too many encoding layers"):
        RequestDirector(SchemaPath.from_dict({}))._build_url(
            "/items/{id}", {"id": value}, "https://api.example.com"
        )

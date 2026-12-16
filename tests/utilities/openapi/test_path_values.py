"""Path values remain data within an operation's declared route."""

from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Thread
from urllib.parse import quote

import httpx2
import pytest
from jsonschema_path import SchemaPath
from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import JSONResponse
from starlette.routing import Route

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError, ValidationError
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
    async with httpx2.AsyncClient(
        transport=httpx2.ASGITransport(app=backend), base_url="http://backend"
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
        async with httpx2.AsyncClient(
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


@pytest.mark.parametrize(
    "base_url",
    [
        "https://api.example.com",
        "https://api.example.com/",
        "https://api.example.com/v1",
        "https://api.example.com/v1/",
    ],
)
@pytest.mark.parametrize(
    "template,params,path",
    [
        ("/things:batchGet", {}, "/things:batchGet"),
        ("/{job}:cancel", {"job": "abc123"}, "/abc123:cancel"),
        ("/jobs/{job}:cancel", {"job": "abc123"}, "/jobs/abc123:cancel"),
        ("/v1/things:search", {}, "/v1/things:search"),
        ("things", {}, "/things"),
    ],
)
def test_path_keeps_leading_segment_with_colon(
    base_url: str, template: str, params: dict[str, str], path: str
):
    url = RequestDirector(SchemaPath.from_dict({}))._build_url(
        template, params, base_url
    )
    assert url == base_url.rstrip("/") + path


async def test_colon_path_segment_reaches_http_endpoint():
    spec = {
        "openapi": "3.1.0",
        "info": {"title": "API", "version": "1"},
        "paths": {
            "/{job}:cancel": {
                "post": {
                    "operationId": "cancel_job",
                    "parameters": [
                        {
                            "name": "job",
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
    requests: list[httpx2.Request] = []

    def capture(request: httpx2.Request) -> httpx2.Response:
        requests.append(request)
        return httpx2.Response(200, json={"ok": True})

    async with httpx2.AsyncClient(
        base_url="https://api.example.com/v1",
        transport=httpx2.MockTransport(capture),
    ) as http:
        server = FastMCP.from_openapi(openapi_spec=spec, client=http)
        async with Client(server) as client:
            await client.call_tool("cancel_job", {"job": "abc123"})

    assert [str(request.url) for request in requests] == [
        "https://api.example.com/v1/abc123:cancel"
    ]


def test_path_template_requires_every_parameter_value():
    director = RequestDirector(SchemaPath.from_dict({}))
    with pytest.raises(
        ValueError, match=r"Missing required path parameters: \{'org', 'repo'\}"
    ):
        director._build_url("/orgs/{org}/repos/{repo}/{org}", {}, "https://x.test")
    with pytest.raises(
        ValueError, match=r"Missing required path parameters: \{'repo'\}"
    ):
        director._build_url(
            "/orgs/{org}/repos/{repo}", {"org": "acme"}, "https://x.test"
        )


@pytest.mark.parametrize("value,segment", [("", ""), (0, "0")])
def test_path_template_accepts_falsy_values(value: str | int, segment: str):
    url = RequestDirector(SchemaPath.from_dict({}))._build_url(
        "/items/{id}", {"id": value}, "https://x.test"
    )
    assert url == f"https://x.test/items/{segment}"


@pytest.mark.parametrize(
    "arguments,argument_name",
    [
        ({}, "user_id"),
        ({"user_id": None}, "user_id"),
        ({"user_id__path": None, "user_id__query": "x"}, "user_id__path"),
    ],
)
async def test_missing_path_parameter_is_a_validation_error(
    arguments: dict[str, str | None], argument_name: str
):
    spec = {
        "openapi": "3.1.0",
        "info": {"title": "API", "version": "1"},
        "paths": {
            "/users/{user_id}": {
                "delete": {
                    "operationId": "delete_user",
                    "parameters": [
                        {
                            "name": "user_id",
                            "in": "path",
                            "required": True,
                            "schema": {"type": "integer"},
                        },
                        *(
                            [
                                {
                                    "name": "user_id",
                                    "in": "query",
                                    "schema": {"type": "string"},
                                }
                            ]
                            if "user_id__query" in arguments
                            else []
                        ),
                    ],
                    "responses": {"200": {"description": "OK"}},
                }
            }
        },
    }
    requests: list[httpx2.Request] = []

    def capture(request: httpx2.Request) -> httpx2.Response:
        requests.append(request)
        return httpx2.Response(200, json={"ok": True})

    async with httpx2.AsyncClient(
        base_url="https://api.example.com", transport=httpx2.MockTransport(capture)
    ) as http:
        server = FastMCP.from_openapi(openapi_spec=spec, client=http)
        with pytest.raises(ValidationError) as exc_info:
            await server.call_tool("delete_user", arguments)
        async with Client(server) as client:
            with pytest.raises(
                ToolError, match=f"Missing required arguments: {argument_name}$"
            ):
                await client.call_tool("delete_user", arguments)

    assert str(exc_info.value) == f"Missing required arguments: {argument_name}"
    assert exc_info.value.__cause__ is None
    assert requests == []

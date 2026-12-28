"""Content-based path parameters retain their JSON representation on the wire."""

import json
from typing import Any
from urllib.parse import unquote

import httpx2
import pytest

from fastmcp import Client, FastMCP


def make_spec(version: str, content_type: str = "application/json") -> dict[str, Any]:
    return {
        "openapi": version,
        "info": {"title": "JSON path parameters", "version": "1"},
        "paths": {
            "/stock/{key}": {
                "get": {
                    "operationId": "lookup",
                    "parameters": [
                        {
                            "name": "key",
                            "in": "path",
                            "required": True,
                            "content": {content_type: {"schema": {}}},
                        }
                    ],
                    "responses": {"200": {"description": "OK"}},
                }
            }
        },
    }


async def capture_paths(
    spec: dict[str, Any], arguments: list[dict[str, Any]]
) -> list[str]:
    paths: list[str] = []

    def capture(request: httpx2.Request) -> httpx2.Response:
        paths.append(unquote(request.url.raw_path.decode()))
        return httpx2.Response(200, json={"ok": True})

    async with httpx2.AsyncClient(
        base_url="https://example.test",
        transport=httpx2.MockTransport(capture),
    ) as http:
        async with Client(
            FastMCP.from_openapi(openapi_spec=spec, client=http)
        ) as client:
            for args in arguments:
                await client.call_tool("lookup", args)
    return paths


@pytest.mark.parametrize("version", ["3.0.3", "3.1.0"])
@pytest.mark.parametrize(
    "value",
    [
        "42",
        [2, 3],
        {"zone": "A", "bin": 3},
        "é & =?",
        "..",
        True,
        42,
    ],
)
async def test_json_path_is_one_encoded_value(version: str, value: Any) -> None:
    paths = await capture_paths(make_spec(version), [{"key": value}])
    assert paths[0].startswith("/stock/")
    decoded = json.loads(paths[0].removeprefix("/stock/"))
    assert decoded == value
    assert type(decoded) is type(value)


@pytest.mark.parametrize(
    "content_type", ["application/problem+json", "application/json; charset=utf-8"]
)
async def test_json_media_types(content_type: str) -> None:
    paths = await capture_paths(make_spec("3.1.0", content_type), [{"key": {"q": 1}}])
    assert json.loads(paths[0].removeprefix("/stock/")) == {"q": 1}


async def test_plain_text_content_is_unchanged() -> None:
    paths = await capture_paths(make_spec("3.1.0", "text/plain"), [{"key": "42"}])
    assert paths[0] == "/stock/42"


async def test_schema_path_parameter_is_unchanged() -> None:
    spec = make_spec("3.1.0")
    parameter = spec["paths"]["/stock/{key}"]["get"]["parameters"][0]
    del parameter["content"]
    parameter["schema"] = {"type": "string"}
    paths = await capture_paths(spec, [{"key": "42"}])
    assert paths[0] == "/stock/42"

"""Every JSON representation declared for a success response must be accepted."""

from typing import Any

import httpx2
import pytest

from fastmcp import Client, FastMCP

LOCATION_SCHEMA = {
    "type": "object",
    "properties": {"lat": {"type": "number"}, "lon": {"type": "number"}},
    "required": ["lat", "lon"],
}
POINT_SCHEMA = {
    "type": "object",
    "properties": {
        "type": {"const": "Point"},
        "coordinates": {"type": "array", "items": {"type": "number"}},
    },
    "required": ["type", "coordinates"],
}


@pytest.mark.parametrize("status_code", ["200", "202"])
@pytest.mark.parametrize(
    ("media_type", "payload"),
    [
        ("application/json", {"lat": 22.3, "lon": 114.2}),
        ("application/geo+json", {"type": "Point", "coordinates": [114.2, 22.3]}),
    ],
)
async def test_every_json_media_type_reaches_client(
    status_code: str, media_type: str, payload: dict[str, Any]
) -> None:
    content = {
        "application/json": {"schema": {"$ref": "#/components/schemas/Location"}},
        "application/geo+json": {"schema": {"$ref": "#/components/schemas/Point"}},
    }
    responses: dict[str, Any] = {status_code: {"description": "OK", "content": content}}
    if status_code != "200":
        # The two representations belong to an alternate success response.
        responses["200"] = {
            "description": "OK",
            "content": {"application/json": content["application/json"]},
        }
    spec = {
        "openapi": "3.1.0",
        "info": {"title": "Locations", "version": "1.0"},
        "paths": {
            "/location": {"get": {"operationId": "location", "responses": responses}}
        },
        "components": {"schemas": {"Location": LOCATION_SCHEMA, "Point": POINT_SCHEMA}},
    }

    def respond(request: httpx2.Request) -> httpx2.Response:
        return httpx2.Response(
            int(status_code), json=payload, headers={"content-type": media_type}
        )

    async with httpx2.AsyncClient(
        base_url="https://locations.example.test",
        transport=httpx2.MockTransport(respond),
    ) as upstream:
        server = FastMCP.from_openapi(openapi_spec=spec, client=upstream)
        async with Client(server) as client:
            result = await client.call_tool("location", {})

    assert result.structured_content == payload


async def test_disabled_validation_keeps_wrapping_with_schema_less_media_type() -> None:
    content = {
        "application/json": {"schema": {"type": "array", "items": {"type": "string"}}},
        "application/geo+json": {},
    }
    spec = {
        "openapi": "3.1.0",
        "info": {"title": "Locations", "version": "1.0"},
        "paths": {
            "/location": {
                "get": {
                    "operationId": "location",
                    "responses": {"200": {"description": "OK", "content": content}},
                }
            }
        },
    }

    def respond(request: httpx2.Request) -> httpx2.Response:
        return httpx2.Response(200, json=["harbour"])

    async with httpx2.AsyncClient(
        base_url="https://locations.example.test",
        transport=httpx2.MockTransport(respond),
    ) as upstream:
        server = FastMCP.from_openapi(
            openapi_spec=spec, client=upstream, validate_output=False
        )
        async with Client(server) as client:
            tools = await client.list_tools()
            result = await client.call_tool("location", {})

    assert tools[0].output_schema is not None
    assert result.structured_content == {"result": ["harbour"]}
    assert result.data == ["harbour"]

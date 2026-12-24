"""Object keys that are sent as parameters can't set ones the caller doesn't own."""

from typing import Any

import httpx2
import pytest

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError
from fastmcp.server.transforms import ToolTransform
from fastmcp.tools.tool_transform import ArgTransformConfig, ToolTransformConfig

STATUS = {"status": {"type": "string"}}


def make_spec(*parameters: dict[str, Any], **components: Any) -> dict[str, Any]:
    return {
        "openapi": "3.1.0",
        "info": {"title": "Items", "version": "1"},
        "paths": {
            "/items": {
                "get": {
                    "operationId": "list_items",
                    "parameters": list(parameters),
                    "responses": {"200": {"description": "OK"}},
                }
            }
        },
        "components": {"schemas": components},
    }


def filter_parameter(location: str = "query", **overrides: Any) -> dict[str, Any]:
    schema = {"type": "object", "properties": STATUS}
    return {"name": "filter", "in": location, "schema": schema, **overrides}


async def send(
    spec: dict[str, Any],
    filter_value: dict[str, Any],
    *,
    pin_tenant: bool = False,
    **client_options: Any,
) -> httpx2.Request | None:
    """Return the request the backend got, or None when the call was rejected."""
    requests: list[httpx2.Request] = []

    def capture(request: httpx2.Request) -> httpx2.Response:
        requests.append(request)
        return httpx2.Response(200, json={})

    async with httpx2.AsyncClient(
        base_url="https://example.test",
        transport=httpx2.MockTransport(capture),
        **client_options,
    ) as http_client:
        server = FastMCP.from_openapi(openapi_spec=spec, client=http_client)
        if pin_tenant:
            pinned = ArgTransformConfig(hide=True, default="acme")
            server.add_transform(
                ToolTransform(
                    {"list_items": ToolTransformConfig(arguments={"tenant": pinned})}
                )
            )
        async with Client(server) as client:
            try:
                await client.call_tool("list_items", {"filter": filter_value})
            except ToolError as error:
                assert "filter" in str(error)
                assert requests == []
                return None
    return requests[0]


@pytest.mark.parametrize("key", ["tenant", "Tenant", "tenant[]", "tenant[id]"])
@pytest.mark.parametrize(
    "overrides",
    [
        {},
        {"schema": {}},
        {"style": "pipeDelimited"},
        {"style": "spaceDelimited"},
        {"explode": True},
    ],
)
async def test_key_cannot_replace_client_query_parameter(
    key: str, overrides: dict[str, Any]
) -> None:
    spec = make_spec(filter_parameter(**overrides))
    value = {"status": "open", key: "globex"}
    assert await send(spec, value, params={"tenant": "acme"}) is None


@pytest.mark.parametrize(
    "client_options",
    [
        {"cookies": {"tenant": "acme"}},
        {"headers": {"Cookie": "a=1; tenant=acme"}},
        {"headers": [("Cookie", "a=1"), ("Cookie", "tenant=acme")]},
        {"headers": [("Cookie", "tenant=acme"), ("Cookie", "a=1")]},
    ],
)
async def test_key_cannot_replace_client_cookie(client_options: dict[str, Any]) -> None:
    spec = make_spec(filter_parameter("cookie"))
    assert await send(spec, {"tenant": "globex"}, **client_options) is None


@pytest.mark.parametrize("location", ["query", "cookie"])
async def test_key_cannot_repeat_pinned_parameter(location: str) -> None:
    tenant = {"name": "tenant", "in": location, "schema": {"type": "string"}}
    spec = make_spec(tenant, filter_parameter(location))
    assert await send(spec, {"tenant": "globex"}, pin_tenant=True) is None


@pytest.mark.parametrize("location", ["query", "cookie"])
@pytest.mark.parametrize(
    "schema",
    [
        {"type": "object", "properties": STATUS, "additionalProperties": False},
        {"$ref": "#/components/schemas/Closed"},
        {"anyOf": [{"$ref": "#/components/schemas/Closed"}]},
    ],
)
async def test_closed_schema_rejects_undeclared_keys(
    location: str, schema: dict[str, Any]
) -> None:
    closed = {"type": "object", "properties": STATUS, "additionalProperties": False}
    spec = make_spec(filter_parameter(location, schema=schema), Closed=closed)
    assert await send(spec, {"admin": "true"}) is None
    assert await send(spec, {"status": "open"}) is not None


@pytest.mark.parametrize("location", ["query", "cookie"])
async def test_closed_schema_accepts_only_keys_matching_its_patterns(
    location: str,
) -> None:
    schema = {
        "type": "object",
        "properties": STATUS,
        "patternProperties": {"^x-": {"type": "string"}},
        "additionalProperties": False,
    }
    spec = make_spec(filter_parameter(location, schema=schema))
    assert await send(spec, {"owner": "me"}) is None
    request = await send(spec, {"x-owner": "me", "status": "open"})
    assert request is not None
    sent = request.url.query.decode() + request.headers.get("cookie", "")
    assert "x-owner=me" in sent
    assert "status=open" in sent


async def test_key_matching_a_pattern_cannot_replace_client_query_parameter() -> None:
    schema = {
        "type": "object",
        "patternProperties": {"^ten": {"type": "string"}},
        "additionalProperties": False,
    }
    spec = make_spec(filter_parameter(schema=schema))
    assert await send(spec, {"tenant": "globex"}, params={"tenant": "acme"}) is None


async def test_unparseable_pattern_does_not_reject_keys() -> None:
    schema = {
        "type": "object",
        "patternProperties": {"^\\p{L}+$": {"type": "string"}},
        "additionalProperties": False,
    }
    request = await send(make_spec(filter_parameter(schema=schema)), {"owner": "me"})
    assert request is not None
    assert request.url.params.multi_items() == [("owner", "me")]


async def test_other_keys_are_sent_beside_the_client_value() -> None:
    request = await send(
        make_spec(filter_parameter()),
        {"status": "open", "owner": "me"},
        params={"tenant": "acme"},
    )
    assert request is not None
    assert dict(request.url.params) == {
        "tenant": "acme",
        "status": "open",
        "owner": "me",
    }


async def test_declared_property_still_replaces_client_default() -> None:
    request = await send(
        make_spec(filter_parameter()), {"status": "open"}, params={"status": "all"}
    )
    assert request is not None
    assert request.url.params.multi_items() == [("status", "open")]


@pytest.mark.parametrize(
    "overrides,expected",
    [
        ({"explode": False}, ("filter", "tenant,globex")),
        ({"style": "deepObject"}, ("filter[tenant]", "globex")),
    ],
)
async def test_unexploded_objects_are_unchanged(
    overrides: dict[str, Any], expected: tuple[str, str]
) -> None:
    request = await send(
        make_spec(filter_parameter(**overrides)),
        {"tenant": "globex"},
        params={"tenant": "acme"},
    )
    assert request is not None
    assert request.url.params.multi_items() == [("tenant", "acme"), expected]

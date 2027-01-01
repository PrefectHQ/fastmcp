"""Strict input validation enforces nested OpenAPI request-body schemas.

With ``strict_input_validation=True``, an OpenAPI-generated tool must reject
calls whose arguments violate the advertised schema *inside* nested objects
(wrong types, extra keys under ``additionalProperties: false``, missing
required properties), not just undeclared top-level arguments. Without this,
invalid values reach the HTTP transport verbatim.
"""

import json
from typing import Any

import httpx2
import pytest

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError

BASE_URL = "https://api.example.com"

NESTED_SCHEMA = {
    "type": "object",
    "properties": {
        "options": {
            "type": "object",
            "properties": {"level": {"type": "integer"}},
            "required": ["level"],
            "additionalProperties": False,
        }
    },
    "required": ["options"],
}

REF_SCHEMA = {
    "type": "object",
    "properties": {"payload": {"$ref": "#/components/schemas/Item"}},
    "required": ["payload"],
}


def _spec(body_schema: dict[str, Any]) -> dict[str, Any]:
    return {
        "openapi": "3.1.0",
        "info": {"title": "Fixture", "version": "1"},
        "paths": {
            "/run": {
                "post": {
                    "operationId": "submit",
                    "requestBody": {
                        "required": True,
                        "content": {"application/json": {"schema": body_schema}},
                    },
                    "responses": {"200": {"description": "ok"}},
                }
            }
        },
    }


def _spec_with_components(body_schema: dict[str, Any]) -> dict[str, Any]:
    spec = _spec(body_schema)
    spec["components"] = {
        "schemas": {
            "Item": {
                "type": "object",
                "properties": {"count": {"type": "integer"}},
                "required": ["count"],
                "additionalProperties": False,
            }
        }
    }
    return spec


def _upstream_client(requests: list[httpx2.Request]) -> httpx2.AsyncClient:
    def capture(request: httpx2.Request) -> httpx2.Response:
        requests.append(request)
        return httpx2.Response(200, json={"ok": True})

    return httpx2.AsyncClient(
        base_url=BASE_URL, transport=httpx2.MockTransport(capture)
    )


async def _call_tool(
    spec: dict[str, Any], arguments: dict[str, Any], *, strict: bool
) -> list[httpx2.Request]:
    requests: list[httpx2.Request] = []
    async with _upstream_client(requests) as http_client:
        server = FastMCP.from_openapi(
            openapi_spec=spec, client=http_client, strict_input_validation=strict
        )
        async with Client(server) as client:
            await client.call_tool("submit", arguments)
    return requests


@pytest.mark.parametrize(
    ("arguments", "label"),
    [
        pytest.param({"options": {"level": "one", "extra": 1}}, "type", id="type"),
        pytest.param(
            {"options": {"level": 1, "extra": 1}},
            "additional-properties",
            id="additional-properties",
        ),
        pytest.param({"options": {}}, "missing-required", id="missing-required"),
        pytest.param({"options": None}, "null", id="null"),
    ],
)
async def test_strict_validation_rejects_nested_violations(
    arguments: dict[str, Any], label: str
) -> None:
    requests = []
    with pytest.raises(ToolError, match="does not match its schema"):
        async with _upstream_client(requests) as http_client:
            server = FastMCP.from_openapi(
                openapi_spec=_spec(NESTED_SCHEMA),
                client=http_client,
                strict_input_validation=True,
            )
            async with Client(server) as client:
                await client.call_tool("submit", arguments)
    assert requests == [], f"{label} violation was dispatched to the transport"


async def test_strict_validation_accepts_valid_nested_body() -> None:
    requests = await _call_tool(
        _spec(NESTED_SCHEMA), {"options": {"level": 3}}, strict=True
    )
    assert [json.loads(r.content) for r in requests] == [{"options": {"level": 3}}]


async def test_strict_validation_checks_nested_properties_with_extra_body_fields() -> (
    None
):
    schema = {**NESTED_SCHEMA, "additionalProperties": True}
    requests = []
    with pytest.raises(ToolError, match="does not match its schema"):
        async with _upstream_client(requests) as http_client:
            server = FastMCP.from_openapi(
                openapi_spec=_spec(schema),
                client=http_client,
                strict_input_validation=True,
            )
            async with Client(server) as client:
                await client.call_tool(
                    "submit", {"options": {"level": "one"}, "extra": "kept"}
                )
    assert requests == []


async def test_strict_validation_dispatches_extra_body_fields() -> None:
    schema = {**NESTED_SCHEMA, "additionalProperties": True}
    arguments = {"options": {"level": 3}, "extra": "kept"}
    requests = await _call_tool(_spec(schema), arguments, strict=True)
    assert [json.loads(r.content) for r in requests] == [arguments]


@pytest.mark.parametrize("amount", [0.29, 0.58, 1.15])
async def test_strict_validation_accepts_decimal_multiple_of(amount: float) -> None:
    schema = {
        "type": "object",
        "properties": {"amount": {"type": "number", "multipleOf": 0.01}},
    }
    requests = await _call_tool(_spec(schema), {"amount": amount}, strict=True)
    assert [json.loads(r.content) for r in requests] == [{"amount": amount}]


async def test_strict_validation_rejects_value_not_decimal_multiple() -> None:
    schema = {
        "type": "object",
        "properties": {"amount": {"type": "number", "multipleOf": 0.01}},
    }
    requests = []
    with pytest.raises(ToolError, match="does not match its schema"):
        async with _upstream_client(requests) as http_client:
            server = FastMCP.from_openapi(
                openapi_spec=_spec(schema),
                client=http_client,
                strict_input_validation=True,
            )
            async with Client(server) as client:
                await client.call_tool("submit", {"amount": 0.291})
    assert requests == []


async def test_lax_validation_still_dispatches_invalid_nested_values() -> None:
    requests = await _call_tool(
        _spec(NESTED_SCHEMA),
        {"options": {"level": "one", "extra": 1}},
        strict=False,
    )
    assert [json.loads(r.content) for r in requests] == [
        {"options": {"level": "one", "extra": 1}}
    ]


async def test_strict_validation_rejects_nested_violation_behind_ref() -> None:
    requests = []
    with pytest.raises(ToolError, match="does not match its schema"):
        async with _upstream_client(requests) as http_client:
            server = FastMCP.from_openapi(
                openapi_spec=_spec_with_components(REF_SCHEMA),
                client=http_client,
                strict_input_validation=True,
            )
            async with Client(server) as client:
                await client.call_tool("submit", {"payload": {"count": "one"}})
    assert requests == []


async def test_strict_validation_accepts_valid_nested_body_behind_ref() -> None:
    requests = await _call_tool(
        _spec_with_components(REF_SCHEMA), {"payload": {"count": 1}}, strict=True
    )
    assert [json.loads(r.content) for r in requests] == [{"payload": {"count": 1}}]


ID_SCHEMA = {
    "type": "object",
    "properties": {
        "options": {
            "$id": "https://schemas.example.com/options",
            "$defs": {"Level": {"type": "integer", "minimum": 1}},
            "type": "object",
            "properties": {"level": {"$ref": "#/$defs/Level"}},
            "required": ["level"],
            "additionalProperties": False,
        }
    },
    "required": ["options"],
}


async def test_strict_validation_accepts_property_schema_with_own_id() -> None:
    """A property schema carrying its own ``$id`` and ``$defs`` is its own
    schema resource: refs inside it must resolve in the subschema scope, not
    against the tool schema root."""
    requests = await _call_tool(
        _spec(ID_SCHEMA), {"options": {"level": 3}}, strict=True
    )
    assert [json.loads(r.content) for r in requests] == [{"options": {"level": 3}}]


def _spec_with_decimal_component() -> dict[str, Any]:
    spec = _spec(REF_SCHEMA)
    spec["components"] = {
        "schemas": {
            "Item": {
                "$id": "https://schemas.example.com/item",
                "$schema": "https://json-schema.org/draft/2020-12/schema",
                "type": "object",
                "properties": {"amount": {"type": "number", "multipleOf": 0.01}},
                "required": ["amount"],
                "additionalProperties": False,
            }
        }
    }
    return spec


@pytest.mark.parametrize("amount", [0.29, 0.58, 1.15])
async def test_strict_validation_accepts_decimal_multiple_in_draft_component(
    amount: float,
) -> None:
    requests = await _call_tool(
        _spec_with_decimal_component(), {"payload": {"amount": amount}}, strict=True
    )
    assert [json.loads(r.content) for r in requests] == [
        {"payload": {"amount": amount}}
    ]


async def test_strict_validation_rejects_non_multiple_in_draft_component() -> None:
    requests = []
    with pytest.raises(ToolError, match="does not match its schema"):
        async with _upstream_client(requests) as http_client:
            server = FastMCP.from_openapi(
                openapi_spec=_spec_with_decimal_component(),
                client=http_client,
                strict_input_validation=True,
            )
            async with Client(server) as client:
                await client.call_tool("submit", {"payload": {"amount": 0.291}})
    assert requests == []

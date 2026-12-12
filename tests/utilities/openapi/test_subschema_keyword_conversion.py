"""OpenAPI-to-JSON-Schema conversion recurses into applicator subschema keywords."""

from typing import Any

import httpx2
import pytest
from jsonschema import Draft202012Validator

from fastmcp import Client, FastMCP
from fastmcp.utilities.openapi.json_schema_converter import (
    convert_openapi_schema_to_json_schema,
)


@pytest.mark.parametrize(
    "keyword",
    [
        "contains",
        "contentSchema",
        "propertyNames",
        "unevaluatedItems",
        "unevaluatedProperties",
        "if",
        "then",
        "else",
        "not",
    ],
)
def test_single_subschema_keywords_are_converted(keyword: str) -> None:
    schema: dict[str, Any] = {
        keyword: {
            "type": "integer",
            "minimum": 0,
            "exclusiveMinimum": True,
            "nullable": True,
            "example": 1,
            "xml": {"name": "item"},
        }
    }

    result = convert_openapi_schema_to_json_schema(schema, "3.0.3")

    assert result == {
        keyword: {
            "type": ["integer", "null"],
            "exclusiveMinimum": 0,
            "example": 1,
        }
    }
    Draft202012Validator.check_schema(result)


@pytest.mark.parametrize("keyword", ["patternProperties", "dependentSchemas"])
def test_map_subschema_keywords_are_converted(keyword: str) -> None:
    schema: dict[str, Any] = {
        "type": "object",
        keyword: {
            "entry": {
                "type": "object",
                "properties": {
                    "id": {"type": "string", "readOnly": True},
                    "score": {
                        "type": "number",
                        "maximum": 100,
                        "exclusiveMaximum": True,
                        "nullable": True,
                    },
                },
                "required": ["id", "score"],
            }
        },
    }

    result = convert_openapi_schema_to_json_schema(
        schema,
        "3.0.3",
        remove_read_only=True,
    )

    assert result[keyword]["entry"] == {
        "type": "object",
        "properties": {
            "score": {
                "type": ["number", "null"],
                "exclusiveMaximum": 100,
            }
        },
        "required": ["score"],
    }
    Draft202012Validator.check_schema(result)


def test_prefix_items_subschemas_are_converted() -> None:
    schema: dict[str, Any] = {
        "type": "array",
        "prefixItems": [
            True,
            {
                "oneOf": [
                    {"type": "string", "nullable": True},
                    {"type": "integer", "minimum": 1, "exclusiveMinimum": True},
                ]
            },
            False,
        ],
    }

    result = convert_openapi_schema_to_json_schema(schema, "3.0.3")

    assert result["prefixItems"] == [
        True,
        {
            "anyOf": [
                {"type": ["string", "null"]},
                {"type": "integer", "exclusiveMinimum": 1},
            ]
        },
        False,
    ]
    Draft202012Validator.check_schema(result)


def test_boolean_subschemas_and_keyword_named_properties_are_preserved() -> None:
    schema: dict[str, Any] = {
        "type": "object",
        "properties": {
            "if": {"type": "string", "nullable": True},
            "patternProperties": {
                "type": "integer",
                "minimum": 0,
                "exclusiveMinimum": True,
            },
        },
        "additionalProperties": False,
        "unevaluatedProperties": False,
    }

    result = convert_openapi_schema_to_json_schema(schema, "3.0.3")

    assert result == {
        "type": "object",
        "properties": {
            "if": {"type": ["string", "null"]},
            "patternProperties": {"type": "integer", "exclusiveMinimum": 0},
        },
        "additionalProperties": False,
        "unevaluatedProperties": False,
    }
    Draft202012Validator.check_schema(result)


def test_unchanged_applicator_subschemas_return_same_object() -> None:
    schema: dict[str, Any] = {
        "type": "object",
        "patternProperties": {"^[a-z]+$": {"type": "string"}},
        "dependentSchemas": {"kind": {"required": ["kind"]}},
        "if": {"properties": {"kind": {"const": "a"}}},
        "then": {"required": ["kind"]},
        "additionalProperties": False,
    }

    assert convert_openapi_schema_to_json_schema(schema, "3.0.3") is schema


async def test_from_openapi_tool_with_pattern_properties_and_conditionals() -> None:
    metrics_schema: dict[str, Any] = {
        "type": "object",
        "properties": {"mode": {"type": "string"}},
        "patternProperties": {
            "^metric_": {
                "type": "integer",
                "minimum": 0,
                "exclusiveMinimum": True,
                "nullable": True,
            }
        },
        "if": {"properties": {"mode": {"const": "strict"}}},
        "then": {
            "properties": {
                "cap": {
                    "type": "integer",
                    "maximum": 10,
                    "exclusiveMaximum": True,
                }
            }
        },
    }
    spec: dict[str, Any] = {
        "openapi": "3.0.3",
        "info": {"title": "Metrics", "version": "1.0.0"},
        "paths": {
            "/metrics": {
                "post": {
                    "operationId": "record_metrics",
                    "requestBody": {
                        "required": True,
                        "content": {
                            "application/json": {
                                "schema": {
                                    "type": "object",
                                    "properties": {"payload": metrics_schema},
                                    "required": ["payload"],
                                }
                            }
                        },
                    },
                    "responses": {
                        "200": {
                            "description": "OK",
                            "content": {"application/json": {"schema": metrics_schema}},
                        }
                    },
                }
            }
        },
    }

    def handler(request: httpx2.Request) -> httpx2.Response:
        return httpx2.Response(
            200, json={"mode": "strict", "metric_latency": 5, "metric_dropped": None}
        )

    http = httpx2.AsyncClient(
        base_url="http://test", transport=httpx2.MockTransport(handler)
    )
    async with Client(FastMCP.from_openapi(openapi_spec=spec, client=http)) as client:
        (tool,) = await client.list_tools()
        Draft202012Validator.check_schema(tool.input_schema)
        assert tool.output_schema is not None
        Draft202012Validator.check_schema(tool.output_schema)

        payload_schema = tool.input_schema["properties"]["payload"]
        assert payload_schema["patternProperties"]["^metric_"] == {
            "type": ["integer", "null"],
            "exclusiveMinimum": 0,
        }
        assert payload_schema["then"]["properties"]["cap"] == {
            "type": "integer",
            "exclusiveMaximum": 10,
        }

        result = await client.call_tool(
            "record_metrics",
            {
                "payload": {
                    "mode": "strict",
                    "metric_latency": 5,
                    "metric_dropped": None,
                }
            },
        )
        assert result.structured_content == {
            "mode": "strict",
            "metric_latency": 5,
            "metric_dropped": None,
        }

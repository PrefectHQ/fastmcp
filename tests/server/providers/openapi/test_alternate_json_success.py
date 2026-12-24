"""Successful JSON responses must be accepted for every advertised status."""

from copy import deepcopy
from dataclasses import asdict, is_dataclass
from typing import Any

import httpx2
import pytest
from jsonschema import Draft202012Validator

from fastmcp import Client, FastMCP
from fastmcp.utilities.openapi import parse_openapi_to_http_routes
from fastmcp.utilities.openapi.schemas import extract_output_schema_from_responses

READY_SCHEMA = {
    "type": "object",
    "properties": {"report_id": {"type": "integer"}},
    "required": ["report_id"],
}
QUEUED_SCHEMA = {
    "type": "object",
    "properties": {"job_id": {"type": "string"}},
    "required": ["job_id"],
}


def response(schema: dict[str, Any]) -> dict[str, Any]:
    return {"description": "OK", "content": {"application/json": {"schema": schema}}}


def spec_for(responses: dict[str, Any], version: str = "3.1.0") -> dict[str, Any]:
    return {
        "openapi": version,
        "info": {"title": "Report generation", "version": "1.0"},
        "paths": {
            "/reports": {
                "post": {
                    "operationId": "generate_report",
                    "responses": responses,
                }
            }
        },
    }


async def call_report(
    spec: dict[str, Any],
    status_code: int,
    payload: Any,
    *,
    validate_output: bool = True,
    media_type: str = "application/json",
):
    calls = 0

    def respond(request: httpx2.Request) -> httpx2.Response:
        nonlocal calls
        calls += 1
        headers = {"content-type": media_type}
        if payload is None:
            # httpx2 sends an empty body for json=None.
            return httpx2.Response(status_code, content=b"null", headers=headers)
        return httpx2.Response(status_code, json=payload, headers=headers)

    async with httpx2.AsyncClient(
        base_url="https://reports.example.test", transport=httpx2.MockTransport(respond)
    ) as upstream:
        server = FastMCP.from_openapi(
            openapi_spec=spec, client=upstream, validate_output=validate_output
        )
        async with Client(server) as client:
            (tool,) = await client.list_tools()
            try:
                result = await client.call_tool("generate_report", {})
            finally:
                assert calls == 1
    return tool, result


@pytest.mark.parametrize("version", ["3.0.3", "3.1.0"])
@pytest.mark.parametrize("status_code", [200, 202])
@pytest.mark.parametrize("references", [False, True])
@pytest.mark.parametrize("reverse", [False, True])
async def test_alternate_json_success_reaches_client(
    version: str, status_code: int, references: bool, reverse: bool
) -> None:
    schemas = {"Ready": READY_SCHEMA, "Queued": QUEUED_SCHEMA}
    responses = {
        code: response(
            {"$ref": f"#/components/schemas/{name}"} if references else schemas[name]
        )
        for code, name in [("200", "Ready"), ("202", "Queued")]
    }
    if reverse:
        responses = dict(reversed(list(responses.items())))
    spec = spec_for(responses, version)
    spec["components"] = {"schemas": schemas}
    expected = {"report_id": 42} if status_code == 200 else {"job_id": "job-42"}
    tool, result = await call_report(spec, status_code, expected)

    assert tool.output_schema is not None
    assert tool.output_schema["type"] == "object"
    assert result.is_error is False
    assert result.structured_content == expected
    # Each declared response still hydrates to its own dataclass.
    assert is_dataclass(result.data)
    assert asdict(result.data) == expected
    if status_code == 200:
        assert result.data.report_id == 42
    else:
        assert result.data.job_id == "job-42"


@pytest.mark.parametrize("version", ["3.0.3", "3.1.0"])
@pytest.mark.parametrize("status_code", [200, 202])
async def test_alternate_json_media_type_reaches_client(
    version: str, status_code: int
) -> None:
    media_type = "application/vnd.reports.job+json"
    responses = {"200": response(READY_SCHEMA), "202": response(READY_SCHEMA)}
    responses[str(status_code)]["content"][media_type] = {
        "schema": {"$ref": "#/components/schemas/Queued"}
    }
    spec = spec_for(responses, version)
    spec["components"] = {"schemas": {"Queued": QUEUED_SCHEMA}}
    job = {"job_id": "job-42"}

    tool, result = await call_report(spec, status_code, job, media_type=media_type)

    assert result.structured_content == job
    assert result.data.job_id == "job-42"
    assert tool.output_schema is not None
    validator = Draft202012Validator(tool.output_schema)
    assert validator.is_valid({"report_id": 42})
    assert not validator.is_valid({"job_id": 42})


async def test_extra_media_type_preserves_other_status_result_type() -> None:
    ready = response(READY_SCHEMA)
    ready["content"]["application/vnd.reports+json"] = {"schema": {"type": "object"}}
    spec = spec_for({"200": ready, "202": response(QUEUED_SCHEMA)})

    _, result = await call_report(spec, 202, {"job_id": "job-42"})

    assert result.data.job_id == "job-42"


@pytest.mark.parametrize("validate_output", [True, False])
async def test_preferred_json_media_type_still_controls_wrapping(
    validate_output: bool,
) -> None:
    media_type = "application/vnd.reports.job+json"
    content = {
        media_type: {"schema": QUEUED_SCHEMA},
        "application/json": {"schema": {"type": "integer"}},
    }
    spec = spec_for({"200": {"description": "OK", "content": content}})
    job = {"job_id": "job-42"}

    _, result = await call_report(
        spec, 200, job, media_type=media_type, validate_output=validate_output
    )

    assert result.structured_content == {"result": job}
    data = asdict(result.data) if is_dataclass(result.data) else result.data
    assert data == job


@pytest.mark.parametrize(
    "schema,value",
    [
        ({"type": "string"}, "job-42"),
        ({"type": "integer"}, 42),
        ({"type": "array", "items": {"type": "integer"}}, [41, 42]),
    ],
)
@pytest.mark.parametrize("status_code", [200, 202])
@pytest.mark.parametrize("primary_object", [False, True])
async def test_mixed_object_and_non_object_successes(
    schema: dict[str, Any], value: Any, status_code: int, primary_object: bool
) -> None:
    schemas = (READY_SCHEMA, schema) if primary_object else (schema, READY_SCHEMA)
    spec = spec_for({code: response(s) for code, s in zip(("200", "202"), schemas)})
    is_object = (status_code == 200) == primary_object
    expected = {"report_id": 42} if is_object else value
    tool, result = await call_report(spec, status_code, expected)

    assert tool.output_schema is not None
    assert bool(tool.output_schema.get("x-fastmcp-wrap-result")) is not primary_object
    structured = expected if primary_object and is_object else {"result": expected}
    assert result.structured_content == structured
    data = asdict(result.data) if is_dataclass(result.data) else result.data
    assert data == (structured if primary_object else expected)


@pytest.mark.parametrize("payload", [{"job_id": "job-42"}, {"retry_in": 15}])
async def test_alternate_union_returns_each_object_directly(
    payload: dict[str, Any],
) -> None:
    # FastAPI emits an anyOf of references for a model like Queued | Delayed.
    alternate = {
        "anyOf": [
            {"$ref": "#/components/schemas/Queued"},
            {"$ref": "#/components/schemas/Delayed"},
        ]
    }
    spec = spec_for({"200": response(READY_SCHEMA), "202": response(alternate)})
    spec["components"] = {
        "schemas": {
            "Queued": QUEUED_SCHEMA,
            "Delayed": {
                "type": "object",
                "properties": {"retry_in": {"type": "integer"}},
                "required": ["retry_in"],
            },
        }
    }

    _, result = await call_report(spec, 202, payload)

    assert result.structured_content == payload
    assert is_dataclass(result.data)
    assert asdict(result.data) == payload


async def test_mixed_alternate_wraps_only_non_objects() -> None:
    alternate = {"anyOf": [QUEUED_SCHEMA, {"type": "array", "items": QUEUED_SCHEMA}]}
    spec = spec_for({"200": response(READY_SCHEMA), "202": response(alternate)})
    job = {"job_id": "job-42"}

    tool, result = await call_report(spec, 202, [job])

    assert result.structured_content == {"result": [job]}
    assert result.data.result[0].job_id == "job-42"
    assert tool.output_schema is not None
    validator = Draft202012Validator(tool.output_schema)
    assert validator.is_valid(job)
    assert not validator.is_valid({"job_id": 42})
    assert not validator.is_valid({"result": job})


async def test_nullable_alternate_wraps_only_null() -> None:
    alternate = {**QUEUED_SCHEMA, "type": ["object", "null"]}
    spec = spec_for({"200": response(READY_SCHEMA), "202": response(alternate)})
    job = {"job_id": "job-42"}

    _, queued = await call_report(spec, 202, job)
    _, empty = await call_report(spec, 202, None)

    assert queued.structured_content == job
    assert empty.structured_content == {"result": None}


async def test_overlapping_json_success_schemas_accept_a_shared_result() -> None:
    spec = spec_for({"200": response(READY_SCHEMA), "202": response(QUEUED_SCHEMA)})
    expected = {"report_id": 42, "job_id": "job-42"}
    _, result = await call_report(spec, 202, expected)
    assert result.structured_content == expected


@pytest.mark.parametrize("other_status", ["400", "500", "default"])
async def test_error_response_schema_does_not_widen_success_output(
    other_status: str,
) -> None:
    spec = spec_for(
        {
            "200": response(READY_SCHEMA),
            "202": response(QUEUED_SCHEMA),
            other_status: response({"type": "object"}),
        }
    )
    with pytest.raises(RuntimeError, match="Invalid structured content"):
        await call_report(spec, 200, {"unexpected": True})


@pytest.mark.parametrize("status_code", [200, 202])
@pytest.mark.parametrize("field", ["value", "default"])
async def test_distinct_response_local_definitions_remain_distinct(
    status_code: int, field: str
) -> None:
    schemas = {}
    for code, kind, value_type in [
        ("200", "ready", "integer"),
        ("202", "queued", "string"),
    ]:
        schemas[code] = {
            "type": "object",
            "properties": {
                "kind": {"type": "string", "enum": [kind]},
                field: {"$ref": "#/$defs/Value"},
            },
            "required": ["kind", field],
            "$defs": {"Value": {"type": value_type}},
        }
    spec = spec_for({code: response(schema) for code, schema in schemas.items()})
    before = deepcopy(spec)
    expected = (
        {"kind": "ready", field: 42}
        if status_code == 200
        else {"kind": "queued", field: "job-42"}
    )
    _, result = await call_report(spec, status_code, expected)
    assert result.structured_content == expected
    assert spec == before


async def test_identical_json_successes_keep_single_output_schema() -> None:
    spec = spec_for({"200": response(READY_SCHEMA), "202": response(READY_SCHEMA)})
    tool, result = await call_report(spec, 202, {"report_id": 42})
    assert tool.output_schema == READY_SCHEMA
    assert result.structured_content == {"report_id": 42}


@pytest.mark.parametrize(
    "schema,value",
    [
        ({"type": "integer"}, 42),
        ({"type": "array", "items": {"type": "integer"}}, [41, 42]),
    ],
)
@pytest.mark.parametrize("status_code", [200, 202])
async def test_disabled_validation_preserves_primary_response_wrapping(
    schema: dict[str, Any], value: Any, status_code: int
) -> None:
    spec = spec_for({"200": response(READY_SCHEMA), "202": response(schema)})
    payload = {"report_id": 42} if status_code == 200 else value
    tool, result = await call_report(spec, status_code, payload, validate_output=False)

    assert tool.output_schema == {"type": "object", "additionalProperties": True}
    expected = payload if status_code == 200 else {"result": payload}
    assert result.structured_content == expected
    assert result.data == expected


@pytest.mark.parametrize("status_code", [200, 202])
@pytest.mark.parametrize("local_definitions", [False, True])
async def test_boolean_and_number_success_values_remain_distinct(
    status_code: int, local_definitions: bool
) -> None:
    responses = {}
    for code, value in [("200", 1), ("202", True)]:
        value_schema = {"enum": [value]}
        schema: dict[str, Any] = {
            "type": "object",
            "properties": {"value": value_schema},
            "required": ["value"],
        }
        if local_definitions:
            # Distinct response shapes must not share conflicting definitions.
            schema["properties"] = {
                "kind": {"enum": [code]},
                "value": {"$ref": "#/$defs/Value"},
            }
            schema["required"] = ["kind", "value"]
            schema["$defs"] = {"Value": value_schema}
        responses[code] = response(schema)

    expected: dict[str, Any] = {"value": 1 if status_code == 200 else True}
    if local_definitions:
        expected["kind"] = str(status_code)
    _, result = await call_report(spec_for(responses), status_code, expected)
    assert result.structured_content == expected
    assert type(result.structured_content["value"]) is type(expected["value"])


@pytest.mark.parametrize("status_code", [200, 202])
@pytest.mark.parametrize("conflicting_definitions", [False, True])
async def test_response_schema_ids_keep_local_definitions(
    status_code: int, conflicting_definitions: bool
) -> None:
    responses = {}
    for code in ["200", "202"]:
        value_type = (
            "string" if conflicting_definitions and code == "202" else "integer"
        )
        schema = {
            "$id": f"https://schemas.example.test/reports/{code}",
            "type": "object",
            "properties": {"value": {"$ref": "#/$defs/Value"}},
            "required": ["value"],
            "$defs": {"Value": {"type": value_type}},
        }
        responses[code] = response(schema)
    spec = spec_for(responses)
    before = deepcopy(spec)
    value = "job-42" if conflicting_definitions and status_code == 202 else 42

    # Validate the exported schema before Tool's compression can inline refs.
    (route,) = parse_openapi_to_http_routes(spec)
    output_schema = extract_output_schema_from_responses(
        route.responses, route.response_schemas, route.openapi_version
    )
    assert output_schema is not None
    Draft202012Validator(output_schema).validate({"value": value})

    _, result = await call_report(spec, status_code, {"value": value})

    assert result.structured_content == {"value": value}
    assert spec == before


@pytest.mark.parametrize("status_code", [200, 202])
async def test_embedded_schema_ids_keep_their_reference_scope(status_code: int) -> None:
    responses = {}
    for code in ["200", "202"]:
        schema = {
            "type": "object",
            "properties": {
                "kind": {"$ref": "#/$defs/Kind"},
                "item": {
                    "$id": f"https://schemas.example.test/items/{code}",
                    "type": "object",
                    "properties": {"value": {"$ref": "#/$defs/Value"}},
                    "required": ["value"],
                    "$defs": {"Value": {"type": "integer"}},
                },
            },
            "required": ["kind", "item"],
            "$defs": {"Kind": {"enum": [code]}},
        }
        responses[code] = response(schema)
    expected = {"kind": str(status_code), "item": {"value": 42}}

    _, result = await call_report(spec_for(responses), status_code, expected)

    assert result.structured_content == expected

"""Multipart file properties are sent as file parts, with a filename."""

import io
from email.parser import BytesParser
from email.policy import default
from typing import Any, NamedTuple

import pytest
from fastapi import FastAPI, UploadFile
from jsonschema_path import SchemaPath

from fastmcp import Client, FastMCP
from fastmcp.utilities.openapi.director import RequestDirector
from fastmcp.utilities.openapi.models import HTTPRoute, RequestBodyInfo

BINARY = {"type": "string", "format": "binary"}
OCTET_STREAM = {"type": "string", "contentMediaType": "application/octet-stream"}


class Part(NamedTuple):
    name: str
    filename: str | None
    content_type: str
    payload: bytes


def _build_parts(
    prop_schema: dict[str, Any],
    value: Any,
    encoding: dict[str, Any] | None = None,
    request_schemas: dict[str, Any] | None = None,
) -> list[Part]:
    """Build a request with one `field` property and return its parts."""
    route = HTTPRoute(
        path="/items",
        method="POST",
        request_body=RequestBodyInfo(
            content_schema={
                "multipart/form-data": {
                    "type": "object",
                    "properties": {"field": prop_schema},
                }
            },
            encoding={"multipart/form-data": {"field": encoding}} if encoding else {},
        ),
        parameter_map={"field": {"location": "body", "openapi_name": "field"}},
        request_schemas=request_schemas or {},
    )
    request = RequestDirector(SchemaPath.from_dict({})).build(
        route, {"field": value}, "http://test"
    )
    message = BytesParser(policy=default).parsebytes(
        f"Content-Type: {request.headers['content-type']}\r\n\r\n".encode()
        + request.read()
    )
    parts: list[Part] = []
    for part in message.iter_parts():
        payload = part.get_payload(decode=True)
        assert isinstance(payload, bytes)
        parts.append(
            Part(
                name=str(part.get_param("name", header="content-disposition")),
                filename=part.get_filename(),
                content_type=part.get_content_type(),
                payload=payload,
            )
        )
    return parts


def _file(payload: bytes, content_type: str = "application/octet-stream") -> Part:
    return Part("field", "upload", content_type, payload)


def _form_field(payload: bytes) -> Part:
    return Part("field", None, "text/plain", payload)


@pytest.mark.parametrize(
    "prop_schema",
    [
        pytest.param(BINARY, id="format-binary"),
        pytest.param(OCTET_STREAM, id="content-media-type"),
        pytest.param({"$ref": "#/components/schemas/Upload"}, id="ref"),
        pytest.param({"anyOf": [OCTET_STREAM, {"type": "null"}]}, id="optional-any-of"),
        pytest.param({"oneOf": [BINARY, {"type": "null"}]}, id="optional-one-of"),
        pytest.param(
            {"allOf": [{"$ref": "#/components/schemas/Upload"}]}, id="all-of-ref"
        ),
        pytest.param(
            {"type": ["string", "null"], "format": "binary"}, id="optional-type-list"
        ),
    ],
)
def test_file_property_is_sent_as_a_file_part(prop_schema: dict[str, Any]) -> None:
    parts = _build_parts(prop_schema, "hello", request_schemas={"Upload": BINARY})

    assert parts == [_file(b"hello")]


@pytest.mark.parametrize(
    "prop_schema",
    [
        pytest.param({"type": "array", "items": OCTET_STREAM}, id="array"),
        pytest.param(
            {"anyOf": [{"type": "array", "items": OCTET_STREAM}, {"type": "null"}]},
            id="optional-array",
        ),
    ],
)
@pytest.mark.parametrize("value", [["a"], ["a", "b"]], ids=["one", "two"])
def test_array_of_files_is_sent_as_one_file_part_per_item(
    prop_schema: dict[str, Any], value: list[str]
) -> None:
    parts = _build_parts(prop_schema, value)

    assert parts == [_file(item.encode()) for item in value]


def test_bytes_are_sent_as_a_file_part() -> None:
    assert _build_parts(BINARY, b"\x00\xff") == [_file(b"\x00\xff")]


@pytest.mark.parametrize(
    "encoding,content_type",
    [
        (None, "application/octet-stream"),
        ({"contentType": "image/png"}, "image/png"),
    ],
)
def test_file_object_keeps_its_own_filename(
    encoding: dict[str, Any] | None, content_type: str
) -> None:
    file = io.BytesIO(b"hello")
    file.name = "/tmp/report"

    parts = _build_parts(BINARY, file, encoding)

    assert parts == [Part("field", "report", content_type, b"hello")]


def test_tuple_keeps_its_own_filename() -> None:
    parts = _build_parts(
        BINARY,
        ("report.csv", b"a,b", "text/csv"),
        encoding={"contentType": "image/png"},
    )

    assert parts == [Part("field", "report.csv", "text/csv", b"a,b")]


@pytest.mark.parametrize(
    "declared,sent",
    [
        pytest.param("image/png", "image/png", id="one-type"),
        pytest.param("image/*", "application/octet-stream", id="range"),
        pytest.param("image/png, image/jpeg", "application/octet-stream", id="list"),
    ],
)
@pytest.mark.parametrize(
    "prop_schema,value",
    [
        pytest.param(BINARY, "a", id="file"),
        pytest.param({"type": "array", "items": BINARY}, ["a", "b"], id="array"),
    ],
)
def test_encoding_content_type_is_used_when_it_names_one_type(
    prop_schema: dict[str, Any], value: str | list[str], declared: str, sent: str
) -> None:
    parts = _build_parts(prop_schema, value, encoding={"contentType": declared})

    assert parts == [_file(item.encode(), sent) for item in value]


@pytest.mark.parametrize(
    "prop_schema",
    [
        pytest.param({"type": "string"}, id="plain"),
        pytest.param({"type": "string", "format": "byte"}, id="format-byte"),
        pytest.param(
            {"type": "string", "contentEncoding": "base64"}, id="content-encoding"
        ),
        pytest.param(
            {**OCTET_STREAM, "contentEncoding": "base64"},
            id="content-encoding-with-media-type",
        ),
    ],
)
def test_other_strings_stay_form_fields(prop_schema: dict[str, Any]) -> None:
    assert _build_parts(prop_schema, "aGVsbG8=") == [_form_field(b"aGVsbG8=")]

    parts = _build_parts({"type": "array", "items": prop_schema}, ["YQ==", "Yg=="])
    assert parts == [_form_field(b"YQ=="), _form_field(b"Yg==")]


def test_circular_reference_stays_a_form_field() -> None:
    schemas = {"Loop": {"anyOf": [{"$ref": "#/components/schemas/Loop"}]}}

    parts = _build_parts(
        {"$ref": "#/components/schemas/Loop"}, "hello", request_schemas=schemas
    )

    assert parts == [_form_field(b"hello")]


async def test_fastapi_upload_file_endpoint_receives_files() -> None:
    app = FastAPI()

    @app.post("/upload", operation_id="upload")
    async def upload(
        file: UploadFile, extras: list[UploadFile] | None = None
    ) -> dict[str, Any]:
        return {
            "name": file.filename,
            "size": len(await file.read()),
            "extras": [(await extra.read()).decode() for extra in extras or []],
        }

    async with Client(FastMCP.from_fastapi(app)) as client:
        result = await client.call_tool("upload", {"file": "hello"})
        assert result.structured_content == {
            "name": "upload",
            "size": 5,
            "extras": [],
        }

        result = await client.call_tool(
            "upload", {"file": "hello", "extras": ["a", "b"]}
        )
        assert result.structured_content == {
            "name": "upload",
            "size": 5,
            "extras": ["a", "b"],
        }

"""Output schemas are only derived from success responses that declare JSON documents."""

from typing import Any

import pytest

from fastmcp.utilities.openapi.models import ResponseInfo
from fastmcp.utilities.openapi.schemas import extract_output_schema_from_responses

BINARY = {"type": "string", "format": "binary"}
ITEM = {"type": "object", "properties": {"name": {"type": "string"}}}


def _output_schema(content: dict[str, Any]) -> dict[str, Any] | None:
    return extract_output_schema_from_responses(
        {"200": ResponseInfo(description="OK", content_schema=content)},
        openapi_version="3.0.3",
    )


@pytest.mark.parametrize(
    "content",
    [
        pytest.param({"application/zip": BINARY}, id="zip"),
        pytest.param({"image/png": BINARY}, id="image"),
        pytest.param({"text/markdown": {"type": "string"}}, id="text"),
        pytest.param({"application/octet-stream": BINARY}, id="octet-stream"),
        pytest.param({"application/json": BINARY}, id="json-declared-binary"),
        pytest.param({"application/zip": BINARY, "application/json": ITEM}, id="mixed"),
    ],
)
def test_non_json_success_response_has_no_output_schema(content: dict[str, Any]):
    assert _output_schema(content) is None


@pytest.mark.parametrize(
    "content",
    [
        pytest.param({"application/json": ITEM}, id="json"),
        pytest.param({"application/hal+json": ITEM}, id="json-compatible"),
        pytest.param({"application/vnd.acme+json": ITEM}, id="vendor-json"),
        pytest.param({"application/json; charset=utf-8": ITEM}, id="json-parameter"),
        pytest.param({"Application/JSON": ITEM}, id="json-mixed-case"),
        pytest.param({"Application/Vnd.Acme+JSON": ITEM}, id="vendor-json-mixed-case"),
    ],
)
def test_json_success_response_keeps_output_schema(content: dict[str, Any]):
    schema = _output_schema(content)

    assert schema is not None
    assert schema["properties"]["name"] == {"type": "string"}


def test_json_media_type_without_schema_leaves_no_output_schema():
    """Its body can be any JSON, so another media type's schema cannot apply."""
    assert (
        _output_schema({"application/json": ITEM, "application/geo+json": {}}) is None
    )


@pytest.mark.parametrize(
    "annotations",
    [
        pytest.param({"contentMediaType": "text/html"}, id="media-type"),
        pytest.param(
            {"contentEncoding": "base64", "contentMediaType": "application/pdf"},
            id="encoded-media-type",
        ),
    ],
)
def test_json_string_with_content_annotations_keeps_output_schema(
    annotations: dict[str, str],
):
    schema = _output_schema(
        {"application/json": {"type": "string", "minLength": 8, **annotations}}
    )

    assert schema is not None
    assert schema["x-fastmcp-wrap-result"] is True
    assert schema["properties"]["result"]["minLength"] == 8


def test_json_string_response_is_still_wrapped():
    schema = _output_schema({"application/json": {"type": "string"}})

    assert schema is not None
    assert schema["x-fastmcp-wrap-result"] is True
    assert schema["properties"]["result"] == {"type": "string"}

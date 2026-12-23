"""Multipart scalar arrays arrive as repeated form fields."""

import io
from email.parser import BytesParser
from email.policy import default
from typing import Any

import httpx2
import pytest
from fastapi import FastAPI, Request
from jsonschema_path import SchemaPath

from fastmcp import Client, FastMCP
from fastmcp.utilities.openapi.director import RequestDirector
from fastmcp.utilities.openapi.models import HTTPRoute, RequestBodyInfo


@pytest.mark.parametrize("include_label", [False, True])
@pytest.mark.parametrize("openapi_version", ["3.0.3", "3.1.0"])
@pytest.mark.parametrize("tags", [["a", "b"], ["a"], [], ["中文", "a&b"]])
@pytest.mark.parametrize(
    "encoding,repeat",
    [
        (None, True),
        ({}, True),
        ({"explode": True}, True),
        ({"style": "form"}, True),
        ({"contentType": "text/plain"}, True),
        (
            {
                "style": "form",
                "explode": True,
                "contentType": "text/plain",
                "allowReserved": False,
                "headers": {},
            },
            True,
        ),
        ({"explode": False}, False),
        ({"contentType": "application/json"}, False),
        ({"contentType": "text/plain; charset=iso-8859-1"}, False),
        ({"headers": {"X-Part": {"schema": {"type": "string"}}}}, False),
    ],
)
async def test_multipart_string_array_defaults(
    include_label: bool,
    openapi_version: str,
    tags: list[str],
    encoding: dict[str, Any] | None,
    repeat: bool,
):
    app = FastAPI()

    @app.post("/items")
    async def receive(request: Request):
        form = await request.form()
        assert request.headers["content-type"].startswith(
            "multipart/form-data; boundary="
        )
        return {"tags": form.getlist("tags"), "label": form.get("label")}

    media: dict[str, Any] = {
        "schema": {
            "type": "object",
            "properties": {
                "tags": {"type": "array", "items": {"type": "string"}},
                "label": {"type": "string"},
            },
            "required": ["tags", "label"],
        }
    }
    if not include_label:
        del media["schema"]["properties"]["label"]
        media["schema"]["required"].remove("label")
    if encoding is not None:
        media["encoding"] = {"tags": encoding}
    spec = {
        "openapi": openapi_version,
        "info": {"title": "Multipart", "version": "1"},
        "paths": {
            "/items": {
                "post": {
                    "operationId": "submit",
                    "requestBody": {
                        "required": True,
                        "content": {"multipart/form-data": media},
                    },
                    "responses": {"200": {"description": "OK"}},
                }
            }
        },
    }
    async with httpx2.AsyncClient(
        base_url="http://test", transport=httpx2.ASGITransport(app=app)
    ) as http:
        server = FastMCP.from_openapi(openapi_spec=spec, client=http)
        async with Client(server) as client:
            arguments: dict[str, Any] = {"tags": tags}
            if include_label:
                arguments["label"] = "keep"
            result = await client.call_tool("submit", arguments)
    # Custom encodings keep their existing wire format.
    assert result.structured_content == {
        "tags": tags if tags and repeat else [str(tags)],
        "label": "keep" if include_label else None,
    }


def _parse_multipart_parts(request: httpx2.Request) -> list[tuple[str, str, str]]:
    """Parse a multipart request into (name, content_type, decoded_text) tuples."""
    message = BytesParser(policy=default).parsebytes(
        f"Content-Type: {request.headers['content-type']}\r\n\r\n".encode()
        + request.read()
    )
    assert message.get_content_type() == "multipart/form-data"
    result: list[tuple[str, str, str]] = []
    for part in message.iter_parts():
        name = str(part.get_param("name", header="content-disposition"))
        payload = part.get_payload(decode=True)
        assert isinstance(payload, bytes)
        result.append((name, part.get_content_type(), payload.decode()))
    return result


@pytest.mark.parametrize("openapi_version", ["3.0.3", "3.1.0"])
@pytest.mark.parametrize(
    "item_type,values,expected_repeated",
    [
        ("integer", [1, 2], ["1", "2"]),
        ("integer", [0, -5], ["0", "-5"]),
        ("integer", [], []),
        ("number", [1.5, 2.5], ["1.5", "2.5"]),
        ("boolean", [True, False], ["true", "false"]),
        ("boolean", [], []),
    ],
)
@pytest.mark.parametrize(
    "encoding,repeat",
    [
        (None, True),
        ({}, True),
        ({"explode": True}, True),
        ({"style": "form"}, True),
        ({"contentType": "text/plain"}, True),
        (
            {
                "style": "form",
                "explode": True,
                "contentType": "text/plain",
                "allowReserved": False,
                "headers": {},
            },
            True,
        ),
        ({"explode": False}, False),
        ({"contentType": "application/json"}, False),
        ({"contentType": "text/plain; charset=iso-8859-1"}, False),
        ({"headers": {"X-Part": {"schema": {"type": "string"}}}}, False),
    ],
)
async def test_multipart_scalar_array_defaults(
    openapi_version: str,
    item_type: str,
    values: list[Any],
    expected_repeated: list[str],
    encoding: dict[str, Any] | None,
    repeat: bool,
) -> None:
    captured: list[httpx2.Request] = []

    def handler(request: httpx2.Request) -> httpx2.Response:
        captured.append(request)
        return httpx2.Response(200, json={})

    media: dict[str, Any] = {
        "schema": {
            "type": "object",
            "properties": {
                "items": {"type": "array", "items": {"type": item_type}},
            },
            "required": ["items"],
        }
    }
    if encoding is not None:
        media["encoding"] = {"items": encoding}
    spec = {
        "openapi": openapi_version,
        "info": {"title": "Multipart Scalars", "version": "1"},
        "paths": {
            "/items": {
                "post": {
                    "operationId": "submit",
                    "requestBody": {
                        "required": True,
                        "content": {"multipart/form-data": media},
                    },
                    "responses": {
                        "200": {
                            "description": "OK",
                            "content": {
                                "application/json": {"schema": {"type": "object"}}
                            },
                        }
                    },
                }
            }
        },
    }
    async with httpx2.AsyncClient(
        base_url="http://test", transport=httpx2.MockTransport(handler)
    ) as http:
        server = FastMCP.from_openapi(openapi_spec=spec, client=http)
        async with Client(server) as client:
            await client.call_tool("submit", {"items": values})

    assert len(captured) == 1
    parts = _parse_multipart_parts(captured[0])
    expected_values = expected_repeated if values and repeat else [str(values)]
    assert parts == [("items", "text/plain", text) for text in expected_values]


async def test_multipart_multiple_typed_and_mixed_scalar_arrays() -> None:
    captured: list[httpx2.Request] = []

    def handler(request: httpx2.Request) -> httpx2.Response:
        captured.append(request)
        return httpx2.Response(200, json={})

    spec = {
        "openapi": "3.1.0",
        "info": {"title": "Multipart Multi", "version": "1"},
        "components": {"schemas": {"ItemId": {"type": "integer"}}},
        "paths": {
            "/items": {
                "post": {
                    "operationId": "submit",
                    "requestBody": {
                        "required": True,
                        "content": {
                            "multipart/form-data": {
                                "schema": {
                                    "type": "object",
                                    "properties": {
                                        "ids": {
                                            "type": "array",
                                            "items": {
                                                "$ref": "#/components/schemas/ItemId"
                                            },
                                        },
                                        "weights": {
                                            "type": "array",
                                            "items": {"type": "number"},
                                        },
                                        "flags": {
                                            "type": "array",
                                            "items": {"type": "boolean"},
                                        },
                                        "mixed": {
                                            "type": "array",
                                            "items": {
                                                "anyOf": [
                                                    {"type": "string"},
                                                    {"type": "integer"},
                                                    {"type": "boolean"},
                                                ]
                                            },
                                        },
                                    },
                                    "required": ["ids", "weights", "flags", "mixed"],
                                }
                            }
                        },
                    },
                    "responses": {
                        "200": {
                            "description": "OK",
                            "content": {
                                "application/json": {"schema": {"type": "object"}}
                            },
                        }
                    },
                }
            }
        },
    }
    async with httpx2.AsyncClient(
        base_url="http://test", transport=httpx2.MockTransport(handler)
    ) as http:
        server = FastMCP.from_openapi(openapi_spec=spec, client=http)
        async with Client(server) as client:
            await client.call_tool(
                "submit",
                {
                    "ids": [1, 2],
                    "weights": [1.5, 2.5],
                    "flags": [True, False],
                    "mixed": ["a", 2, True, 0, False],
                },
            )

    assert len(captured) == 1
    parts = _parse_multipart_parts(captured[0])
    assert parts == [
        ("ids", "text/plain", "1"),
        ("ids", "text/plain", "2"),
        ("weights", "text/plain", "1.5"),
        ("weights", "text/plain", "2.5"),
        ("flags", "text/plain", "true"),
        ("flags", "text/plain", "false"),
        ("mixed", "text/plain", "a"),
        ("mixed", "text/plain", "2"),
        ("mixed", "text/plain", "true"),
        ("mixed", "text/plain", "0"),
        ("mixed", "text/plain", "false"),
    ]


@pytest.mark.parametrize("item_type", ["string", "integer", "number", "boolean"])
def test_only_empty_array_preserves_multipart_content_type(item_type: str) -> None:
    route = HTTPRoute(
        path="/items",
        method="POST",
        request_body=RequestBodyInfo(
            content_schema={
                "multipart/form-data": {
                    "type": "object",
                    "properties": {
                        "tags": {"type": "array", "items": {"type": item_type}}
                    },
                }
            }
        ),
        parameter_map={"tags": {"location": "body", "openapi_name": "tags"}},
    )
    request = RequestDirector(SchemaPath.from_dict({})).build(
        route, {"tags": []}, "http://test"
    )
    message = BytesParser(policy=default).parsebytes(
        f"Content-Type: {request.headers['content-type']}\r\n\r\n".encode()
        + request.read()
    )
    assert message.get_content_type() == "multipart/form-data"
    parts = list(message.iter_parts())
    assert len(parts) == 1
    assert parts[0].get_payload(decode=True) == b"[]"


@pytest.mark.parametrize(
    "kind",
    ["tuple", "bytes", "stream", "object", "nested", "null_item", "boolean"],
)
def test_multipart_arrays_preserve_other_parts(kind: str) -> None:
    values = {
        "tuple": ("sample.txt", b"payload", "text/plain"),
        "bytes": b"payload",
        "stream": io.BytesIO(b"payload"),
        "object": {"name": "alice"},
        "nested": [["a"]],
        "null_item": [1, None],
        "boolean": True,
    }
    route = HTTPRoute(
        path="/items",
        method="POST",
        request_body=RequestBodyInfo(
            content_schema={
                "multipart/form-data": {
                    "type": "object",
                    "properties": {
                        "tags": {"type": "array", "items": {"type": "string"}},
                        "other": {},
                    },
                }
            }
        ),
        parameter_map={
            name: {"location": "body", "openapi_name": name}
            for name in ["tags", "other"]
        },
    )
    try:
        request = RequestDirector(SchemaPath.from_dict({})).build(
            route, {"tags": ["a", "b"], "other": values[kind]}, "http://test"
        )
        raw = request.read()
        message = BytesParser(policy=default).parsebytes(
            f"Content-Type: {request.headers['content-type']}\r\n\r\n".encode() + raw
        )
        parts = list(message.iter_parts())
        assert [
            part.get_param("name", header="content-disposition") for part in parts
        ] == ["tags", "tags", "other"]
        assert [part.get_payload(decode=True) for part in parts[:2]] == [b"a", b"b"]
        expected = {
            "tuple": b"payload",
            "bytes": b"payload",
            "stream": b"payload",
            "object": b'{"name": "alice"}',
            "boolean": b"true",
        }.get(kind, str(values[kind]).encode())
        assert parts[2].get_payload(decode=True) == expected
        if kind == "tuple":
            assert parts[2].get_filename() == "sample.txt"
    finally:
        values["stream"].close()

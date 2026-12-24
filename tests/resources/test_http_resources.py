import base64

import mcp_types
import pytest

from fastmcp import Client, FastMCP
from fastmcp.resources import HttpResource
from tests.utilities.httpx2_mock import HTTPXMock


@pytest.mark.parametrize(
    ("mime_type", "body"),
    [
        ("application/octet-stream", b"\x00\xff\x80\x01"),
        ("Application/Octet-Stream; version=1", b"ascii bytes"),
        ("application/octet-stream", b""),
        ("image/png", b"\x89PNG\r\n\x1a\n\xff"),
        ("application/pdf", b"%PDF-1.7\n%\xe2\xe3\xcf\xd3"),
        ("application/x-custom", b"ASCII-only payload"),
    ],
)
async def test_http_resource_returns_binary_content_as_blob(
    httpx_mock: HTTPXMock, mime_type: str, body: bytes
) -> None:
    url = "https://example.com/artifact"
    httpx_mock.add_response(url=url, content=body)
    resource = HttpResource(
        uri="artifact://download", name="artifact", url=url, mime_type=mime_type
    )
    server = FastMCP("download")
    server.add_resource(resource)
    async with Client(server) as client:
        (content,) = await client.read_resource(resource.uri)

    assert isinstance(content, mcp_types.BlobResourceContents)
    assert base64.b64decode(content.blob, validate=True) == body
    assert content.mime_type == mime_type


@pytest.mark.parametrize(
    ("mime_type", "text"),
    [
        (None, '{"word":"café"}'),  # HttpResource defaults to application/json.
        ("text/plain", "café"),
        ("text/html", "<p>café</p>"),
        ("application/json", '{"word":"café"}'),
        ("application/xml", "<word>café</word>"),
        ("Application/Problem+JSON; profile=example", '{"detail":"café"}'),
        ("image/svg+xml", "<svg><title>café</title></svg>"),
    ],
)
async def test_http_resource_uses_response_charset_for_text(
    httpx_mock: HTTPXMock, mime_type: str | None, text: str
) -> None:
    url = "https://example.com/report"
    httpx_mock.add_response(
        url=url,
        content=text.encode("latin-1"),
        headers={"Content-Type": "text/plain; charset=iso-8859-1"},
    )
    if mime_type is None:
        resource = HttpResource(uri="report://today", name="report", url=url)
    else:
        resource = HttpResource(
            uri="report://today", name="report", url=url, mime_type=mime_type
        )
    server = FastMCP("report")
    server.add_resource(resource)
    async with Client(server) as client:
        (content,) = await client.read_resource(resource.uri)

    assert isinstance(content, mcp_types.TextResourceContents)
    assert content.text == text
    assert content.mime_type == (mime_type or "application/json")

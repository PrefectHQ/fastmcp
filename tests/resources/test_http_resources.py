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
    ],
)
async def test_http_resource_returns_octet_stream_as_blob(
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


async def test_http_resource_uses_response_charset_for_text(
    httpx_mock: HTTPXMock,
) -> None:
    url = "https://example.com/report"
    httpx_mock.add_response(
        url=url,
        content="café".encode("latin-1"),
        headers={"Content-Type": "text/plain; charset=iso-8859-1"},
    )
    resource = HttpResource(
        uri="report://today", name="report", url=url, mime_type="text/plain"
    )
    server = FastMCP("report")
    server.add_resource(resource)
    async with Client(server) as client:
        (content,) = await client.read_resource(resource.uri)

    assert isinstance(content, mcp_types.TextResourceContents)
    assert content.text == "café"

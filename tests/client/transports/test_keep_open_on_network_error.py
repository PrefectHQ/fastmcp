import contextlib

import pytest

from fastmcp.client.transports import StreamableHttpTransport
from fastmcp.client.transports import http as http_transport
from fastmcp.client.transports.base import TransportOptions
from fastmcp.mcp_config import RemoteMCPServer


class _FakeSession:
    def __init__(self, read_stream, write_stream, **kwargs):
        pass

    async def __aenter__(self):
        return self

    async def __aexit__(self, *exc):
        return None


@pytest.mark.parametrize("keep_open", [False, True])
async def test_keep_open_on_network_error_forwarded(monkeypatch, keep_open):
    captured = {}

    @contextlib.asynccontextmanager
    async def fake_streamable_http_client(url, **kwargs):
        captured.update(kwargs)
        yield object(), object()

    monkeypatch.setattr(
        http_transport, "streamable_http_client", fake_streamable_http_client
    )
    transport = StreamableHttpTransport(
        "https://api.example.com/mcp", keep_open_on_network_error=keep_open
    )
    options = TransportOptions(session_class=_FakeSession)  # ty: ignore[invalid-argument-type]
    async with transport.connect_session(transport_options=options):
        pass
    assert captured["keep_open_on_network_error"] is keep_open


def test_keep_open_on_network_error_defaults_to_false():
    transport = StreamableHttpTransport("https://api.example.com/mcp")
    assert transport.keep_open_on_network_error is False


def test_remote_config_keep_open_on_network_error_passthrough():
    server = RemoteMCPServer(
        url="http://localhost:8000", keep_open_on_network_error=True
    )
    transport = server.to_transport()
    assert isinstance(transport, StreamableHttpTransport)
    assert transport.keep_open_on_network_error is True

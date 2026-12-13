from pathlib import Path
from typing import Literal

import pytest
from cryptography.fernet import Fernet
from mcp.shared.auth import OAuthToken

from fastmcp import FastMCP
from fastmcp.cli.client import _build_client
from fastmcp.client.auth.oauth import OAuth
from fastmcp.client.transports import SSETransport, StreamableHttpTransport
from fastmcp.server.dependencies import get_http_headers
from fastmcp.settings import Settings
from fastmcp.utilities.tests import asgi_server, temporary_settings


@pytest.mark.parametrize("transport", ["http", "sse"])
@pytest.mark.parametrize(
    ("auth", "expected"),
    [
        (None, "Bearer configured-token"),
        ("none", None),
        ("replacement-token", "Bearer replacement-token"),
    ],
)
async def test_cli_auth_override_for_configured_transport(
    transport: Literal["http", "sse"], auth: str | None, expected: str | None
) -> None:
    server = FastMCP("headers")

    @server.tool
    def authorization() -> str | None:
        return get_http_headers(include={"authorization"}).get("authorization")

    async with asgi_server(server, transport=transport) as running:
        resolved = running.transport(auth="configured-token")
        async with _build_client(resolved, auth=auth) as client:
            result = await client.call_tool("authorization")

    assert result.data == expected


@pytest.mark.parametrize("transport_cls", [StreamableHttpTransport, SSETransport])
async def test_configured_oauth_keeps_cli_token_storage(
    transport_cls: type[StreamableHttpTransport] | type[SSETransport],
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setenv("FASTMCP_OAUTH_ENCRYPTION_KEY", Fernet.generate_key().decode())
    with temporary_settings(**Settings(home=tmp_path, _env_file=None).model_dump()):
        first = _build_client(
            transport_cls("https://example.com/mcp", auth="oauth")
        ).transport.auth
        assert isinstance(first, OAuth)
        token = OAuthToken(access_token="synthetic-access-token", token_type="Bearer")
        await first.token_storage_adapter.set_tokens(token)
        second = _build_client(
            transport_cls("https://example.com/mcp", auth="oauth")
        ).transport.auth
        assert isinstance(second, OAuth)
        assert await second.token_storage_adapter.get_tokens() == token

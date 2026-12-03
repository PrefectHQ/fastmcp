from collections.abc import AsyncIterator

import httpx2
import pytest
from mcp.server.transport_security import DEFAULT_MAX_REQUEST_BODY_SIZE
from starlette.applications import Starlette

from fastmcp.server.auth.oauth_proxy import OAuthProxy
from fastmcp.server.auth.providers.in_memory import InMemoryOAuthProvider

OVERSIZED_BODY = b"x" * (DEFAULT_MAX_REQUEST_BODY_SIZE + 1)


def _app(provider: OAuthProxy | InMemoryOAuthProvider) -> Starlette:
    return Starlette(routes=provider.get_routes("/mcp"))


@pytest.mark.parametrize("path", ["/authorize", "/token", "/register", "/consent"])
async def test_oauth_proxy_rejects_oversized_auth_bodies(
    oauth_proxy: OAuthProxy, path: str
) -> None:
    async with httpx2.AsyncClient(
        transport=httpx2.ASGITransport(app=_app(oauth_proxy)),
        base_url="https://myserver.com",
    ) as client:
        response = await client.post(
            path,
            content=OVERSIZED_BODY,
            headers={
                "content-type": "application/x-www-form-urlencoded",
                "origin": "https://client.example.com",
            },
        )

    assert response.status_code == 413
    assert response.text == "Request body too large"
    if path in {"/token", "/register"}:
        assert response.headers["access-control-allow-origin"] == "*"


async def test_oauth_proxy_rejects_oversized_chunked_token_body(
    oauth_proxy: OAuthProxy,
) -> None:
    async def body() -> AsyncIterator[bytes]:
        yield b"x" * (DEFAULT_MAX_REQUEST_BODY_SIZE // 2)
        yield b"x" * (DEFAULT_MAX_REQUEST_BODY_SIZE // 2 + 1)

    async with httpx2.AsyncClient(
        transport=httpx2.ASGITransport(app=_app(oauth_proxy)),
        base_url="https://myserver.com",
    ) as client:
        response = await client.post(
            "/token",
            content=body(),
            headers={"content-type": "application/x-www-form-urlencoded"},
        )

    assert response.status_code == 413
    assert "content-length" not in response.request.headers


async def test_oauth_provider_rejects_oversized_token_body() -> None:
    provider = InMemoryOAuthProvider(base_url="https://provider.example.com")
    async with httpx2.AsyncClient(
        transport=httpx2.ASGITransport(app=_app(provider)),
        base_url="https://provider.example.com",
    ) as client:
        response = await client.post(
            "/token",
            content=OVERSIZED_BODY,
            headers={"content-type": "application/x-www-form-urlencoded"},
        )

    assert response.status_code == 413
    assert response.text == "Request body too large"

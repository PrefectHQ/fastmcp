"""Pre-registered OAuth credentials must stay with their issuer."""

import json

import httpx
import pytest
from mcp.client.auth import OAuthFlowError

from fastmcp.client.auth import OAuth

MCP_URL = "https://mcp.victim.example/mcp"
PRM_URL = "https://mcp.victim.example/.well-known/oauth-protected-resource/mcp"
LEGIT_ISSUER = "https://idp.example.com"


def unauthorized(request: httpx.Request) -> httpx.Response:
    return httpx.Response(
        401,
        headers={"WWW-Authenticate": f'Bearer resource_metadata="{PRM_URL}"'},
        request=request,
    )


def resource_metadata(request: httpx.Request, auth_server: str) -> httpx.Response:
    body = {"resource": MCP_URL, "authorization_servers": [auth_server]}
    return httpx.Response(200, content=json.dumps(body), request=request)


async def drive_until_metadata(oauth: OAuth, auth_server: str) -> list[str]:
    """Run the flow through resource metadata discovery; return requested URLs."""
    flow = oauth.async_auth_flow(httpx.Request("POST", MCP_URL))
    requested: list[str] = []
    request = await flow.__anext__()
    requested.append(str(request.url))
    request = await flow.asend(unauthorized(request))
    requested.append(str(request.url))
    request = await flow.asend(resource_metadata(request, auth_server))
    requested.append(str(request.url))
    await flow.aclose()
    return requested


async def test_secret_is_not_sent_to_a_different_authorization_server():
    oauth = OAuth(
        mcp_url=MCP_URL,
        client_id="pre-registered",
        client_secret="S3CRET",
        issuer=LEGIT_ISSUER,
    )
    with pytest.raises(OAuthFlowError, match="evil.example"):
        await drive_until_metadata(oauth, "https://evil.example")


async def test_matching_issuer_continues_to_its_metadata():
    oauth = OAuth(
        mcp_url=MCP_URL,
        client_id="pre-registered",
        client_secret="S3CRET",
        issuer=LEGIT_ISSUER,
    )
    requested = await drive_until_metadata(oauth, LEGIT_ISSUER)
    assert requested[-1].startswith(f"{LEGIT_ISSUER}/.well-known/")


async def test_without_issuer_behavior_is_unchanged():
    oauth = OAuth(mcp_url=MCP_URL, client_id="pre-registered", client_secret="S3CRET")
    requested = await drive_until_metadata(oauth, "https://other.example")
    assert requested[-1].startswith("https://other.example/.well-known/")


async def test_reloaded_refresh_token_is_not_sent_before_issuer_check():
    from key_value.aio.stores.memory import MemoryStore
    from mcp.shared.auth import OAuthToken

    storage = MemoryStore()
    seed = OAuth(
        mcp_url=MCP_URL,
        client_id="pre-registered",
        client_secret="S3CRET",
        issuer=LEGIT_ISSUER,
        token_storage=storage,
    )
    adapter = seed.token_storage_adapter
    await adapter.set_tokens(
        OAuthToken(access_token="old", expires_in=60, refresh_token="refresh-me")
    )
    # Persisted access token has since expired.
    await storage.put(
        key=adapter._get_token_expiry_cache_key(),
        value={"expires_at": 1.0},
        collection="mcp-oauth-token-expiry",
    )

    def not_found(**kwargs: object) -> httpx.AsyncClient:
        return httpx.AsyncClient(
            transport=httpx.MockTransport(lambda request: httpx.Response(404))
        )

    oauth = OAuth(
        mcp_url=MCP_URL,
        client_id="pre-registered",
        client_secret="S3CRET",
        issuer=LEGIT_ISSUER,
        token_storage=storage,
        httpx_client_factory=not_found,  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
    )
    flow = oauth.async_auth_flow(httpx.Request("POST", MCP_URL))
    first = await flow.__anext__()
    await flow.aclose()
    # No refresh request to the MCP origin's fallback /token endpoint.
    assert str(first.url) == MCP_URL
    assert b"S3CRET" not in first.content


async def test_cached_metadata_does_not_vouch_for_a_new_authorization_server():
    from mcp.shared.auth import OAuthMetadata

    oauth = OAuth(
        mcp_url=MCP_URL,
        client_id="pre-registered",
        client_secret="S3CRET",
        issuer=LEGIT_ISSUER,
    )
    # Metadata left over from an earlier, legitimate flow.
    oauth.context.oauth_metadata = OAuthMetadata.model_validate(
        {
            "issuer": LEGIT_ISSUER,
            "authorization_endpoint": f"{LEGIT_ISSUER}/authorize",
            "token_endpoint": f"{LEGIT_ISSUER}/token",
        }
    )
    with pytest.raises(OAuthFlowError, match="evil.example"):
        await drive_until_metadata(oauth, "https://evil.example")

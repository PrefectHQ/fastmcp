"""JWTVerifier must distinguish invalid tokens from missing required scopes."""

import asyncio

import httpx2
from pydantic import AnyHttpUrl

from fastmcp import FastMCP
from fastmcp.server.auth import MultiAuth, RemoteAuthProvider
from fastmcp.server.auth.providers.jwt import JWTVerifier, RSAKeyPair

ISSUER = "https://auth.example.com"
AUDIENCE = "https://api.example.com"
BASE_URL = "https://api.example.com"
REQUIRED_SCOPES = ["notes:read"]

INITIALIZE_REQUEST = {
    "jsonrpc": "2.0",
    "id": 1,
    "method": "initialize",
    "params": {
        "protocolVersion": "2025-06-18",
        "capabilities": {},
        "clientInfo": {"name": "t", "version": "1"},
    },
}
REQUEST_HEADERS = {
    "Accept": "application/json, text/event-stream",
    "Content-Type": "application/json",
}


def _verifier(
    public_key: str, *, required_scopes: list[str] | None = None
) -> JWTVerifier:
    return JWTVerifier(
        public_key=public_key,
        issuer=ISSUER,
        audience=AUDIENCE,
        required_scopes=REQUIRED_SCOPES if required_scopes is None else required_scopes,
    )


def _token(
    keys: RSAKeyPair,
    *,
    scopes: list[str] | None = None,
    expires_in_seconds: int = 3600,
    issuer: str = ISSUER,
) -> str:
    return keys.create_token(
        issuer=issuer,
        audience=AUDIENCE,
        scopes=scopes,
        expires_in_seconds=expires_in_seconds,
    )


async def _post(auth, token: str | None) -> httpx2.Response:
    app = FastMCP("test", auth=auth).http_app()
    headers = dict(REQUEST_HEADERS)
    if token is not None:
        headers["Authorization"] = f"Bearer {token}"
    async with app.router.lifespan_context(app):
        async with httpx2.AsyncClient(
            transport=httpx2.ASGITransport(app=app), base_url=BASE_URL
        ) as client:
            return await client.post("/mcp", json=INITIALIZE_REQUEST, headers=headers)


async def test_valid_token_missing_required_scope_returns_403(
    rsa_key_pair: RSAKeyPair,
):
    response = await _post(
        _verifier(rsa_key_pair.public_key),
        _token(rsa_key_pair, scopes=["profile"]),
    )

    assert response.status_code == 403
    www_authenticate = response.headers["www-authenticate"]
    assert 'error="insufficient_scope"' in www_authenticate
    assert 'error="invalid_token"' not in www_authenticate
    assert response.json()["error"] == "insufficient_scope"


async def test_remote_auth_valid_token_missing_required_scope_returns_403(
    rsa_key_pair: RSAKeyPair,
):
    auth = RemoteAuthProvider(
        token_verifier=_verifier(rsa_key_pair.public_key),
        authorization_servers=[AnyHttpUrl(ISSUER)],
        base_url=BASE_URL,
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=["profile"]))

    assert response.status_code == 403
    www_authenticate = response.headers["www-authenticate"]
    assert 'error="insufficient_scope"' in www_authenticate
    assert 'error="invalid_token"' not in www_authenticate


async def test_direct_verification_returns_none_for_missing_scope(
    rsa_key_pair: RSAKeyPair,
):
    verifier = _verifier(rsa_key_pair.public_key)
    token = _token(rsa_key_pair, scopes=["profile"])
    remote = RemoteAuthProvider(
        token_verifier=verifier,
        authorization_servers=[AnyHttpUrl(ISSUER)],
        base_url=BASE_URL,
    )

    assert await verifier.load_access_token(token) is None
    assert await verifier.verify_token(token) is None
    assert await remote.verify_token(token) is None


async def test_invalid_token_missing_scopes_still_returns_401(
    rsa_key_pair: RSAKeyPair,
):
    response = await _post(_verifier(rsa_key_pair.public_key), "not-a-jwt")

    assert response.status_code == 401
    assert 'error="invalid_token"' in response.headers["www-authenticate"]


async def test_expired_token_missing_scopes_still_returns_401(
    rsa_key_pair: RSAKeyPair,
):
    response = await _post(
        _verifier(rsa_key_pair.public_key),
        _token(rsa_key_pair, scopes=["profile"], expires_in_seconds=-3600),
    )

    assert response.status_code == 401
    assert 'error="invalid_token"' in response.headers["www-authenticate"]


async def test_wrong_issuer_token_missing_scopes_still_returns_401(
    rsa_key_pair: RSAKeyPair,
):
    response = await _post(
        _verifier(rsa_key_pair.public_key),
        _token(
            rsa_key_pair,
            scopes=["profile"],
            issuer="https://evil.example.com",
        ),
    )

    assert response.status_code == 401
    assert 'error="invalid_token"' in response.headers["www-authenticate"]


async def test_token_with_required_scopes_is_accepted(rsa_key_pair: RSAKeyPair):
    response = await _post(
        _verifier(rsa_key_pair.public_key),
        _token(rsa_key_pair, scopes=["notes:read"]),
    )

    assert response.status_code == 200


async def test_multi_auth_fallback_accepts_token_rejected_only_for_scopes(
    rsa_key_pair: RSAKeyPair,
):
    auth = MultiAuth(
        verifiers={
            "strict": _verifier(rsa_key_pair.public_key),
            "open": _verifier(rsa_key_pair.public_key, required_scopes=[]),
        },
        required_scopes=[],
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=["profile"]))

    assert response.status_code == 200


async def test_multi_auth_empty_required_scopes_still_denies_underscoped_jwt(
    rsa_key_pair: RSAKeyPair,
):
    auth = MultiAuth(
        verifiers=[_verifier(rsa_key_pair.public_key)],
        required_scopes=[],
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=["profile"]))

    assert response.status_code == 403
    assert 'error="insufficient_scope"' in response.headers["www-authenticate"]


async def test_concurrent_scope_failure_does_not_change_invalid_token_response(
    rsa_key_pair: RSAKeyPair,
):
    auth = _verifier(rsa_key_pair.public_key)
    underscoped = _token(rsa_key_pair, scopes=["profile"])
    app = FastMCP("test", auth=auth).http_app()

    async with app.router.lifespan_context(app):
        async with httpx2.AsyncClient(
            transport=httpx2.ASGITransport(app=app), base_url=BASE_URL
        ) as client:
            underscoped_response, invalid_response = await asyncio.gather(
                client.post(
                    "/mcp",
                    json=INITIALIZE_REQUEST,
                    headers={
                        **REQUEST_HEADERS,
                        "Authorization": f"Bearer {underscoped}",
                    },
                ),
                client.post(
                    "/mcp",
                    json=INITIALIZE_REQUEST,
                    headers={**REQUEST_HEADERS, "Authorization": "Bearer not-a-jwt"},
                ),
            )

    assert underscoped_response.status_code == 403
    assert (
        'error="insufficient_scope"' in underscoped_response.headers["www-authenticate"]
    )
    assert invalid_response.status_code == 401
    assert 'error="invalid_token"' in invalid_response.headers["www-authenticate"]

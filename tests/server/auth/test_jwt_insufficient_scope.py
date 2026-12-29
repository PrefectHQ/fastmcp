"""JWTVerifier must distinguish invalid tokens from missing required scopes."""

import asyncio

import httpx2
from pydantic import AnyHttpUrl

from fastmcp import FastMCP
from fastmcp.server.auth import MultiAuth, RemoteAuthProvider
from fastmcp.server.auth.providers.azure import AzureJWTVerifier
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
    assert response.json()["error_description"] == "Required scope: notes:read"
    assert 'scope="notes:read"' in www_authenticate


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
    assert response.json()["error_description"] == "Required scope: notes:read"
    assert 'scope="notes:read"' in www_authenticate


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


async def test_partial_scopes_403_names_the_missing_scope(rsa_key_pair: RSAKeyPair):
    auth = _verifier(
        rsa_key_pair.public_key, required_scopes=["notes:read", "notes:write"]
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=["notes:read"]))

    assert response.status_code == 403
    www_authenticate = response.headers["www-authenticate"]
    assert response.json()["error_description"] == "Required scope: notes:write"
    assert 'error_description="Required scope: notes:write"' in www_authenticate
    assert 'error_description="Required scope: notes:read"' not in www_authenticate
    assert 'scope="notes:write"' in www_authenticate
    assert "notes:read" not in www_authenticate.split('scope="', 1)[1]


async def test_remote_auth_partial_scopes_403_names_the_missing_scope(
    rsa_key_pair: RSAKeyPair,
):
    auth = RemoteAuthProvider(
        token_verifier=_verifier(
            rsa_key_pair.public_key, required_scopes=["notes:read", "notes:write"]
        ),
        authorization_servers=[AnyHttpUrl(ISSUER)],
        base_url=BASE_URL,
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=["notes:read"]))

    assert response.status_code == 403
    assert response.json()["error_description"] == "Required scope: notes:write"
    www_authenticate = response.headers["www-authenticate"]
    assert 'error_description="Required scope: notes:write"' in www_authenticate
    assert 'scope="notes:write"' in www_authenticate


async def test_multi_auth_empty_required_scopes_403_names_verifier_scopes(
    rsa_key_pair: RSAKeyPair,
):
    auth = MultiAuth(
        verifiers=[_verifier(rsa_key_pair.public_key)],
        required_scopes=[],
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=["profile"]))

    assert response.status_code == 403
    www_authenticate = response.headers["www-authenticate"]
    assert response.json()["error_description"] == "Required scope: notes:read"
    assert 'error_description="Required scope: notes:read"' in www_authenticate
    assert 'scope="notes:read"' in www_authenticate
    assert "required scopes" not in www_authenticate


async def test_multi_auth_different_verifier_scopes_uses_rejecting_verifier(
    rsa_key_pair: RSAKeyPair,
):
    auth = MultiAuth(
        verifiers={
            "reader": _verifier(
                rsa_key_pair.public_key, required_scopes=["notes:read"]
            ),
            "writer": _verifier(
                rsa_key_pair.public_key, required_scopes=["notes:write"]
            ),
        },
        required_scopes=[],
    )

    denied = await _post(auth, _token(rsa_key_pair, scopes=["profile"]))
    assert denied.status_code == 403
    denied_challenge = denied.headers["www-authenticate"]
    assert denied.json()["error_description"] == "Required scope: notes:read"
    assert 'scope="notes:read"' in denied_challenge
    assert "notes:write" not in denied_challenge

    accepted = await _post(auth, _token(rsa_key_pair, scopes=["notes:write"]))
    assert accepted.status_code == 200

    reversed_auth = MultiAuth(
        verifiers={
            "writer": _verifier(
                rsa_key_pair.public_key, required_scopes=["notes:write"]
            ),
            "reader": _verifier(
                rsa_key_pair.public_key, required_scopes=["notes:read"]
            ),
        },
        required_scopes=[],
    )
    reversed_denied = await _post(
        reversed_auth, _token(rsa_key_pair, scopes=["profile"])
    )
    assert reversed_denied.status_code == 403
    assert reversed_denied.json()["error_description"] == "Required scope: notes:write"
    assert 'scope="notes:write"' in reversed_denied.headers["www-authenticate"]


async def test_multiple_missing_scopes_are_named_in_403_challenge(
    rsa_key_pair: RSAKeyPair,
):
    auth = _verifier(
        rsa_key_pair.public_key,
        required_scopes=["notes:read", "notes:write", "notes:admin"],
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=["notes:read"]))

    assert response.status_code == 403
    www_authenticate = response.headers["www-authenticate"]
    assert response.json()["error_description"] == "Required scope: notes:write"
    assert 'scope="notes:write notes:admin"' in www_authenticate
    assert "notes:read" not in www_authenticate.split('scope="', 1)[1]


async def test_multi_auth_outer_scope_does_not_replace_inner_missing_scope(
    rsa_key_pair: RSAKeyPair,
):
    auth = MultiAuth(
        verifiers=[
            _verifier(rsa_key_pair.public_key, required_scopes=["notes:write"]),
        ],
        required_scopes=["notes:read"],
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=["notes:read"]))

    assert response.status_code == 403
    www_authenticate = response.headers["www-authenticate"]
    assert response.json()["error_description"] == "Required scope: notes:write"
    assert 'scope="notes:write"' in www_authenticate
    assert 'scope="notes:read"' not in www_authenticate


async def test_remote_auth_custom_challenge_scopes_translate_missing_scope(
    rsa_key_pair: RSAKeyPair,
):
    auth = RemoteAuthProvider(
        token_verifier=_verifier(
            rsa_key_pair.public_key, required_scopes=["notes:read", "notes:write"]
        ),
        authorization_servers=[AnyHttpUrl(ISSUER)],
        base_url=BASE_URL,
        challenge_scopes=["api://notes/read", "api://notes/write"],
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=["notes:read"]))

    assert response.status_code == 403
    www_authenticate = response.headers["www-authenticate"]
    assert response.json()["error_description"] == "Required scope: notes:write"
    assert 'scope="api://notes/write"' in www_authenticate
    assert "api://notes/read" not in www_authenticate
    assert 'scope="notes:write"' not in www_authenticate


async def test_azure_403_challenge_uses_translated_missing_scopes(
    rsa_key_pair: RSAKeyPair,
):
    verifier = AzureJWTVerifier(
        client_id="my-client-id",
        tenant_id="my-tenant-id",
        required_scopes=["read", "write"],
    )
    verifier.public_key = rsa_key_pair.public_key
    verifier.jwks_uri = None
    token = rsa_key_pair.create_token(
        issuer="https://login.microsoftonline.com/my-tenant-id/v2.0",
        audience="api://my-client-id",
        additional_claims={"scp": "read"},
    )
    response = await _post(verifier, token)

    assert response.status_code == 403
    www_authenticate = response.headers["www-authenticate"]
    assert response.json()["error_description"] == "Required scope: write"
    assert 'scope="api://my-client-id/write"' in www_authenticate
    assert "api://my-client-id/read" not in www_authenticate
    assert 'scope="write"' not in www_authenticate


async def test_multi_auth_scope_challenge_does_not_leak_across_requests(
    rsa_key_pair: RSAKeyPair,
):
    auth = MultiAuth(
        verifiers={
            "reader": _verifier(
                rsa_key_pair.public_key, required_scopes=["notes:read"]
            ),
            "writer": _verifier(
                rsa_key_pair.public_key, required_scopes=["notes:write"]
            ),
        },
        required_scopes=[],
    )
    app = FastMCP("test", auth=auth).http_app()

    async with app.router.lifespan_context(app):
        async with httpx2.AsyncClient(
            transport=httpx2.ASGITransport(app=app), base_url=BASE_URL
        ) as client:
            underscoped = await client.post(
                "/mcp",
                json=INITIALIZE_REQUEST,
                headers={
                    **REQUEST_HEADERS,
                    "Authorization": f"Bearer {_token(rsa_key_pair, scopes=['profile'])}",
                },
            )
            invalid = await client.post(
                "/mcp",
                json=INITIALIZE_REQUEST,
                headers={**REQUEST_HEADERS, "Authorization": "Bearer not-a-jwt"},
            )

    assert underscoped.status_code == 403
    assert underscoped.json()["error_description"] == "Required scope: notes:read"
    assert invalid.status_code == 401
    assert 'error="invalid_token"' in invalid.headers["www-authenticate"]
    assert "notes:read" not in invalid.headers["www-authenticate"]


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
    assert 'scope="notes:read"' in underscoped_response.headers["www-authenticate"]
    assert invalid_response.status_code == 401
    assert 'error="invalid_token"' in invalid_response.headers["www-authenticate"]
    assert 'scope="notes:read"' in invalid_response.headers["www-authenticate"]

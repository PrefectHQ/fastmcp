"""JWTVerifier must distinguish invalid tokens from missing required scopes."""

import asyncio
import re

import httpx2
import pytest
from pydantic import AnyHttpUrl

from fastmcp import FastMCP
from fastmcp.server.auth import MultiAuth, RemoteAuthProvider
from fastmcp.server.auth.providers.aws import AWSCognitoTokenVerifier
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


def _remote(
    verifier: JWTVerifier,
    *,
    required_scopes: list[str] | None = None,
    challenge_scopes: list[str] | None = None,
) -> RemoteAuthProvider:
    return RemoteAuthProvider(
        token_verifier=verifier,
        authorization_servers=[AnyHttpUrl(ISSUER)],
        base_url=BASE_URL,
        required_scopes=required_scopes,
        challenge_scopes=challenge_scopes,
    )


def _challenge_scope(response: httpx2.Response) -> str | None:
    match = re.search(r'(?:^|, )scope="([^"]*)"', response.headers["www-authenticate"])
    return match.group(1) if match else None


def _azure_verifier(keys: RSAKeyPair, required_scopes: list[str]) -> AzureJWTVerifier:
    verifier = AzureJWTVerifier(
        client_id="my-client-id",
        tenant_id="my-tenant-id",
        required_scopes=required_scopes,
    )
    verifier.public_key = keys.public_key
    verifier.jwks_uri = None
    return verifier


def _azure_token(keys: RSAKeyPair, scopes: str) -> str:
    return keys.create_token(
        issuer="https://login.microsoftonline.com/my-tenant-id/v2.0",
        audience="api://my-client-id",
        additional_claims={"scp": scopes},
    )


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


@pytest.mark.parametrize("token_scopes", [["read"], ["profile"]])
@pytest.mark.parametrize(
    "challenge_scopes",
    [
        ["api://notes/.default"],
        [],
        ["api://notes/write", "api://notes/read"],
    ],
    ids=["aggregate", "empty", "same-length"],
)
async def test_remote_auth_403_preserves_explicit_challenge_scopes(
    rsa_key_pair: RSAKeyPair,
    challenge_scopes: list[str],
    token_scopes: list[str],
):
    auth = _remote(
        _verifier(rsa_key_pair.public_key, required_scopes=["read", "write"]),
        challenge_scopes=challenge_scopes,
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=token_scopes))

    missing = "write" if "read" in token_scopes else "read"
    assert response.status_code == 403
    assert response.json()["error_description"] == f"Required scope: {missing}"
    assert _challenge_scope(response) == (" ".join(challenge_scopes) or None)


@pytest.mark.parametrize("challenge_scopes", [["api://notes/.default"], []])
async def test_remote_auth_without_required_scopes_preserves_challenge_override(
    rsa_key_pair: RSAKeyPair, challenge_scopes: list[str]
):
    auth = _remote(
        _verifier(rsa_key_pair.public_key),
        required_scopes=[],
        challenge_scopes=challenge_scopes,
    )
    response = await _post(auth, _token(rsa_key_pair, scopes=["profile"]))

    assert response.status_code == 403
    assert response.json()["error_description"] == "Required scope: notes:read"
    assert _challenge_scope(response) == (" ".join(challenge_scopes) or None)


@pytest.mark.parametrize("challenge_scopes", [["api://notes/.default"], []])
async def test_multi_auth_403_preserves_server_challenge_override(
    rsa_key_pair: RSAKeyPair, challenge_scopes: list[str]
):
    server = _remote(
        _verifier(rsa_key_pair.public_key, required_scopes=["read", "write"]),
        challenge_scopes=challenge_scopes,
    )
    response = await _post(
        MultiAuth(server=server), _token(rsa_key_pair, scopes=["read"])
    )

    assert response.status_code == 403
    assert _challenge_scope(response) == (" ".join(challenge_scopes) or None)


async def test_multi_auth_without_override_names_server_missing_scope(
    rsa_key_pair: RSAKeyPair,
):
    server = _remote(
        _verifier(rsa_key_pair.public_key, required_scopes=["read", "write"])
    )
    response = await _post(
        MultiAuth(server=server), _token(rsa_key_pair, scopes=["read"])
    )

    assert response.status_code == 403
    assert _challenge_scope(response) == "write"


async def test_multi_auth_replaced_required_scopes_drop_server_override(
    rsa_key_pair: RSAKeyPair,
):
    server = _remote(
        _verifier(rsa_key_pair.public_key, required_scopes=["read", "write"]),
        challenge_scopes=["api://notes/.default"],
    )
    auth = MultiAuth(server=server, required_scopes=[])
    response = await _post(auth, _token(rsa_key_pair, scopes=["read"]))

    assert response.status_code == 403
    assert _challenge_scope(response) == "write"


class _PrefixedRemoteAuthProvider(RemoteAuthProvider):
    def get_challenge_scopes(
        self, required_scopes: list[str] | None = None
    ) -> list[str]:
        scopes = super().get_challenge_scopes(required_scopes)
        return [f"api://notes/{scope}" for scope in scopes]


def _prefixed_remote(verifier: JWTVerifier) -> _PrefixedRemoteAuthProvider:
    return _PrefixedRemoteAuthProvider(
        token_verifier=verifier,
        authorization_servers=[AnyHttpUrl(ISSUER)],
        base_url=BASE_URL,
    )


@pytest.mark.parametrize("wrap", ["direct", "multi", "multi-override", "nested-multi"])
async def test_remote_auth_hook_translates_missing_scopes(
    rsa_key_pair: RSAKeyPair, wrap: str
):
    provider = _prefixed_remote(
        _verifier(rsa_key_pair.public_key, required_scopes=["read", "write"])
    )
    auth = {
        "direct": provider,
        "multi": MultiAuth(server=provider),
        "multi-override": MultiAuth(server=provider, required_scopes=[]),
        "nested-multi": MultiAuth(server=MultiAuth(server=provider)),
    }[wrap]
    response = await _post(auth, _token(rsa_key_pair, scopes=["read"]))

    assert response.status_code == 403
    assert _challenge_scope(response) == "api://notes/write"


async def test_multi_auth_server_hook_only_translates_its_own_rejection(
    rsa_key_pair: RSAKeyPair,
):
    server = _prefixed_remote(
        _verifier(rsa_key_pair.public_key, required_scopes=["read", "write"])
    )
    machine = JWTVerifier(
        public_key=rsa_key_pair.public_key,
        issuer="https://machine.example.com",
        audience=AUDIENCE,
        required_scopes=["read", "write"],
    )
    auth = MultiAuth(server=server, verifiers=[machine])

    from_server = await _post(auth, _token(rsa_key_pair, scopes=["read"]))
    from_machine = await _post(
        auth,
        _token(rsa_key_pair, scopes=["read"], issuer="https://machine.example.com"),
    )

    assert from_server.status_code == 403
    assert _challenge_scope(from_server) == "api://notes/write"
    assert from_machine.status_code == 403
    assert _challenge_scope(from_machine) == "write"


@pytest.mark.parametrize("wrap", ["remote", "multi", "multi-remote"])
async def test_wrapped_azure_403_translates_missing_scopes(
    rsa_key_pair: RSAKeyPair, wrap: str
):
    verifier = _azure_verifier(rsa_key_pair, ["read", "write"])
    auth = {
        "remote": _remote(verifier),
        "multi": MultiAuth(verifiers=verifier),
        "multi-remote": MultiAuth(server=_remote(verifier)),
    }[wrap]
    response = await _post(auth, _azure_token(rsa_key_pair, "read"))

    assert response.status_code == 403
    assert _challenge_scope(response) == "api://my-client-id/write"


@pytest.mark.parametrize("required_scopes", [None, [], ["read", "write"]])
async def test_multi_auth_keeps_rejecting_verifier_translation(
    rsa_key_pair: RSAKeyPair, required_scopes: list[str] | None
):
    auth = MultiAuth(
        verifiers={
            "plain": _verifier(
                rsa_key_pair.public_key, required_scopes=["read", "write"]
            ),
            "azure": _azure_verifier(rsa_key_pair, ["read", "write"]),
        },
        required_scopes=required_scopes,
    )

    azure = await _post(auth, _azure_token(rsa_key_pair, "read"))
    plain = await _post(auth, _token(rsa_key_pair, scopes=["read"]))

    assert azure.status_code == 403
    assert _challenge_scope(azure) == "api://my-client-id/write"
    assert plain.status_code == 403
    assert _challenge_scope(plain) == "write"


@pytest.mark.parametrize("order", [("app-a", "app-b"), ("app-b", "app-a")])
async def test_multi_auth_cognito_order_keeps_rejecting_verifier_challenge(
    rsa_key_pair: RSAKeyPair, order: tuple[str, str]
):
    issuer = "https://cognito-idp.us-east-1.amazonaws.com/us-east-1_example"
    verifiers = {
        client: AWSCognitoTokenVerifier(
            public_key=rsa_key_pair.public_key,
            issuer=issuer,
            audience=client,
            required_scopes=[f"{client}/read"],
        )
        for client in order
    }
    token = rsa_key_pair.create_token(
        issuer=issuer,
        scopes=["profile"],
        additional_claims={"client_id": "app-a"},
    )
    response = await _post(MultiAuth(verifiers=verifiers), token)

    assert response.status_code == 403
    assert response.json()["error_description"] == "Required scope: app-a/read"
    assert _challenge_scope(response) == "app-a/read"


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


@pytest.mark.parametrize("wrapped", [True, False])
@pytest.mark.parametrize(
    "override, expected", [(None, "read write"), ([], None), (["all"], "all")]
)
async def test_rejected_jwt_challenge_covers_provider_and_verifier(
    rsa_key_pair: RSAKeyPair,
    wrapped: bool,
    override: list[str] | None,
    expected: str | None,
):
    server = _remote(
        _verifier(rsa_key_pair.public_key, required_scopes=["read"]),
        required_scopes=["write"],
        challenge_scopes=override,
    )
    auth = MultiAuth(server=server) if wrapped else server
    response = await _post(auth, _token(rsa_key_pair, scopes=[]))
    assert response.status_code == 403
    assert _challenge_scope(response) == expected
    granted = await _post(auth, _token(rsa_key_pair, scopes=["read", "write"]))
    assert granted.status_code == 200

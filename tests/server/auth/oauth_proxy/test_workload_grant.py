"""Tests for workload authorization grants (WAG) on the OAuthProxy token endpoint.

Grants are minted locally with a per-test EC key (ES256, as agent platforms
sign them). The proxy's JWKS and OIDC discovery fetches are served by
httpx_mock, so no real network calls are made.
"""

import time
from collections.abc import Callable
from typing import Any

import httpx2
import pytest
from joserfc import jwk, jwt
from key_value.aio.stores.memory import MemoryStore
from mcp.server.auth.provider import principal_components
from mcp.shared.auth import OAuthClientInformationFull
from pydantic import AnyUrl

from fastmcp import FastMCP
from fastmcp.client.auth import JWTBearerOAuthProvider
from fastmcp.experimental.auth import WorkloadGrant
from fastmcp.experimental.auth.workload_grant import WAG_GRANT_PROFILE, WAG_TYP
from fastmcp.server.auth import IdentityAssertion
from fastmcp.server.auth.identity_assertion import (
    ID_JAG_GRANT_PROFILE,
    ID_JAG_TYP,
    JWT_BEARER_GRANT_TYPE,
)
from fastmcp.server.auth.oauth_proxy import OAuthProxy
from fastmcp.server.dependencies import get_access_token
from fastmcp.utilities.tests import asgi_client
from tests.server.auth.oauth_proxy.conftest import MockTokenVerifier
from tests.utilities.httpx2_mock import HTTPXMock

BASE_URL = "https://myserver.com"
RESOURCE = f"{BASE_URL}/mcp"
PLATFORM = "https://agents.example.com/issuers/acme"
PLATFORM_JWKS = "https://agents.example.com/issuers/acme/jwks"
OTHER_PLATFORM = "https://agents.example.org"
OTHER_PLATFORM_JWKS = "https://agents.example.org/jwks"
AGENT = "wimse://agents.example.com/issuers/acme/agent/release-bot"


def _jwks(key: jwk.ECKey, kid: str = "platform-key-1") -> dict:
    entry = key.as_dict(private=False)
    entry["kid"] = kid
    entry["alg"] = "ES256"
    return {"keys": [entry]}


def _mint_grant(
    key: jwk.ECKey,
    *,
    issuer: str = PLATFORM,
    audience: str = BASE_URL,
    subject: str = AGENT,
    typ: str = WAG_TYP,
    jti: str = "grant-1",
    expires_in: int = 45,
    scope: str | None = None,
    extra: dict[str, Any] | None = None,
    kid: str = "platform-key-1",
) -> str:
    now = int(time.time())
    header = {"alg": "ES256", "typ": typ, "kid": kid}
    payload: dict[str, Any] = {
        "iss": issuer,
        "sub": subject,
        "aud": [audience],
        "iat": now,
        "nbf": now - 15,
        "exp": now + expires_in,
        "jti": jti,
        "agent_id": "release-bot",
    }
    if scope is not None:
        payload["scope"] = scope
    if extra:
        payload.update(extra)
    return jwt.encode(header, payload, key, algorithms=["ES256"])


def _make_proxy(
    workload_grant: WorkloadGrant | None,
    *,
    identity_assertion: IdentityAssertion | None = None,
    base_url: str = BASE_URL,
) -> OAuthProxy:
    return OAuthProxy(
        upstream_authorization_endpoint="https://login.example.com/authorize",
        upstream_token_endpoint="https://login.example.com/token",
        upstream_client_id="upstream-client",
        upstream_client_secret="upstream-secret",
        token_verifier=MockTokenVerifier(),
        base_url=base_url,
        jwt_signing_key="test-signing-key",
        client_storage=MemoryStore(),
        identity_assertion=identity_assertion,
        workload_grant=workload_grant,
    )


def _config(**overrides: Any) -> WorkloadGrant:
    # Explicit jwks_uris avoids OIDC discovery so only the JWKS fetch is mocked.
    values: dict[str, Any] = {
        "trusted_issuers": [PLATFORM],
        "jwks_uris": {PLATFORM: PLATFORM_JWKS},
        "algorithm": "ES256",
    }
    values.update(overrides)
    return WorkloadGrant(**values)


async def _post_token(proxy: OAuthProxy, data: dict[str, str]) -> httpx2.Response:
    app = FastMCP("WAG Server", auth=proxy).http_app()
    transport = httpx2.ASGITransport(app=app)
    async with httpx2.AsyncClient(transport=transport, base_url=BASE_URL) as client:
        return await client.post("/token", data=data)


async def _exchange(
    proxy: OAuthProxy,
    grant: str,
    *,
    scope: str | None = None,
    resource: str | None = RESOURCE,
) -> httpx2.Response:
    """Present a grant the way an agent does: no client_id, no client secret."""
    data = {"grant_type": JWT_BEARER_GRANT_TYPE, "assertion": grant}
    if scope is not None:
        data["scope"] = scope
    if resource is not None:
        data["resource"] = resource
    return await _post_token(proxy, data)


@pytest.fixture
def platform_key() -> jwk.ECKey:
    return jwk.ECKey.generate_key("P-256")


@pytest.fixture
def serve_jwks(platform_key: jwk.ECKey, httpx_mock: HTTPXMock) -> Callable[..., None]:
    def serve(url: str = PLATFORM_JWKS, key: jwk.ECKey | None = None) -> None:
        httpx_mock.add_response(url=url, json=_jwks(key or platform_key))

    return serve


class TestWorkloadGrantConfig:
    def test_requires_trusted_issuers(self):
        with pytest.raises(ValueError):
            WorkloadGrant(trusted_issuers=[])

    def test_policy_left_out_of_dump(self):
        config = WorkloadGrant(trusted_issuers=[PLATFORM], policy=lambda c: True)
        assert "policy" not in config.model_dump()

    def test_not_exported_from_stable_auth_package(self):
        # Draft-spec features live under fastmcp.experimental.
        from fastmcp.server import auth

        assert not hasattr(auth, "WorkloadGrant")


class TestMetadata:
    async def _metadata(self, proxy: OAuthProxy) -> dict:
        app = FastMCP("WAG Server", auth=proxy).http_app()
        transport = httpx2.ASGITransport(app=app)
        async with httpx2.AsyncClient(transport=transport, base_url=BASE_URL) as client:
            resp = await client.get("/.well-known/oauth-authorization-server")
            return resp.json()

    async def test_advertises_wag_profile(self):
        metadata = await self._metadata(_make_proxy(_config()))
        assert JWT_BEARER_GRANT_TYPE in metadata["grant_types_supported"]
        assert metadata["authorization_grant_profiles_supported"] == [WAG_GRANT_PROFILE]

    async def test_advertises_both_profiles_alongside_id_jag(self):
        proxy = _make_proxy(
            _config(),
            identity_assertion=IdentityAssertion(trusted_issuers=[OTHER_PLATFORM]),
        )
        metadata = await self._metadata(proxy)
        assert metadata["grant_types_supported"].count(JWT_BEARER_GRANT_TYPE) == 1
        assert set(metadata["authorization_grant_profiles_supported"]) == {
            ID_JAG_GRANT_PROFILE,
            WAG_GRANT_PROFILE,
        }

    async def test_not_advertised_when_disabled(self):
        metadata = await self._metadata(_make_proxy(None))
        assert JWT_BEARER_GRANT_TYPE not in metadata["grant_types_supported"]
        assert metadata.get("authorization_grant_profiles_supported") is None


class TestExchange:
    async def test_grant_without_client_auth_issues_token(
        self, platform_key: jwk.ECKey, serve_jwks: Callable[..., None]
    ):
        serve_jwks()
        config = _config()

        resp = await _exchange(_make_proxy(config), _mint_grant(platform_key))

        assert resp.status_code == 200, resp.text
        body = resp.json()
        assert body["token_type"] == "Bearer"
        assert body["expires_in"] == config.access_token_expiry_seconds
        assert body.get("refresh_token") is None

    async def test_token_identifies_agent_by_platform_and_subject(
        self, platform_key: jwk.ECKey, serve_jwks: Callable[..., None]
    ):
        serve_jwks()
        proxy = _make_proxy(_config())
        proxy.set_mcp_path("/mcp")

        resp = await _exchange(proxy, _mint_grant(platform_key))
        loaded = await proxy.load_access_token(resp.json()["access_token"])

        assert loaded is not None
        assert loaded.claims is not None
        assert loaded.subject == AGENT
        assert loaded.claims["iss"] == PLATFORM
        assert loaded.claims["workload"]["agent_id"] == "release-bot"
        assert "jti" not in loaded.claims["workload"]
        assert principal_components(loaded) == (AGENT, PLATFORM, AGENT)

    async def test_unconfigured_server_rejects_grant(self, platform_key: jwk.ECKey):
        # Without workload grants the request is an ordinary token request
        # with no client, so client authentication refuses it.
        resp = await _exchange(_make_proxy(None), _mint_grant(platform_key))

        assert resp.status_code == 401
        assert resp.json()["error"] == "invalid_client"

    async def test_id_jag_typed_assertion_rejected_without_identity_assertion(
        self, platform_key: jwk.ECKey
    ):
        resp = await _exchange(
            _make_proxy(_config()), _mint_grant(platform_key, typ=ID_JAG_TYP)
        )

        assert resp.status_code == 401
        assert resp.json()["error"] == "invalid_grant"

    async def test_missing_assertion_rejected(self):
        resp = await _post_token(
            _make_proxy(_config()), {"grant_type": JWT_BEARER_GRANT_TYPE}
        )

        assert resp.status_code == 401
        assert resp.json()["error"] == "invalid_grant"

    async def test_resource_for_other_server_rejected(self, platform_key: jwk.ECKey):
        proxy = _make_proxy(_config())
        proxy.set_mcp_path("/mcp")

        resp = await _exchange(
            proxy, _mint_grant(platform_key), resource="https://other.example.com/mcp"
        )

        assert resp.status_code == 400
        assert resp.json()["error"] == "invalid_target"


class TestPolicy:
    @pytest.mark.parametrize("is_async", [False, True])
    async def test_policy_refusal_rejects_grant(
        self,
        platform_key: jwk.ECKey,
        serve_jwks: Callable[..., None],
        is_async: bool,
    ):
        serve_jwks()

        def refuse(claims: dict) -> bool:
            return False

        async def refuse_async(claims: dict) -> bool:
            return False

        config = _config(policy=refuse_async if is_async else refuse)

        resp = await _exchange(_make_proxy(config), _mint_grant(platform_key))

        assert resp.status_code == 401
        assert resp.json()["error"] == "invalid_grant"
        assert "administrator" in resp.json()["error_description"]

    async def test_policy_receives_verified_claims(
        self, platform_key: jwk.ECKey, serve_jwks: Callable[..., None]
    ):
        serve_jwks()
        seen: list[dict] = []

        def allow_release_bot(claims: dict) -> bool:
            seen.append(claims)
            return claims["iss"] == PLATFORM and claims["sub"] == AGENT

        config = _config(policy=allow_release_bot)

        resp = await _exchange(_make_proxy(config), _mint_grant(platform_key))

        assert resp.status_code == 200
        assert seen[0]["agent_id"] == "release-bot"


class TestScopes:
    @pytest.mark.parametrize(
        ("cap", "asserted", "requested", "granted"),
        [
            # No cap configured: the server's own scopes are the limit.
            (None, None, None, "read write"),
            (None, "read write", None, "read write"),
            (None, "read admin", None, "read"),
            # The cap narrows what the platform asserted.
            (["read"], "read write", None, "read"),
            # Without asserted scopes, the cap is the grant.
            (["read", "deploy"], None, None, "read deploy"),
            # The request picks from the allowed set.
            (["read", "deploy"], None, "deploy", "deploy"),
            (None, "read write", "write", "write"),
        ],
    )
    async def test_granted_scopes(
        self,
        platform_key: jwk.ECKey,
        serve_jwks: Callable[..., None],
        cap: list[str] | None,
        asserted: str | None,
        requested: str | None,
        granted: str,
    ):
        serve_jwks()
        config = _config(scopes=cap)

        resp = await _exchange(
            _make_proxy(config),
            _mint_grant(platform_key, scope=asserted),
            scope=requested,
        )

        assert resp.status_code == 200, resp.text
        assert resp.json()["scope"] == granted

    async def test_request_outside_allowed_scopes_rejected(
        self, platform_key: jwk.ECKey, serve_jwks: Callable[..., None]
    ):
        serve_jwks()
        config = _config(scopes=["read"])

        resp = await _exchange(
            _make_proxy(config),
            _mint_grant(platform_key, scope="read write"),
            scope="write",
        )

        assert resp.status_code == 400
        assert resp.json()["error"] == "invalid_scope"


class TestValidation:
    async def test_replayed_grant_rejected(
        self, platform_key: jwk.ECKey, serve_jwks: Callable[..., None]
    ):
        serve_jwks()
        proxy = _make_proxy(_config())
        grant = _mint_grant(platform_key)

        first = await _exchange(proxy, grant)
        second = await _exchange(proxy, grant)

        assert first.status_code == 200
        assert second.status_code == 401
        assert second.json()["error"] == "invalid_grant"

    async def test_same_jti_from_two_platforms_accepted(
        self, platform_key: jwk.ECKey, serve_jwks: Callable[..., None]
    ):
        # The draft scopes jti to the platform that signed it.
        other_key = jwk.ECKey.generate_key("P-256")
        serve_jwks()
        serve_jwks(OTHER_PLATFORM_JWKS, other_key)
        config = _config(
            trusted_issuers=[PLATFORM, OTHER_PLATFORM],
            jwks_uris={PLATFORM: PLATFORM_JWKS, OTHER_PLATFORM: OTHER_PLATFORM_JWKS},
        )
        proxy = _make_proxy(config)

        first = await _exchange(proxy, _mint_grant(platform_key, jti="same"))
        second = await _exchange(
            proxy, _mint_grant(other_key, issuer=OTHER_PLATFORM, jti="same")
        )

        assert first.status_code == 200
        assert second.status_code == 200

    @pytest.mark.parametrize(
        "grant_kwargs",
        [
            {"issuer": OTHER_PLATFORM},
            {"audience": "https://other-server.example.com"},
            {"typ": "JWT"},
            {"expires_in": -60},
            {"expires_in": 3600},
        ],
        ids=["untrusted-issuer", "wrong-audience", "wrong-typ", "expired", "too-long"],
    )
    async def test_invalid_grant_rejected(
        self,
        platform_key: jwk.ECKey,
        httpx_mock: HTTPXMock,
        grant_kwargs: dict[str, Any],
    ):
        httpx_mock.add_response(
            url=PLATFORM_JWKS, json=_jwks(platform_key), is_optional=True
        )

        resp = await _exchange(
            _make_proxy(_config()), _mint_grant(platform_key, **grant_kwargs)
        )

        assert resp.status_code == 401
        assert resp.json()["error"] == "invalid_grant"

    async def test_wrong_signing_key_rejected(
        self, platform_key: jwk.ECKey, serve_jwks: Callable[..., None]
    ):
        serve_jwks()
        attacker_key = jwk.ECKey.generate_key("P-256")

        resp = await _exchange(_make_proxy(_config()), _mint_grant(attacker_key))

        assert resp.status_code == 401
        assert resp.json()["error"] == "invalid_grant"


class TestKeyDiscovery:
    async def test_keys_discovered_from_platform_metadata(
        self, platform_key: jwk.ECKey, httpx_mock: HTTPXMock
    ):
        httpx_mock.add_response(
            url=f"{PLATFORM}/.well-known/openid-configuration",
            json={"issuer": PLATFORM, "jwks_uri": PLATFORM_JWKS},
        )
        httpx_mock.add_response(url=PLATFORM_JWKS, json=_jwks(platform_key))
        config = WorkloadGrant(trusted_issuers=[PLATFORM], algorithm="ES256")

        resp = await _exchange(_make_proxy(config), _mint_grant(platform_key))

        assert resp.status_code == 200, resp.text

    async def test_metadata_naming_another_issuer_rejected(
        self, platform_key: jwk.ECKey, httpx_mock: HTTPXMock
    ):
        httpx_mock.add_response(
            url=f"{PLATFORM}/.well-known/openid-configuration",
            json={"issuer": OTHER_PLATFORM, "jwks_uri": PLATFORM_JWKS},
        )
        config = WorkloadGrant(trusted_issuers=[PLATFORM], algorithm="ES256")

        resp = await _exchange(_make_proxy(config), _mint_grant(platform_key))

        assert resp.status_code == 401
        assert resp.json()["error"] == "invalid_grant"


class TestTokenLifecycle:
    async def test_revoked_token_rejected(
        self, platform_key: jwk.ECKey, serve_jwks: Callable[..., None]
    ):
        serve_jwks()
        proxy = _make_proxy(_config())
        resp = await _exchange(proxy, _mint_grant(platform_key))
        loaded = await proxy.load_access_token(resp.json()["access_token"])
        assert loaded is not None

        await proxy.revoke_token(loaded)

        assert await proxy.load_access_token(loaded.token) is None

    async def test_token_rejected_once_workload_grants_disabled(
        self, platform_key: jwk.ECKey, serve_jwks: Callable[..., None]
    ):
        # Same signing key, workload grants no longer configured: a token
        # minted earlier must not validate (the #5115 guard, for this grant).
        serve_jwks()
        resp = await _exchange(_make_proxy(_config()), _mint_grant(platform_key))
        token = resp.json()["access_token"]

        assert await _make_proxy(None).load_access_token(token) is None


class TestAlongsideIdentityAssertion:
    async def test_both_grants_work_on_one_proxy(
        self,
        platform_key: jwk.ECKey,
        serve_jwks: Callable[..., None],
    ):
        idp_key = jwk.ECKey.generate_key("P-256")
        serve_jwks()
        serve_jwks(OTHER_PLATFORM_JWKS, idp_key)
        proxy = _make_proxy(
            _config(),
            identity_assertion=IdentityAssertion(
                trusted_issuers=[OTHER_PLATFORM],
                jwks_uris={OTHER_PLATFORM: OTHER_PLATFORM_JWKS},
                algorithm="ES256",
            ),
        )
        proxy.set_mcp_path("/mcp")
        await proxy.register_client(
            OAuthClientInformationFull(
                client_id="mcp-client",
                client_secret="mcp-secret",
                redirect_uris=[AnyUrl("http://localhost/callback")],
                grant_types=[JWT_BEARER_GRANT_TYPE],
            )
        )
        id_jag = _mint_grant(
            idp_key,
            issuer=OTHER_PLATFORM,
            subject="alice@example.org",
            typ=ID_JAG_TYP,
            extra={"client_id": "mcp-client", "resource": RESOURCE},
        )

        workload = await _exchange(proxy, _mint_grant(platform_key))
        user = await _post_token(
            proxy,
            {
                "grant_type": JWT_BEARER_GRANT_TYPE,
                "assertion": id_jag,
                "client_id": "mcp-client",
                "client_secret": "mcp-secret",
                "resource": RESOURCE,
            },
        )

        assert workload.status_code == 200, workload.text
        assert user.status_code == 200, user.text


class TestClientEndToEnd:
    async def test_jwt_bearer_client_calls_protected_tool(
        self, platform_key: jwk.ECKey, serve_jwks: Callable[..., None]
    ):
        serve_jwks()
        server_url = "http://127.0.0.1"
        proxy = _make_proxy(_config(), base_url=server_url)
        mcp = FastMCP("WAG Server", auth=proxy)

        @mcp.tool
        def whoami() -> str:
            token = get_access_token()
            assert token is not None
            return token.claims["workload"]["agent_id"]

        audiences: list[str] = []

        async def get_grant(audience: str) -> str:
            audiences.append(audience)
            return _mint_grant(platform_key, audience=audience)

        auth = JWTBearerOAuthProvider(assertion_provider=get_grant, issuer=server_url)

        async with asgi_client(mcp, auth=auth) as client:
            result = await client.call_tool("whoami", {})

        assert result.data == "release-bot"
        # The grant is addressed to the issuer the server advertises.
        assert audiences == [f"{server_url}/"]

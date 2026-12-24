"""Tests for the JWT bearer grant (RFC 7523 §2.1) client provider."""

import httpx2
import pytest
from key_value.aio.stores.memory import MemoryStore
from mcp.client.auth import OAuthFlowError

from fastmcp.client.auth import JWTBearerOAuthProvider, static_assertion_provider
from tests.client.auth.test_client_credentials import (
    AUTH_SERVER_URL,
    SERVER_URL,
    drive_auth_flow,
    form_body,
    make_m2m_responder,
)

JWT_BEARER = "urn:ietf:params:oauth:grant-type:jwt-bearer"
TOKEN_RESPONSE = {"access_token": "T", "token_type": "Bearer", "expires_in": 300}


class TestJWTBearerFlow:
    async def test_presents_grant_without_client_authentication(self):
        audiences: list[str] = []

        async def get_grant(audience: str) -> str:
            audiences.append(audience)
            return "signed-grant"

        provider = JWTBearerOAuthProvider(
            SERVER_URL, assertion_provider=get_grant, issuer=AUTH_SERVER_URL
        )
        responder, captured = make_m2m_responder(token_response=TOKEN_RESPONSE)

        requests = await drive_auth_flow(provider, responder)

        token_request = captured["token_request"]
        body = form_body(token_request)
        assert body["grant_type"] == JWT_BEARER
        assert body["assertion"] == "signed-grant"
        assert body["resource"] == SERVER_URL
        assert "client_id" not in body
        assert "client_assertion" not in body
        assert "authorization" not in {k.lower() for k in token_request.headers}
        # The grant is addressed to the authorization server's issuer.
        assert audiences == [AUTH_SERVER_URL]
        assert requests[-1].headers["Authorization"] == "Bearer T"

    async def test_explicit_scopes_sent(self):
        provider = JWTBearerOAuthProvider(
            SERVER_URL,
            assertion_provider=static_assertion_provider("signed-grant"),
            scopes=["deploy"],
            issuer=AUTH_SERVER_URL,
        )
        responder, captured = make_m2m_responder(
            token_response=TOKEN_RESPONSE, prm_scopes_supported=["read", "deploy"]
        )

        await drive_auth_flow(provider, responder)

        assert form_body(captured["token_request"])["scope"] == "deploy"

    async def test_grant_not_requested_for_other_issuer(self):
        audiences: list[str] = []

        async def get_grant(audience: str) -> str:
            audiences.append(audience)
            return "signed-grant"

        provider = JWTBearerOAuthProvider(
            SERVER_URL, assertion_provider=get_grant, issuer=AUTH_SERVER_URL
        )
        responder, captured = make_m2m_responder(
            token_response=TOKEN_RESPONSE,
            auth_server_url="https://attacker.example.com",
        )

        with pytest.raises(OAuthFlowError, match="issuer"):
            await drive_auth_flow(provider, responder)
        assert "token_request" not in captured
        assert audiences == []

    async def test_unbound_provider_raises(self):
        provider = JWTBearerOAuthProvider(
            assertion_provider=static_assertion_provider("signed-grant"),
            issuer=AUTH_SERVER_URL,
        )
        with pytest.raises(
            RuntimeError, match="JWTBearerOAuthProvider has no server URL"
        ):
            provider.async_auth_flow(httpx2.Request("POST", SERVER_URL))


class TestJWTBearerTokenCache:
    @staticmethod
    def _provider(store: MemoryStore, grant: str, cache_key: str | None):
        return JWTBearerOAuthProvider(
            SERVER_URL,
            assertion_provider=static_assertion_provider(grant),
            issuer=AUTH_SERVER_URL,
            token_storage=store,
            cache_key=cache_key,
        )

    @staticmethod
    def _responder(token: str):
        return make_m2m_responder(
            token_response={
                "access_token": token,
                "token_type": "Bearer",
                "expires_in": 3600,
            }
        )

    @pytest.mark.parametrize("keys", [(None, None), ("agent-a", "agent-b")])
    async def test_workloads_sharing_a_store_do_not_share_tokens(self, keys):
        store = MemoryStore()
        provider_a = self._provider(store, "grant-a", keys[0])
        provider_b = self._provider(store, "grant-b", keys[1])
        responder_a, _ = self._responder("TOKEN-A")
        responder_b, captured_b = self._responder("TOKEN-B")

        await drive_auth_flow(provider_a, responder_a)
        requests_b = await drive_auth_flow(provider_b, responder_b)

        # Workload B presents its own grant instead of reusing A's token.
        assert form_body(captured_b["token_request"])["assertion"] == "grant-b"
        assert requests_b[-1].headers["Authorization"] == "Bearer TOKEN-B"

    async def test_same_cache_key_reuses_stored_token(self):
        store = MemoryStore()
        first = self._provider(store, "grant", "agent-a")
        responder, _ = self._responder("TOKEN-A")
        await drive_auth_flow(first, responder)

        restarted = self._provider(store, "grant", "agent-a")
        responder, captured = self._responder("UNUSED")
        requests = await drive_auth_flow(restarted, responder)

        assert "token_request" not in captured
        assert requests[-1].headers["Authorization"] == "Bearer TOKEN-A"

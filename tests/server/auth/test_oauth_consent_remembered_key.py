"""Tests that a remembered approval covers only what the consent page showed.

In ``"remember"`` mode the proxy silently approves a returning client from a
signed cookie. The remembered entry must be specific to the redirect URI
(including its query) and the scopes the user approved, so a later request for
more scopes, or for another redirect URI of the same client, is prompted.
"""

import re
import time
from urllib.parse import parse_qs, urlparse

import httpx2
import pytest
from key_value.aio.stores.memory import MemoryStore
from mcp.server.auth.provider import AuthorizationParams
from mcp.shared.auth import OAuthClientInformationFull
from pydantic import AnyUrl
from starlette.applications import Starlette
from starlette.testclient import TestClient

from fastmcp.server.auth.auth import AccessToken, TokenVerifier
from fastmcp.server.auth.oauth_proxy import OAuthProxy

UPSTREAM_AUTHORIZE = "https://github.com/login/oauth/authorize"
APPROVED_COOKIE = "__Host-MCP_APPROVED_CLIENTS"
DENIED_COOKIE = "__Host-MCP_DENIED_CLIENTS"
CLIENT_ID = "client-remembered-key"
REDIRECT = "http://localhost:5016/callback"
REDIRECT_TENANT_A = "http://localhost:5016/callback?tenant=A"
REDIRECT_TENANT_B = "http://localhost:5016/callback?tenant=B"
REDIRECTS = [REDIRECT, REDIRECT_TENANT_A, REDIRECT_TENANT_B]


class _Verifier(TokenVerifier):
    def __init__(self):
        self.required_scopes = ["read"]

    async def verify_token(self, token: str):
        return AccessToken(
            token=token,
            client_id="c",
            scopes=self.required_scopes,
            expires_at=int(time.time() + 3600),
        )


@pytest.fixture
def proxy() -> OAuthProxy:
    """OAuthProxy in 'remember' mode."""
    return OAuthProxy(
        upstream_authorization_endpoint=UPSTREAM_AUTHORIZE,
        upstream_token_endpoint="https://github.com/login/oauth/access_token",
        upstream_client_id="client-id",
        upstream_client_secret="client-secret",
        token_verifier=_Verifier(),
        base_url="https://myserver.example",
        client_storage=MemoryStore(),
        jwt_signing_key="test-secret",
        require_authorization_consent="remember",
        valid_scopes=["read", "write"],
    )


async def _start_flow(proxy: OAuthProxy, redirect: str, scopes: list[str]) -> str:
    """Register the client (idempotent) and start a flow; returns the txn_id."""
    client = OAuthClientInformationFull(
        client_id=CLIENT_ID,
        client_secret="s",
        redirect_uris=[AnyUrl(uri) for uri in REDIRECTS],
    )
    await proxy.register_client(client)
    consent_url = await proxy.authorize(
        client,
        AuthorizationParams(
            redirect_uri=AnyUrl(redirect),
            redirect_uri_provided_explicitly=True,
            state="client-state-xyz",
            code_challenge="challenge",
            scopes=scopes,
        ),
    )
    return parse_qs(urlparse(consent_url).query)["txn_id"][0]


def _approve(client: TestClient, txn_id: str) -> None:
    """Render the explicit consent prompt, approve it and keep the cookie.

    The remembered-approval cookie is a ``__Host-`` (Secure) cookie, which the
    plain-HTTP test client would not send back, so it is copied by hand.
    """
    consent = client.get(f"/consent?txn_id={txn_id}")
    assert consent.status_code == 200
    m = re.search(r"name=\"csrf_token\"\s+value=\"([^\"]+)\"", consent.text)
    assert m
    for k, v in consent.cookies.items():
        client.cookies.set(k, v)
    response = client.post(
        "/consent",
        data={"action": "approve", "txn_id": txn_id, "csrf_token": m.group(1)},
        follow_redirects=False,
    )
    assert response.status_code in (302, 303)
    assert response.headers["location"].startswith(UPSTREAM_AUTHORIZE)
    set_cookie = ";\n".join(response.headers.get_list("set-cookie"))
    approved = re.search(rf"{APPROVED_COOKIE}=([^;]+)", set_cookie)
    assert approved, "approved cookie should be set in 'remember' mode"
    client.cookies.set(APPROVED_COOKIE, approved.group(1))


def _return_visit(client: TestClient, txn_id: str) -> httpx2.Response:
    """Visit the consent page the way a client-initiated navigation does."""
    return client.get(
        f"/consent?txn_id={txn_id}",
        headers={"Sec-Fetch-Site": "none"},
        follow_redirects=False,
    )


def _apply_set_cookies(client: TestClient, response: httpx2.Response) -> None:
    """Mirror Secure/__Host- Set-Cookie headers onto the plain-HTTP TestClient."""
    for header in response.headers.get_list("set-cookie"):
        pair = header.split(";", 1)[0]
        name, value = pair.split("=", 1)
        client.cookies.delete(name)
        if value and value != '""' and "Max-Age=0" not in header:
            client.cookies.set(name, value)


def _submit_decision(
    client: TestClient,
    txn_id: str,
    action: str,
    *,
    headers: dict[str, str] | None = None,
) -> httpx2.Response:
    """Render the explicit consent prompt, submit approve/deny, and mirror cookies."""
    consent = client.get(f"/consent?txn_id={txn_id}", headers=headers)
    assert consent.status_code == 200
    m = re.search(r"name=\"csrf_token\"\s+value=\"([^\"]+)\"", consent.text)
    assert m
    _apply_set_cookies(client, consent)
    response = client.post(
        "/consent",
        data={"action": action, "txn_id": txn_id, "csrf_token": m.group(1)},
        follow_redirects=False,
    )
    assert response.status_code in (302, 303)
    _apply_set_cookies(client, response)
    return response


def _is_silent_denial(response: httpx2.Response) -> bool:
    if response.status_code not in (302, 303):
        return False
    loc = response.headers.get("location", "")
    return parse_qs(urlparse(loc).query).get("error") == ["access_denied"]


def _is_silent_approval(response: httpx2.Response) -> bool:
    return response.status_code in (302, 303) and response.headers.get(
        "location", ""
    ).startswith(UPSTREAM_AUTHORIZE)


class TestRememberedApprovalKey:
    async def test_wider_scopes_are_prompted(self, proxy: OAuthProxy):
        """An approval for `read` must not silently approve `read write`."""
        app = Starlette(routes=proxy.get_routes())
        with TestClient(app) as c:
            _approve(c, await _start_flow(proxy, REDIRECT, ["read"]))

            wider = _return_visit(
                c, await _start_flow(proxy, REDIRECT, ["read", "write"])
            )

        assert not _is_silent_approval(wider)
        assert wider.status_code == 200
        assert "read, write" in wider.text

    async def test_other_redirect_query_is_prompted(self, proxy: OAuthProxy):
        """An approval for `?tenant=A` must not silently approve `?tenant=B`."""
        app = Starlette(routes=proxy.get_routes())
        with TestClient(app) as c:
            _approve(c, await _start_flow(proxy, REDIRECT_TENANT_A, ["read"]))

            other = _return_visit(
                c, await _start_flow(proxy, REDIRECT_TENANT_B, ["read"])
            )

        assert not _is_silent_approval(other)
        assert other.status_code == 200
        assert "tenant=B" in other.text

    async def test_same_request_is_still_silently_approved(self, proxy: OAuthProxy):
        """The same client, redirect URI and scopes stay remembered, in any
        scope order."""
        app = Starlette(routes=proxy.get_routes())
        with TestClient(app) as c:
            _approve(c, await _start_flow(proxy, REDIRECT_TENANT_A, ["read", "write"]))

            again = _return_visit(
                c, await _start_flow(proxy, REDIRECT_TENANT_A, ["write", "read"])
            )

        assert _is_silent_approval(again)

    async def test_narrower_scopes_are_prompted(self, proxy: OAuthProxy):
        """The remembered entry is the exact scope set, so a subset of it is a
        different request and is shown to the user once."""
        app = Starlette(routes=proxy.get_routes())
        with TestClient(app) as c:
            _approve(c, await _start_flow(proxy, REDIRECT, ["read", "write"]))

            narrower = _return_visit(c, await _start_flow(proxy, REDIRECT, ["read"]))

        assert narrower.status_code == 200

    async def test_denying_revokes_remembered_approval(self, proxy: OAuthProxy):
        """Clicking Deny on a re-prompt must revoke a remembered approval."""
        app = Starlette(routes=proxy.get_routes())
        with TestClient(app) as c:
            _approve(c, await _start_flow(proxy, REDIRECT, ["read"]))

            # Cross-site navigation forces the explicit prompt; user clicks Deny.
            deny_resp = _submit_decision(
                c,
                await _start_flow(proxy, REDIRECT, ["read"]),
                "deny",
                headers={"Sec-Fetch-Site": "cross-site"},
            )
            assert _is_silent_denial(deny_resp)
            assert APPROVED_COOKIE not in c.cookies
            assert DENIED_COOKIE in c.cookies

            # Next direct visit must silently deny, not silently approve.
            next_visit = _return_visit(c, await _start_flow(proxy, REDIRECT, ["read"]))
            assert _is_silent_denial(next_visit)
            assert not _is_silent_approval(next_visit)

    async def test_denying_preserves_other_remembered_approvals(
        self, proxy: OAuthProxy
    ):
        """Revoking one remembered approval must leave other approved entries intact."""
        app = Starlette(routes=proxy.get_routes())
        with TestClient(app) as c:
            _approve(c, await _start_flow(proxy, REDIRECT_TENANT_A, ["read"]))
            _approve(c, await _start_flow(proxy, REDIRECT_TENANT_B, ["read"]))

            _submit_decision(
                c,
                await _start_flow(proxy, REDIRECT_TENANT_A, ["read"]),
                "deny",
                headers={"Sec-Fetch-Site": "cross-site"},
            )

            visit_a = _return_visit(
                c, await _start_flow(proxy, REDIRECT_TENANT_A, ["read"])
            )
            visit_b = _return_visit(
                c, await _start_flow(proxy, REDIRECT_TENANT_B, ["read"])
            )
            assert _is_silent_denial(visit_a)
            assert _is_silent_approval(visit_b)

    async def test_approving_clears_prior_remembered_denial(self, proxy: OAuthProxy):
        """Explicitly approving a previously denied client clears the denial cookie."""
        app = Starlette(routes=proxy.get_routes())
        with TestClient(app) as c:
            deny_resp = _submit_decision(
                c, await _start_flow(proxy, REDIRECT, ["read"]), "deny"
            )
            assert _is_silent_denial(deny_resp)
            assert DENIED_COOKIE in c.cookies

            approve_resp = _submit_decision(
                c,
                await _start_flow(proxy, REDIRECT, ["read"]),
                "approve",
                headers={"Sec-Fetch-Site": "cross-site"},
            )
            assert _is_silent_approval(approve_resp)
            assert DENIED_COOKIE not in c.cookies
            assert APPROVED_COOKIE in c.cookies

            next_visit = _return_visit(c, await _start_flow(proxy, REDIRECT, ["read"]))
            assert _is_silent_approval(next_visit)

    async def test_contradictory_cookies_fail_closed_to_prompt(self, proxy: OAuthProxy):
        """If pre-upgrade cookies list a key as both approved and denied, prompt explicitly."""
        app = Starlette(routes=proxy.get_routes())
        with TestClient(app) as c:
            # Capture a valid signed cookie for both lists containing the same key.
            _approve(c, await _start_flow(proxy, REDIRECT, ["read"]))
            approved_cookie = next(
                cookie.value
                for cookie in c.cookies.jar
                if cookie.name == APPROVED_COOKIE
            )
            assert approved_cookie

            c.cookies.clear()
            _submit_decision(c, await _start_flow(proxy, REDIRECT, ["read"]), "deny")
            denied_cookie = next(
                cookie.value for cookie in c.cookies.jar if cookie.name == DENIED_COOKIE
            )
            assert denied_cookie

            c.cookies.clear()
            c.cookies.set(APPROVED_COOKIE, approved_cookie)
            c.cookies.set(DENIED_COOKIE, denied_cookie)

            visit = _return_visit(c, await _start_flow(proxy, REDIRECT, ["read"]))
            assert visit.status_code == 200
            assert not _is_silent_approval(visit)
            assert not _is_silent_denial(visit)

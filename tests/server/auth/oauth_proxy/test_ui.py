"""Tests for OAuth proxy UI and error page rendering."""

import time
from unittest.mock import Mock

import httpx2
import pytest
from key_value.aio.stores.memory import MemoryStore
from mcp_types import Icon
from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import HTMLResponse

from fastmcp import FastMCP
from fastmcp.server.auth.oauth_proxy import OAuthProxy
from fastmcp.server.auth.oauth_proxy.models import OAuthTransaction
from fastmcp.server.auth.oauth_proxy.ui import create_consent_html, create_error_html
from fastmcp.server.auth.providers.jwt import JWTVerifier


class TestErrorPageRendering:
    """Test error page rendering for OAuth callback errors."""

    def test_create_error_html_basic(self):
        """Test basic error page generation."""

        html = create_error_html(
            error_title="Test Error",
            error_message="This is a test error message",
        )

        # Verify it's valid HTML
        assert "<!DOCTYPE html>" in html
        assert "<title>Test Error</title>" in html
        assert "This is a test error message" in html
        assert 'class="info-box error"' in html

    def test_create_error_html_with_details(self):
        """Test error page with error details."""

        html = create_error_html(
            error_title="OAuth Error",
            error_message="Authentication failed",
            error_details={
                "Error Code": "invalid_scope",
                "Description": "Requested scope does not exist",
            },
        )

        # Verify error details are included
        assert "Error Details" in html
        assert "Error Code" in html
        assert "invalid_scope" in html
        assert "Description" in html
        assert "Requested scope does not exist" in html

    def test_create_error_html_escapes_user_input(self):
        """Test that error page properly escapes HTML in user input."""

        html = create_error_html(
            error_title="Error <script>alert('xss')</script>",
            error_message="Message with <b>HTML</b> tags",
            error_details={"Key<script>": "Value<img>"},
        )

        # Verify HTML is escaped
        assert "<script>alert('xss')</script>" not in html
        assert "&lt;script&gt;" in html
        assert "<b>HTML</b>" not in html
        assert "&lt;b&gt;HTML&lt;/b&gt;" in html

    async def test_callback_error_returns_html_page(self):
        """Test that OAuth callback errors return styled HTML instead of data: URLs."""
        # Create a minimal OAuth proxy
        provider = OAuthProxy(
            upstream_authorization_endpoint="https://idp.example.com/authorize",
            upstream_token_endpoint="https://idp.example.com/token",
            upstream_client_id="test-client",
            upstream_client_secret="test-secret",
            token_verifier=JWTVerifier(
                jwks_uri="https://idp.example.com/.well-known/jwks.json",
                issuer="https://idp.example.com",
                audience="test-client",
            ),
            base_url="http://localhost:8000",
            jwt_signing_key="test-signing-key",
            client_storage=MemoryStore(),
        )

        # Mock a request with an error from the IdP
        mock_request = Mock(spec=Request)
        mock_request.query_params = {
            "error": "invalid_scope",
            "error_description": "The application asked for scope 'read' that doesn't exist",
            "state": "test-state",
        }

        # Call the callback handler
        response = await provider._handle_idp_callback(mock_request)

        # Verify we get an HTMLResponse, not a RedirectResponse
        assert isinstance(response, HTMLResponse)
        assert response.status_code == 400

        # Verify the response contains the error message
        assert b"invalid_scope" in response.body
        assert b"doesn&#x27;t exist" in response.body  # HTML-escaped apostrophe
        assert b"OAuth Error" in response.body


class TestConsentPageRendering:
    """Test consent page rendering and escaping."""

    def test_create_consent_html_escapes_client_id_in_details(self):
        """Test that Application ID is escaped in advanced details."""

        html = create_consent_html(
            client_id='evil<img src=x onerror=alert("xss")>',
            redirect_uri="https://example.com/callback",
            scopes=["read"],
            txn_id="txn",
            csrf_token="csrf",
        )

        assert 'evil<img src=x onerror=alert("xss")>' not in html
        assert "evil&lt;img src=x onerror=alert(&quot;xss&quot;)&gt;" in html

    def test_consent_tooltip_uses_default_branding_without_server_name(self):
        """Without a server name, the tooltip keeps FastMCP branding."""

        html = create_consent_html(
            client_id="client-123",
            redirect_uri="https://example.com/callback",
            scopes=["read"],
            txn_id="txn",
            csrf_token="csrf",
        )

        assert "This FastMCP server requires your consent" in html
        assert "Learn more about\n                    FastMCP security" in html

    def test_consent_tooltip_uses_server_name_when_provided(self):
        """With a server name, the tooltip refers to the server by name and
        omits the FastMCP-branded documentation link."""

        html = create_consent_html(
            client_id="client-123",
            redirect_uri="https://example.com/callback",
            scopes=["read"],
            txn_id="txn",
            csrf_token="csrf",
            server_name="Acme Cloud",
            server_icon_url="https://acme.example.com/logo.png",
        )

        assert "This Acme Cloud server requires your consent" in html
        # No residual FastMCP branding anywhere on a fully-branded page
        assert "FastMCP" not in html
        assert "gofastmcp.com" not in html

    def test_consent_tooltip_escapes_server_name(self):
        """Server name is HTML-escaped in the tooltip."""

        html = create_consent_html(
            client_id="client-123",
            redirect_uri="https://example.com/callback",
            scopes=["read"],
            txn_id="txn",
            csrf_token="csrf",
            server_name="<script>alert('xss')</script>",
        )

        assert "<script>alert('xss')</script>" not in html
        assert "This &lt;script&gt;alert(&#x27;xss&#x27;)&lt;/script&gt; server" in html


class TestConsentPageBrandingThroughServer:
    """The consent page rendered for a real FastMCP server keeps the FastMCP
    help link under default branding and drops it under a custom icon."""

    @pytest.mark.parametrize(
        ("server", "expect_fastmcp_link"),
        [
            (FastMCP(), True),
            (FastMCP("Acme Cloud"), True),
            (
                FastMCP(
                    "Acme Cloud",
                    icons=[Icon(src="https://acme.example.com/logo.png")],
                ),
                False,
            ),
        ],
    )
    async def test_consent_page_fastmcp_link(
        self, server: FastMCP, expect_fastmcp_link: bool
    ):
        provider = OAuthProxy(
            upstream_authorization_endpoint="https://idp.example.com/authorize",
            upstream_token_endpoint="https://idp.example.com/token",
            upstream_client_id="test-client",
            upstream_client_secret="test-secret",
            token_verifier=JWTVerifier(
                jwks_uri="https://idp.example.com/.well-known/jwks.json",
                issuer="https://idp.example.com",
                audience="test-client",
            ),
            base_url="http://localhost:8000",
            jwt_signing_key="test-signing-key",
            client_storage=MemoryStore(),
        )
        txn_id = "txn-branding"
        await provider._transaction_store.put(
            key=txn_id,
            value=OAuthTransaction(
                txn_id=txn_id,
                client_id="test-client",
                client_redirect_uri="http://localhost:12345/callback",
                client_state="state",
                code_challenge=None,
                code_challenge_method="S256",
                scopes=["read"],
                created_at=time.time(),
            ),
        )

        app = Starlette(routes=provider.get_routes())
        app.state.fastmcp_server = server
        async with httpx2.AsyncClient(
            transport=httpx2.ASGITransport(app=app),
            base_url="http://localhost:8000",
        ) as client:
            response = await client.get(f"/consent?txn_id={txn_id}")

        assert response.status_code == 200
        html = response.text
        assert f"This {server.name} server requires your consent" in html
        assert "modelcontextprotocol.io/specification" in html
        assert ("gofastmcp.com/servers/auth/oauth-proxy" in html) is expect_fastmcp_link

"""Tests for the AWS Cognito resource server provider."""

import httpx2
import pytest
from joserfc import jwk as jose_jwk

from fastmcp import FastMCP
from fastmcp.server.auth import MultiAuth
from fastmcp.server.auth.providers.aws import AWSCognitoMCPProvider
from fastmcp.server.auth.providers.jwt import JWTVerifier, RSAKeyPair
from tests.utilities.httpx2_mock import HTTPXMock

BASE_URL = "https://mcp.example.com"
RESOURCE_URL = f"{BASE_URL}/mcp"
ISSUER = "https://cognito-idp.us-east-1.amazonaws.com/us-east-1_XXXXXXXXX"
CONFIG_URL = f"{ISSUER}/.well-known/openid-configuration"
JWKS_URI = f"{ISSUER}/.well-known/jwks.json"
DOMAIN = "https://test.auth.us-east-1.amazoncognito.com"
KID = "cognito-key-1"

DISCOVERY_DOCUMENT = {
    "issuer": ISSUER,
    "authorization_endpoint": f"{DOMAIN}/oauth2/authorize",
    "token_endpoint": f"{DOMAIN}/oauth2/token",
    "registration_endpoint": f"{DOMAIN}/oauth2/register",
    "jwks_uri": JWKS_URI,
    "userinfo_endpoint": f"{DOMAIN}/oauth2/userInfo",
    "response_types_supported": ["code", "token"],
    "subject_types_supported": ["public"],
    "id_token_signing_alg_values_supported": ["RS256"],
    "scopes_supported": ["openid", "email", "phone", "profile"],
    "token_endpoint_auth_methods_supported": [
        "client_secret_basic",
        "client_secret_post",
    ],
    "code_challenge_methods_supported": ["S256"],
    "client_id_metadata_document_supported": True,
}

INITIALIZE = {
    "jsonrpc": "2.0",
    "id": 1,
    "method": "initialize",
    "params": {
        "protocolVersion": "2025-06-18",
        "capabilities": {},
        "clientInfo": {"name": "test", "version": "1"},
    },
}


@pytest.fixture
def cognito(httpx_mock: HTTPXMock, rsa_key_pair: RSAKeyPair) -> HTTPXMock:
    """A user pool that serves its discovery document and signing key."""
    public_jwk = jose_jwk.import_key(rsa_key_pair.public_key, "RSA").as_dict()
    public_jwk.update(kid=KID, alg="RS256", use="sig")
    httpx_mock.add_response(url=CONFIG_URL, json=DISCOVERY_DOCUMENT)
    httpx_mock.add_response(url=JWKS_URI, json={"keys": [public_jwk]}, is_optional=True)
    return httpx_mock


def access_token(
    key_pair: RSAKeyPair,
    *,
    issuer: str = ISSUER,
    audience: str | None = RESOURCE_URL,
    scope: str = "openid",
) -> str:
    """A token shaped like a Cognito access token for a signed-in user."""
    return key_pair.create_token(
        subject="6a1b2c3d-user",
        issuer=issuer,
        audience=audience,
        kid=KID,
        additional_claims={
            "token_use": "access",
            "client_id": "registered-client-id",
            "username": "alice",
            "scope": scope,
        },
    )


async def initialize(mcp: FastMCP, token: str | None) -> httpx2.Response:
    """Send an MCP initialize request to the server over HTTP."""
    app = mcp.http_app()
    headers = {
        "Accept": "application/json, text/event-stream",
        "Content-Type": "application/json",
    }
    if token is not None:
        headers["Authorization"] = f"Bearer {token}"
    async with app.router.lifespan_context(app):
        async with httpx2.AsyncClient(
            transport=httpx2.ASGITransport(app=app), base_url=BASE_URL
        ) as client:
            return await client.post("/mcp", json=INITIALIZE, headers=headers)


class TestAWSCognitoMCPProviderInit:
    def test_init_from_oidc_discovery(self, cognito: HTTPXMock):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)

        assert provider.issuer == ISSUER
        assert str(provider.base_url) == f"{BASE_URL}/"
        assert [str(server) for server in provider.authorization_servers] == [ISSUER]
        verifier = provider.token_verifier
        assert isinstance(verifier, JWTVerifier)
        assert verifier.jwks_uri == JWKS_URI
        assert verifier.issuer == ISSUER
        assert verifier.algorithm == "RS256"

    def test_unreachable_discovery_document_fails_construction(
        self, httpx_mock: HTTPXMock
    ):
        httpx_mock.add_response(url=CONFIG_URL, status_code=404)

        with pytest.raises(httpx2.HTTPStatusError):
            AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)

    def test_required_scopes_reach_the_default_verifier(self, cognito: HTTPXMock):
        provider = AWSCognitoMCPProvider(
            config_url=CONFIG_URL,
            base_url=BASE_URL,
            required_scopes=[f"{RESOURCE_URL}/read"],
        )

        assert provider.required_scopes == [f"{RESOURCE_URL}/read"]
        assert provider.token_verifier.required_scopes == [f"{RESOURCE_URL}/read"]
        assert provider.scopes_supported == [f"{RESOURCE_URL}/read"]

    def test_custom_token_verifier_not_replaced(self, cognito: HTTPXMock):
        custom = JWTVerifier(
            jwks_uri=JWKS_URI, issuer=ISSUER, audience="https://other.example.com"
        )

        provider = AWSCognitoMCPProvider(
            config_url=CONFIG_URL, base_url=BASE_URL, token_verifier=custom
        )
        provider.set_mcp_path("/mcp")

        assert provider.token_verifier is custom
        assert custom.audience == "https://other.example.com"


class TestAWSCognitoMCPAudienceBinding:
    def test_audience_unbound_until_path_is_known(self, cognito: HTTPXMock):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)

        verifier = provider.token_verifier
        assert isinstance(verifier, JWTVerifier)
        assert verifier.audience is None

    @pytest.mark.parametrize(
        ("mcp_path", "resource_base_url", "expected"),
        [
            ("/mcp", None, RESOURCE_URL),
            (None, None, f"{BASE_URL}/"),
            ("/mcp", "https://api.example.com", "https://api.example.com/mcp"),
        ],
    )
    def test_audience_binds_on_set_mcp_path(
        self,
        cognito: HTTPXMock,
        mcp_path: str | None,
        resource_base_url: str | None,
        expected: str,
    ):
        provider = AWSCognitoMCPProvider(
            config_url=CONFIG_URL,
            base_url=BASE_URL,
            resource_base_url=resource_base_url,
        )

        provider.set_mcp_path(mcp_path)

        verifier = provider.token_verifier
        assert isinstance(verifier, JWTVerifier)
        assert verifier.audience == expected

    def test_audience_binds_through_http_app(self, cognito: HTTPXMock):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)

        FastMCP("test", auth=provider).http_app(path="/mcp")

        verifier = provider.token_verifier
        assert isinstance(verifier, JWTVerifier)
        assert verifier.audience == RESOURCE_URL


class TestAWSCognitoMCPTokenValidation:
    async def test_token_bound_to_resource_is_accepted(
        self, cognito: HTTPXMock, rsa_key_pair: RSAKeyPair
    ):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)
        provider.set_mcp_path("/mcp")

        verified = await provider.verify_token(access_token(rsa_key_pair))

        assert verified is not None
        assert verified.client_id == "registered-client-id"
        assert verified.scopes == ["openid"]
        assert verified.claims["username"] == "alice"
        assert verified.claims["aud"] == RESOURCE_URL

    @pytest.mark.parametrize(
        "claims",
        [
            pytest.param({"audience": None}, id="no-resource-binding"),
            pytest.param(
                {"audience": "https://other.example.com/mcp"}, id="other-resource"
            ),
            pytest.param(
                {
                    "issuer": "https://cognito-idp.us-east-1.amazonaws.com/us-east-1_OTHERPOOL"
                },
                id="other-user-pool",
            ),
        ],
    )
    async def test_token_for_another_use_is_rejected(
        self, cognito: HTTPXMock, rsa_key_pair: RSAKeyPair, claims: dict
    ):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)
        provider.set_mcp_path("/mcp")

        verified = await provider.verify_token(access_token(rsa_key_pair, **claims))

        assert verified is None

    async def test_token_signed_by_another_key_is_rejected(
        self, cognito: HTTPXMock, rsa_key_pair_2: RSAKeyPair
    ):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)
        provider.set_mcp_path("/mcp")

        verified = await provider.verify_token(access_token(rsa_key_pair_2))

        assert verified is None

    async def test_required_scope_is_read_from_cognito_scope_claim(
        self, cognito: HTTPXMock, rsa_key_pair: RSAKeyPair
    ):
        read_scope = f"{RESOURCE_URL}/read"
        provider = AWSCognitoMCPProvider(
            config_url=CONFIG_URL, base_url=BASE_URL, required_scopes=[read_scope]
        )
        provider.set_mcp_path("/mcp")

        with_scope = await provider.verify_token(
            access_token(rsa_key_pair, scope=f"openid {read_scope}")
        )
        without_scope = await provider.verify_token(access_token(rsa_key_pair))

        assert with_scope is not None
        assert with_scope.scopes == ["openid", read_scope]
        assert without_scope is None


class TestAWSCognitoMCPHttp:
    async def test_request_with_bound_token_is_served(
        self, cognito: HTTPXMock, rsa_key_pair: RSAKeyPair
    ):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)
        mcp = FastMCP("test", auth=provider)

        response = await initialize(mcp, access_token(rsa_key_pair))

        assert response.status_code == 200

    @pytest.mark.parametrize("audience", [None, "https://other.example.com/mcp"])
    async def test_request_with_unbound_token_is_challenged(
        self, cognito: HTTPXMock, rsa_key_pair: RSAKeyPair, audience: str | None
    ):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)
        mcp = FastMCP("test", auth=provider)

        response = await initialize(mcp, access_token(rsa_key_pair, audience=audience))

        assert response.status_code == 401
        assert 'error="invalid_token"' in response.headers["www-authenticate"]

    @pytest.mark.parametrize(
        ("audience", "status_code"),
        [(RESOURCE_URL, 200), ("https://other.example.com/mcp", 401)],
    )
    async def test_audience_is_bound_inside_multi_auth(
        self,
        cognito: HTTPXMock,
        rsa_key_pair: RSAKeyPair,
        audience: str,
        status_code: int,
    ):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)
        mcp = FastMCP("test", auth=MultiAuth(server=provider))

        response = await initialize(mcp, access_token(rsa_key_pair, audience=audience))

        assert response.status_code == status_code

    async def test_unauthenticated_request_points_to_resource_metadata(
        self, cognito: HTTPXMock
    ):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)
        mcp = FastMCP("test", auth=provider)

        response = await initialize(mcp, None)

        assert response.status_code == 401
        assert (
            f'resource_metadata="{BASE_URL}/.well-known/oauth-protected-resource/mcp"'
            in response.headers["www-authenticate"]
        )


class TestAWSCognitoMCPMetadata:
    async def test_protected_resource_metadata_names_the_user_pool(
        self, cognito: HTTPXMock
    ):
        provider = AWSCognitoMCPProvider(
            config_url=CONFIG_URL,
            base_url=BASE_URL,
            required_scopes=[f"{RESOURCE_URL}/read"],
        )
        app = FastMCP("test", auth=provider).http_app()

        async with httpx2.AsyncClient(
            transport=httpx2.ASGITransport(app=app), base_url=BASE_URL
        ) as client:
            response = await client.get("/.well-known/oauth-protected-resource/mcp")

        assert response.status_code == 200
        data = response.json()
        assert data["resource"] == RESOURCE_URL
        assert data["authorization_servers"] == [ISSUER]
        assert data["scopes_supported"] == [f"{RESOURCE_URL}/read"]

    async def test_forwards_the_user_pool_discovery_document(self, cognito: HTTPXMock):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)
        app = FastMCP("test", auth=provider).http_app()

        async with httpx2.AsyncClient(
            transport=httpx2.ASGITransport(app=app), base_url=BASE_URL
        ) as client:
            response = await client.get("/.well-known/oauth-authorization-server")

        assert response.status_code == 200
        assert response.json() == DISCOVERY_DOCUMENT
        requested = [str(request.url) for request in cognito.get_requests()]
        assert requested == [CONFIG_URL, CONFIG_URL]

    async def test_server_has_no_registration_route(self, cognito: HTTPXMock):
        provider = AWSCognitoMCPProvider(config_url=CONFIG_URL, base_url=BASE_URL)
        app = FastMCP("test", auth=provider).http_app()

        async with httpx2.AsyncClient(
            transport=httpx2.ASGITransport(app=app), base_url=BASE_URL
        ) as client:
            response = await client.post(
                "/register",
                json={"client_name": "Test", "redirect_uris": ["http://localhost/cb"]},
            )

        assert response.status_code == 404

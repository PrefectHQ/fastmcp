"""Unit tests for AWS Cognito OAuth provider."""

from contextlib import contextmanager
from unittest.mock import patch

import pytest

from fastmcp.server.auth.providers.aws import (
    AWSCognitoProvider,
    AWSCognitoTokenVerifier,
    _cognito_expected_issuers,
)
from fastmcp.server.auth.providers.jwt import RSAKeyPair


@contextmanager
def mock_cognito_oidc_discovery(
    issuer: str = "https://cognito-idp.us-east-1.amazonaws.com/us-east-1_XXXXXXXXX",
):
    """Context manager to mock AWS Cognito OIDC discovery endpoint."""
    mock_oidc_config = {
        "issuer": issuer,
        "authorization_endpoint": "https://test.auth.us-east-1.amazoncognito.com/oauth2/authorize",
        "token_endpoint": "https://test.auth.us-east-1.amazoncognito.com/oauth2/token",
        "jwks_uri": f"{issuer}/.well-known/jwks.json",
        "userinfo_endpoint": "https://test.auth.us-east-1.amazoncognito.com/oauth2/userInfo",
        "response_types_supported": ["code", "token"],
        "subject_types_supported": ["public"],
        "id_token_signing_alg_values_supported": ["RS256"],
        "scopes_supported": ["openid", "email", "phone", "profile"],
        "token_endpoint_auth_methods_supported": [
            "client_secret_basic",
            "client_secret_post",
        ],
    }

    with patch("httpx2.get") as mock_get:
        mock_response = mock_get.return_value
        mock_response.raise_for_status.return_value = None
        mock_response.json.return_value = mock_oidc_config
        yield mock_get


class TestAWSCognitoProvider:
    """Test AWSCognitoProvider initialization."""

    def test_init_with_explicit_params(self):
        """Test initialization with explicit parameters."""
        with mock_cognito_oidc_discovery():
            provider = AWSCognitoProvider(
                user_pool_id="us-east-1_XXXXXXXXX",
                aws_region="us-east-1",
                client_id="test_client",
                client_secret="test_secret",
                base_url="https://example.com",
                redirect_path="/custom/callback",
                required_scopes=["openid", "email"],
                jwt_signing_key="test-secret",
            )

            # Check that the provider was initialized correctly
            assert provider._upstream_client_id == "test_client"
            assert provider._upstream_client_secret is not None
            assert provider._upstream_client_secret.get_secret_value() == "test_secret"
            assert (
                str(provider.base_url) == "https://example.com/"
            )  # URLs get normalized with trailing slash
            assert provider._redirect_path == "/custom/callback"
            # OIDC provider should have discovered the endpoints automatically
            assert (
                provider._upstream_authorization_endpoint
                == "https://test.auth.us-east-1.amazoncognito.com/oauth2/authorize"
            )
            assert (
                provider._upstream_token_endpoint
                == "https://test.auth.us-east-1.amazoncognito.com/oauth2/token"
            )

    def test_init_defaults(self):
        """Test that default values are applied correctly."""
        with mock_cognito_oidc_discovery():
            provider = AWSCognitoProvider(
                user_pool_id="us-east-1_XXXXXXXXX",
                client_id="test_client",
                client_secret="test_secret",
                base_url="https://example.com",
                jwt_signing_key="test-secret",
            )

            # Check defaults
            assert str(provider.base_url) == "https://example.com/"
            assert provider._redirect_path == "/auth/callback"
            assert provider._token_validator.required_scopes == ["openid"]
            assert provider.aws_region == "eu-central-1"

    def test_oidc_discovery_integration(self):
        """Test that OIDC discovery endpoints are used correctly."""
        with mock_cognito_oidc_discovery():
            provider = AWSCognitoProvider(
                user_pool_id="us-west-2_YYYYYYYY",
                aws_region="us-west-2",
                client_id="test_client",
                client_secret="test_secret",
                base_url="https://example.com",
                jwt_signing_key="test-secret",
            )

            # OIDC discovery should have configured the endpoints automatically
            assert provider._upstream_authorization_endpoint is not None
            assert provider._upstream_token_endpoint is not None
            assert "amazoncognito.com" in provider._upstream_authorization_endpoint

    def test_token_verifier_checks_client_id_not_aud(self):
        """Cognito verifier should check client_id claim, not aud."""
        with mock_cognito_oidc_discovery():
            provider = AWSCognitoProvider(
                user_pool_id="us-east-1_XXXXXXXXX",
                client_id="test_client",
                client_secret="test_secret",
                base_url="https://example.com",
                jwt_signing_key="test-secret",
            )

            verifier = provider.get_token_verifier()

            assert verifier._expected_client_id == "test_client"
            assert verifier.audience is None

    def test_token_verifier_supports_audience_override(self):
        """Audience param maps to client_id validation in Cognito verifier."""
        with mock_cognito_oidc_discovery():
            provider = AWSCognitoProvider(
                user_pool_id="us-east-1_XXXXXXXXX",
                client_id="test_client",
                client_secret="test_secret",
                base_url="https://example.com",
                jwt_signing_key="test-secret",
            )

            verifier = provider.get_token_verifier(audience="custom-audience")

            assert verifier._expected_client_id == "custom-audience"
            assert verifier.audience is None


class TestAWSCognitoIssuerValidation:
    """Cognito user pools can use either the original or updated OIDC issuer.

    Discovery on `cognito-idp` always advertises the original issuer host even
    when a pool is configured for the updated `issuer-cognito-idp` host. Both
    issuers identify the same user pool and must validate against the provider.
    """

    POOL_ID = "us-east-1_XXXXXXXXX"
    ORIGINAL_ISSUER = f"https://cognito-idp.us-east-1.amazonaws.com/{POOL_ID}"
    UPDATED_ISSUER = f"https://issuer-cognito-idp.us-east-1.amazonaws.com/{POOL_ID}"

    @pytest.fixture
    def key_pair(self) -> RSAKeyPair:
        return RSAKeyPair.generate()

    def _build_provider(
        self,
        *,
        discovered_issuer: str = ORIGINAL_ISSUER,
    ) -> AWSCognitoProvider:
        with mock_cognito_oidc_discovery(issuer=discovered_issuer):
            return AWSCognitoProvider(
                user_pool_id=self.POOL_ID,
                aws_region="us-east-1",
                client_id="app-client",
                client_secret="test_secret",
                base_url="https://example.com",
                jwt_signing_key="test-signing-key-1234",
            )

    @pytest.mark.parametrize(
        "token_issuer",
        [ORIGINAL_ISSUER, UPDATED_ISSUER],
        ids=["original-issuer", "updated-issuer"],
    )
    async def test_accepts_original_and_updated_issuers(
        self,
        key_pair: RSAKeyPair,
        token_issuer: str,
    ):
        """Tokens from either official Cognito issuer validate and preserve claims."""
        provider = self._build_provider()
        token = key_pair.create_token(
            subject="user-123",
            issuer=token_issuer,
            scopes=["openid"],
            additional_claims={
                "client_id": "app-client",
                "username": "alice",
                "cognito:groups": ["admins"],
                "extra_claim": "dropped",
            },
        )

        # Verify both the verifier wired into OAuthProxy and a freshly created one.
        for verifier in (provider._token_validator, provider.get_token_verifier()):
            assert isinstance(verifier, AWSCognitoTokenVerifier)
            verifier.public_key = key_pair.public_key
            verifier.jwks_uri = None

            access_token = await verifier.verify_token(token)
            assert access_token is not None
            assert access_token.client_id == "app-client"
            assert access_token.subject == "user-123"
            assert access_token.claims == {
                "sub": "user-123",
                "username": "alice",
                "cognito:groups": ["admins"],
            }

    @pytest.mark.parametrize(
        "token_issuer",
        [ORIGINAL_ISSUER, UPDATED_ISSUER],
        ids=["original-issuer", "updated-issuer"],
    )
    async def test_accepts_both_when_discovery_advertises_updated_issuer(
        self,
        key_pair: RSAKeyPair,
        token_issuer: str,
    ):
        """When discovery returns the updated host, both issuers are still accepted."""
        provider = self._build_provider(discovered_issuer=self.UPDATED_ISSUER)
        verifier = provider.get_token_verifier()
        verifier.public_key = key_pair.public_key
        verifier.jwks_uri = None

        token = key_pair.create_token(
            issuer=token_issuer,
            additional_claims={"client_id": "app-client"},
        )
        assert await verifier.verify_token(token) is not None

    @pytest.mark.parametrize(
        "bad_issuer",
        [
            "https://cognito-idp.us-east-1.amazonaws.com/us-east-1_OTHERPOOL",
            "https://issuer-cognito-idp.us-east-1.amazonaws.com/us-east-1_OTHERPOOL",
            "https://cognito-idp.eu-west-1.amazonaws.com/us-east-1_XXXXXXXXX",
            "https://issuer-cognito-idp.eu-west-1.amazonaws.com/us-east-1_XXXXXXXXX",
            "https://evil.example.com/us-east-1_XXXXXXXXX",
            "https://issuer-cognito-idp.us-east-1.amazonaws.com.evil.com/us-east-1_XXXXXXXXX",
            "http://issuer-cognito-idp.us-east-1.amazonaws.com/us-east-1_XXXXXXXXX",
            "https://issuer-cognito-idp.us-east-1.amazonaws.com/us-east-1_XXXXXXXXX/",
            "https://issuer-cognito-idp.us-east-1.amazonaws.com/us-east-1_XXXXXXXXX/extra",
        ],
    )
    async def test_rejects_untrusted_issuers(
        self,
        key_pair: RSAKeyPair,
        bad_issuer: str,
    ):
        """Any issuer other than this pool's original or updated Cognito URL is rejected."""
        provider = self._build_provider()
        verifier = provider.get_token_verifier()
        verifier.public_key = key_pair.public_key
        verifier.jwks_uri = None

        token = key_pair.create_token(
            issuer=bad_issuer,
            additional_claims={"client_id": "app-client"},
        )
        assert await verifier.verify_token(token) is None

    async def test_updated_issuer_still_enforces_client_id(self, key_pair: RSAKeyPair):
        """Updated-issuer tokens with a mismatched client_id are still rejected."""
        provider = self._build_provider()
        verifier = provider.get_token_verifier()
        verifier.public_key = key_pair.public_key
        verifier.jwks_uri = None

        token = key_pair.create_token(
            issuer=self.UPDATED_ISSUER,
            additional_claims={"client_id": "other-client"},
        )
        assert await verifier.verify_token(token) is None

    @pytest.mark.parametrize(
        ("discovered", "expected_alternate"),
        [
            (
                "https://cognito-idp.us-gov-west-1.amazonaws.com/us-gov-west-1_XXXXXXXXX",
                "https://issuer-cognito-idp.us-gov-west-1.amazonaws.com/us-gov-west-1_XXXXXXXXX",
            ),
            (
                "https://cognito-idp.cn-north-1.amazonaws.com.cn/cn-north-1_XXXXXXXXX",
                "https://issuer-cognito-idp.cn-north-1.amazonaws.com.cn/cn-north-1_XXXXXXXXX",
            ),
            (
                "https://issuer-cognito-idp.eu-central-1.amazonaws.com/eu-central-1_XXXXXXXXX",
                "https://cognito-idp.eu-central-1.amazonaws.com/eu-central-1_XXXXXXXXX",
            ),
        ],
    )
    def test_expected_issuers_for_cognito_partitions(
        self,
        discovered: str,
        expected_alternate: str,
    ):
        """Cognito issuer pairing supports commercial, GovCloud, and China partitions."""
        assert _cognito_expected_issuers(discovered) == [
            discovered,
            expected_alternate,
        ]

    @pytest.mark.parametrize(
        "non_cognito_issuer",
        [
            "https://auth.example.com/us-east-1_XXXXXXXXX",
            "https://cognito-idp.us-east-1.amazonaws.com.evil.com/us-east-1_XXXXXXXXX",
            "http://cognito-idp.us-east-1.amazonaws.com/us-east-1_XXXXXXXXX",
            "https://cognito-idp.us-east-1.amazonaws.com:8443/us-east-1_XXXXXXXXX",
            "https://cognito-idp.us-east-1.amazonaws.com/",
            "https://cognito-idp.us-east-1.amazonaws.com/us-east-1_XXXXXXXXX/extra",
            "https://cognito-idp.us-east-1.amazonaws.com/us-east-1_XXXXXXXXX?foo=bar",
            "https://cognito-idp.us-east-1.amazonaws.com/..",
        ],
    )
    def test_non_cognito_or_malformed_issuer_not_widened(
        self,
        non_cognito_issuer: str,
    ):
        """Non-Cognito or malformed issuer URLs are returned unchanged."""
        assert _cognito_expected_issuers(non_cognito_issuer) == non_cognito_issuer

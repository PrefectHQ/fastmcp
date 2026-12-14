"""OAuth providers should forward `client_registration_ttl_seconds` to their proxy base."""

import inspect
from unittest.mock import patch

import pytest

from fastmcp.server.auth.oidc_proxy import OIDCProxy
from fastmcp.server.auth.providers.auth0 import Auth0Provider
from fastmcp.server.auth.providers.aws import AWSCognitoProvider
from fastmcp.server.auth.providers.azure import AzureProvider
from fastmcp.server.auth.providers.clerk import ClerkProvider
from fastmcp.server.auth.providers.discord import DiscordProvider
from fastmcp.server.auth.providers.github import GitHubProvider
from fastmcp.server.auth.providers.google import GoogleProvider
from fastmcp.server.auth.providers.huggingface import HuggingFaceProvider
from fastmcp.server.auth.providers.oci import OCIProvider
from fastmcp.server.auth.providers.workos import WorkOSProvider

BASE_URL = "https://resource.example.test"

# Constructor kwargs for the providers that reach OAuthProxy.__init__ without
# performing network I/O (no OIDC discovery, no JWKS fetch at construction).
OAUTH_KWARGS: list[tuple[type, dict]] = [
    (GoogleProvider, {"client_id": "test", "client_secret": "secret"}),
    (GitHubProvider, {"client_id": "test", "client_secret": "secret"}),
    (DiscordProvider, {"client_id": "test", "client_secret": "secret"}),
    (HuggingFaceProvider, {"client_id": "test", "client_secret": "secret"}),
    (
        ClerkProvider,
        {
            "domain": "clerk.example.test",
            "client_id": "test",
            "client_secret": "secret",
        },
    ),
    (
        WorkOSProvider,
        {
            "client_id": "test",
            "client_secret": "secret",
            "authkit_domain": "https://authkit.example.test",
        },
    ),
    (
        AzureProvider,
        {
            "client_id": "test",
            "client_secret": "secret",
            "tenant_id": "test-tenant",
            "required_scopes": ["read"],
        },
    ),
]

# Constructor kwargs for the OIDC providers. Their base __init__ performs
# discovery against `config_url`, so the constructor is intercepted instead.
OIDC_KWARGS: list[tuple[type, dict]] = [
    (
        Auth0Provider,
        {
            "config_url": "https://auth.example.test/.well-known/openid-configuration",
            "client_id": "test",
            "client_secret": "secret",
            "audience": "test-audience",
        },
    ),
    (
        AWSCognitoProvider,
        {
            "user_pool_id": "us-east-1_test",
            "client_id": "test",
            "client_secret": "secret",
        },
    ),
    (
        OCIProvider,
        {
            "config_url": "https://auth.example.test/.well-known/openid-configuration",
            "client_id": "test",
            "client_secret": "secret",
        },
    ),
]


@pytest.mark.parametrize(
    "provider",
    [
        Auth0Provider,
        AWSCognitoProvider,
        AzureProvider,
        ClerkProvider,
        DiscordProvider,
        GitHubProvider,
        GoogleProvider,
        HuggingFaceProvider,
        OCIProvider,
        WorkOSProvider,
    ],
)
def test_client_registration_ttl_seconds_is_public_parameter(provider: type) -> None:
    signature = inspect.signature(provider)
    assert "client_registration_ttl_seconds" in signature.parameters
    assert signature.parameters["client_registration_ttl_seconds"].default is None


@pytest.mark.parametrize(("provider", "kwargs"), OAUTH_KWARGS)
def test_oauth_providers_forward_registration_ttl(provider: type, kwargs: dict) -> None:
    instance = provider(
        **kwargs,
        base_url=BASE_URL,
        client_registration_ttl_seconds=3600,
    )
    assert instance._client_registration_ttl_seconds == 3600


@pytest.mark.parametrize(("provider", "kwargs"), OIDC_KWARGS)
def test_oidc_providers_forward_registration_ttl(provider: type, kwargs: dict) -> None:
    with patch.object(OIDCProxy, "__init__", return_value=None) as base_init:
        provider(
            **kwargs,
            base_url=BASE_URL,
            client_registration_ttl_seconds=3600,
        )
    assert base_init.call_args.kwargs["client_registration_ttl_seconds"] == 3600


def test_oauth_provider_default_leaves_registrations_persistent() -> None:
    instance = GoogleProvider(
        client_id="test",
        client_secret="secret",
        base_url=BASE_URL,
    )
    assert instance._client_registration_ttl_seconds is None

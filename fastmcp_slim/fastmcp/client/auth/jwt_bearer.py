"""JWT bearer grant (RFC 7523 §2.1) client authentication for FastMCP.

`JWTBearerOAuthProvider` lets a workload call a protected MCP server with a
JWT its platform signed for it, such as a workload authorization grant. The
client presents the JWT at the authorization server's token endpoint with the
`urn:ietf:params:oauth:grant-type:jwt-bearer` grant and no client
authentication: the JWT is the credential, and no client registration is
needed.
"""

from __future__ import annotations

import uuid
from collections.abc import Awaitable, Callable
from typing import Any

from key_value.aio.protocols import AsyncKeyValue
from mcp.shared.auth import JWT_BEARER_GRANT_TYPE
from typing_extensions import override

from fastmcp.client.auth.client_credentials import PrivateKeyJWTOAuthProvider

__all__ = ["JWTBearerOAuthProvider"]

#: Prefix of the client ID the SDK's flow expects. Never sent: this grant
#: carries no client authentication. It only namespaces the token cache.
_CACHE_ID_PREFIX = "jwt-bearer"


class JWTBearerOAuthProvider(PrivateKeyJWTOAuthProvider):
    """OAuth provider for the JWT bearer grant (RFC 7523 §2.1).

    The ``assertion_provider`` callback receives the authorization server's
    issuer identifier, which is the JWT's required audience, and returns the
    signed JWT. Fetch it from your agent platform or workload identity
    provider each time: grants are short-lived and single-use, so a fresh one
    is requested whenever the access token runs out. No refresh token is used.

    Example:
        ```python
        from fastmcp import Client
        from fastmcp.client.auth import JWTBearerOAuthProvider


        async def get_grant(audience: str) -> str:
            # Ask your agent platform for a grant addressed to `audience`.
            return await my_platform.sign_grant(audience=audience)


        auth = JWTBearerOAuthProvider(
            assertion_provider=get_grant,
            issuer="https://auth.example.com",
        )

        async with Client("https://example.com/mcp", auth=auth) as client:
            await client.list_tools()
        ```
    """

    def __init__(
        self,
        mcp_url: str | None = None,
        *,
        assertion_provider: Callable[[str], Awaitable[str]],
        scopes: str | list[str] | None = None,
        issuer: str | None = None,
        token_storage: AsyncKeyValue | None = None,
        cache_key: str | None = None,
    ) -> None:
        """Initialize a JWT bearer grant OAuth provider.

        Args:
            mcp_url: Full URL to the MCP endpoint (e.g. "https://host/mcp").
                Optional when the provider is passed to `Client(auth=...)`, which
                supplies the URL automatically from the transport.
            assertion_provider: Async callback that receives the authorization
                server's issuer identifier (the JWT audience) and returns the
                signed JWT to present as the grant.
            scopes: OAuth scopes to request, as a space-separated string or a list
                of strings.
            issuer: The issuer identifier of the authorization server the JWT is
                meant for. Grants are only requested, and token requests only
                built, once metadata for this issuer has been discovered;
                otherwise the flow stops with `OAuthFlowError`. Without it, the
                MCP server decides which authorization server receives the grant,
                so always pass it.
            token_storage: An AsyncKeyValue-compatible token store. Tokens are kept
                in memory if not provided.
            cache_key: Names the workload whose tokens this provider caches in
                ``token_storage``, such as its agent or workload ID. Providers
                that share a store only reuse each other's tokens when they pass
                the same key. Without one, each provider caches under its own
                random key, so a token is never reused across providers or
                restarts.
        """
        identity = cache_key if cache_key is not None else uuid.uuid4().hex
        super().__init__(
            mcp_url,
            client_id=f"{_CACHE_ID_PREFIX}:{identity}",
            assertion_provider=assertion_provider,
            scopes=scopes,
            issuer=issuer,
            token_storage=token_storage,
        )

    @override
    def _bind(self, mcp_url: str) -> None:
        was_bound = self._bound
        super()._bind(mcp_url)
        if was_bound:
            return
        # Describe this grant to the SDK flow: no client authentication, and no
        # refresh tokens (so scope selection never asks for offline_access).
        self.context.client_metadata.grant_types = [JWT_BEARER_GRANT_TYPE]
        self.context.client_metadata.token_endpoint_auth_method = "none"

    @override
    async def _add_client_authentication_jwt(
        self, *, token_data: dict[str, Any]
    ) -> None:
        # The inherited token request is a client_credentials grant that
        # authenticates the client with a JWT. Present the JWT as the grant
        # itself instead (RFC 7523 §2.1), with no client authentication.
        if not self.context.oauth_metadata:
            raise RuntimeError("Missing OAuth metadata for the JWT bearer grant")
        audience = str(self.context.oauth_metadata.issuer)
        token_data["grant_type"] = JWT_BEARER_GRANT_TYPE
        token_data["assertion"] = await self._assertion_provider(audience)

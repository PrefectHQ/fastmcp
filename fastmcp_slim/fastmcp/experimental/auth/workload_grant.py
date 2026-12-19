"""Server-side workload authorization grant (WAG) support for FastMCP.

Experimental: workload authorization grants follow an early IETF draft
(draft-carleton-workload-authz-grant) and an experimental MCP extension. This
API may change without deprecation.

A workload authorization grant lets an unattended agent call an MCP server as
itself. The platform that runs the agent signs a short-lived JWT naming the
agent (`sub`) and the authorization server (`aud`). The agent presents it at the
token endpoint with the RFC 7523 `jwt-bearer` grant, without client
authentication or a client registration, and receives a short-lived access
token. The server trusts each platform once, by its issuer, and decides with
its own policy what each agent may do.

This module provides:

- `WorkloadGrant`: a pydantic config model attached to `OAuthProxy` via the
  `workload_grant` parameter.
- `WorkloadGrantValidator`: validates a grant against the trusted platforms,
  reusing the trusted-issuer checks shared with SEP-990 identity assertions.
"""

from __future__ import annotations

import inspect
from collections.abc import Awaitable, Callable
from typing import Any

from pydantic import Field

from fastmcp.server.auth.identity_assertion import (
    IdentityAssertionError,
    TrustedIssuerConfig,
    TrustedIssuerValidator,
)
from fastmcp.utilities.logging import get_logger

logger = get_logger(__name__)

#: Grant profile advertised in `authorization_grant_profiles_supported`.
WAG_GRANT_PROFILE = "urn:ietf:params:oauth:grant-profile:wag"

#: JOSE header `typ` a workload authorization grant carries.
WAG_TYP = "oauth-wag+jwt"

#: Policy hook: receives the grant's verified claims, returns whether the
#: workload may get a token.
WorkloadPolicy = Callable[[dict[str, Any]], bool | Awaitable[bool]]


class WorkloadGrant(TrustedIssuerConfig):
    """Configuration for accepting workload authorization grants.

    Experimental: this API may change without deprecation.

    When attached to an :class:`~fastmcp.server.auth.oauth_proxy.OAuthProxy` via
    the `workload_grant` parameter, the proxy's token endpoint accepts the RFC
    7523 `jwt-bearer` grant carrying a workload authorization grant from one of
    the `trusted_issuers`, with no client authentication, and mints a short-lived
    FastMCP access token for the agent the grant names.

    Every agent a trusted platform signs a grant for can get a token unless
    `policy` says otherwise. Use `policy` to allow specific agents, and `scopes`
    to cap what any of them can be granted.

    Example:
        ```python
        from fastmcp.experimental.auth import WorkloadGrant
        from fastmcp.server.auth import OAuthProxy

        RELEASE_AGENT = "wimse://agents.example.com/agent/release-bot"

        auth = OAuthProxy(
            ...,
            workload_grant=WorkloadGrant(
                trusted_issuers=["https://agents.example.com"],
                algorithm="ES256",
                scopes=["deploy"],
                policy=lambda claims: claims["sub"] == RELEASE_AGENT,
            ),
        )
        ```
    """

    scopes: list[str] | None = Field(
        default=None,
        description=(
            "Scopes a workload can be granted. The grant's own `scope` claim and "
            "the token request's `scope` parameter can only narrow this set. When "
            "omitted, the server's own scopes (`valid_scopes`, or the token "
            "verifier's required scopes) are the limit. A workload that asks for a "
            "scope outside the allowed set is refused with `invalid_scope`."
        ),
    )
    policy: WorkloadPolicy | None = Field(
        default=None,
        description=(
            "Optional callable (sync or async) that receives the grant's verified "
            "claims and returns whether the workload may get a token. Identify an "
            "agent by `iss` and `sub` together: a `sub` is only unique within its "
            "platform. When omitted, every workload of a trusted issuer is accepted."
        ),
        exclude=True,
    )

    async def allows(self, claims: dict[str, Any]) -> bool:
        """Run `policy` on verified claims; True when no policy is set."""
        if self.policy is None:
            return True
        result = self.policy(claims)
        if inspect.isawaitable(result):
            result = await result
        return bool(result)


class WorkloadGrantValidator(TrustedIssuerValidator):
    """Validates workload authorization grants.

    Applies the shared trusted-issuer checks with the `oauth-wag+jwt` type. A
    discovered OIDC document must name the issuer it was fetched for, and a
    `jti` is tracked per issuer, since the draft scopes `sub` and `jti` to the
    platform that signed them.
    """

    expected_typ = WAG_TYP
    require_discovery_issuer_match = True

    def __init__(self, config: WorkloadGrant, audience: str):
        super().__init__(config, audience)
        self.config: WorkloadGrant = config

    async def validate(self, assertion: str) -> dict[str, Any]:
        """Validate a workload authorization grant and return its claims.

        Raises:
            IdentityAssertionError: If the grant is invalid for any reason.
        """
        claims = await self._verify(assertion)
        self._consume_jti(claims, key=f"{claims['iss']}\x00{claims.get('jti')}")
        logger.debug(
            "Workload grant validated for subject=%s issuer=%s",
            claims["sub"],
            claims["iss"],
        )
        return claims


__all__ = [
    "WAG_GRANT_PROFILE",
    "WAG_TYP",
    "IdentityAssertionError",
    "WorkloadGrant",
    "WorkloadGrantValidator",
    "WorkloadPolicy",
]

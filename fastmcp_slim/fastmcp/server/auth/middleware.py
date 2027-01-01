"""Enhanced authentication middleware with better error messages.

This module provides enhanced versions of MCP SDK authentication middleware
that return more helpful error messages for developers troubleshooting
authentication issues.

Implements RFC 6750 §3.1 compliance by distinguishing between missing
authentication (no error attribute) and invalid authentication (with error).
"""

from __future__ import annotations

import json
from collections.abc import Callable, Mapping, Sequence
from contextvars import ContextVar
from dataclasses import dataclass, replace
from typing import Any

from mcp.server.auth.middleware.bearer_auth import (
    AuthenticatedUser,
)
from mcp.server.auth.middleware.bearer_auth import (
    BearerAuthBackend as SDKBearerAuthBackend,
)
from mcp.server.auth.middleware.bearer_auth import (
    RequireAuthMiddleware as SDKRequireAuthMiddleware,
)
from pydantic import AnyHttpUrl
from starlette.requests import HTTPConnection
from starlette.types import Receive, Scope, Send

from fastmcp.utilities.logging import get_logger

logger = get_logger(__name__)

# Per-request record that a JWT passed every check except required_scopes.
# JWTVerifier still returns None, so the request never becomes authenticated.
_http_auth_active: ContextVar[bool] = ContextVar(
    "fastmcp_http_auth_active", default=False
)


@dataclass(frozen=True)
class UnderscopedTokenRejection:
    """Scope shortfall recorded by the verifier that rejected a valid JWT."""

    claims: Mapping[str, Any]
    missing_scopes: tuple[str, ...]
    challenge_scopes: tuple[str, ...]
    # Reports whether the serving provider's challenge for a set of required
    # scopes is a configured list that cannot be narrowed.
    has_fixed_challenge_scopes: Callable[[list[str]], bool] | None = None


_underscoped_token_rejection: ContextVar[UnderscopedTokenRejection | None] = ContextVar(
    "fastmcp_underscoped_token_rejection", default=None
)


def reset_underscoped_token_rejection() -> None:
    """Clear any recorded scope shortfall for the current request."""
    _underscoped_token_rejection.set(None)


def restore_underscoped_token_rejection(
    rejection: UnderscopedTokenRejection | None,
) -> None:
    """Replace the current request's recorded scope shortfall."""
    _underscoped_token_rejection.set(rejection)


def record_underscoped_token_rejection(
    claims: Mapping[str, Any],
    *,
    missing_scopes: Sequence[str],
    challenge_scopes: Sequence[str],
) -> None:
    """Remember that HTTP auth rejected a fully validated JWT for missing scopes.

    MultiAuth may try several verifiers for one request. Keep the first recorded
    shortfall so a later source cannot replace the scopes of the verifier that
    already rejected this token.
    """
    if not _http_auth_active.get():
        return
    if _underscoped_token_rejection.get() is not None:
        return
    _underscoped_token_rejection.set(
        UnderscopedTokenRejection(
            claims=claims,
            missing_scopes=tuple(missing_scopes),
            challenge_scopes=tuple(challenge_scopes),
        )
    )


def underscoped_token_rejection() -> UnderscopedTokenRejection | None:
    """Return the recorded scope shortfall for the current request, if any."""
    return _underscoped_token_rejection.get()


def translate_underscoped_token_rejection(provider: object) -> None:
    """Translate the recorded shortfall through the provider that produced it.

    Providers that wrap another verifier, such as `RemoteAuthProvider`, may
    define their own `get_challenge_scopes` translation. Applying it here keeps
    that translation when the provider is one of several MultiAuth sources.
    """
    pending = underscoped_token_rejection()
    translate = getattr(provider, "_translate_missing_scopes", None)
    if pending is None or translate is None:
        return
    translated = translate(list(pending.missing_scopes), list(pending.challenge_scopes))
    _underscoped_token_rejection.set(
        replace(pending, challenge_scopes=tuple(translated))
    )


class BearerAuthBackend(SDKBearerAuthBackend):
    """SDK bearer backend that scopes JWT scope shortfalls to the current request."""

    async def authenticate(self, conn: HTTPConnection):
        reset_underscoped_token_rejection()
        token = _http_auth_active.set(True)
        try:
            result = await super().authenticate(conn)
            pending = underscoped_token_rejection()
            has_fixed = getattr(
                self.token_verifier, "_has_fixed_challenge_scopes", None
            )
            translate = getattr(self.token_verifier, "_translate_missing_scopes", None)
            if pending is not None and has_fixed is not None and translate is not None:
                translated = translate(
                    list(pending.missing_scopes), list(pending.challenge_scopes)
                )
                _underscoped_token_rejection.set(
                    replace(
                        pending,
                        challenge_scopes=tuple(translated),
                        has_fixed_challenge_scopes=has_fixed,
                    )
                )
            return result
        finally:
            _http_auth_active.reset(token)


class RequireAuthMiddleware(SDKRequireAuthMiddleware):
    """Enhanced authentication middleware with detailed error messages.

    Extends the SDK's RequireAuthMiddleware to provide more actionable
    error messages when authentication fails. This helps developers
    understand what went wrong and how to fix it.

    Also implements RFC 6750 §3.1 compliance by distinguishing between
    missing authentication (initial discovery) and invalid authentication
    (token validation failure).
    """

    def __init__(
        self,
        app: Any,
        required_scopes: list[str],
        resource_metadata_url: AnyHttpUrl | None = None,
        challenge_scopes: list[str] | None = None,
    ) -> None:
        super().__init__(app, required_scopes, resource_metadata_url)
        self.challenge_scopes = (
            required_scopes if challenge_scopes is None else challenge_scopes
        )

    async def __call__(
        self,
        scope: Scope,
        receive: Receive,
        send: Send,
    ) -> None:
        """Process ASGI scope, distinguishing missing vs invalid auth.

        Per RFC 6750 §3.1:
        - Missing auth (no Bearer credentials) → 401 without error attribute
        - Invalid auth (Bearer credentials present) → 401 with error attribute

        An Authorization header using another scheme (e.g. Basic) is an
        unsupported authentication method, which §3.1 treats like missing
        authentication.

        This ensures OAuth flow initialization works correctly in MCP clients
        during initial discovery phase.

        Args:
            scope: ASGI scope
            receive: ASGI receive callable
            send: ASGI send callable
        """
        if scope["type"] != "http":
            await self.app(scope, receive, send)
            return

        # Check if Bearer credentials are present. This mirrors the SDK's
        # BearerAuthBackend, which ignores any other Authorization scheme.
        headers = scope.get("headers", [])
        has_bearer_credentials = any(
            name.lower() == b"authorization" and value[:7].lower() == b"bearer "
            for name, value in headers
        )

        if not has_bearer_credentials:
            # Per RFC 6750 §3.1: missing auth should not include error attribute
            await self._send_missing_auth(send)
            return

        # JWTVerifier still returns None for a missing required scope, so the
        # SDK would answer 401. A recorded scope shortfall is a 403 instead.
        if not isinstance(scope.get("user"), AuthenticatedUser):
            pending = underscoped_token_rejection()
            if pending is not None:
                missing_scope = (
                    pending.missing_scopes[0]
                    if pending.missing_scopes
                    else "required scopes"
                )
                await self._send_auth_error(
                    send,
                    status_code=403,
                    error="insufficient_scope",
                    description=f"Required scope: {missing_scope}",
                    challenge_scopes=self._missing_challenge_scopes(pending),
                )
                return

        # Bearer credentials are present - use parent's validation logic
        # This will check token validity and call _send_auth_error if invalid
        await super().__call__(scope, receive, send)

    async def _send_missing_auth(self, send: Send) -> None:
        """Send 401 response for missing authentication (RFC 6750 §3.1 compliant).

        When a request lacks any authentication information, per RFC 6750 §3.1:
        "If the request lacks any authentication information, the error
        attribute SHOULD NOT be included."

        This allows MCP clients to properly initiate OAuth flow during
        initial discovery phase.

        Args:
            send: ASGI send callable
        """
        www_auth_parts = self._challenge_context()

        www_authenticate = (
            ("Bearer " + ", ".join(www_auth_parts)) if www_auth_parts else "Bearer"
        )

        await send(
            {
                "type": "http.response.start",
                "status": 401,
                "headers": [
                    (b"content-length", b"0"),
                    (b"www-authenticate", www_authenticate.encode()),
                ],
            }
        )
        await send({"type": "http.response.body", "body": b""})

        logger.debug(
            "Missing auth: sent 401 without error attribute (RFC 6750 §3.1 compliant)"
        )

    def _missing_challenge_scopes(
        self, pending: UnderscopedTokenRejection
    ) -> list[str]:
        """Return request-facing scopes for the shortfall that caused this 403.

        An explicitly configured challenge, such as `RemoteAuthProvider`'s
        `challenge_scopes`, replaces the full required set and defines no
        translation for individual scopes. It is kept whole, including when it
        is empty. Otherwise use the missing scopes as translated by
        `get_challenge_scopes`; under MultiAuth that is the translation of the
        source that rejected the token.
        """
        has_fixed = pending.has_fixed_challenge_scopes
        if has_fixed is not None and has_fixed(list(self.required_scopes)):
            return list(self.challenge_scopes)
        return list(pending.challenge_scopes)

    def _challenge_context(
        self, challenge_scopes: list[str] | None = None
    ) -> list[str]:
        """Build shared scope and resource metadata challenge parameters."""
        parts = []
        scopes = self.challenge_scopes if challenge_scopes is None else challenge_scopes
        if scopes:
            scope_value = " ".join(scopes)
            parts.append(f'scope="{scope_value}"')
        if self.resource_metadata_url:
            parts.append(f'resource_metadata="{self.resource_metadata_url}"')
        return parts

    async def _send_auth_error(
        self,
        send: Send,
        status_code: int,
        error: str,
        description: str,
        challenge_scopes: list[str] | None = None,
    ) -> None:
        """Send an authentication error response with enhanced error messages.

        Overrides the SDK's _send_auth_error to provide more detailed
        error descriptions that help developers troubleshoot authentication
        issues.

        Args:
            send: ASGI send callable
            status_code: HTTP status code (401 or 403)
            error: OAuth error code
            description: Base error description
        """
        # Enhance error descriptions based on error type
        enhanced_description = description

        if error == "invalid_token" and status_code == 401:
            # This is the "Authentication required" error
            enhanced_description = (
                "Authentication failed. The provided bearer token is invalid, expired, or no longer recognized by the server. "
                "To resolve: clear authentication tokens in your MCP client and reconnect. "
                "Your client should automatically re-register and obtain new tokens."
            )
        elif error == "insufficient_scope":
            # Scope error - already has good detail from SDK
            pass

        # Build WWW-Authenticate header value
        www_auth_parts = [
            f'error="{error}"',
            f'error_description="{enhanced_description}"',
        ]
        www_auth_parts.extend(self._challenge_context(challenge_scopes))

        www_authenticate = f"Bearer {', '.join(www_auth_parts)}"

        # Send response
        body = {"error": error, "error_description": enhanced_description}
        body_bytes = json.dumps(body).encode()

        await send(
            {
                "type": "http.response.start",
                "status": status_code,
                "headers": [
                    (b"content-type", b"application/json"),
                    (b"content-length", str(len(body_bytes)).encode()),
                    (b"www-authenticate", www_authenticate.encode()),
                ],
            }
        )

        await send(
            {
                "type": "http.response.body",
                "body": body_bytes,
            }
        )

        logger.info(
            "Auth error returned: %s (status=%d)",
            error,
            status_code,
        )

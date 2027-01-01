from __future__ import annotations

import hashlib
import json
import time
from collections.abc import Awaitable, Callable, Mapping, Sequence
from dataclasses import dataclass
from typing import TYPE_CHECKING, Any
from urllib.parse import urlparse

import anyio
import httpx2
from joserfc.errors import JoseError
from joserfc.jws import extract_compact
from mcp.server.auth.handlers.metadata import MetadataHandler
from mcp.server.auth.handlers.token import TokenErrorResponse
from mcp.server.auth.handlers.token import TokenHandler as _SDKTokenHandler
from mcp.server.auth.json_response import PydanticJSONResponse
from mcp.server.auth.middleware.auth_context import AuthContextMiddleware
from mcp.server.auth.middleware.client_auth import (
    AuthenticationError,
    ClientAuthenticator,
)
from mcp.server.auth.middleware.client_auth import (
    ClientAuthenticator as _SDKClientAuthenticator,
)
from mcp.server.auth.provider import (
    AccessToken as _SDKAccessToken,
)
from mcp.server.auth.provider import (
    AuthorizationCode,
    IdentityAssertionParams,
    OAuthAuthorizationServerProvider,
    RefreshToken,
    TokenError,
    principal_components,
)
from mcp.server.auth.provider import (
    TokenVerifier as TokenVerifierProtocol,
)
from mcp.server.auth.routes import (
    build_metadata,
    cors_middleware,
    create_auth_routes,
    create_protected_resource_routes,
)
from mcp.server.auth.settings import (
    ClientRegistrationOptions,
    RevocationOptions,
)
from mcp.server.transport_security import (
    DEFAULT_MAX_REQUEST_BODY_SIZE,
    RequestBodyLimitMiddleware,
)
from mcp.shared.auth import JWT_BEARER_GRANT_TYPE, OAuthClientInformationFull
from mcp.shared.inbound import MCP_PROTOCOL_VERSION_HEADER
from pydantic import AnyHttpUrl, Field
from starlette.datastructures import FormData
from starlette.middleware import Middleware
from starlette.middleware.authentication import AuthenticationMiddleware
from starlette.middleware.cors import CORSMiddleware
from starlette.requests import Request
from starlette.responses import JSONResponse, Response
from starlette.routing import Route, request_response
from starlette.types import ASGIApp

from fastmcp.server.auth.middleware import (
    BearerAuthBackend,
    translate_underscoped_token_rejection,
    underscoped_token_rejection,
)
from fastmcp.utilities.logging import get_logger

if TYPE_CHECKING:
    from fastmcp.server.auth.cimd import CIMDClientManager

logger = get_logger(__name__)


def body_limited_endpoint(
    handler: Callable[[Request], Response | Awaitable[Response]],
) -> ASGIApp:
    """Wrap an OAuth endpoint with the SDK's request body size limit.

    `create_auth_routes` applies this limit to every endpoint that reads a
    request body. Routes FastMCP builds in place of (or alongside) the SDK's
    must apply it too, or a client can send an unbounded body.
    """
    return RequestBodyLimitMiddleware(
        request_response(handler), DEFAULT_MAX_REQUEST_BODY_SIZE
    )


def body_limited_cors_endpoint(
    handler: Callable[[Request], Response | Awaitable[Response]],
    allow_methods: list[str],
) -> ASGIApp:
    """Like the SDK's `cors_middleware`, with its request body size limit.

    CORS stays outermost, as in `create_auth_routes`, so a 413 still carries
    CORS headers.
    """
    return CORSMiddleware(
        app=body_limited_endpoint(handler),
        allow_origins="*",
        allow_methods=allow_methods,
        allow_headers=[MCP_PROTOCOL_VERSION_HEADER],
    )


class AccessToken(_SDKAccessToken):
    """AccessToken that includes all JWT claims."""

    claims: dict[str, Any] = Field(default_factory=dict)  # ty:ignore[incompatible-mutable-override]
    original_client_id: str | None = None
    """Client ID before MultiAuth qualified it with its configured source."""


def _assertion_typ(form_data: FormData) -> str | None:
    """Read the unverified JOSE `typ` of a jwt-bearer `assertion`, for routing only."""
    from fastmcp.utilities.auth import decode_jwt_header

    assertion = form_data.get("assertion")
    if not isinstance(assertion, str) or not assertion:
        return None
    try:
        header = decode_jwt_header(assertion)
    except (ValueError, KeyError, IndexError):
        return None
    if not isinstance(header, dict):
        return None
    typ = header.get("typ")
    return typ if isinstance(typ, str) else None


@dataclass
class TokenHandler(_SDKTokenHandler):
    """TokenHandler that returns MCP-compliant error responses.

    This handler addresses two SDK issues:

    1. Error code: The SDK returns `unauthorized_client` for client authentication
       failures, but RFC 6749 Section 5.2 requires `invalid_client` with HTTP 401.
       This distinction matters for client re-registration behavior.

    2. Status code: The SDK returns HTTP 400 for all token errors including
       `invalid_grant` (expired/invalid tokens). However, the MCP spec requires:
       "Invalid or expired tokens MUST receive a HTTP 401 response."

    This handler transforms responses to be compliant with both OAuth 2.1 and MCP specs.
    """

    workload_grant_enabled: bool = False

    async def handle(self, request: Any):
        """Wrap SDK handle() and transform auth error responses.

        The SEP-990 jwt-bearer (ID-JAG) grant is dispatched here rather than by
        the SDK. The SDK requires a confidential client (a stored client_secret)
        before it will call `exchange_identity_assertion`. FastMCP OAuth-proxy
        clients are always public (`token_endpoint_auth_method="none"`, no stored
        secret), and in the proxy trust model the ID-JAG — validated against a
        trusted issuer — is the authoritative grant, not a per-client secret.
        So when identity assertion is enabled we authenticate the client and
        dispatch the grant ourselves, without the SDK's confidential precondition.

        A workload authorization grant arrives on the same grant type, without
        client authentication; the assertion's `typ` header tells the two apart.
        """
        if self.identity_assertion_enabled or self.workload_grant_enabled:
            jwt_bearer_response = await self._maybe_handle_jwt_bearer(request)
            if jwt_bearer_response is not None:
                return jwt_bearer_response

        response = await super().handle(request)

        # Transform 401 unauthorized_client -> invalid_client
        if response.status_code == 401:
            try:
                body = json.loads(response.body)
                if body.get("error") == "unauthorized_client":
                    return PydanticJSONResponse(
                        content=TokenErrorResponse(
                            error="invalid_client",
                            error_description=body.get("error_description"),
                        ),
                        status_code=401,
                        headers={
                            "Cache-Control": "no-store",
                            "Pragma": "no-cache",
                        },
                    )
            except (json.JSONDecodeError, AttributeError):
                pass  # Not JSON or unexpected format, return as-is

        # Transform 400 invalid_grant -> 401 for expired/invalid tokens
        # Per MCP spec: "Invalid or expired tokens MUST receive a HTTP 401 response."
        if response.status_code == 400:
            try:
                body = json.loads(response.body)
                if body.get("error") == "invalid_grant":
                    return PydanticJSONResponse(
                        content=TokenErrorResponse(
                            error="invalid_grant",
                            error_description=body.get("error_description"),
                        ),
                        status_code=401,
                        headers={
                            "Cache-Control": "no-store",
                            "Pragma": "no-cache",
                        },
                    )
            except (json.JSONDecodeError, AttributeError):
                pass  # Not JSON or unexpected format, return as-is

        return response

    async def _maybe_handle_jwt_bearer(self, request: Request):
        """Dispatch the jwt-bearer grant, or None to fall through.

        Returns a response for the jwt-bearer grant (ID-JAG or workload
        authorization grant), or None when the request is not a jwt-bearer
        grant so the SDK handler runs normally.
        """
        form_data = await request.form()
        if form_data.get("grant_type") != JWT_BEARER_GRANT_TYPE:
            return None

        from fastmcp.experimental.auth.workload_grant import WAG_TYP

        if self.workload_grant_enabled and _assertion_typ(form_data) == WAG_TYP:
            return await self._handle_workload_grant(form_data)
        if not self.identity_assertion_enabled:
            return self._token_error(
                "invalid_grant", "Invalid workload authorization grant"
            )
        return await self._handle_id_jag(request, form_data)

    def _token_error(self, error: str, description: str) -> Response:
        # Per MCP spec, invalid/expired grants MUST return 401.
        status_code = 401 if error == "invalid_grant" else 400
        return PydanticJSONResponse(
            content=TokenErrorResponse(
                error=error,  # ty: ignore[invalid-argument-type]
                error_description=description,
            ),
            status_code=status_code,
            headers={"Cache-Control": "no-store", "Pragma": "no-cache"},
        )

    async def _handle_workload_grant(self, form_data: FormData) -> Response:
        """Exchange a workload authorization grant. No client authentication."""
        assertion = form_data.get("assertion")
        if not isinstance(assertion, str) or not assertion:
            return self._token_error("invalid_request", "Missing assertion")
        exchange = getattr(self.provider, "exchange_workload_grant", None)
        if exchange is None:
            return self._token_error(
                "unsupported_grant_type",
                "The JWT bearer grant is not supported by this authorization server",
            )
        scope = form_data.get("scope")
        resource = form_data.get("resource")
        try:
            tokens = await exchange(
                assertion,
                scopes=scope.split() if isinstance(scope, str) and scope else None,
                resource=resource if isinstance(resource, str) else None,
            )
        except TokenError as e:
            return self._token_error(e.error, e.error_description or "")
        return self.response(tokens)

    async def _handle_id_jag(self, request: Request, form_data: FormData) -> Response:
        """Exchange a SEP-990 ID-JAG for an authenticated client."""

        try:
            client_info = await self.client_authenticator.authenticate_request(request)
        except AuthenticationError as e:
            return PydanticJSONResponse(
                content=TokenErrorResponse(
                    error="invalid_client",
                    error_description=e.message,
                ),
                status_code=401,
                headers={"Cache-Control": "no-store", "Pragma": "no-cache"},
            )

        # Dispatching the jwt-bearer grant ourselves bypasses the SDK's
        # `grant_type not in client_info.grant_types` check, so enforce it here:
        # a client may only use the ID-JAG grant if it registered for it. On the
        # proxy, DCR adds this grant type to registered clients when identity
        # assertion is enabled, so legitimately-registered clients are accepted
        # while clients registered only for authorization_code/refresh_token are not.
        if JWT_BEARER_GRANT_TYPE not in client_info.grant_types:
            return self.response(
                TokenErrorResponse(
                    error="unsupported_grant_type",
                    error_description=(
                        "Unsupported grant type (supported grant types are "
                        f"{client_info.grant_types})"
                    ),
                )
            )

        assertion = form_data.get("assertion")
        if not isinstance(assertion, str) or not assertion:
            return self.response(
                TokenErrorResponse(
                    error="invalid_request",
                    error_description="Missing assertion",
                )
            )

        scope = form_data.get("scope")
        resource = form_data.get("resource")
        params = IdentityAssertionParams(
            assertion=assertion,
            scopes=scope.split(" ") if isinstance(scope, str) and scope else None,
            resource=resource if isinstance(resource, str) else None,
        )

        try:
            tokens = await self.provider.exchange_identity_assertion(
                client_info, params
            )
        except TokenError as e:
            # Per MCP spec, invalid/expired grants MUST return 401 (the SDK path is
            # transformed the same way in handle()).
            status_code = 401 if e.error == "invalid_grant" else 400
            return PydanticJSONResponse(
                content=TokenErrorResponse(
                    error=e.error, error_description=e.error_description
                ),
                status_code=status_code,
                headers={"Cache-Control": "no-store", "Pragma": "no-cache"},
            )

        return self.response(tokens)


# Expected assertion type for private_key_jwt
JWT_BEARER_ASSERTION_TYPE = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"


class PrivateKeyJWTClientAuthenticator(_SDKClientAuthenticator):
    """Client authenticator with private_key_jwt support for CIMD clients.

    Extends the SDK's ClientAuthenticator to add support for the `private_key_jwt`
    authentication method per RFC 7523. This is required for CIMD (Client ID Metadata
    Document) clients that use asymmetric keys for authentication.

    The authenticator:
    1. Delegates to SDK for standard methods (client_secret_basic, client_secret_post, none)
    2. Adds private_key_jwt handling for CIMD clients
    3. Validates JWT assertions against client's JWKS
    """

    def __init__(
        self,
        provider: OAuthAuthorizationServerProvider[Any, Any, Any],
        cimd_manager: CIMDClientManager,
        token_endpoint_url: str,
    ):
        """Initialize the authenticator.

        Args:
            provider: OAuth provider for client lookups
            cimd_manager: CIMD manager for private_key_jwt validation
            token_endpoint_url: Token endpoint URL for audience validation
        """
        super().__init__(provider)
        self._cimd_manager = cimd_manager
        self._token_endpoint_url = token_endpoint_url

    async def authenticate_request(
        self, request: Request
    ) -> OAuthClientInformationFull:
        """Authenticate a client from an HTTP request.

        Extends SDK authentication to support private_key_jwt for CIMD clients.
        Delegates to SDK for client_secret_basic (Authorization header) and
        client_secret_post (form body) authentication.
        """
        form_data = await request.form()
        client_id = form_data.get("client_id")
        assertion_type = form_data.get("client_assertion_type")
        assertion = form_data.get("client_assertion")
        inferred_client_id = False

        if not client_id:
            if assertion_type != JWT_BEARER_ASSERTION_TYPE:
                return await super().authenticate_request(request)
            if not isinstance(assertion, str) or not assertion:
                raise AuthenticationError("Missing client_assertion")
            # RFC 7523 identifies the client in sub; use it only for lookup.
            # Signature and claims are still verified against that client's JWKS.
            try:
                compact = extract_compact(assertion.encode())
                if not isinstance(compact.protected, dict):
                    raise ValueError("Invalid assertion header")
                claims = json.loads(compact.payload)
            except (JoseError, ValueError, TypeError) as e:
                raise AuthenticationError("Invalid client assertion") from e
            client_id = claims.get("sub") if isinstance(claims, dict) else None
            if not isinstance(client_id, str) or not client_id:
                raise AuthenticationError("Missing client assertion subject")
            inferred_client_id = True

        client = await self.provider.get_client(str(client_id))
        if not client:
            raise AuthenticationError("Invalid client_id")

        # Handle private_key_jwt authentication for CIMD clients
        if client.token_endpoint_auth_method == "private_key_jwt":
            # Validate assertion parameters
            if assertion_type != JWT_BEARER_ASSERTION_TYPE:
                raise AuthenticationError(
                    f"Invalid client_assertion_type: expected {JWT_BEARER_ASSERTION_TYPE}"
                )

            if not assertion or not isinstance(assertion, str):
                raise AuthenticationError("Missing client_assertion")

            # Validate the JWT assertion using CIMD manager
            try:
                await self._cimd_manager.validate_private_key_jwt(
                    assertion=assertion,
                    client=client,
                    token_endpoint=self._token_endpoint_url,
                )
            except ValueError as e:
                raise AuthenticationError(f"Invalid client assertion: {e}") from e

            if inferred_client_id:
                # The SDK's token request models require client_id in the form,
                # even when RFC 7523 authentication supplied it through sub.
                request._form = FormData(
                    [*form_data.multi_items(), ("client_id", str(client_id))]
                )
            return client

        if inferred_client_id:
            raise AuthenticationError("Client does not use private_key_jwt")

        # Delegate to SDK for other authentication methods
        return await super().authenticate_request(request)


class AuthProvider(TokenVerifierProtocol):
    """Base class for all FastMCP authentication providers.

    This class provides a unified interface for all authentication providers,
    whether they are simple token verifiers or full OAuth authorization servers.
    All providers must be able to verify tokens and can optionally provide
    custom authentication routes.
    """

    def __init__(
        self,
        base_url: AnyHttpUrl | str | None = None,
        required_scopes: list[str] | None = None,
        resource_base_url: AnyHttpUrl | str | None = None,
    ):
        """
        Initialize the auth provider.

        Args:
            base_url: The base URL of this server (e.g., http://localhost:8000).
                This is used for constructing .well-known endpoints and OAuth metadata.
            resource_base_url: Optional public base URL for the protected resource.
                When provided, the resource URL advertised in protected resource
                metadata (RFC 9728) is derived from this URL instead of ``base_url``,
                while operational OAuth routes remain rooted at ``base_url``.
                Providers that mint their own downstream tokens (e.g. ``OAuthProxy``)
                also use this as the minted token audience. Upstream token audience
                validation is configured separately on the token verifier.
            required_scopes: List of OAuth scopes required for all requests.
        """
        if isinstance(base_url, str):
            base_url = AnyHttpUrl(base_url)
        if isinstance(resource_base_url, str):
            resource_base_url = AnyHttpUrl(resource_base_url)
        self.base_url = base_url
        self.resource_base_url = resource_base_url
        self.required_scopes = required_scopes or []
        self._mcp_path: str | None = None
        self._resource_url: AnyHttpUrl | None = None

    async def verify_token(self, token: str) -> AccessToken | None:
        """Verify a bearer token and return access info if valid.

        All auth providers must implement token verification.

        Args:
            token: The token string to validate

        Returns:
            AccessToken object if valid, None if invalid or expired
        """
        raise NotImplementedError("Subclasses must implement verify_token")

    @property
    def scopes_supported(self) -> list[str]:
        """Scopes advertised in protected resource metadata."""
        return self.required_scopes

    @property
    def challenge_scopes(self) -> list[str]:
        """Scopes clients must request to access this resource."""
        return self.get_challenge_scopes()

    def get_challenge_scopes(
        self, required_scopes: list[str] | None = None
    ) -> list[str]:
        """Select the scopes a `WWW-Authenticate` challenge asks clients to request.

        Called without arguments for the server-wide challenge, which defaults to
        `required_scopes`. Override this method to translate scopes for an
        authorization server that uses a different format, or to request
        optional scopes up front.
        """
        return self.required_scopes if required_scopes is None else required_scopes

    def _has_fixed_challenge_scopes(self, required_scopes: list[str]) -> bool:
        """Whether the challenge for `required_scopes` is a configured list.

        A configured list replaces the whole challenge and defines no
        translation for a subset of the required scopes.
        """
        return False

    def _translate_missing_scopes(
        self, missing_scopes: list[str], verifier_challenge_scopes: list[str]
    ) -> list[str]:
        """Translate missing scopes through this provider's challenge hook.

        When this provider adds no translation of its own, keep the one from
        the verifier that rejected the token.
        """
        translated = list(self.get_challenge_scopes(list(missing_scopes)))
        if translated == missing_scopes:
            return verifier_challenge_scopes
        return translated

    def set_mcp_path(self, mcp_path: str | None) -> None:
        """Set the MCP endpoint path and compute resource URL.

        This method is called by get_routes() to configure the expected
        resource URL before route creation. Subclasses can override to
        perform additional initialization that depends on knowing the
        MCP endpoint path.

        Args:
            mcp_path: The path where the MCP endpoint is mounted (e.g., "/mcp")
        """
        self._mcp_path = mcp_path
        self._resource_url = self._get_resource_url(mcp_path)

    def get_routes(
        self,
        mcp_path: str | None = None,
    ) -> list[Route]:
        """Get all routes for this authentication provider.

        This includes both well-known discovery routes and operational routes.
        Each provider is responsible for creating whatever routes it needs:
        - TokenVerifier: typically no routes (default implementation)
        - RemoteAuthProvider: protected resource metadata routes
        - OAuthProvider: full OAuth authorization server routes
        - Custom providers: whatever routes they need

        Args:
            mcp_path: The path where the MCP endpoint is mounted (e.g., "/mcp")
                This is used to advertise the resource URL in metadata, but the
                provider does not create the actual MCP endpoint route.

        Returns:
            List of all routes for this provider (excluding the MCP endpoint itself)
        """
        return []

    def get_well_known_routes(
        self,
        mcp_path: str | None = None,
    ) -> list[Route]:
        """Get well-known discovery routes for this authentication provider.

        This is a utility method that filters get_routes() to return only
        well-known discovery routes (those starting with /.well-known/).

        Well-known routes provide OAuth metadata and discovery endpoints that
        clients use to discover authentication capabilities. These routes should
        be mounted at the root level of the application to comply with RFC 8414
        and RFC 9728.

        Common well-known routes:
        - /.well-known/oauth-authorization-server (authorization server metadata)
        - /.well-known/oauth-protected-resource/* (protected resource metadata)

        Args:
            mcp_path: The path where the MCP endpoint is mounted (e.g., "/mcp")
                This is used to construct path-scoped well-known URLs.

        Returns:
            List of well-known discovery routes (typically mounted at root level)
        """
        all_routes = self.get_routes(mcp_path)
        return [
            route
            for route in all_routes
            if isinstance(route, Route) and route.path.startswith("/.well-known/")
        ]

    def get_middleware(self) -> list:
        """Get HTTP application-level middleware for this auth provider.

        Returns:
            List of Starlette Middleware instances to apply to the HTTP app
        """
        return [
            Middleware(
                AuthenticationMiddleware,  # type: ignore[arg-type]
                backend=BearerAuthBackend(self),
            ),
            Middleware(AuthContextMiddleware),  # type: ignore[arg-type]
        ]

    def _get_resource_url(self, path: str | None = None) -> AnyHttpUrl | None:
        """Get the actual resource URL being protected.

        Uses ``resource_base_url`` if set; otherwise falls back to
        ``base_url``.

        Args:
            path: The path where the resource endpoint is mounted (e.g., "/mcp")

        Returns:
            The full URL of the protected resource
        """
        resource_base_url = self.resource_base_url or self.base_url
        if resource_base_url is None:
            return None

        if path:
            prefix = str(resource_base_url).rstrip("/")
            suffix = path.lstrip("/")
            return AnyHttpUrl(f"{prefix}/{suffix}")
        return resource_base_url


class TokenVerificationError(RuntimeError):
    """Token validity could not be determined because verification was unavailable.

    Verifiers should raise this for operational failures such as an upstream
    service outage or transport error. Returning ``None`` remains reserved for
    credentials that were actually determined to be invalid or unacceptable.
    """


class TokenVerifier(AuthProvider):
    """Base class for token verifiers (Resource Servers).

    This class provides token verification capability without OAuth server functionality.
    Token verifiers typically don't provide authentication routes by default.
    """

    def __init__(
        self,
        base_url: AnyHttpUrl | str | None = None,
        required_scopes: list[str] | None = None,
        resource_base_url: AnyHttpUrl | str | None = None,
    ):
        """
        Initialize the token verifier.

        Args:
            base_url: The base URL of this server
            resource_base_url: Optional public base URL for the protected resource.
                When provided, the resource URL advertised in protected resource
                metadata is derived from this URL instead of ``base_url``. Does not
                configure upstream token audience validation — set ``audience`` on
                your verifier to match.
            required_scopes: Scopes that are required for all requests
        """
        super().__init__(
            base_url=base_url,
            resource_base_url=resource_base_url,
            required_scopes=required_scopes,
        )

    async def verify_token(self, token: str) -> AccessToken | None:
        """Verify a bearer token and return access info if valid."""
        raise NotImplementedError("Subclasses must implement verify_token")


class RemoteAuthProvider(AuthProvider):
    """Authentication provider for resource servers that verify tokens from known authorization servers.

    This provider composes a TokenVerifier with authorization server metadata to create
    standardized OAuth 2.0 Protected Resource endpoints (RFC 9728). Perfect for:
    - JWT verification with known issuers
    - Remote token introspection services
    - Any resource server that knows where its tokens come from

    Use this when you have token verification logic and want to advertise
    the authorization servers that issue valid tokens.
    """

    base_url: AnyHttpUrl

    def __init__(
        self,
        token_verifier: TokenVerifier,
        authorization_servers: list[AnyHttpUrl],
        base_url: AnyHttpUrl | str,
        scopes_supported: list[str] | None = None,
        resource_base_url: AnyHttpUrl | str | None = None,
        resource_name: str | None = None,
        resource_documentation: AnyHttpUrl | None = None,
        challenge_scopes: list[str] | None = None,
        required_scopes: list[str] | None = None,
    ):
        """Initialize the remote auth provider.

        Args:
            token_verifier: TokenVerifier instance for token validation
            authorization_servers: List of authorization servers that issue valid tokens
            base_url: The base URL of this server
            resource_base_url: Optional public base URL for the protected resource.
                When provided, the resource URL advertised in protected resource
                metadata is derived from this URL instead of ``base_url``. Does not
                configure the token verifier's audience — set ``audience`` on the
                verifier to match if you want validated tokens bound to the same
                resource.
            scopes_supported: Scopes to advertise in OAuth metadata. If None,
                uses the token verifier's scopes_supported property. Use this
                when the scopes clients request differ from the scopes that
                appear in tokens (e.g., Azure AD full URI scopes vs short-form).
            challenge_scopes: Request-facing form of the required validation scopes.
                When omitted, scope translation delegates to the token verifier.
            resource_name: Optional name for the protected resource
            resource_documentation: Optional documentation URL for the protected resource
            required_scopes: Scopes required for all requests. If None, uses the
                token verifier's required_scopes. Pass this when the verifier was
                built separately, so the server-wide scope check still applies.
        """
        super().__init__(
            base_url=base_url,
            resource_base_url=resource_base_url,
            required_scopes=(
                required_scopes
                if required_scopes is not None
                else token_verifier.required_scopes
            ),
        )
        self.token_verifier = token_verifier
        self.authorization_servers = authorization_servers
        # State of the forwarded authorization-server metadata cache; see
        # _forward_authorization_server_metadata().
        self._forwarded_metadata_lock: anyio.Lock | None = None
        self._forwarded_metadata: Any = None
        self._forwarded_metadata_expires_at = 0.0
        self._forwarded_metadata_retry_at = 0.0
        self._scopes_supported = scopes_supported
        self._challenge_scopes = challenge_scopes
        self.resource_name = resource_name
        self.resource_documentation = resource_documentation

    @property
    def scopes_supported(self) -> list[str]:
        """Scopes advertised in protected resource metadata."""
        if self._scopes_supported is not None:
            return self._scopes_supported
        return self.token_verifier.scopes_supported

    def get_challenge_scopes(
        self, required_scopes: list[str] | None = None
    ) -> list[str]:
        """Translate effective validation scopes for the authorization server."""
        effective_scopes = (
            self.required_scopes if required_scopes is None else required_scopes
        )
        if (
            effective_scopes == self.required_scopes
            and self._challenge_scopes is not None
        ):
            return self._challenge_scopes
        if required_scopes is None:
            verifier_scopes = getattr(self.token_verifier, "required_scopes", None)
            if not set(self.required_scopes).issubset(verifier_scopes or []):
                # Tokens must satisfy both sets, but the verifier's default
                # challenge only covers its own.
                required_scopes = effective_scopes = list(
                    dict.fromkeys([*(verifier_scopes or []), *self.required_scopes])
                )
        translator = getattr(self.token_verifier, "get_challenge_scopes", None)
        if translator is None:
            return effective_scopes
        return translator(required_scopes)

    def _has_fixed_challenge_scopes(self, required_scopes: list[str]) -> bool:
        return (
            self._challenge_scopes is not None
            and required_scopes == self.required_scopes
        )

    def _translate_missing_scopes(
        self, missing_scopes: list[str], verifier_challenge_scopes: list[str]
    ) -> list[str]:
        # A verifier can reject a JWT before the provider checks its own
        # additional scopes. Keep the full translated challenge in that case.
        verifier_scopes = getattr(self.token_verifier, "required_scopes", None)
        if self._challenge_scopes is None and not set(self.required_scopes).issubset(
            verifier_scopes or []
        ):
            return self.get_challenge_scopes()
        if self._has_fixed_challenge_scopes(missing_scopes):
            return verifier_challenge_scopes
        return super()._translate_missing_scopes(
            missing_scopes, verifier_challenge_scopes
        )

    async def verify_token(self, token: str) -> AccessToken | None:
        """Verify token using the configured token verifier."""
        return await self.token_verifier.verify_token(token)

    # Upstream authorization-server metadata forwarded by provider subclasses is
    # served from a short-lived cache with a single in-flight refresh, so that an
    # unauthenticated GET on the public /.well-known route is not turned into one
    # upstream fetch per request.
    FORWARDED_METADATA_TTL_SECONDS: float = 300.0
    FORWARDED_METADATA_ERROR_TTL_SECONDS: float = 5.0

    async def _forward_authorization_server_metadata(
        self, metadata_urls: Sequence[str], provider_name: str
    ) -> Response:
        """Return the upstream authorization server metadata, cached per provider.

        The first URL in ``metadata_urls`` that answers 2xx with a JSON body is
        used. A document is served for ``FORWARDED_METADATA_TTL_SECONDS``; after
        a failed refresh the previous document (if any) is served and no upstream
        request is made for ``FORWARDED_METADATA_ERROR_TTL_SECONDS``. Refreshes
        are serialised, so a burst arriving on a cold cache costs one request.
        """
        if self._forwarded_metadata_lock is None:
            self._forwarded_metadata_lock = anyio.Lock()

        def cached() -> Response | None:
            if (
                self._forwarded_metadata is not None
                and time.monotonic() < self._forwarded_metadata_expires_at
            ):
                return JSONResponse(self._forwarded_metadata)
            return None

        if (response := cached()) is not None:
            return response

        async with self._forwarded_metadata_lock:
            if (response := cached()) is not None:
                return response

            if time.monotonic() < self._forwarded_metadata_retry_at:
                error = "upstream temporarily unavailable"
            else:
                last_error: Exception | None = None
                try:
                    async with httpx2.AsyncClient() as client:
                        for metadata_url in metadata_urls:
                            try:
                                upstream = await client.get(metadata_url)
                                upstream.raise_for_status()
                                document = upstream.json()
                            except Exception as e:
                                last_error = e
                                continue
                            self._forwarded_metadata = document
                            self._forwarded_metadata_expires_at = (
                                time.monotonic() + self.FORWARDED_METADATA_TTL_SECONDS
                            )
                            return JSONResponse(document)
                except Exception as e:
                    last_error = e
                self._forwarded_metadata_retry_at = (
                    time.monotonic() + self.FORWARDED_METADATA_ERROR_TTL_SECONDS
                )
                logger.debug(
                    "Failed to fetch %s metadata: %s", provider_name, last_error
                )
                error = str(last_error)

            if self._forwarded_metadata is not None:
                return JSONResponse(self._forwarded_metadata)
            return JSONResponse(
                {
                    "error": "server_error",
                    "error_description": (
                        f"Failed to fetch {provider_name} metadata: {error}"
                    ),
                },
                status_code=500,
            )

    def get_routes(
        self,
        mcp_path: str | None = None,
    ) -> list[Route]:
        """Get routes for this provider.

        Creates protected resource metadata routes (RFC 9728).
        """
        # Lifecycle hook: let subclasses react to the mcp_path becoming known
        # (e.g., bind token audience to the resource URL). Mirrors the call in
        # OAuthAuthorizationServerProvider.get_routes so all providers see the
        # path at the same point in their lifecycle.
        self.set_mcp_path(mcp_path)

        routes = []

        # Get the resource URL based on the MCP path
        resource_url = self._get_resource_url(mcp_path)

        if resource_url:
            # Add protected resource metadata routes
            routes.extend(
                create_protected_resource_routes(
                    resource_url=resource_url,
                    authorization_servers=self.authorization_servers,
                    scopes_supported=self.scopes_supported,
                    resource_name=self.resource_name,
                    resource_documentation=self.resource_documentation,
                )
            )

        return routes


class MultiAuth(AuthProvider):
    """Composes an optional auth server with additional token verifiers.

    Use this when a single server needs to accept tokens from multiple sources.
    For example, an OAuth proxy for interactive clients combined with a JWT
    verifier for machine-to-machine tokens.

    Token verification tries the server first (if present), then each verifier
    in order, returning the first successful result. Routes and OAuth metadata
    come from the server; verifiers contribute only token verification.

    Example:
        ```python
        from fastmcp import FastMCP
        from fastmcp.server.auth import MultiAuth, JWTVerifier, OAuthProxy

        upstream = OAuthProxy(
            upstream_authorization_endpoint="https://login.example.com/oauth/authorize",
            upstream_token_endpoint="https://login.example.com/oauth/token",
            upstream_client_id="my-app",
            upstream_client_secret="secret",
            token_verifier=JWTVerifier(
                jwks_uri="https://login.example.com/.well-known/jwks.json"
            ),
            base_url="https://my-server.com",
        )

        auth = MultiAuth(
            server=upstream,
            verifiers=[JWTVerifier(jwks_uri="https://example.com/.well-known/jwks.json")],
        )
        mcp = FastMCP("my-server", auth=auth)
        ```
    """

    def __init__(
        self,
        *,
        server: AuthProvider | None = None,
        verifiers: Mapping[str, TokenVerifier]
        | Sequence[TokenVerifier]
        | TokenVerifier
        | None = None,
        server_source_id: str | None = None,
        base_url: AnyHttpUrl | str | None = None,
        resource_base_url: AnyHttpUrl | str | None = None,
        required_scopes: list[str] | None = None,
    ):
        """Initialize the multi-auth provider.

        Args:
            server: Optional auth provider (e.g., OAuthProxy) that owns routes
                and OAuth metadata. Also participates in token verification as
                the first verifier tried.
            verifiers: Named token verifiers, or configured verifiers with distinct
                issuer or endpoint identities, tried after the server.
            server_source_id: Stable name for the server trust source. Defaults
                to its configured issuer, endpoint, or provider type identity.
            base_url: Override the base URL. Defaults to the server's base_url.
            resource_base_url: Override the protected resource base URL. Defaults
                to the server's resource_base_url when available.
            required_scopes: Override required scopes. Defaults to the server's.
        """
        explicit_ids: dict[str, TokenVerifier] | None = None
        if isinstance(verifiers, Mapping):
            explicit_ids = dict(verifiers)
            normalized_verifiers = list(explicit_ids.values())
        elif isinstance(verifiers, TokenVerifier):
            normalized_verifiers = [verifiers]
        else:
            normalized_verifiers = list(verifiers or [])

        if server_source_id is not None and server is None:
            raise ValueError("server_source_id requires a server")
        if server is None and not normalized_verifiers:
            raise ValueError("MultiAuth requires at least a server or one verifier")

        effective_base_url = base_url or (server.base_url if server else None)
        effective_resource_base_url = resource_base_url or (
            server.resource_base_url if server else None
        )
        effective_scopes = (
            required_scopes
            if required_scopes is not None
            else (server.required_scopes if server else None)
        )

        super().__init__(
            base_url=effective_base_url,
            resource_base_url=effective_resource_base_url,
            required_scopes=effective_scopes,
        )
        self.server = server
        self._required_scopes_override = required_scopes
        self.verifiers = normalized_verifiers

        # If an explicit resource_base_url override was passed to MultiAuth,
        # propagate it to the wrapped server so its routes advertise metadata
        # consistent with the outer auth challenge URL.
        if resource_base_url is not None and self.server is not None:
            self.server.resource_base_url = self.resource_base_url

        self._sources: list[AuthProvider] = []
        if self.server is not None:
            self._sources.append(self.server)
        self._sources.extend(self.verifiers)
        self._source_ids = []
        if self.server is not None:
            self._source_ids.append(
                server_source_id
                if server_source_id is not None
                else self._configured_source_id(self.server)
            )
        if explicit_ids is not None:
            self._source_ids.extend(explicit_ids)
        else:
            self._source_ids.extend(
                self._configured_source_id(v) for v in self.verifiers
            )
        if any(
            not isinstance(value, str) or not value.strip() or value != value.strip()
            for value in self._source_ids
        ):
            raise ValueError(
                "MultiAuth source IDs must be nonempty strings without outer whitespace"
            )
        if len(set(self._source_ids)) != len(self._source_ids):
            raise ValueError(
                "MultiAuth source IDs must be unique; name each distinct source explicitly"
            )

    @staticmethod
    def _configured_source_id(source: AuthProvider) -> str:
        """Identify a configured trust source independently of its credentials."""
        from fastmcp.server.auth.oauth_proxy import OAuthProxy
        from fastmcp.server.auth.providers.introspection import (
            IntrospectionTokenVerifier,
        )
        from fastmcp.server.auth.providers.jwt import JWTVerifier

        descriptor: dict[str, Any] = {}
        if isinstance(source, JWTVerifier):
            if source.issuer:
                descriptor["issuer"] = (
                    sorted(source.issuer)
                    if isinstance(source.issuer, list)
                    else source.issuer
                )
            if source.jwks_uri:
                descriptor["jwks_uri"] = str(source.jwks_uri)
        elif isinstance(source, IntrospectionTokenVerifier):
            descriptor["introspection_url"] = source.introspection_url
        elif isinstance(source, RemoteAuthProvider):
            descriptor["token_verifier"] = MultiAuth._configured_source_id(
                source.token_verifier
            )
        elif isinstance(source, OAuthProxy):
            descriptor["issuer_url"] = str(source.issuer_url)
            descriptor["upstream_authorization_endpoint"] = (
                source._upstream_authorization_endpoint
            )
            descriptor["upstream_token_endpoint"] = source._upstream_token_endpoint
            descriptor["token_verifier"] = MultiAuth._configured_source_id(
                source._token_validator
            )
        elif isinstance(source, OAuthProvider):
            descriptor["issuer_url"] = str(source.issuer_url)
        if not descriptor:
            descriptor["provider"] = (
                f"{type(source).__module__}.{type(source).__qualname__}"
            )
        raw = json.dumps(descriptor, sort_keys=True, separators=(",", ":"))
        return "configured:" + hashlib.sha256(raw.encode()).hexdigest()

    @property
    def scopes_supported(self) -> list[str]:
        """Scopes advertised by the delegated auth server."""
        if self.server is not None:
            return self.server.scopes_supported
        return self.required_scopes

    def get_challenge_scopes(
        self, required_scopes: list[str] | None = None
    ) -> list[str]:
        """Select challenge scopes through an unambiguous auth source.

        Without a `required_scopes` override, the server or sole verifier selects
        its own default challenge, including any customization of this hook.
        """
        if required_scopes is None:
            required_scopes = self._required_scopes_override
        if self.server is not None:
            return self.server.get_challenge_scopes(required_scopes)
        effective_scopes = (
            self.required_scopes if required_scopes is None else required_scopes
        )
        if len(self.verifiers) == 1:
            translator = getattr(self.verifiers[0], "get_challenge_scopes", None)
            if translator is not None:
                return translator(required_scopes)
        return effective_scopes

    def _has_fixed_challenge_scopes(self, required_scopes: list[str]) -> bool:
        # Mirrors get_challenge_scopes(): the server's configured list applies
        # only when the effective scopes match the server's required scopes.
        if self.server is None:
            return False
        return self.server._has_fixed_challenge_scopes(required_scopes)

    def _translate_missing_scopes(
        self, missing_scopes: list[str], verifier_challenge_scopes: list[str]
    ) -> list[str]:
        # Each source may use its own scope format. verify_token() has already
        # applied the rejecting source's translation, so keep it.
        return verifier_challenge_scopes

    async def verify_token(self, token: str) -> AccessToken | None:
        """Verify a token by trying the server, then each verifier in order.

        Each source is tried independently. Operational verification failures
        do not prevent later sources from validating the token, but are
        re-raised if no source ultimately succeeds.
        """
        verification_error: TokenVerificationError | None = None
        rejecting_source: AuthProvider | None = None
        awaiting_rejection = underscoped_token_rejection() is None
        for source_id, source in zip(self._source_ids, self._sources, strict=True):
            try:
                result = await source.verify_token(token)
                if result is not None:
                    # Normalize SDK-only tokens to the FastMCP model so the
                    # original identifier survives task-context serialization.
                    if not isinstance(result, AccessToken):
                        result = AccessToken(
                            **result.model_dump(exclude={"claims"}),
                            claims=result.claims or {},
                        )
                    original_client_id = (
                        result.original_client_id
                        if isinstance(source, MultiAuth)
                        and result.original_client_id is not None
                        else result.client_id
                    )
                    qualified_client_id = json.dumps(
                        [source_id, *principal_components(result)],
                        separators=(",", ":"),
                    )
                    return result.model_copy(
                        update={
                            "client_id": qualified_client_id,
                            "original_client_id": original_client_id,
                        }
                    )
            except TokenVerificationError as error:
                if verification_error is None:
                    verification_error = error
                logger.debug(
                    "Token verification unavailable for %s, trying next source",
                    type(source).__name__,
                    exc_info=True,
                )
            except Exception:
                logger.debug(
                    "Token verification failed for %s, trying next source",
                    type(source).__name__,
                    exc_info=True,
                )

            if awaiting_rejection and underscoped_token_rejection() is not None:
                rejecting_source = source
                awaiting_rejection = False

        if verification_error is not None:
            raise verification_error

        if rejecting_source is not None:
            translate_underscoped_token_rejection(rejecting_source)

        return None

    def set_mcp_path(self, mcp_path: str | None) -> None:
        """Propagate MCP path to the server and all verifiers."""
        super().set_mcp_path(mcp_path)
        if self.server is not None:
            self.server.set_mcp_path(mcp_path)
        for verifier in self.verifiers:
            verifier.set_mcp_path(mcp_path)

    def get_routes(self, mcp_path: str | None = None) -> list[Route]:
        """Delegate route creation to the server."""
        if self.server is not None:
            return self.server.get_routes(mcp_path)
        return []

    def get_well_known_routes(self, mcp_path: str | None = None) -> list[Route]:
        """Delegate well-known route creation to the server.

        This ensures that server-specific well-known route logic (e.g.,
        OAuthProvider's RFC 8414 path-aware discovery) is preserved.
        """
        if self.server is not None:
            return self.server.get_well_known_routes(mcp_path)
        return []


class OAuthProvider(
    AuthProvider,
    OAuthAuthorizationServerProvider[AuthorizationCode, RefreshToken, AccessToken],
):
    """OAuth Authorization Server provider.

    This class provides full OAuth server functionality including client registration,
    authorization flows, token issuance, and token verification.
    """

    def __init__(
        self,
        *,
        base_url: AnyHttpUrl | str,
        resource_base_url: AnyHttpUrl | str | None = None,
        issuer_url: AnyHttpUrl | str | None = None,
        service_documentation_url: AnyHttpUrl | str | None = None,
        client_registration_options: ClientRegistrationOptions | None = None,
        revocation_options: RevocationOptions | None = None,
        required_scopes: list[str] | None = None,
    ):
        """
        Initialize the OAuth provider.

        Args:
            base_url: The public URL of this FastMCP server
            resource_base_url: Optional public base URL for the protected resource.
                When provided, the protected resource metadata and token audience are
                derived from this URL instead of ``base_url``.
            issuer_url: The issuer URL for OAuth metadata (defaults to base_url)
            service_documentation_url: The URL of the service documentation.
            client_registration_options: The client registration options.
            revocation_options: The revocation options.
            required_scopes: Scopes that are required for all requests.
        """

        super().__init__(
            base_url=base_url,
            resource_base_url=resource_base_url,
            required_scopes=required_scopes,
        )

        if issuer_url is None:
            self.issuer_url = self.base_url
        elif isinstance(issuer_url, str):
            self.issuer_url = AnyHttpUrl(issuer_url)
        else:
            self.issuer_url = issuer_url

        # Log if issuer_url and base_url differ (requires additional setup)
        if (
            self.base_url is not None
            and self.issuer_url is not None
            and str(self.base_url) != str(self.issuer_url)
        ):
            logger.info(
                f"OAuth endpoints at {self.base_url}, issuer at {self.issuer_url}. "
                f"Ensure well-known routes are accessible at root "
                f"({str(self.issuer_url).rstrip('/')}/.well-known/). "
                f"See: https://gofastmcp.com/deployment/http#mounting-authenticated-servers"
            )

        # Initialize OAuth Authorization Server Provider
        OAuthAuthorizationServerProvider.__init__(self)

        if isinstance(service_documentation_url, str):
            service_documentation_url = AnyHttpUrl(service_documentation_url)

        self.service_documentation_url = service_documentation_url
        self.client_registration_options = client_registration_options
        self.revocation_options = revocation_options

    async def verify_token(self, token: str) -> AccessToken | None:
        """
        Verify a bearer token and return access info if valid.

        This method implements the TokenVerifier protocol by delegating
        to our existing load_access_token method.

        Args:
            token: The token string to validate

        Returns:
            AccessToken object if valid, None if invalid or expired
        """
        return await self.load_access_token(token)

    @property
    def scopes_supported(self) -> list[str]:
        """Scopes advertised by this authorization server."""
        if (
            self.client_registration_options
            and self.client_registration_options.valid_scopes
        ):
            return self.client_registration_options.valid_scopes
        return self.required_scopes

    def get_routes(
        self,
        mcp_path: str | None = None,
    ) -> list[Route]:
        """Get OAuth authorization server routes and optional protected resource routes.

        This method creates the full set of OAuth routes including:
        - Standard OAuth authorization server routes (/.well-known/oauth-authorization-server, /authorize, /token, etc.)
        - Optional protected resource routes

        Returns:
            List of OAuth routes
        """
        # Configure resource URL before creating routes
        self.set_mcp_path(mcp_path)

        # Create standard OAuth authorization server routes. Pass base_url so
        # the SDK mounts operational routes and declares endpoint URLs where
        # they're actually accessible; the metadata route is replaced below so
        # that the advertised `issuer` reports issuer_url instead.
        assert self.base_url is not None  # typing check
        assert (
            self.issuer_url is not None
        )  # typing check (issuer_url defaults to base_url)

        sdk_routes = create_auth_routes(
            provider=self,
            issuer_url=self.base_url,
            service_documentation_url=self.service_documentation_url,
            client_registration_options=self.client_registration_options,
            revocation_options=self.revocation_options,
        )

        # Replace the token endpoint with our custom handler that returns
        # proper OAuth 2.1 error codes (invalid_client instead of unauthorized_client)
        oauth_routes: list[Route] = []
        for route in sdk_routes:
            if (
                isinstance(route, Route)
                and route.path == "/.well-known/oauth-authorization-server"
            ):
                # The SDK bakes the metadata into the handler when it builds the
                # route, and derives both `issuer` and every endpoint URL from a
                # single argument. Rebuild it here so the endpoints stay on
                # base_url (where the routes are mounted) while `issuer`
                # reports issuer_url — the identifier clients used for RFC 8414
                # discovery, which §3.3 requires the metadata to match.
                metadata = build_metadata(
                    self.base_url,
                    self.service_documentation_url,
                    self.client_registration_options or ClientRegistrationOptions(),
                    self.revocation_options or RevocationOptions(),
                )
                metadata.issuer = self.issuer_url
                metadata_handler = MetadataHandler(metadata)
                oauth_routes.append(
                    Route(
                        path=route.path,
                        endpoint=cors_middleware(
                            metadata_handler.handle, ["GET", "OPTIONS"]
                        ),
                        methods=route.methods or ["GET", "OPTIONS"],
                        name=route.name,
                        include_in_schema=route.include_in_schema,
                    )
                )
            elif (
                isinstance(route, Route)
                and route.path == "/token"
                and route.methods is not None
                and "POST" in route.methods
            ):
                # Replace with our OAuth 2.1 compliant token handler
                token_handler = TokenHandler(
                    provider=self, client_authenticator=ClientAuthenticator(self)
                )
                oauth_routes.append(
                    Route(
                        path="/token",
                        endpoint=body_limited_cors_endpoint(
                            token_handler.handle, ["POST", "OPTIONS"]
                        ),
                        methods=["POST", "OPTIONS"],
                    )
                )
            else:
                oauth_routes.append(route)

        # Add protected resource routes if this server is also acting as a resource server
        if self._resource_url:
            protected_routes = create_protected_resource_routes(
                resource_url=self._resource_url,
                authorization_servers=[self.issuer_url],
                scopes_supported=self.scopes_supported,
            )
            oauth_routes.extend(protected_routes)

        # Add base routes
        oauth_routes.extend(super().get_routes(mcp_path))

        return oauth_routes

    def get_well_known_routes(
        self,
        mcp_path: str | None = None,
    ) -> list[Route]:
        """Get well-known discovery routes with RFC 8414 path-aware support.

        Overrides the base implementation to support path-aware authorization
        server metadata discovery per RFC 8414. If issuer_url has a path component,
        the authorization server metadata route is adjusted to include that path.

        For example, if issuer_url is "http://example.com/api", the discovery
        endpoint will be at "/.well-known/oauth-authorization-server/api" instead
        of just "/.well-known/oauth-authorization-server".

        Args:
            mcp_path: The path where the MCP endpoint is mounted (e.g., "/mcp")

        Returns:
            List of well-known discovery routes
        """
        routes = super().get_well_known_routes(mcp_path)

        if not self.issuer_url:
            return routes

        parsed = urlparse(str(self.issuer_url))
        issuer_path = parsed.path.rstrip("/")

        new_routes = []
        for route in routes:
            if route.path != "/.well-known/oauth-authorization-server":
                new_routes.append(route)
                continue

            if issuer_path and issuer_path != "/":
                # RFC 8414: replace base path with path-aware authorization server metadata
                new_routes.append(
                    Route(
                        f"/.well-known/oauth-authorization-server{issuer_path}",
                        endpoint=route.endpoint,
                        methods=route.methods,
                    )
                )
                # RFC 8414 §5: path-aware OIDC discovery alias
                new_routes.append(
                    Route(
                        f"/.well-known/openid-configuration{issuer_path}",
                        endpoint=route.endpoint,
                        methods=route.methods,
                    )
                )
            else:
                # Root deployment: keep standard RFC 8414 path
                new_routes.append(route)

            # Always register /.well-known/openid-configuration regardless of path depth.
            # Two reasons:
            # 1. Root deployments: direct OIDC discovery alias (RFC 8414 §5 / OIDC 1.0).
            # 2. Path-prefix reverse proxy deployments: the proxy strips the path prefix
            #    before forwarding, so a client request for
            #    /{prefix}/.well-known/openid-configuration arrives here as
            #    /.well-known/openid-configuration.
            new_routes.append(
                Route(
                    "/.well-known/openid-configuration",
                    endpoint=route.endpoint,
                    methods=route.methods,
                )
            )

        return new_routes

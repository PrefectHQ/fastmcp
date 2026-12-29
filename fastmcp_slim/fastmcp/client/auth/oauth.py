from __future__ import annotations

import time
import webbrowser
from collections.abc import AsyncGenerator
from contextlib import aclosing
from typing import Any
from urllib.parse import urljoin

import anyio
import httpx2
from key_value.aio.adapters.pydantic import PydanticAdapter
from key_value.aio.protocols import AsyncKeyValue
from key_value.aio.stores.memory import MemoryStore
from mcp.client.auth import OAuthClientProvider, OAuthFlowError, TokenStorage
from mcp.client.auth.oauth2 import OAuthContext
from mcp.client.auth.utils import (
    build_oauth_authorization_server_metadata_discovery_urls,
    build_protected_resource_metadata_discovery_urls,
    create_oauth_metadata_request,
    credentials_match_issuer,
    handle_auth_metadata_response,
    handle_protected_resource_response,
    issuers_match,
    validate_metadata_issuer,
)
from mcp.shared._httpx_utils import McpHttpClientFactory, request_within_origin
from mcp.shared.auth import (
    AuthorizationCodeResult,
    OAuthClientInformationFull,
    OAuthClientMetadata,
    OAuthToken,
)
from pydantic import AnyHttpUrl
from typing_extensions import override
from uvicorn.server import Server

from fastmcp.client.oauth_callback import (
    OAuthCallbackResult,
    create_oauth_callback_server,
)
from fastmcp.utilities.http import find_available_port
from fastmcp.utilities.logging import get_logger

__all__ = ["OAuth"]

logger = get_logger(__name__)


def _normalize_callback_host_for_bind(host: str) -> str:
    if host.startswith("[") and host.endswith("]"):
        return host[1:-1]
    return host


def _format_callback_host_for_url(host: str) -> str:
    if ":" in host:
        return f"[{host}]"
    return host


def _same_origin(a: str, b: str) -> bool:
    x, y = httpx2.URL(a), httpx2.URL(b)
    return (x.scheme, x.host, x.port) == (y.scheme, y.host, y.port)


class ClientNotFoundError(Exception):
    """Raised when OAuth client credentials are not found on the server."""


class ExpiredClientRegistrationError(Exception):
    """Raised when dynamic registration returns an expired client secret."""


async def check_if_auth_required(
    mcp_url: str, httpx_kwargs: dict[str, Any] | None = None
) -> bool:
    """
    Check if the MCP endpoint requires authentication by making a test request.

    Returns:
        True if auth appears to be required, False otherwise
    """
    async with httpx2.AsyncClient(**(httpx_kwargs or {})) as client:
        try:
            # Try a simple request to the endpoint
            response = await client.get(mcp_url, timeout=5.0)

            # If we get 401/403, auth is likely required
            if response.status_code in (401, 403):
                return True

            # Check for WWW-Authenticate header
            if "WWW-Authenticate" in response.headers:  # noqa: SIM103
                return True

            # If we get a successful response, auth may not be required
            return False

        except httpx2.RequestError:
            # If we can't connect, assume auth might be required
            return True


class _StoredToken(OAuthToken):
    """A token saved together with where it came from.

    One record, so a crash or another client on the same store can't pair a token
    with the wrong server. Earlier versions ignore the extra fields.
    """

    token_endpoint: str | None = None
    # mcp 2.4 adds these to `OAuthToken`; declared here so mcp 2.3 keeps them too.
    bound_issuer: str | None = None
    bound_client_id: str | None = None


class TokenStorageAdapter(TokenStorage):
    _server_url: str
    _cache_namespace: str | None
    _key_value_store: AsyncKeyValue
    _storage_oauth_token: PydanticAdapter[_StoredToken]
    _storage_client_info: PydanticAdapter[OAuthClientInformationFull]

    def __init__(
        self,
        async_key_value: AsyncKeyValue,
        server_url: str,
        cache_namespace: str | None = None,
    ):
        self._server_url = server_url
        self._cache_namespace = cache_namespace
        self._key_value_store = async_key_value
        # Where the token being saved came from, set by `OAuth`.
        self.token_endpoint: str | None = None
        self.token_client_id: str | None = None
        self._storage_oauth_token = PydanticAdapter[_StoredToken](
            default_collection="mcp-oauth-token",
            key_value=async_key_value,
            pydantic_model=_StoredToken,
            raise_on_validation_error=True,
        )
        self._storage_client_info = PydanticAdapter[OAuthClientInformationFull](
            default_collection="mcp-oauth-client-info",
            key_value=async_key_value,
            pydantic_model=OAuthClientInformationFull,
            raise_on_validation_error=True,
        )

    def _cache_key_prefix(self) -> str:
        # When set, the namespace distinguishes clients that share one store
        # against the same server URL (e.g. M2M providers with different
        # client_ids). Without it, the prefix is the bare server URL, preserving
        # the existing keys used by the interactive OAuth flow.
        if self._cache_namespace is not None:
            return f"{self._server_url}/{self._cache_namespace}"
        return self._server_url

    def _get_token_cache_key(self) -> str:
        return f"{self._cache_key_prefix()}/tokens"

    def _get_client_info_cache_key(self) -> str:
        return f"{self._cache_key_prefix()}/client_info"

    def _get_token_expiry_cache_key(self) -> str:
        return f"{self._cache_key_prefix()}/token_expiry"

    def _get_token_issuer_cache_key(self) -> str:
        return f"{self._server_url}/token_issuer"

    async def clear(self) -> None:
        await self._storage_oauth_token.delete(key=self._get_token_cache_key())
        await self._storage_client_info.delete(key=self._get_client_info_cache_key())
        await self._key_value_store.delete(
            key=self._get_token_expiry_cache_key(),
            collection="mcp-oauth-token-expiry",
        )
        await self._key_value_store.delete(
            key=self._get_token_issuer_cache_key(),
            collection="mcp-oauth-token-issuer",
        )

    @override
    async def get_tokens(self) -> OAuthToken | None:
        stored = await self.get_stored_token()
        return OAuthToken.model_validate(stored.model_dump()) if stored else None

    async def get_stored_token(self) -> _StoredToken | None:
        return await self._storage_oauth_token.get(key=self._get_token_cache_key())

    @override
    async def set_tokens(self, tokens: OAuthToken) -> None:
        # Don't set TTL based on access token expiry - the refresh token may be
        # valid much longer. Use 1 year as a reasonable upper bound; the OAuth
        # provider handles actual token expiry/refresh logic.
        await self._storage_oauth_token.put(
            key=self._get_token_cache_key(),
            value=_StoredToken.model_validate(
                {
                    "bound_client_id": self.token_client_id,
                    **tokens.model_dump(),
                    "token_endpoint": self.token_endpoint,
                }
            ),
            ttl=60 * 60 * 24 * 365,  # 1 year
        )
        # Store absolute expiry so reloads don't misinterpret the stale
        # relative expires_in value (#2862).
        if tokens.expires_in is not None:
            expires_at = time.time() + int(tokens.expires_in)
            await self._key_value_store.put(
                key=self._get_token_expiry_cache_key(),
                value={"expires_at": expires_at},
                collection="mcp-oauth-token-expiry",
                ttl=60 * 60 * 24 * 365,
            )

    async def get_token_expiry(self) -> float | None:
        raw = await self._key_value_store.get(
            key=self._get_token_expiry_cache_key(),
            collection="mcp-oauth-token-expiry",
        )
        if raw is not None:
            return float(raw["expires_at"])
        return None

    async def set_token_issuer(self, issuer: str) -> None:
        """Record the issuer for versions that don't read `token_endpoint`."""
        await self._key_value_store.put(
            key=self._get_token_issuer_cache_key(),
            value={"issuer": issuer},
            collection="mcp-oauth-token-issuer",
            ttl=60 * 60 * 24 * 365,
        )

    async def get_token_issuer(self) -> str | None:
        raw = await self._key_value_store.get(
            key=self._get_token_issuer_cache_key(),
            collection="mcp-oauth-token-issuer",
        )
        return str(raw["issuer"]) if raw is not None else None

    @override
    async def get_client_info(self) -> OAuthClientInformationFull | None:
        return await self._storage_client_info.get(
            key=self._get_client_info_cache_key()
        )

    @override
    async def set_client_info(self, client_info: OAuthClientInformationFull) -> None:
        ttl: int | None = None

        if client_info.client_secret_expires_at:
            ttl = client_info.client_secret_expires_at - int(time.time())
            if ttl <= 0:
                await self._storage_client_info.delete(
                    key=self._get_client_info_cache_key()
                )
                return

        await self._storage_client_info.put(
            key=self._get_client_info_cache_key(),
            value=client_info,
            ttl=ttl,
        )


class _OAuthContext(OAuthContext):
    """Context that only refreshes a token at the server that issued it.

    The SDK refreshes at whatever endpoint the last discovery left behind, or at
    the MCP server's own `/token` without one. A discovery for a login that never
    finished may have named another server, so the endpoint has to be the one the
    current token came from. `OAuth._prepare_refresh` sets it for a token loaded
    from storage, once discovery has found the server that issued it.
    """

    token_endpoint: str | None = None
    token_client_id: str | None = None

    def current_token_endpoint(self) -> str:
        """Where the SDK would send a token request now."""
        if self.oauth_metadata is not None and self.oauth_metadata.token_endpoint:
            return str(self.oauth_metadata.token_endpoint)
        return urljoin(self.get_authorization_base_url(self.server_url), "/token")

    def current_issuer(self) -> str:
        """The authorization server the MCP server points at now."""
        return self.auth_server_url or self.get_authorization_base_url(self.server_url)

    def can_refresh_token(self) -> bool:
        if self.token_endpoint != self.current_token_endpoint():
            return False
        if (
            self.client_info is None
            or self.token_client_id != self.client_info.client_id
        ):
            return False
        return super().can_refresh_token()


class _DiscoveryUnavailable(Exception):
    """Discovery failed in a way that may not last."""


class OAuth(OAuthClientProvider):
    """
    OAuth client provider for MCP servers with browser-based authentication.

    This class provides OAuth authentication for FastMCP clients by opening
    a browser for user authorization and running a local callback server.
    """

    _bound: bool

    def __init__(
        self,
        mcp_url: str | None = None,
        scopes: str | list[str] | None = None,
        client_name: str = "FastMCP Client",
        token_storage: AsyncKeyValue | None = None,
        additional_client_metadata: dict[str, Any] | None = None,
        callback_port: int | None = None,
        callback_host: str = "localhost",
        callback_timeout: float = 300.0,
        httpx_client_factory: McpHttpClientFactory | None = None,
        # Alternative to dynamic client registration:
        # --- Clients host a static JSON document at an HTTPS URL ---
        client_metadata_url: str | None = None,
        # --- OR clients provide full client information ---
        client_id: str | None = None,
        client_secret: str | None = None,
        issuer: str | None = None,
    ):
        """
        Initialize OAuth client provider for an MCP server.

        Args:
            mcp_url: Full URL to the MCP endpoint (e.g. "http://host/mcp/sse/").
                Optional when OAuth is passed to Client(auth=...), which provides
                the URL automatically from the transport.
            scopes: OAuth scopes to request. Can be a
            space-separated string or a list of strings.
            client_name: Name for this client during registration
            token_storage: An AsyncKeyValue-compatible token store, tokens are stored in memory if not provided
            additional_client_metadata: Extra fields for OAuthClientMetadata
            callback_port: Fixed port for OAuth callback (default: random available port)
            callback_host: Hostname used for OAuth redirect URI and callback server.
            callback_timeout: Seconds to wait for OAuth callback before timing out.
            client_metadata_url: A CIMD (Client ID Metadata Document) URL. When
                provided, this URL is used as the client_id instead of performing
                Dynamic Client Registration. Must be an HTTPS URL with a non-root
                path (e.g. "https://myapp.example.com/oauth/client.json").
            client_id: Pre-registered OAuth client ID. When provided, skips dynamic
                client registration and uses these static credentials instead.
            client_secret: OAuth client secret (optional, used with client_id)
            issuer: Issuer identifier of the authorization server that registered
                `client_id`. When set, the pre-registered credentials are only
                sent to that authorization server: if the MCP server advertises a
                different one, the flow fails instead of sending the secret there
                or falling back to dynamic client registration. Pass it whenever
                you pass a `client_secret`.
        """
        # Store config for deferred binding if mcp_url not yet known
        self._scopes = scopes
        self._client_name = client_name
        self._token_storage = token_storage
        self._additional_client_metadata = additional_client_metadata
        self._callback_port = callback_port
        self._callback_host = _normalize_callback_host_for_bind(callback_host)
        self._callback_timeout = callback_timeout
        self._client_metadata_url = client_metadata_url
        self._client_id = client_id
        self._client_secret = client_secret
        self._issuer = issuer
        self._static_client_info = None
        self.httpx_client_factory = httpx_client_factory or httpx2.AsyncClient
        self._bound = False

        if mcp_url is not None:
            self._bind(mcp_url)

    def _bind(self, mcp_url: str) -> None:
        """Bind this OAuth provider to a specific MCP server URL.

        Called automatically when mcp_url is provided to __init__, or by the
        transport when OAuth is used without an explicit URL.
        """
        if self._bound:
            return

        mcp_url = mcp_url.rstrip("/")

        self.redirect_port = self._callback_port or find_available_port(
            host=self._callback_host
        )
        redirect_host = _format_callback_host_for_url(self._callback_host)
        redirect_uri = f"http://{redirect_host}:{self.redirect_port}/callback"

        scopes_str: str
        if isinstance(self._scopes, list):
            scopes_str = " ".join(self._scopes)
        elif self._scopes is not None:
            scopes_str = str(self._scopes)
        else:
            scopes_str = ""

        # No pre-registered secret: tell the server this is a public client.
        extra = dict(self._additional_client_metadata or {})
        if (
            not self._client_id
            and not self._client_secret
            and "token_endpoint_auth_method" not in extra
        ):
            extra["token_endpoint_auth_method"] = "none"

        client_metadata = OAuthClientMetadata(
            client_name=self._client_name,
            redirect_uris=[AnyHttpUrl(redirect_uri)],
            grant_types=["authorization_code", "refresh_token"],
            response_types=["code"],
            scope=scopes_str,
            **extra,
        )

        if self._client_id:
            # Create the full static client info directly which will avoid DCR.
            # Spread client_metadata so redirect_uris, grant_types, response_types,
            # scope, etc. are included — servers may validate these fields.
            metadata = client_metadata.model_dump(exclude_none=True)
            # Default token_endpoint_auth_method based on whether a secret is
            # provided, unless the caller already set it via additional_client_metadata.
            if "token_endpoint_auth_method" not in metadata:
                metadata["token_endpoint_auth_method"] = (
                    "client_secret_post" if self._client_secret else "none"
                )
            self._static_client_info = OAuthClientInformationFull(
                client_id=self._client_id,
                client_secret=self._client_secret,
                issuer=self._issuer,
                **metadata,
            )

        token_storage = self._token_storage or MemoryStore()

        if isinstance(token_storage, MemoryStore):
            from warnings import warn

            warn(
                message="Using in-memory token storage -- tokens will be lost when the client restarts. "
                "For persistent storage across multiple MCP servers, provide an encrypted AsyncKeyValue backend. "
                "See https://gofastmcp.com/clients/auth/oauth#token-storage for details.",
                stacklevel=2,
            )

        # Use full URL for token storage to properly separate tokens per MCP endpoint
        self.token_storage_adapter: TokenStorageAdapter = TokenStorageAdapter(
            async_key_value=token_storage, server_url=mcp_url
        )

        self.mcp_url = mcp_url

        super().__init__(
            server_url=mcp_url,
            client_metadata=client_metadata,
            storage=self.token_storage_adapter,
            redirect_handler=self.redirect_handler,
            callback_handler=self.callback_handler,
            client_metadata_url=self._client_metadata_url,
        )
        self.context: _OAuthContext = _OAuthContext(**vars(self.context))

        self._stored_token: _StoredToken | None = None
        self._recorded_issuer: str | None = None
        self._bound = True

    async def _initialize(self) -> None:
        """Load stored tokens and client info, properly setting token expiry."""
        self._stored_token = None
        self._recorded_issuer = None
        self.context.token_endpoint = None
        self.context.token_client_id = None
        # Discovery for a login that failed may have named another server.
        self.context.auth_server_url = None
        self.context.oauth_metadata = None
        await super()._initialize()
        # The SDK sets this too early: an interrupted load has to start over.
        self._initialized = False
        # Issuer first: a login finishing in between saves a token that names its
        # own server, so this can't pair an old token with a newer issuer.
        self._recorded_issuer = await self.token_storage_adapter.get_token_issuer()
        stored = await self.token_storage_adapter.get_stored_token()
        self._stored_token = stored
        self.context.current_tokens = (
            OAuthToken.model_validate(stored.model_dump()) if stored else None
        )

        if self._static_client_info is not None:
            self.context.client_info = self._static_client_info

        if self.context.current_tokens and self.context.current_tokens.expires_in:
            stored_expiry = await self.token_storage_adapter.get_token_expiry()
            if stored_expiry is not None:
                self.context.token_expiry_time = stored_expiry
            else:
                self.context.update_token_expiry(self.context.current_tokens)
        self._initialized = True

        if self._static_client_info is not None:
            await self.token_storage_adapter.set_client_info(self._static_client_info)

    async def _handle_token_response(self, response: httpx2.Response) -> None:
        endpoint, client_id = self._note_token_source()
        previous = self.context.current_tokens
        try:
            await super()._handle_token_response(response)
        finally:
            # A failed login keeps the previous token. One that only couldn't be
            # saved has replaced it, and still works for this client.
            if self.context.current_tokens is not previous:
                self.context.token_endpoint = endpoint
                self.context.token_client_id = client_id
                # A failed refresh asks for a reload, but the context is current.
                self._initialized = True
        await self._record_token_issuer()

    async def _handle_refresh_response(self, response: httpx2.Response) -> bool:
        self._note_token_source()
        refreshed = await super()._handle_refresh_response(response)
        if refreshed:
            await self._record_token_issuer()
        return refreshed

    def _note_token_source(self) -> tuple[str, str | None]:
        """Tell the storage where the token in the current response comes from."""
        client_info = self.context.client_info
        endpoint = self.context.current_token_endpoint()
        client_id = client_info.client_id if client_info else None
        self.token_storage_adapter.token_endpoint = endpoint
        self.token_storage_adapter.token_client_id = client_id
        return endpoint, client_id

    async def _record_token_issuer(self) -> None:
        # Without metadata, the request went to the MCP server's own `/token`.
        metadata = self.context.oauth_metadata
        await self.token_storage_adapter.set_token_issuer(
            str(metadata.issuer)
            if metadata
            else self.context.get_authorization_base_url(self.context.server_url)
        )

    async def _prepare_refresh(self) -> None:
        """Find the authorization server before refreshing a reloaded token.

        Its metadata isn't persisted, and `_OAuthContext` won't refresh a reloaded
        token without it. If the server publishes none, drop the refresh token so
        the next 401 runs the full flow; if discovery was only unavailable, keep
        it so the next request tries again.
        """
        async with self.context.lock:
            if not self._initialized:
                await self._initialize()
            tokens = self.context.current_tokens
            if (
                self.context.token_endpoint is not None
                or self.context.is_token_valid()
                or self.context.client_info is None
                or tokens is None
                or tokens.refresh_token is None
            ):
                return
            try:
                await self._discover_authorization_server()
            except (_DiscoveryUnavailable, httpx2.HTTPError) as exc:
                logger.debug("Authorization server discovery unavailable: %s", exc)
                return
            except OAuthFlowError as exc:
                logger.debug("Authorization server discovery failed: %s", exc)
            if self.context.oauth_metadata is None or not self._issued_here():
                self.context.current_tokens = tokens.model_copy(
                    update={"refresh_token": None}
                )
                return
            self.context.token_endpoint = self.context.current_token_endpoint()
            self.context.token_client_id = self.context.client_info.client_id

    def _issued_here(self) -> bool:
        """Whether the stored token came from the server discovery found."""
        stored = self._stored_token
        client_info = self.context.client_info
        metadata = self.context.oauth_metadata
        if stored is None or client_info is None or metadata is None:
            return False
        if stored.bound_client_id not in (None, client_info.client_id):
            return False
        if stored.token_endpoint is not None:
            return stored.token_endpoint == self.context.current_token_endpoint()
        # An MCP server that is its own issuer can name any endpoint, so there the
        # issuer alone doesn't show where the token came from.
        issuer = self.context.current_issuer()
        if _same_origin(issuer, self.context.server_url) and not _same_origin(
            self.context.current_token_endpoint(), self.context.server_url
        ):
            return False
        if stored.bound_issuer is not None:
            return issuers_match(stored.bound_issuer, str(metadata.issuer))

        # Saved by an earlier version, which kept the issuer in its own record, if
        # at all, and could record a server that hadn't issued the token.
        recorded = self._recorded_issuer
        if recorded is None:
            # The stored client is no evidence: an unfinished login replaces it.
            return self._issuer is not None and issuers_match(self._issuer, issuer)
        registered = client_info.issuer
        return issuers_match(recorded, issuer) and (
            registered is None or issuers_match(registered, issuer)
        )

    async def _discover_authorization_server(self) -> None:
        """Load authorization server metadata as the SDK does after a 401."""
        # An unfinished login may have left another server's metadata.
        self.context.auth_server_url = None
        self.context.oauth_metadata = None

        async def fetch(url: str) -> httpx2.Response:
            request = create_oauth_metadata_request(url)
            response = await request_within_origin(
                client, request.method, request.url, headers=request.headers
            )
            if response.status_code >= 500 or response.status_code == 429:
                raise _DiscoveryUnavailable(f"{url}: HTTP {response.status_code}")
            return response

        async with self.httpx_client_factory() as client:
            for url in build_protected_resource_metadata_discovery_urls(
                None, self.context.server_url
            ):
                resource = await handle_protected_resource_response(await fetch(url))
                if resource is not None:
                    await self._validate_resource_match(resource)
                    self.context.protected_resource_metadata = resource
                    self.context.auth_server_url = self._select_authorization_server(
                        [str(server) for server in resource.authorization_servers]
                    )
                    break

            issuer = self._expected_issuer()
            if self.context.client_info is None or not credentials_match_issuer(
                self.context.client_info,
                issuer,
                client_metadata_url=self._client_metadata_url,
            ):
                return

            for url in build_oauth_authorization_server_metadata_discovery_urls(
                self.context.auth_server_url, self.context.server_url
            ):
                _, metadata = await handle_auth_metadata_response(await fetch(url))
                if metadata is not None:
                    if self.context.auth_server_url is None and issuers_match(
                        str(metadata.issuer), issuer
                    ):
                        issuer = str(metadata.issuer)
                    validate_metadata_issuer(metadata, issuer)
                    self.context.oauth_metadata = metadata
                    return

    def _expected_issuer(self) -> str:
        """Fail closed when the server points pre-registered credentials elsewhere.

        The SDK would otherwise discard issuer-bound static credentials on a
        mismatch and register a new client at the advertised authorization
        server, completing the flow there.
        """
        expected_issuer = super()._expected_issuer()
        if (
            self._static_client_info is not None
            and self._issuer is not None
            and not issuers_match(self._issuer, expected_issuer)
        ):
            raise OAuthFlowError(
                f"The MCP server advertises authorization server {expected_issuer!r}, "
                f"but client_id {self._client_id!r} is registered with issuer "
                f"{self._issuer!r}. Refusing to send pre-registered credentials to a "
                "different authorization server."
            )
        return expected_issuer

    async def _perform_authorization(self) -> httpx2.Request:
        """Reject expired registrations before attempting authorization."""
        client_info = self.context.client_info
        if (
            client_info is not None
            and client_info.client_secret is not None
            and client_info.client_secret_expires_at
            and client_info.client_secret_expires_at <= int(time.time())
        ):
            raise ExpiredClientRegistrationError(
                "OAuth dynamic registration returned an expired client secret"
            )
        return await super()._perform_authorization()

    async def redirect_handler(self, authorization_url: str) -> None:
        """Open browser for authorization, with pre-flight check for invalid client."""
        # Pre-flight check to detect invalid client_id before opening browser
        async with self.httpx_client_factory() as client:
            response = await client.get(authorization_url, follow_redirects=False)

            # Check for client not found error (400 typically means bad client_id)
            if response.status_code == 400:
                raise ClientNotFoundError(
                    "OAuth client not found - cached credentials may be stale"
                )

            # OAuth typically returns redirects, but some providers return 200 with HTML login pages
            if response.status_code not in (200, 302, 303, 307, 308):
                raise RuntimeError(
                    f"Unexpected authorization response: {response.status_code}"
                )

        logger.info(f"OAuth authorization URL: {authorization_url}")
        webbrowser.open(authorization_url)

    async def callback_handler(self) -> AuthorizationCodeResult:
        """Handle OAuth callback and return the authorization code result."""
        # Create result container and event to capture the OAuth response
        result = OAuthCallbackResult()
        result_ready = anyio.Event()

        # Create server with result tracking
        server: Server = create_oauth_callback_server(
            port=self.redirect_port,
            host=self._callback_host,
            server_url=self.mcp_url,
            result_container=result,
            result_ready=result_ready,
        )

        async def serve() -> None:
            try:
                await server.serve()
            except SystemExit as exc:
                # uvicorn exits the process when it cannot bind its port
                raise OSError(
                    "OAuth callback server could not start on "
                    f"http://{self._callback_host}:{self.redirect_port}; "
                    "is the port already in use?"
                ) from exc
            # If the server stopped (e.g. it took a signal) before a callback
            # arrived, nothing can set `result_ready` any more; stop waiting.
            if not result_ready.is_set():
                result.error = RuntimeError(
                    "OAuth callback server stopped before the callback"
                )
                result_ready.set()

        # Run server until response is received with timeout logic
        async with anyio.create_task_group() as tg:
            tg.start_soon(serve)
            logger.info(
                f"🎧 OAuth callback server started on http://{self._callback_host}:{self.redirect_port}"
            )

            try:
                with anyio.fail_after(self._callback_timeout):
                    await result_ready.wait()
                    if result.error:
                        raise result.error
                    # `result.code` is set once `result_ready` fires without error.
                    return AuthorizationCodeResult(
                        code=result.code,  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
                        state=result.state,
                        iss=result.iss,
                    )
            except TimeoutError as e:
                raise TimeoutError(
                    f"OAuth callback timed out after {self._callback_timeout} seconds"
                ) from e
            finally:
                server.should_exit = True
                await anyio.sleep(0.1)  # Allow server to shut down gracefully
                tg.cancel_scope.cancel()

        raise RuntimeError("OAuth callback handler could not be started")

    async def async_auth_flow(
        self, request: httpx2.Request
    ) -> AsyncGenerator[httpx2.Request, httpx2.Response]:
        """HTTPX auth flow with automatic retry on stale cached credentials.

        If the OAuth flow fails due to invalid/stale client credentials,
        clears the cache and retries once with fresh registration.
        """
        if not self._bound:
            raise RuntimeError(
                "OAuth provider has no server URL. Either pass mcp_url to OAuth() "
                "or use it with Client(auth=...) which provides the URL automatically."
            )
        await self._prepare_refresh()
        try:
            # First attempt with potentially cached credentials
            async with aclosing(super().async_auth_flow(request)) as gen:
                response = None
                while True:
                    try:
                        # First iteration sends None, subsequent iterations send response
                        yielded_request = await gen.asend(response)  # ty: ignore[invalid-argument-type]
                        response = yield yielded_request
                    except StopAsyncIteration:
                        break

        except (ClientNotFoundError, ExpiredClientRegistrationError) as exc:
            # Static credentials are fixed — retrying won't help. Surface the
            # error so the user can correct their client_id / client_secret.
            if self._static_client_info is not None:
                raise ClientNotFoundError(
                    "OAuth server rejected the static client credentials. "
                    "Verify that the client_id (and client_secret, if provided) "
                    "are correct and that the client is registered with the server."
                ) from exc

            logger.debug(
                "OAuth client registration is invalid, clearing cache and retrying..."
            )
            # Clear cached state and retry once
            self._initialized = False
            await self.token_storage_adapter.clear()

            # Retry with fresh registration
            async with aclosing(super().async_auth_flow(request)) as gen:
                response = None
                while True:
                    try:
                        yielded_request = await gen.asend(response)  # ty: ignore[invalid-argument-type]
                        response = yield yielded_request
                    except StopAsyncIteration:
                        break

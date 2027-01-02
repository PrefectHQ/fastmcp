from __future__ import annotations

from collections.abc import AsyncGenerator, Callable, Generator, Sequence
from contextlib import asynccontextmanager, contextmanager
from contextvars import ContextVar
from fnmatch import fnmatchcase
from ipaddress import ip_address
from typing import TYPE_CHECKING, Any, Literal
from urllib.parse import urlsplit
from uuid import uuid4

from mcp.server.auth.routes import build_resource_metadata_url
from mcp.server.lowlevel.server import LifespanResultT
from mcp.server.sse import SseServerTransport
from mcp.server.streamable_http import (
    EventStore,
)
from mcp.server.streamable_http_manager import StreamableHTTPSessionManager
from mcp.server.transport_security import TransportSecuritySettings
from pydantic import AnyHttpUrl
from starlette.applications import Starlette
from starlette.datastructures import Headers
from starlette.middleware import Middleware
from starlette.requests import Request
from starlette.responses import Response
from starlette.routing import BaseRoute, Mount, Route
from starlette.types import ASGIApp, Lifespan, Receive, Scope, Send

from fastmcp.server.auth import AuthProvider
from fastmcp.server.auth.middleware import RequireAuthMiddleware
from fastmcp.server.landing import LandingPageMiddleware
from fastmcp.server.session_scoped_event_store import SessionScopedEventStore
from fastmcp.utilities.logging import get_logger

if TYPE_CHECKING:
    from fastmcp.server.server import FastMCP

logger = get_logger(__name__)

DEFAULT_HOSTS = ("127.0.0.1", "localhost", "::1")
HostOriginProtection = bool | Literal["auto"]
HostOriginProtectionMode = Literal["auto", "strict"]


def _current_principal() -> str | None:
    # `sessions` imports this module through `dependencies`.
    from fastmcp.server.sessions import current_principal

    return current_principal()


class _SessionOwners(dict[Any, Any]):
    """The SDK's session-owner map, also bound to FastMCP's principal.

    The SDK compares client, issuer, and subject, which can't tell two users of
    one client apart when their tokens have no subject. `current_principal`
    narrows those tokens to the token itself.
    """

    def __setitem__(self, session_id: Any, owner: Any) -> None:
        super().__setitem__(session_id, (owner, _current_principal()))

    def get(self, session_id: Any, default: Any = None) -> Any:
        if session_id not in self:
            return default
        owner, principal = self[session_id]
        # An empty mapping never equals a caller, authenticated or not.
        return owner if principal == _current_principal() else {}


class FastMCPSseServerTransport(SseServerTransport):
    """SSE transport that binds each session to FastMCP's principal."""

    def __init__(self, *args: Any, **kwargs: Any) -> None:
        super().__init__(*args, **kwargs)
        self._session_owners = _SessionOwners()


class FastMCPStreamableHTTPSessionManager(StreamableHTTPSessionManager):
    """Session manager that scopes resumability storage per transport session."""

    def __init__(
        self,
        app: Any,
        event_store: EventStore | None = None,
        json_response: bool = False,
        stateless: bool = False,
        security_settings: TransportSecuritySettings | None = None,
        retry_interval: int | None = None,
        session_idle_timeout: float | Literal["auto"] | None = "auto",
        max_request_body_size: int | None = None,
    ) -> None:
        self._shared_event_store: EventStore | None = None
        session_options: dict[str, Any] = {}
        if session_idle_timeout != "auto":
            session_options["session_idle_timeout"] = session_idle_timeout
        if max_request_body_size is not None:
            session_options["max_request_body_size"] = max_request_body_size
        super().__init__(
            app=app,
            event_store=event_store,
            json_response=json_response,
            stateless=stateless,
            security_settings=security_settings,
            retry_interval=retry_interval,
            **session_options,
        )
        self._session_owners = _SessionOwners()

    @property
    def event_store(self) -> EventStore | None:
        if self._shared_event_store is None:
            return None
        # The SDK reads `self.event_store` once when constructing each transport.
        # A fresh adapter gives that transport a private stream namespace.
        return SessionScopedEventStore(self._shared_event_store, session_id=uuid4().hex)

    @event_store.setter
    def event_store(self, event_store: EventStore | None) -> None:
        self._shared_event_store = event_store


class StreamableHTTPASGIApp:
    """ASGI application wrapper for Streamable HTTP server transport."""

    def __init__(self, session_manager: StreamableHTTPSessionManager | None):
        self.session_manager = session_manager

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        try:
            if self.session_manager is None:
                raise RuntimeError(
                    "Task group is not initialized. Make sure to use run()."
                )
            await self.session_manager.handle_request(scope, receive, send)
        except RuntimeError as e:
            if str(e) == "Task group is not initialized. Make sure to use run().":
                logger.error(
                    f"Original RuntimeError from mcp library: {e}", exc_info=True
                )
                new_error_message = (
                    "FastMCP's StreamableHTTPSessionManager task group was not initialized. "
                    "This commonly occurs when the FastMCP application's lifespan is not "
                    "passed to the parent ASGI application (e.g., FastAPI or Starlette). "
                    "Please ensure you are setting `lifespan=mcp_app.lifespan` in your "
                    "parent app's constructor, where `mcp_app` is the application instance "
                    "returned by `fastmcp_instance.http_app()`.\n"
                    "For more details, see the FastMCP ASGI integration documentation: "
                    "https://gofastmcp.com/deployment/http#integration-with-web-frameworks"
                )
                # Raise a new RuntimeError that includes the original error's message
                # for full context, but leads with the more helpful guidance.
                raise RuntimeError(f"{new_error_message}\nOriginal error: {e}") from e
            else:
                # Re-raise other RuntimeErrors if they don't match the specific message
                raise


def _normalize_host(host: str) -> str:
    host = host.strip().lower()
    if not host:
        return ""

    if host.startswith("["):
        end = host.find("]")
        if end == -1:
            return host
        return host[1:end]

    if host.count(":") == 1:
        return host.rsplit(":", 1)[0]

    return host


def _is_loopback_host(host: str) -> bool:
    host = _normalize_host(host)
    if host == "localhost":
        return True

    try:
        return ip_address(host).is_loopback
    except ValueError:
        return False


def _is_unspecified_host(host: str) -> bool:
    host = _normalize_host(host)
    if not host:
        return True

    try:
        return ip_address(host).is_unspecified
    except ValueError:
        return False


def _host_matches(host: str, allowed_hosts: Sequence[str]) -> bool:
    host = _normalize_host(host)
    for allowed_host in allowed_hosts:
        pattern = _normalize_host(allowed_host)
        if pattern == "*" or fnmatchcase(host, pattern):
            return True

    return False


def _origin_host(origin: str) -> str:
    try:
        parsed = urlsplit(origin)
    except ValueError:
        return ""

    return parsed.hostname or ""


def _origin_port(scheme: str, port: int | None) -> int | None:
    if port is not None:
        return port
    if scheme == "http":
        return 80
    if scheme == "https":
        return 443
    return None


def _format_origin_host(host: str) -> str:
    if ":" in host and not host.startswith("["):
        return f"[{host}]"
    return host


def _normalize_origin(origin: str) -> str:
    origin = origin.strip().rstrip("/")
    try:
        parsed = urlsplit(origin)
        port = parsed.port
    except ValueError:
        return origin.lower()

    if not parsed.scheme or not parsed.hostname:
        return origin.lower()

    if parsed.path or parsed.query or parsed.fragment:
        return origin.lower()

    scheme = parsed.scheme.lower()
    host = _format_origin_host(_normalize_host(parsed.hostname))
    normalized_port = _origin_port(scheme, port)
    if normalized_port is None:
        return f"{scheme}://{host}"

    return f"{scheme}://{host}:{normalized_port}"


def _request_origin(scope: Scope, host: str) -> str:
    return _normalize_origin(f"{scope.get('scheme', 'http')}://{host}")


def _origin_matches(origin: str, allowed_origins: Sequence[str]) -> bool:
    origin = _normalize_origin(origin)
    for allowed_origin in allowed_origins:
        pattern = _normalize_origin(allowed_origin)
        if pattern == "*" or fnmatchcase(origin, pattern):
            return True

    return False


class HostOriginGuardMiddleware:
    """Validate Host and Origin headers before requests reach MCP sessions."""

    def __init__(
        self,
        app: ASGIApp,
        allowed_hosts: Sequence[str] | None = None,
        allowed_origins: Sequence[str] | None = None,
        mode: HostOriginProtectionMode = "auto",
    ) -> None:
        self.app = app
        self.allowed_hosts = tuple(allowed_hosts or ())
        self.allowed_origins = tuple(allowed_origins or ())
        self.mode = mode
        self.has_explicit_allowed_hosts = allowed_hosts is not None
        self.has_explicit_allowed_origins = allowed_origins is not None
        self._warned_rejected_host = False

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] != "http":
            await self.app(scope, receive, send)
            return

        headers = Headers(scope=scope)
        host = headers.get("host", "")

        if self._should_validate_host(scope) and not _host_matches(
            host,
            self._allowed_hosts_for_scope(scope),
        ):
            self._log_rejected_host(host)
            response = Response("Misdirected Request", status_code=421)
            await response(scope, receive, send)
            return

        origin = headers.get("origin")
        request_origin = _request_origin(scope, host)
        if (
            origin
            and self._should_validate_origin(scope, host)
            and not self._origin_allowed(
                origin,
                request_origin,
                host,
                allow_same_origin_fallback=self._allow_same_origin_fallback(
                    scope,
                    host,
                ),
            )
        ):
            response = Response("Forbidden Origin", status_code=403)
            await response(scope, receive, send)
            return

        await self.app(scope, receive, send)

    def _log_rejected_host(self, host: str) -> None:
        # A tunnel or reverse proxy that forwards its public Host header gets a
        # bare 421, so tell the operator once how to allow it.
        if self._warned_rejected_host:
            logger.debug("Rejected request with Host header %r", host)
            return
        self._warned_rejected_host = True
        logger.warning(
            "Rejected a request with Host header %r (421 Misdirected Request). "
            "If this server is reached through a tunnel or reverse proxy, add "
            "that hostname with allowed_hosts (FASTMCP_HTTP_ALLOWED_HOSTS), or "
            "set host_origin_protection=False to turn off the Host and Origin "
            "guard.",
            host,
        )

    def _should_validate_host(self, scope: Scope) -> bool:
        if self.mode == "strict" or self.has_explicit_allowed_hosts:
            return True

        server = scope.get("server")
        return bool(server and _is_loopback_host(server[0]))

    def _should_validate_origin(self, scope: Scope, host: str) -> bool:
        if (
            self.mode == "strict"
            or self.has_explicit_allowed_hosts
            or self.has_explicit_allowed_origins
            or _is_loopback_host(host)
        ):
            return True

        server = scope.get("server")
        return bool(server and _is_loopback_host(server[0]))

    def _allow_same_origin_fallback(self, scope: Scope, host: str) -> bool:
        if not self.has_explicit_allowed_origins:
            return True

        if self.mode == "strict" or self.has_explicit_allowed_hosts:
            return True

        server = scope.get("server")
        return _is_loopback_host(host) or bool(server and _is_loopback_host(server[0]))

    def _allowed_hosts_for_scope(self, scope: Scope) -> tuple[str, ...]:
        allowed_hosts = list(DEFAULT_HOSTS)
        allowed_hosts.extend(self.allowed_hosts)

        server = scope.get("server")
        if server:
            server_host = server[0]
            if not _is_unspecified_host(server_host):
                allowed_hosts.append(server_host)

        return tuple(allowed_hosts)

    def _origin_allowed(
        self,
        origin: str,
        request_origin: str,
        host: str,
        allow_same_origin_fallback: bool,
    ) -> bool:
        if _origin_matches(origin, self.allowed_origins):
            return True

        if not allow_same_origin_fallback:
            return False

        origin_host = _origin_host(origin)
        if _is_loopback_host(origin_host) and _is_loopback_host(host):
            return True

        return _normalize_origin(origin) == request_origin


def _host_origin_guard_middleware(
    host_origin_protection: HostOriginProtection,
    allowed_hosts: Sequence[str] | None,
    allowed_origins: Sequence[str] | None,
) -> Middleware | None:
    """Build the Host/Origin guard for an HTTP transport app.

    Returns None when `host_origin_protection` is False. `True` validates every
    request; `"auto"` validates localhost-bound servers and requests covered by
    explicit host/origin allowlists.
    """
    if host_origin_protection not in (True, False, "auto"):
        raise ValueError("host_origin_protection must be True, False, or 'auto'.")

    # False removes FastMCP's Host/Origin guard. The SDK guard is also disabled
    # on every transport, so DNS-rebinding protection then depends on the deployment.
    if host_origin_protection is False:
        return None

    return Middleware(
        HostOriginGuardMiddleware,
        allowed_hosts=allowed_hosts,
        allowed_origins=allowed_origins,
        mode="strict" if host_origin_protection is True else "auto",
    )


_current_http_request: ContextVar[Request | None] = ContextVar(
    "http_request",
    default=None,
)


class StarletteWithLifespan(Starlette):
    @property
    def lifespan(self) -> Lifespan[Starlette]:
        return self.router.lifespan_context


@contextmanager
def set_http_request(request: Request) -> Generator[Request, None, None]:
    token = _current_http_request.set(request)
    try:
        yield request
    finally:
        _current_http_request.reset(token)


class RequestContextMiddleware:
    """
    Middleware that stores each request in a ContextVar and sets transport type.
    """

    def __init__(self, app):
        self.app = app

    async def __call__(self, scope, receive, send):
        if scope["type"] == "http":
            from fastmcp.server.context import reset_transport, set_transport

            # Get transport type from app state (set during app creation)
            transport_type = getattr(scope["app"].state, "transport_type", None)
            transport_token = set_transport(transport_type) if transport_type else None
            try:
                with set_http_request(Request(scope)):
                    await self.app(scope, receive, send)
            finally:
                if transport_token is not None:
                    reset_transport(transport_token)
        else:
            await self.app(scope, receive, send)


def create_base_app(
    routes: list[BaseRoute],
    middleware: list[Middleware],
    debug: bool = False,
    lifespan: Callable | None = None,
) -> StarletteWithLifespan:
    """Create a base Starlette app with common middleware and routes.

    Args:
        routes: List of routes to include in the app
        middleware: List of middleware to include in the app
        debug: Whether to enable debug mode
        lifespan: Optional lifespan manager for the app

    Returns:
        A Starlette application
    """
    # Always add RequestContextMiddleware as the outermost middleware
    middleware.insert(0, Middleware(RequestContextMiddleware))  # type: ignore[arg-type]

    return StarletteWithLifespan(
        routes=routes,
        middleware=middleware,
        debug=debug,
        lifespan=lifespan,
    )


def _served_resource_metadata_url(
    auth: AuthProvider, auth_routes: Sequence[BaseRoute], mcp_path: str
) -> AnyHttpUrl | None:
    """Return the RFC 9728 metadata URL that auth challenges may advertise.

    The URL is derived from the provider's resource URL and is advertised only
    when the provider contributes a route at that URL's path. A provider that
    verifies tokens without serving protected resource metadata, such as a bare
    `TokenVerifier` or a `MultiAuth` without a server, yields None so that the
    challenge does not point clients at a URL that answers 404.
    """
    resource_url = auth._get_resource_url(mcp_path)
    if resource_url is None:
        return None
    metadata_url = build_resource_metadata_url(resource_url)
    metadata_path = urlsplit(str(metadata_url)).path
    for route in auth_routes:
        if isinstance(route, Route) and route.path == metadata_path:
            return metadata_url
    return None


class _SSEEndpoint:
    """Serve an ASGI handler from a `Route` without request/response wrapping."""

    def __init__(self, app: ASGIApp):
        self.app = app

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        await self.app(scope, receive, send)


def create_sse_app(
    server: FastMCP[LifespanResultT],
    message_path: str,
    sse_path: str,
    auth: AuthProvider | None = None,
    debug: bool = False,
    routes: list[BaseRoute] | None = None,
    middleware: list[Middleware] | None = None,
    host_origin_protection: HostOriginProtection = False,
    allowed_hosts: Sequence[str] | None = None,
    allowed_origins: Sequence[str] | None = None,
) -> StarletteWithLifespan:
    """Return an instance of the SSE server app.

    Args:
        server: The FastMCP server instance
        message_path: Path for SSE messages
        sse_path: Path for SSE connections
        auth: Optional authentication provider (AuthProvider)
        debug: Whether to enable debug mode
        routes: Optional list of custom routes
        middleware: Optional list of middleware
        host_origin_protection: Whether to validate Host and Origin headers
            before requests reach the SSE connection and message endpoints.
            Defaults to False for compatibility. "auto" protects
            localhost-bound servers and explicit host/origin allowlists.
        allowed_hosts: Additional hostnames that may appear in the Host header.
        allowed_origins: Additional browser origins trusted by the request guard.
            Configure CORS separately when browser JavaScript must read
            cross-origin responses.
    Returns:
        A Starlette application with RequestContextMiddleware
    """

    server_routes: list[BaseRoute] = []
    server_middleware: list[Middleware] = []

    host_origin_guard = _host_origin_guard_middleware(
        host_origin_protection,
        allowed_hosts,
        allowed_origins,
    )

    # FastMCP owns DNS-rebinding protection via HostOriginGuardMiddleware, as
    # for streamable HTTP, so the SDK's own check stays disabled.
    sse = FastMCPSseServerTransport(
        message_path,
        security_settings=TransportSecuritySettings(
            enable_dns_rebinding_protection=False
        ),
    )

    # Create handler for SSE connections
    # connect_sse sends the whole response, so this is a raw ASGI app: a
    # request/response endpoint would send a second response after the stream.
    async def handle_sse(scope: Scope, receive: Receive, send: Send) -> None:
        async with sse.connect_sse(scope, receive, send) as streams:
            await server._mcp_server.run(
                streams[0],
                streams[1],
                server._mcp_server.create_initialization_options(),
            )

    # Set up auth if enabled
    if auth:
        # Get auth middleware from the provider
        auth_middleware = auth.get_middleware()

        # Get auth provider's own routes (OAuth endpoints, metadata, etc)
        auth_routes = auth.get_routes(mcp_path=sse_path)
        server_routes.extend(auth_routes)
        server_middleware.extend(auth_middleware)

        # Advertise the RFC 9728 metadata URL only when the provider serves it
        resource_metadata_url = _served_resource_metadata_url(
            auth, auth_routes, sse_path
        )

        # Create protected SSE endpoint route
        server_routes.append(
            Route(
                sse_path,
                endpoint=RequireAuthMiddleware(
                    handle_sse,
                    auth.required_scopes,
                    resource_metadata_url,
                    auth.challenge_scopes,
                ),
                methods=["GET"],
            )
        )

        # Wrap the SSE message endpoint with RequireAuthMiddleware
        server_routes.append(
            Mount(
                message_path,
                app=RequireAuthMiddleware(
                    sse.handle_post_message,
                    auth.required_scopes,
                    resource_metadata_url,
                    auth.challenge_scopes,
                ),
            )
        )
    else:
        # auth=None removes bearer-token enforcement. A gateway's authentication
        # is outside FastMCP's guarantees and must prevent direct unauthenticated access.
        server_routes.append(
            Route(
                sse_path,
                endpoint=_SSEEndpoint(handle_sse),
                methods=["GET"],
            )
        )
        server_routes.append(
            Mount(
                message_path,
                app=sse.handle_post_message,
            )
        )

    # Add custom routes with lowest precedence
    if routes:
        server_routes.extend(routes)
    server_routes.extend(server._get_additional_http_routes())

    # Add middleware
    if host_origin_guard is not None:
        server_middleware.insert(0, host_origin_guard)
    if middleware:
        server_middleware.extend(middleware)

    @asynccontextmanager
    async def lifespan(app: Starlette) -> AsyncGenerator[None, None]:
        async with server._lifespan_manager():
            yield

    # Create and return the app
    app = create_base_app(
        routes=server_routes,
        middleware=server_middleware,
        debug=debug,
        lifespan=lifespan,
    )
    # Store the FastMCP server instance on the Starlette app state
    app.state.fastmcp_server = server
    app.state.fastmcp_auth = auth
    app.state.path = sse_path
    app.state.transport_type = "sse"

    return app


def create_streamable_http_app(
    server: FastMCP[LifespanResultT],
    streamable_http_path: str,
    event_store: EventStore | None = None,
    retry_interval: int | None = None,
    auth: AuthProvider | None = None,
    json_response: bool = False,
    stateless_http: bool = False,
    debug: bool = False,
    routes: list[BaseRoute] | None = None,
    middleware: list[Middleware] | None = None,
    host_origin_protection: HostOriginProtection = False,
    allowed_hosts: Sequence[str] | None = None,
    allowed_origins: Sequence[str] | None = None,
    session_idle_timeout: float | Literal["auto"] | None = "auto",
    max_request_body_size: int | None = None,
) -> StarletteWithLifespan:
    """Return an instance of the StreamableHTTP server app.

    Args:
        server: The FastMCP server instance
        streamable_http_path: Path for StreamableHTTP connections
        event_store: Optional event store for SSE polling/resumability
        retry_interval: Optional retry interval in milliseconds for SSE polling.
            Controls how quickly clients should reconnect after server-initiated
            disconnections. Requires event_store to be set. Defaults to SDK default.
        auth: Optional authentication provider (AuthProvider)
        json_response: Whether to use JSON response format
        stateless_http: Whether to use stateless mode (new transport per request)
        debug: Whether to enable debug mode
        routes: Optional list of custom routes
        middleware: Optional list of middleware
        host_origin_protection: Whether to validate Host and Origin headers
            before requests reach the MCP endpoint. Defaults to False for
            compatibility. "auto" protects localhost-bound servers and explicit
            host/origin allowlists.
        allowed_hosts: Additional hostnames that may appear in the Host header.
        allowed_origins: Additional browser origins trusted by the request guard.
            Configure CORS separately when browser JavaScript must read
            cross-origin responses.
        session_idle_timeout: Maximum time in seconds a session may remain idle
            before it is terminated. The deadline is pushed forward on every
            request. Defaults to "auto", which uses the MCP SDK's default
            (1800 seconds as of SDK 2.2). When None, sessions never expire
            from inactivity. Only applies to stateful HTTP sessions.
        max_request_body_size: Maximum size in bytes of a request body. Larger
            requests receive a 413 response. When None, uses the MCP SDK's
            default (4 MiB).

    Returns:
        A Starlette application with StreamableHTTP support
    """
    server_routes: list[BaseRoute] = []
    server_middleware: list[Middleware] = []

    # Create the ASGI app wrapper (session manager is set each lifespan cycle)
    streamable_http_app = StreamableHTTPASGIApp(None)

    # Add StreamableHTTP routes with or without auth
    if auth:
        # Get auth middleware from the provider
        auth_middleware = auth.get_middleware()

        # Get auth provider's own routes (OAuth endpoints, metadata, etc)
        auth_routes = auth.get_routes(mcp_path=streamable_http_path)
        server_routes.extend(auth_routes)
        server_middleware.extend(auth_middleware)

        # Advertise the RFC 9728 metadata URL only when the provider serves it
        resource_metadata_url = _served_resource_metadata_url(
            auth, auth_routes, streamable_http_path
        )

        # Create protected HTTP endpoint route
        # Stateless servers have no session tracking, so GET SSE streams
        # (for server-initiated notifications) serve no purpose.
        http_methods = (
            ["POST", "DELETE"] if stateless_http else ["GET", "POST", "DELETE"]
        )
        server_routes.append(
            Route(
                streamable_http_path,
                endpoint=RequireAuthMiddleware(
                    streamable_http_app,
                    auth.required_scopes,
                    resource_metadata_url,
                    auth.challenge_scopes,
                ),
                methods=http_methods,
            )
        )
    else:
        # auth=None removes bearer-token enforcement. A gateway's authentication
        # is outside FastMCP's guarantees and must prevent direct unauthenticated access.
        http_methods = ["POST", "DELETE"] if stateless_http else None
        server_routes.append(
            Route(
                streamable_http_path,
                endpoint=streamable_http_app,
                methods=http_methods,
            )
        )

    # Add custom routes with lowest precedence
    if routes:
        server_routes.extend(routes)
    server_routes.extend(server._get_additional_http_routes())

    # Add middleware
    host_origin_guard = _host_origin_guard_middleware(
        host_origin_protection,
        allowed_hosts,
        allowed_origins,
    )
    if host_origin_guard is not None:
        server_middleware.insert(0, host_origin_guard)
    if middleware:
        server_middleware.extend(middleware)
    # Innermost, so the host guard and the caller's middleware also cover the page.
    if server.landing_page is not False:
        server_middleware.append(
            Middleware(LandingPageMiddleware, server=server, path=streamable_http_path)
        )

    # Create a lifespan manager to start and stop the session manager
    @asynccontextmanager
    async def lifespan(app: Starlette) -> AsyncGenerator[None, None]:
        streamable_http_app.session_manager = FastMCPStreamableHTTPSessionManager(
            app=server._mcp_server,
            event_store=event_store,
            retry_interval=retry_interval,
            json_response=json_response,
            stateless=stateless_http,
            session_idle_timeout=session_idle_timeout,
            max_request_body_size=max_request_body_size,
            # FastMCP owns DNS-rebinding protection via HostOriginGuardMiddleware,
            # which is more expressive and already the documented surface. Always
            # disable the SDK's own protection so the two layers don't
            # double-block with confusing errors from two allowlists.
            security_settings=TransportSecuritySettings(
                enable_dns_rebinding_protection=False
            ),
        )
        # The session manager's `run()` enters `server._mcp_server.lifespan`
        # (our `_lifespan_proxy`), which now drives `server._lifespan_manager()`.
        # Entering it here too would double-stack the same lifespan, so we let
        # the manager own the single entry.
        async with streamable_http_app.session_manager.run():
            try:
                yield
            finally:
                # Gracefully terminate active streamable-HTTP transports before
                # the session manager's task group is cancelled. Without this,
                # active SSE/streaming responses are aborted mid-flight and
                # Uvicorn logs "ASGI callable returned without completing
                # response." See PrefectHQ/fastmcp#3025.
                sm = streamable_http_app.session_manager
                # `_server_instances` is a private attribute of the upstream
                # `StreamableHTTPSessionManager` (mcp SDK); termination is
                # idempotent and tolerates new instances being added concurrently.
                for transport in list(sm._server_instances.values()):
                    try:
                        await transport.terminate()
                    except Exception:
                        logger.debug(
                            "Error terminating streamable-HTTP transport on shutdown",
                            exc_info=True,
                        )

    # Create and return the app with lifespan
    app = create_base_app(
        routes=server_routes,
        middleware=server_middleware,
        debug=debug,
        lifespan=lifespan,
    )
    # Store the FastMCP server instance on the Starlette app state
    app.state.fastmcp_server = server
    app.state.fastmcp_auth = auth
    app.state.path = streamable_http_path
    app.state.transport_type = "streamable-http"

    return app

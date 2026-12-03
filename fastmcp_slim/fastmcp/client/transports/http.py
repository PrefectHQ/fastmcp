"""Streamable HTTP transport for FastMCP Client."""

from __future__ import annotations

import contextlib
import ssl
from collections.abc import AsyncGenerator
from typing import Any, Literal, cast

import httpx2
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client
from mcp.shared._httpx_utils import McpHttpClientFactory, create_mcp_http_client
from pydantic import AnyUrl
from typing_extensions import Unpack

from fastmcp.client.auth.bearer import BearerAuth
from fastmcp.client.auth.client_credentials import (
    ClientCredentialsOAuthProvider,
    PrivateKeyJWTOAuthProvider,
)
from fastmcp.client.auth.oauth import OAuth
from fastmcp.client.dependencies import _merge_forwardable_http_headers
from fastmcp.client.transports.base import (
    ClientTransport,
    SessionKwargs,
    TransportOptions,
    _mark_verify_factory,
)


class StreamableHttpTransport(ClientTransport):
    """Transport implementation that connects to an MCP server via Streamable HTTP Requests."""

    def __init__(
        self,
        url: str | AnyUrl,
        headers: dict[str, str] | None = None,
        auth: httpx2.Auth | Literal["oauth"] | str | None = None,
        httpx_client_factory: McpHttpClientFactory | None = None,
        verify: ssl.SSLContext | bool | str | None = None,
        *,
        max_sse_event_size: int | None = 1024 * 1024,
    ):
        """Initialize a Streamable HTTP transport.

        Args:
            url: The MCP server endpoint URL.
            headers: Optional headers to include in requests.
            auth: Authentication method - httpx2.Auth, "oauth" for OAuth flow,
                or a bearer token string.
            httpx_client_factory: Optional factory for creating httpx2.AsyncClient.
                If provided, must accept keyword arguments: headers, auth,
                follow_redirects, and optionally timeout. Using **kwargs is
                recommended to ensure forward compatibility. `timeout` is passed
                only when the client has one (e.g. `Client(transport, timeout=30)`);
                otherwise the factory owns the timeout. An `httpx2.AsyncClient`
                built without one uses httpx's 5 second default, so set a default
                in the factory, e.g.
                `kwargs.setdefault("timeout", httpx2.Timeout(30.0, read=None))`.
                Keep the read timeout disabled: the session enforces request
                timeouts itself, and a finite read timeout fires on the
                response stream of a long-running request, which the SDK
                treats as a dead connection and poisons the session for
                every later call.
            verify: SSL certificate verification. Accepts False to disable
                verification, a path to a CA bundle, or an ssl.SSLContext
                for full control. None (default) uses httpx defaults (verification
                enabled). Ignored when httpx_client_factory is provided.
            max_sse_event_size: Maximum size in bytes of an incoming SSE event.
                Defaults to 1 MiB. None disables the limit.
        """
        if isinstance(url, AnyUrl):
            url = str(url)
        if not isinstance(url, str) or not url.startswith("http"):
            raise ValueError("Invalid HTTP/S URL provided for Streamable HTTP.")

        # Don't modify the URL path - respect the exact URL provided by the user
        # Some servers are strict about trailing slashes (e.g., PayPal MCP)

        self.url: str = url
        self.headers = headers or {}
        self.httpx_client_factory = httpx_client_factory
        self.verify: ssl.SSLContext | bool | str | None = verify
        self.max_sse_event_size = max_sse_event_size

        if httpx_client_factory is not None and verify is not None:
            import warnings

            warnings.warn(
                "Both 'httpx_client_factory' and 'verify' were provided. "
                "The 'verify' parameter will be ignored because "
                "'httpx_client_factory' takes precedence. Configure SSL "
                "verification directly in your httpx_client_factory instead.",
                UserWarning,
                stacklevel=2,
            )

        self._set_auth(auth)

        # SDK v2's streamable_http_client no longer exposes a get_session_id
        # callback. We recover the session id ourselves by capturing the
        # `mcp-session-id` response header via an httpx event hook on the
        # client we own (see connect_session / _capture_session_id).
        self._session_id: str | None = None

    async def _capture_session_id(self, response: httpx2.Response) -> None:
        """httpx response event hook: record the server's `mcp-session-id`.

        The streamable HTTP server assigns the session id in the response to
        the initialize request and echoes it on subsequent responses; we keep
        the latest non-empty value.
        """
        sid = response.headers.get("mcp-session-id")
        if sid:
            self._session_id = sid

    def _set_auth(self, auth: httpx2.Auth | Literal["oauth"] | str | None):
        resolved: httpx2.Auth | None
        if auth == "oauth":
            resolved = OAuth(
                self.url,
                httpx_client_factory=self.httpx_client_factory
                or self._make_verify_factory(),
            )
        elif isinstance(auth, OAuth):
            auth._bind(self.url)
            # Only inject the transport's factory into OAuth if OAuth still
            # has the bare default — preserve any factory the caller attached
            if auth.httpx_client_factory is httpx2.AsyncClient:
                factory = self.httpx_client_factory or self._make_verify_factory()
                if factory is not None:
                    auth.httpx_client_factory = factory
            resolved = auth
        elif isinstance(
            auth, (ClientCredentialsOAuthProvider, PrivateKeyJWTOAuthProvider)
        ):
            auth._bind(self.url)
            resolved = auth
        elif isinstance(auth, str):
            resolved = BearerAuth(auth)
        else:
            resolved = auth
        self.auth: httpx2.Auth | None = resolved

    def _make_verify_factory(self) -> McpHttpClientFactory | None:
        if self.verify is None:
            return None
        verify = self.verify

        def factory(
            headers: dict[str, str] | None = None,
            timeout: httpx2.Timeout | None = None,
            auth: httpx2.Auth | None = None,
        ) -> httpx2.AsyncClient:
            if timeout is None:
                timeout = httpx2.Timeout(30.0, read=300.0)
            kwargs: dict[str, Any] = {
                "follow_redirects": True,
                "timeout": timeout,
                "verify": verify,
            }
            if headers is not None:
                kwargs["headers"] = headers
            if auth is not None:
                kwargs["auth"] = auth
            return httpx2.AsyncClient(**kwargs)

        return _mark_verify_factory(cast(McpHttpClientFactory, factory))

    @contextlib.asynccontextmanager
    async def connect_session(
        self,
        *,
        transport_options: TransportOptions | None = None,
        **session_kwargs: Unpack[SessionKwargs],
    ) -> AsyncGenerator[ClientSession, None]:
        options = transport_options or TransportOptions()

        # Proxies preserve eligible inbound headers while starting a distinct
        # MCP connection with its own transport state.
        # This is off by default so a plain Client used inside a server tool
        # handler cannot leak caller headers to an unrelated remote server.
        if options.forward_incoming_headers:
            headers = _merge_forwardable_http_headers(self.headers)
        else:
            headers = dict(self.headers)

        # Configure timeout, preserving MCP's 30s connect default.
        # The session enforces request timeouts itself — including per-call
        # timeouts, which the transport cannot see when the client is built —
        # so the HTTP read timeout must never pre-empt it. A finite read
        # timeout fires on the response stream of a long-running request and
        # the SDK treats the ended stream as a dead connection, poisoning
        # the session for every later call (#7041). Disable the read timeout
        # outright and let the session own timeouts. A custom
        # httpx_client_factory still owns the timeout when the client sets
        # none (see test_factory_owned_timeout_is_preserved).
        timeout: httpx2.Timeout | None = None
        if (
            session_kwargs.get("read_timeout_seconds") is not None
            or self.httpx_client_factory is None
        ):
            timeout = httpx2.Timeout(30.0, read=None)

        # Create httpx client from factory or use default with MCP-appropriate
        # timeouts. Note: create_mcp_http_client enables follow_redirects, but
        # httpx automatically strips Authorization headers on cross-origin
        # redirects to prevent credential leakage.
        verify_factory = self._make_verify_factory()
        if self.httpx_client_factory is not None:
            http_client = self.httpx_client_factory(
                headers=headers,
                auth=self.auth,
                follow_redirects=True,  # type: ignore[call-arg]  # ty:ignore[unknown-argument]
                **({"timeout": timeout} if timeout else {}),
            )
        elif verify_factory is not None:
            http_client = verify_factory(
                headers=headers,
                timeout=timeout,
                auth=self.auth,
            )
        else:
            http_client = create_mcp_http_client(
                headers=headers,
                timeout=timeout,
                auth=self.auth,
            )

        # SDK v2's streamable_http_client no longer surfaces the session id, so
        # capture it off the `mcp-session-id` response header on the client we
        # own. Register on whichever instance is actually used (factory paths).
        self._session_id = None
        http_client.event_hooks.setdefault("response", []).append(
            self._capture_session_id
        )

        # Ensure httpx client is closed after use. SDK v2 streamable_http_client
        # yields a 2-tuple (read, write); get_session_id is gone from the transport.
        async with (
            http_client,
            streamable_http_client(
                self.url,
                http_client=http_client,
                max_sse_event_size=self.max_sse_event_size,
            ) as (
                read_stream,
                write_stream,
            ),
            options.session_class(
                read_stream, write_stream, **session_kwargs
            ) as session,
        ):
            yield session

    def get_session_id(self) -> str | None:
        return self._session_id

    async def close(self):
        # Reset the captured session id
        self._session_id = None

    def __repr__(self) -> str:
        return f"<StreamableHttpTransport(url='{self.url}')>"

"""Client-side dependency helpers."""


def get_http_headers(
    include_all: bool = False,
    include: set[str] | None = None,
) -> dict[str, str]:
    """Return HTTP headers from an ambient server request, when available.

    The standalone client package has no server request context. When the full
    FastMCP package is installed, delegate to its request-aware implementation.
    """
    try:
        from fastmcp.server.dependencies import (
            get_http_headers as get_server_http_headers,
        )
    except ImportError:
        return {}

    return get_server_http_headers(include_all=include_all, include=include)


def get_forwardable_http_headers() -> dict[str, str]:
    """Return the inbound headers a proxy forwards to its backend.

    `Authorization` is kept only when this server didn't authenticate the
    request: a token this server accepted was issued for it, and MCP servers
    must not pass such a token through.
    """
    headers = get_http_headers(include={"authorization"})
    if _request_authenticated():
        headers.pop("authorization", None)
    return headers


def _request_authenticated() -> bool:
    """Whether this server's auth accepted a token for the current request."""
    try:
        from fastmcp.server.dependencies import get_access_token
    except ImportError:
        return False
    return get_access_token() is not None

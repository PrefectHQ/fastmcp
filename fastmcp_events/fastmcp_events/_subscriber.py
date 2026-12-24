"""Subscriber context shared by webhook delivery and event evaluation."""

from collections.abc import Generator
from contextlib import contextmanager

from mcp.server.auth.middleware.auth_context import auth_context_var
from mcp.server.auth.middleware.bearer_auth import AuthenticatedUser

from fastmcp.server.auth import AccessToken
from fastmcp.server.context import _current_context
from fastmcp.server.dependencies import fastmcp_request_ctx
from fastmcp.server.http import _current_http_request


@contextmanager
def as_subscriber(identity: AccessToken | None) -> Generator[None]:
    """Hide the invoking request so its credentials cannot stand in for the subscriber."""
    subscriber = None
    if identity is not None:
        subscriber = AuthenticatedUser(
            identity.model_copy(update={"token": ""}, deep=True)
        )
    user = auth_context_var.set(subscriber)
    request = _current_http_request.set(None)
    request_context = fastmcp_request_ctx.set(None)
    context = _current_context.set(None)
    try:
        yield
    finally:
        _current_context.reset(context)
        fastmcp_request_ctx.reset(request_context)
        _current_http_request.reset(request)
        auth_context_var.reset(user)

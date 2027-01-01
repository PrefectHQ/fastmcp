"""Ask for user input while resolving a tool's dependencies."""

from __future__ import annotations

import inspect
from collections.abc import Callable
from typing import Any, TypeVar

from mcp.server.elicitation import UrlElicitationResult

from fastmcp.server._elicitation import InputProvider

__all__ = ["Elicit", "ElicitURL", "Snapshot", "UrlElicitationResult", "confirm"]

F = TypeVar("F", bound=Callable[..., Any])


def Elicit(message: str | Callable[..., Any], response_type: Any = None) -> Any:
    """Inject an answer to a form question, inferred from the parameter type.

    A resolver can return a value directly or return `Elicit(message, response_type)`
    with a question computed from its dependencies. A declined or cancelled
    question stops the call before the tool runs.
    """
    return InputProvider("form", message, response_type=response_type)


def ElicitURL(
    message: str | Callable[..., Any], *, url: str | None = None
) -> UrlElicitationResult | None:
    """Ask permission to open a URL. Returns `None` if URL mode is unavailable.

    A resolver may return `ElicitURL(message, url=...)` to build a URL dynamically.
    Acceptance only signals consent to navigate. Use a sign-in URL that grants
    no access on its own and verify the user's identity in the browser.
    """
    return InputProvider("url", message, url=url)  # ty: ignore[invalid-explicit-return]


def Snapshot(factory: Callable[..., Any]) -> Any:
    """Keep a small, typed dependency result across input rounds of one call.

    The value must round-trip through JSON. Never snapshot credentials, live
    resources, or authorization checks. Recheck availability before committing
    an operation based on a snapshot.
    """
    return InputProvider("snapshot", factory)


def confirm(message: str | Callable[..., Any]) -> Callable[[F], F]:
    """Require an affirmative answer after resolving the tool's arguments.

    Place directly below `@mcp.tool`. Use a format string or a function that
    takes resolved arguments by name and returns a message or `None` to skip.
    """

    def decorate(fn: F) -> F:
        if not inspect.isfunction(fn):
            raise TypeError("Place @confirm directly below @mcp.tool")
        if hasattr(fn, "__fastmcp_confirm__"):
            raise TypeError("Only one @confirm is allowed per tool")
        fn.__fastmcp_confirm__ = message  # ty: ignore[invalid-assignment]
        return fn

    return decorate

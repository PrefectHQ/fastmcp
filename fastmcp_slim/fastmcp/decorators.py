"""Shared decorator utilities for FastMCP."""

from __future__ import annotations

import functools
import inspect
from collections.abc import Callable
from typing import TYPE_CHECKING, Any, Protocol, runtime_checkable

if TYPE_CHECKING:
    from fastmcp.prompts.function_prompt import PromptMeta
    from fastmcp.resources.function_resource import ResourceMeta
    from fastmcp.tools.function_tool import ToolMeta
    from fastmcp.utilities.tasks import TaskConfig

    FastMCPMeta = ToolMeta | ResourceMeta | PromptMeta


def resolve_task_config(task: bool | TaskConfig | None) -> bool | TaskConfig:
    """Resolve task config, defaulting None to False."""
    return task if task is not None else False


@runtime_checkable
class HasFastMCPMeta(Protocol):
    """Protocol for callables decorated with FastMCP metadata."""

    __fastmcp__: Any


def get_fastmcp_meta(fn: Any) -> Any | None:
    """Extract FastMCP metadata from a function, handling bound methods and wrappers."""
    if hasattr(fn, "__fastmcp__"):
        return fn.__fastmcp__
    if hasattr(fn, "__func__") and hasattr(fn.__func__, "__fastmcp__"):
        return fn.__func__.__fastmcp__
    try:
        unwrapped = inspect.unwrap(fn)
        if unwrapped is not fn and hasattr(unwrapped, "__fastmcp__"):
            return unwrapped.__fastmcp__
    except ValueError:
        pass
    return None


def partial_metadata_source(
    fn: Callable[..., Any],
) -> tuple[str | None, Callable[..., Any]]:
    """Resolve the name and docstring source for a callable.

    A ``functools.partial`` has no ``__name__`` of its own and its
    ``__doc__`` is the ``partial`` class docstring, so unnamed partials
    would all be exposed as ``partial``. Unwrap partial layers for
    metadata the partial has not explicitly overridden (mirroring
    ``ParsedFunction`` for tools), keeping the partial itself as the
    callable that is invoked. Non-partial callables are returned
    unchanged.
    """
    target: Callable[..., Any] = fn
    name: str | None = None
    doc_source: Callable[..., Any] | None = None
    while isinstance(target, functools.partial):
        name = name or getattr(target, "__name__", None)
        if doc_source is None and "__doc__" in target.__dict__:
            doc_source = target
        target = target.func
    name = name or getattr(target, "__name__", None)
    return name, doc_source if doc_source is not None else target

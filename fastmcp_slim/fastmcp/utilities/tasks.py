"""Task configuration primitives for FastMCP components."""

from __future__ import annotations

import functools
import inspect
from collections.abc import Callable
from dataclasses import dataclass
from datetime import timedelta
from typing import Any, Literal

from fastmcp.utilities.async_utils import is_coroutine_function

TaskMode = Literal["forbidden", "optional", "required"]

#: Reverse-DNS identifier of the SEP-2663 tasks extension. A tool declared with
#: ``task=True`` requires an extension with this identifier to be registered on
#: the server (``mcp.add_extension(...)``); the ``fastmcp-tasks`` package
#: provides it. Kept here as pure declaration so core can check for the
#: extension without importing the tasks package.
TASKS_EXTENSION_ID = "io.modelcontextprotocol/tasks"

DEFAULT_POLL_INTERVAL = timedelta(seconds=5)
DEFAULT_POLL_INTERVAL_MS = int(DEFAULT_POLL_INTERVAL.total_seconds() * 1000)
DEFAULT_TTL_MS = 60_000


def is_async_callable(fn: Callable[..., Any]) -> bool:
    """Whether `fn` runs asynchronously (a coroutine or async-generator function,
    including callable objects whose `__call__` is one), as background tasks
    require."""
    fn_to_check = fn
    if (
        not inspect.isroutine(fn)
        and not isinstance(fn, functools.partial)
        and callable(fn)
    ):
        fn_to_check = fn.__call__
    if isinstance(fn_to_check, staticmethod):
        fn_to_check = fn_to_check.__func__

    # Async generators are async even though is_coroutine_function
    # returns False for them, exactly as the timeout check in
    # FunctionTool.from_function already allows for. Nothing about
    # them is sync: the generator's iteration has checkpoints, and its
    # result is materialized into a single value before it is used.
    return is_coroutine_function(fn_to_check) or inspect.isasyncgenfunction(fn_to_check)


@dataclass
class TaskMeta:
    """Metadata for task-augmented execution requests.

    Attributes:
        ttl: Client-requested TTL in milliseconds. If None, uses server default.
        fn_key: Docket routing key. Auto-derived from component name if None.
    """

    ttl: int | None = None
    fn_key: str | None = None


@dataclass
class TaskConfig:
    """Configuration for MCP background task execution.

    Controls how a component handles task-augmented requests:

    - ``forbidden``: Component does not support task execution.
    - ``optional``: Component supports both synchronous and task execution.
    - ``required``: Component requires task execution.
    """

    mode: TaskMode = "optional"
    poll_interval: timedelta = DEFAULT_POLL_INTERVAL

    @classmethod
    def from_bool(cls, value: bool) -> TaskConfig:
        """Convert a boolean task flag to a TaskConfig."""
        return cls(mode="optional" if value else "forbidden")

    def supports_tasks(self) -> bool:
        """Check if this component supports task execution."""
        return self.mode != "forbidden"

    def validate_function(self, fn: Callable[..., Any], name: str) -> None:
        """Validate that a function is compatible with this task config."""
        if not self.supports_tasks():
            return

        if not is_async_callable(fn):
            raise ValueError(
                f"'{name}' uses a sync function but has task execution enabled. "
                "Background tasks require async functions."
            )

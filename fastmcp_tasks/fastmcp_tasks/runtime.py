"""Per-server task runtime: the Docket and Worker a tasks extension started.

The tasks extension's lifespan starts a Docket and a Worker for the server that
is the root of a runtime tree. They are recorded here, keyed weakly by that
server, rather than on attributes of the core `FastMCP` object, so core carries
no task-engine state. Mounted children own no runtime: they share the root's
through the `_current_docket` / `_current_worker` ContextVars.
"""

from __future__ import annotations

import weakref
from dataclasses import dataclass
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    from docket import Docket
    from docket.worker import Worker

    from fastmcp.server.server import FastMCP

__all__ = ["get_docket", "get_worker"]


@dataclass
class _Runtime:
    docket: Docket | None = None
    worker: Worker | None = None


_runtimes: weakref.WeakKeyDictionary[FastMCP, _Runtime] = weakref.WeakKeyDictionary()


def _runtime(server: FastMCP) -> _Runtime:
    runtime = _runtimes.get(server)
    if runtime is None:
        runtime = _runtimes[server] = _Runtime()
    return runtime


def get_docket(server: FastMCP) -> Docket | None:
    """Return the Docket the tasks extension started for `server`, if running.

    `None` when no task backend is running for this server, including on a
    mounted child, whose tasks run on the root server's Docket.
    """
    runtime = _runtimes.get(server)
    return runtime.docket if runtime is not None else None


def get_worker(server: FastMCP) -> Worker | None:
    """Return the in-process Worker the tasks extension started for `server`."""
    runtime = _runtimes.get(server)
    return runtime.worker if runtime is not None else None


def _set_docket(server: FastMCP, docket: Docket | None) -> None:
    _runtime(server).docket = docket


def _set_worker(server: FastMCP, worker: Worker | None) -> None:
    _runtime(server).worker = worker

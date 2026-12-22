"""Docket lifecycle for FastMCP background tasks.

Extracted from the SEP-1686 ``LifespanMixin._docket_lifespan`` and driven by
``TasksExtension.lifespan()``. Core's ``_extensions_lifespan`` already enters
this once per runtime tree at the root and defers on mounted children, and
``SharedContext`` plus the server ContextVar are established before extension
lifespans run — so this no longer manages either. It starts Docket and a Worker
when there are task-enabled components, registers those components' callables,
and runs the worker (with the snapshot-restore dependency) until shutdown. The
worker runs under a supervisor: if it stops unexpectedly, the stop is logged
and the worker restarts; the tasks it had claimed are left to Docket's
redelivery.
"""

from __future__ import annotations

import asyncio
from collections.abc import AsyncGenerator
from contextlib import asynccontextmanager, suppress
from typing import TYPE_CHECKING, Any

from fastmcp.utilities.logging import get_logger

if TYPE_CHECKING:
    from redis.credentials import CredentialProvider

    from fastmcp.server.server import FastMCP
    from fastmcp.utilities.components import FastMCPComponent
    from fastmcp_tasks.settings import DocketSettings

logger = get_logger(__name__)


@asynccontextmanager
async def docket_lifespan(
    server: FastMCP,
    settings: DocketSettings,
    *,
    credential_provider: CredentialProvider | None = None,
) -> AsyncGenerator[None, None]:
    """Manage the Docket instance and Worker for background task execution.

    Sets ``server._docket`` / ``server._worker`` for the duration and registers
    each task-enabled component's callable, then runs the worker until the
    context exits. A no-op if pydocket is unavailable or the server declares no
    task-enabled components.
    """
    from docket import Depends, Docket, Worker

    import fastmcp
    from fastmcp_tasks.components import (
        colliding_components,
        register_component_with_docket,
    )
    from fastmcp_tasks.context import restore_task_snapshot
    from fastmcp_tasks.dependencies import (
        _current_docket,
        _current_worker,
        is_docket_available,
    )

    if not is_docket_available():
        yield
        return

    try:
        candidates = list(await server.get_tasks())
    except Exception as e:
        logger.warning(f"Failed to collect task components: {e}")
        if fastmcp.settings.mounted_components_raise_on_load_error:
            raise
        candidates = []

    # get_tasks() applies server-level transforms that can inject non-task tools;
    # re-filter by the actual task config (the recorded landmine).
    task_components = [c for c in candidates if c.task_config.supports_tasks()]
    if not task_components:
        yield
        return

    async with Docket(
        name=settings.name,
        url=settings.url,
        execution_ttl=settings.execution_ttl,
        credential_provider=credential_provider,
    ) as docket:
        server._docket = docket
        registered: dict[str, FastMCPComponent] = {}
        for component in task_components:
            # Two components can share a key (two mounts without namespaces
            # that expose the same tool name). Docket keeps one function per
            # name, so register the one a call resolves to, the first, rather
            # than letting a later one replace it.
            if component.key in registered:
                logger.warning(
                    f"Task component {component.key!r} is defined more than once; "
                    "background tasks run the first definition."
                )
                colliding_components(docket)[component.key] = registered[component.key]
                continue
            registered[component.key] = component
            register_component_with_docket(component, docket)

        docket_token = _current_docket.set(docket)
        try:
            worker_kwargs: dict[str, Any] = {
                "concurrency": settings.concurrency,
                "redelivery_timeout": settings.redelivery_timeout,
                "reconnection_delay": settings.reconnection_delay,
                "minimum_check_interval": settings.minimum_check_interval,
                "parent_task_spans": settings.parent_task_spans,
            }
            if settings.worker_name:
                worker_kwargs["name"] = settings.worker_name

            async with Worker(
                docket,
                dependencies=[Depends(restore_task_snapshot)],
                **worker_kwargs,
            ) as worker:
                server._worker = worker
                worker_token = _current_worker.set(worker)
                stopping = asyncio.Event()

                async def supervise_worker() -> None:
                    """Run the worker; log and restart it if it stops unexpectedly.

                    A worker that stops on its own (rather than at shutdown)
                    used to end silently: the server kept accepting tasks
                    that stayed ``working`` forever, and the error surfaced
                    only at shutdown (#6895). Now the stop is logged when
                    ``run_forever`` hands back control, and the worker
                    restarts after the reconnection delay.

                    The supervisor never changes a task's state. A task the
                    stopped worker had claimed stays pending under its
                    consumer name, and Docket's redelivery sweep hands it to
                    a running worker (this one, restarted, or another) once
                    ``redelivery_timeout`` passes. Deciding from here that
                    such a task failed would need an ownership check that is
                    atomic with the write, which Docket does not expose; a
                    non-atomic one can cancel a task that a healthy worker
                    has since taken over.

                    Limit: Docket drains in-flight tasks before
                    ``run_forever`` returns, so a crash of the worker loop
                    is noticed only once the tasks already running finish.
                    """
                    while not stopping.is_set():
                        try:
                            await worker.run_forever()
                        except asyncio.CancelledError:
                            raise
                        except (Exception, BaseExceptionGroup) as exc:
                            # A TaskGroup wraps a non-Exception failure in a
                            # BaseExceptionGroup, which `except Exception`
                            # misses. Interpreter exits and a cancel of this
                            # supervisor still propagate.
                            if isinstance(exc, BaseExceptionGroup) and (
                                exc.subgroup((KeyboardInterrupt, SystemExit))
                                is not None
                            ):
                                raise
                            if stopping.is_set():
                                break
                            current = asyncio.current_task()
                            if current is not None and current.cancelling():
                                raise
                            logger.exception(
                                "Task worker stopped unexpectedly; restarting "
                                "it. Tasks it had claimed are redelivered "
                                "after the redelivery timeout."
                            )
                        else:
                            if stopping.is_set():
                                break
                            logger.error(
                                "Task worker exited without an error before "
                                "shutdown; restarting it."
                            )
                        await asyncio.sleep(settings.reconnection_delay.total_seconds())

                try:
                    worker_task = asyncio.create_task(supervise_worker())
                    try:
                        yield
                    finally:
                        # End-and-reenter never parks a worker on input, so a
                        # task waiting for input holds no worker slot: cancelling
                        # the supervisor drains promptly regardless of task state.
                        stopping.set()
                        worker_task.cancel()
                        with suppress(asyncio.CancelledError):
                            await worker_task
                finally:
                    _current_worker.reset(worker_token)
                    server._worker = None
        finally:
            _current_docket.reset(docket_token)
            server._docket = None

"""Docket lifecycle for FastMCP background tasks.

Extracted from the SEP-1686 ``LifespanMixin._docket_lifespan`` and driven by
``TasksExtension.lifespan()``. Core's ``_extensions_lifespan`` already enters
this once per runtime tree at the root and defers on mounted children, and
``SharedContext`` plus the server ContextVar are established before extension
lifespans run — so this no longer manages either. It starts Docket and a Worker
when there are task-enabled components, registers those components' callables,
and runs the worker (with the snapshot-restore dependency) until shutdown. The
worker runs under a supervisor: if it stops unexpectedly, the crash is logged,
the executions it stranded are marked failed, and the worker restarts.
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
    from fastmcp_tasks.components import register_component_with_docket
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
        for component in task_components:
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

                async def fail_stranded_executions(reason: str) -> int:
                    """Fail executions our stopped worker left behind.

                    A queued execution will never be claimed while no worker
                    runs, and one claimed by this worker will never finish:
                    left alone, both report ``working`` until their TTL
                    expires. Executions claimed by another worker, already
                    terminal, and executions scheduled for the future are
                    left alone — the restarted worker can still run the last
                    kind. Returns how many were marked failed.
                    """
                    from datetime import UTC, datetime

                    from docket.execution import ExecutionState

                    snapshot = await docket.snapshot()
                    now = datetime.now(UTC)
                    stranded: list[tuple[Any, bool]] = []
                    for execution in snapshot.future:
                        when = getattr(execution, "when", None)
                        if when is not None:
                            if when.tzinfo is None:
                                when = when.replace(tzinfo=UTC)
                            if when > now:
                                continue
                        stranded.append((execution, False))
                    own_worker_name = getattr(worker, "name", None)
                    stranded.extend(
                        (execution, True)
                        for execution in snapshot.running
                        if execution.worker == own_worker_name
                    )
                    failed = 0
                    for execution, claimed_by_us in stranded:
                        try:
                            await execution.sync()
                            # Another worker may have claimed a queued
                            # execution since the snapshot (it reads RUNNING
                            # now); terminal ones are already finished. An
                            # execution claimed by our dead worker reads
                            # RUNNING too, and is exactly what must fail.
                            if execution.state in (
                                ExecutionState.COMPLETED,
                                ExecutionState.FAILED,
                                ExecutionState.CANCELLED,
                            ) or (
                                execution.state == ExecutionState.RUNNING
                                and not claimed_by_us
                            ):
                                continue
                            # Cancel by key first: snapshot executions carry
                            # no stream message id, so a terminal write alone
                            # leaves the stream copy for the restarted worker
                            # to run. Cancel removes it everywhere; marking
                            # the fresh execution failed then records why.
                            await docket.cancel(execution.key)
                            fresh = await docket.get_execution(execution.key)
                            if fresh is not None:
                                await fresh.mark_as_failed(error=reason)
                            failed += 1
                        except Exception:
                            logger.exception(
                                f"Failed to mark stranded task {execution.key} "
                                "as failed after the task worker stopped"
                            )
                    return failed

                async def supervise_worker() -> None:
                    """Run the worker; restart it if it stops unexpectedly.

                    A worker that stops on its own (rather than at shutdown)
                    used to end silently: the server kept accepting tasks
                    that stayed ``working`` forever, and the error surfaced
                    only at shutdown (#6895). Now the crash is logged at
                    once, the executions it stranded are marked failed, and
                    the worker restarts after the reconnection delay so
                    tasks submitted afterwards still run.
                    """
                    while not stopping.is_set():
                        reason = "Task worker exited unexpectedly"
                        try:
                            await worker.run_forever()
                        except asyncio.CancelledError:
                            raise
                        except Exception as exc:
                            logger.exception(
                                "Task worker stopped; marking its stranded "
                                "tasks failed and restarting it"
                            )
                            reason = f"Task worker stopped unexpectedly: {exc!r}"
                        if stopping.is_set():
                            break
                        try:
                            failed = await fail_stranded_executions(reason)
                        except Exception:
                            logger.exception(
                                "Failed to mark stranded tasks after the "
                                "task worker stopped"
                            )
                            failed = 0
                        if failed:
                            logger.warning(
                                f"Marked {failed} stranded task(s) failed "
                                "after the task worker stopped"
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

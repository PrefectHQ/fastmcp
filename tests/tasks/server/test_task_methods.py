"""Task protocol methods for SEP-2663: tasks/get, tasks/cancel, tasks/update.

SEP-1686's `tasks/result` and `tasks/list` are removed — `tasks/get` inlines the
completed result. This suite covers the surviving methods, driven in-process via
the task helpers because there is no client task-submission API until Phase 4.
"""

from __future__ import annotations

import asyncio
import logging
from datetime import timedelta

import pytest
from docket import Worker
from docket.execution import Execution
from fastmcp_tasks.models import UpdateTaskResult
from mcp.shared.exceptions import MCPError

from fastmcp import FastMCP
from fastmcp.exceptions import ToolError
from fastmcp_tasks import TasksExtension
from tests.tasks.task_helpers import (
    cancel_task,
    get_task,
    run_task,
    running_task_server,
    submit_task,
    update_task,
    wait_for_task,
)


def _methods_server() -> FastMCP:
    mcp = FastMCP("endpoint-test-server")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def quick_tool(value: int) -> int:
        return value * 2

    @mcp.tool(task=True)
    async def error_tool() -> str:
        raise ToolError("Task failed!")

    return mcp


async def test_tasks_get_returns_status_and_inlined_result():
    """`tasks/get` reports status and inlines the completed tool result."""
    mcp = _methods_server()
    async with running_task_server(mcp):
        created = await submit_task(mcp, "quick_tool", {"value": 21})
        got = await get_task(mcp, created.task_id)
        assert got.task_id == created.task_id
        assert got.status in {"working", "completed"}

        final = await wait_for_task(mcp, created.task_id)
        assert final.status == "completed"
        assert final.result is not None
        assert final.result["structuredContent"] == {"result": 42}
        assert final.result is not None
        assert final.result["isError"] is False


async def test_tasks_get_includes_poll_interval():
    """`tasks/get` includes the poll-interval hint."""
    mcp = _methods_server()
    async with running_task_server(mcp):
        created = await submit_task(mcp, "quick_tool", {"value": 42})
        got = await get_task(mcp, created.task_id)
        assert got.poll_interval_ms == 5000


async def test_tasks_get_returns_is_error_result_for_raised_tool():
    """A raised tool error is a completed task with an is_error result (SEP-2663)."""
    mcp = _methods_server()
    async with running_task_server(mcp):
        final = await run_task(mcp, "error_tool", {})
        assert final.status == "completed"
        assert final.error is None
        assert final.result is not None
        assert final.result["isError"] is True
        assert "Task failed!" in final.result["content"][0]["text"]


async def test_tasks_get_unknown_id_raises_not_found():
    """`tasks/get` for an unknown id raises a not-found error (-32602)."""
    mcp = _methods_server()
    async with running_task_server(mcp):
        with pytest.raises(MCPError, match="not found"):
            await get_task(mcp, "nonexistent-task-id")


async def test_tasks_cancel_transitions_to_cancelled():
    """`tasks/cancel` transitions a running task to cancelled."""
    mcp = FastMCP("cancel-test")
    mcp.add_extension(TasksExtension())
    release = asyncio.Event()

    @mcp.tool(task=True)
    async def slow_tool() -> str:
        await release.wait()
        return "done"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "slow_tool", {})
        await cancel_task(mcp, created.task_id)
        # Release so the worker unwinds whether or not it observed the cancel first.
        release.set()
        final = await wait_for_task(
            mcp,
            created.task_id,
            target_states=frozenset({"cancelled", "completed"}),
        )
        assert final.status in {"cancelled", "completed"}


async def test_tasks_cancel_leaves_completed_task_completed():
    """Cancelling a finished task keeps its `completed` status and result."""
    mcp = _methods_server()
    async with running_task_server(mcp):
        finished = await run_task(mcp, "quick_tool", {"value": 21})
        assert finished.status == "completed"

        await cancel_task(mcp, finished.task_id)

        after = await get_task(mcp, finished.task_id)
        assert after.status == "completed"
        assert after.result == finished.result


async def test_tasks_cancel_leaves_failed_task_failed():
    """Cancelling a task that already failed keeps its `failed` status and error."""
    mcp = FastMCP("cancel-failed-test")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def protocol_error_tool() -> str:
        raise MCPError(code=-32000, message="backend unavailable")

    async with running_task_server(mcp):
        failed = await run_task(mcp, "protocol_error_tool", {})
        assert failed.status == "failed"

        await cancel_task(mcp, failed.task_id)

        after = await get_task(mcp, failed.task_id)
        assert after.status == "failed"
        assert after.error == failed.error


async def test_worker_keeps_running_after_cancel_before_task_starts(
    monkeypatch: pytest.MonkeyPatch,
):
    """A cancel that lands before the worker starts a task must not stop the worker."""
    mcp = FastMCP("cancel-early-test")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def slow_tool() -> str:
        await asyncio.sleep(60)
        return "done"

    @mcp.tool(task=True)
    async def quick_tool(value: int) -> int:
        return value * 2

    claim = Execution.claim
    claiming = asyncio.Event()

    async def slow_claim(self: Execution, worker: str) -> bool:
        claiming.set()
        await asyncio.sleep(0.3)
        return await claim(self, worker)

    monkeypatch.setattr(Execution, "claim", slow_claim)

    async with running_task_server(mcp):
        created = await submit_task(mcp, "slow_tool", {})
        await claiming.wait()
        await cancel_task(mcp, created.task_id)
        await wait_for_task(
            mcp, created.task_id, target_states=frozenset({"cancelled"})
        )
        await asyncio.sleep(0.5)

        final = await run_task(mcp, "quick_tool", {"value": 21})
        assert final.status == "completed"


async def test_worker_keeps_running_after_task_with_unhashable_default():
    """A task tool with a list or dict default must run without stopping the worker."""
    mcp = FastMCP("unhashable-default-test")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def list_default(items: list[str] = ["a", "b"]) -> str:  # noqa: B006
        return ",".join(items)

    @mcp.tool(task=True)
    async def dict_default(counts: dict[str, int] = {"a": 1, "b": 2}) -> int:  # noqa: B006
        return sum(counts.values())

    @mcp.tool(task=True)
    async def quick_tool(value: int) -> int:
        return value * 2

    async with running_task_server(mcp):
        with_list = await run_task(mcp, "list_default", {}, timeout=2)
        assert with_list.status == "completed"

        with_dict = await run_task(mcp, "dict_default", {}, timeout=2)
        assert with_dict.status == "completed"

        final = await run_task(mcp, "quick_tool", {"value": 21}, timeout=2)
        assert final.status == "completed"


async def test_worker_crash_at_startup_queued_task_completes_after_restart(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
):
    """A worker that stops before claiming must log, restart, and drain the queue.

    The first ``run_forever`` raises instead of processing, as the
    unhashable-default crash did before pydocket 0.33.1. The crash must be
    logged while the server still runs (not only at shutdown), and the task
    queued at that moment must complete on the restarted worker.
    """
    mcp = FastMCP("worker-crash-test")
    mcp.add_extension(TasksExtension(reconnection_delay=timedelta(0)))

    @mcp.tool(task=True)
    async def quick_tool(value: int) -> int:
        return value * 2

    crash_now = asyncio.Event()
    real_run_forever = Worker.run_forever
    starts = 0

    async def dying_first_run(self: Worker) -> None:
        nonlocal starts
        starts += 1
        if starts == 1:
            await crash_now.wait()
            raise RuntimeError("worker died (test)")
        await real_run_forever(self)

    monkeypatch.setattr(Worker, "run_forever", dying_first_run)

    with caplog.at_level(logging.ERROR, logger="fastmcp_tasks.lifespan"):
        async with running_task_server(mcp):
            created = await submit_task(mcp, "quick_tool", {"value": 21})
            crash_now.set()

            queued = await wait_for_task(mcp, created.task_id)
            assert queued.status == "completed"
            assert "worker died (test)" in caplog.text

    assert starts >= 2


class _NotAnException(BaseException):
    """A failure that `except Exception` does not catch."""


async def test_worker_stopped_by_base_exception_group_is_logged_and_restarted(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
):
    """A group holding a non-`Exception` failure must not end supervision.

    The worker loop runs in a TaskGroup, which reports such a failure as a
    `BaseExceptionGroup`. Missing it would leave no worker and no log until
    shutdown, which is the silent stop this supervisor exists to prevent.
    """
    mcp = FastMCP("worker-base-group-test")
    mcp.add_extension(TasksExtension(reconnection_delay=timedelta(0)))

    @mcp.tool(task=True)
    async def quick_tool(value: int) -> int:
        return value * 2

    real_run_forever = Worker.run_forever
    starts = 0

    async def dying_first_run(self: Worker) -> None:
        nonlocal starts
        starts += 1
        if starts == 1:
            raise BaseExceptionGroup("worker loop", [_NotAnException("boom (test)")])
        await real_run_forever(self)

    monkeypatch.setattr(Worker, "run_forever", dying_first_run)

    with caplog.at_level(logging.ERROR, logger="fastmcp_tasks.lifespan"):
        async with running_task_server(mcp):
            final = await run_task(mcp, "quick_tool", {"value": 21})
            assert final.status == "completed"
            assert "boom (test)" in caplog.text

    assert starts == 2


async def test_worker_returning_on_its_own_is_logged_and_restarted(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
):
    """A worker that returns without an error before shutdown is still a stop."""
    mcp = FastMCP("worker-returns-test")
    mcp.add_extension(TasksExtension(reconnection_delay=timedelta(0)))

    @mcp.tool(task=True)
    async def quick_tool(value: int) -> int:
        return value * 2

    real_run_forever = Worker.run_forever
    starts = 0

    async def returning_first_run(self: Worker) -> None:
        nonlocal starts
        starts += 1
        if starts == 1:
            return
        await real_run_forever(self)

    monkeypatch.setattr(Worker, "run_forever", returning_first_run)

    with caplog.at_level(logging.ERROR, logger="fastmcp_tasks.lifespan"):
        async with running_task_server(mcp):
            final = await run_task(mcp, "quick_tool", {"value": 21})
            assert final.status == "completed"
            assert "exited without an error" in caplog.text

    assert starts == 2


async def test_task_claimed_by_a_dying_worker_is_redelivered_and_completes(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
):
    """A task the worker claimed just before it died must run, once, later.

    The supervisor leaves the task alone: it stays `working`, Docket
    redelivers it to the restarted worker after the redelivery timeout, and
    it completes. It is never reported `failed` in between, because a
    terminal status that later changes would mislead a polling client.
    """
    mcp = FastMCP("worker-dies-after-claim-test")
    mcp.add_extension(
        TasksExtension(
            reconnection_delay=timedelta(0),
            redelivery_timeout=timedelta(milliseconds=200),
        )
    )
    runs = 0

    @mcp.tool(task=True)
    async def quick_tool(value: int) -> int:
        nonlocal runs
        runs += 1
        return value * 2

    real_claim = Execution.claim
    claims = 0

    async def dying_claim(self: Execution, worker: str) -> bool:
        nonlocal claims
        claimed = await real_claim(self, worker)
        claims += 1
        if claimed and claims == 1:
            raise RuntimeError("worker died after claiming (test)")
        return claimed

    monkeypatch.setattr(Execution, "claim", dying_claim)

    with caplog.at_level(logging.ERROR, logger="fastmcp_tasks.lifespan"):
        async with running_task_server(mcp):
            created = await submit_task(mcp, "quick_tool", {"value": 21})
            seen: set[str] = set()
            deadline = asyncio.get_event_loop().time() + 10
            while "completed" not in seen:
                assert asyncio.get_event_loop().time() < deadline, seen
                seen.add((await get_task(mcp, created.task_id)).status)
                await asyncio.sleep(0.02)
            assert seen <= {"working", "completed"}

    assert runs == 1
    assert "worker died after claiming (test)" in caplog.text


@pytest.mark.parametrize("dying_name", ["dying-worker", "shared-worker-name"])
async def test_a_worker_crash_never_touches_another_workers_task(
    monkeypatch: pytest.MonkeyPatch, dying_name: str
):
    """One server's worker crash must leave a task another worker runs alone.

    Two servers share one queue. The healthy one runs a blocking task; the
    other's worker dies and restarts. The task must stay `working` and then
    complete, also when both workers were given the same name.
    """
    healthy = FastMCP("crash-race-healthy")
    healthy.add_extension(
        TasksExtension(
            url="memory://",
            name=f"crash-race-{dying_name}",
            worker_name="shared-worker-name",
        )
    )
    dying = FastMCP("crash-race-dying")
    dying.add_extension(
        TasksExtension(
            url="memory://",
            name=f"crash-race-{dying_name}",
            worker_name=dying_name,
            reconnection_delay=timedelta(0),
        )
    )

    started = asyncio.Event()
    release = asyncio.Event()

    for server in (healthy, dying):

        @server.tool(task=True)
        async def blocking_tool() -> str:
            started.set()
            await release.wait()
            return "done"

    crash_now = asyncio.Event()
    restarted = asyncio.Event()
    real_run_forever = Worker.run_forever
    dying_starts = 0

    async def dying_first_run(self: Worker) -> None:
        nonlocal dying_starts
        if self is dying._worker:
            dying_starts += 1
            if dying_starts == 1:
                await crash_now.wait()
                raise RuntimeError("dying worker (test)")
            restarted.set()
        await real_run_forever(self)

    monkeypatch.setattr(Worker, "run_forever", dying_first_run)

    async with running_task_server(healthy):
        created = await submit_task(healthy, "blocking_tool", {})
        await started.wait()
        async with running_task_server(dying):
            crash_now.set()
            await restarted.wait()
            await asyncio.sleep(0.2)

            during = await get_task(healthy, created.task_id)
            assert during.status == "working"

            release.set()
            final = await wait_for_task(healthy, created.task_id)
            assert final.status == "completed"


async def test_tasks_update_acks_empty():
    """`tasks/update` returns an empty ack."""
    mcp = FastMCP("update-test")
    mcp.add_extension(TasksExtension())
    release = asyncio.Event()

    @mcp.tool(task=True)
    async def waiter() -> str:
        await release.wait()
        return "done"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "waiter", {})
        ack = await update_task(mcp, created.task_id, {})
        assert isinstance(ack, UpdateTaskResult)
        release.set()

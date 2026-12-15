"""The guard-pattern reentrant loop driven inside a background task.

A `task=True` tool that *returns* an `InputRequiredResult` (rather than awaiting
`ctx.elicit()`) is the same guard authoring model FastMCP uses foreground. As a
task, the worker drives the multi-round-trip itself: it parks the request on the
poll surface, the client answers via `tasks/update`, and the tool is re-invoked
with the answer on `ctx.input_responses` — identical to the foreground contract,
only the transport differs. These tests exercise that loop end-to-end through
the real interceptor and handlers via `task_helpers`.
"""

from __future__ import annotations

import asyncio
from typing import Any

import mcp_types
from fastmcp_tasks.context import get_task_scope
from fastmcp_tasks.input_store import acquire_update_lock, release_update_lock
from mcp.shared.exceptions import MCPError
from mcp_types import INTERNAL_ERROR

from fastmcp import Context, FastMCP
from fastmcp_tasks import TasksExtension
from fastmcp_tasks import handlers as task_handlers
from tests.tasks.task_helpers import (
    cancel_task,
    get_task,
    running_task_server,
    submit_task,
    update_task,
    wait_for_task,
)


def _elicit_request(message: str) -> mcp_types.ElicitRequest:
    return mcp_types.ElicitRequest(
        params=mcp_types.ElicitRequestFormParams(
            message=message,
            requested_schema={
                "type": "object",
                "properties": {"value": {"type": "string"}},
            },
        )
    )


def _answer(responses: mcp_types.InputResponses, key: str) -> str:
    """Read the string value a client accepted for `key` (test helper)."""
    result = responses[key]
    assert isinstance(result, mcp_types.ElicitResult)
    assert result.content is not None
    return str(result.content["value"])


def _input_required(
    requests: dict[str, mcp_types.ElicitRequest],
    request_state: str | None = None,
) -> mcp_types.InputRequiredResult:
    return mcp_types.InputRequiredResult(
        result_type="input_required",
        input_requests=requests,
        request_state=request_state,
    )


def _key_asking(input_requests: dict[str, Any], message: str) -> str:
    """The surfaced key whose parked request asks *message*."""
    for key, payload in input_requests.items():
        if payload["params"]["message"] == message:
            return key
    raise AssertionError(f"no parked request asks {message!r}")


async def _park_key(mcp: FastMCP, task_id: str) -> str:
    parked = await wait_for_task(
        mcp, task_id, target_states=frozenset({"input_required"})
    )
    assert parked.status == "input_required"
    assert parked.input_requests is not None
    return next(iter(parked.input_requests))


async def test_cancel_parked_task_reports_cancelled_and_refuses_resume():
    """Cancelling an `input_required` task actually cancels it.

    A parked guard leg's Docket execution is already COMPLETED, so cancelling
    only that execution would leave `tasks/get` reporting `input_required`
    forever and let a later `tasks/update` resume the task. The logical
    cancellation marker must make `tasks/get` report `cancelled` and turn a
    subsequent answer into a no-op that never re-enters the tool.
    """
    mcp = FastMCP("guard-cancel")
    mcp.add_extension(TasksExtension())

    ran_after_cancel = False

    @mcp.tool(task=True)
    async def greet(ctx: Context) -> str | mcp_types.InputRequiredResult:
        nonlocal ran_after_cancel
        responses = ctx.input_responses
        if responses is None:
            return _input_required({"name": _elicit_request("Your name?")})
        ran_after_cancel = True
        return f"Hello, {_answer(responses, 'name')}!"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "greet", {})
        key = await _park_key(mcp, created.task_id)

        await cancel_task(mcp, created.task_id)
        cancelled = await get_task(mcp, created.task_id)
        assert cancelled.status == "cancelled"

        # Answering a cancelled task is an idempotent no-op: it must not resume.
        await update_task(
            mcp,
            created.task_id,
            {key: {"action": "accept", "content": {"value": "Ada"}}},
        )
        still_cancelled = await get_task(mcp, created.task_id)
        assert still_cancelled.status == "cancelled"

    assert ran_after_cancel is False


async def test_guard_return_single_round_completes():
    """A tool that returns InputRequiredResult once is driven to completion."""
    mcp = FastMCP("guard")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def greet(ctx: Context) -> str | mcp_types.InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            return _input_required({"name": _elicit_request("Your name?")})
        return f"Hello, {_answer(responses, 'name')}!"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "greet", {})
        key = await _park_key(mcp, created.task_id)
        await update_task(
            mcp,
            created.task_id,
            {key: {"action": "accept", "content": {"value": "Ada"}}},
        )
        final = await wait_for_task(mcp, created.task_id)

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": "Hello, Ada!"}


async def test_guard_return_multiple_rounds_use_distinct_keys():
    """A tool that asks twice surfaces distinct keys across rounds (SEP-2663 L350).

    The second round's key must differ from the first's — a client that
    deduplicates by key must not suppress the second ask. Cross-round state
    travels through `request_state` (each leg's `input_responses` holds only
    that leg's answers, matching the foreground guard contract).
    """
    mcp = FastMCP("guard")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def full_name(ctx: Context) -> str | mcp_types.InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            # Round 1: ask for the first name.
            return _input_required({"first": _elicit_request("First name?")})
        if ctx.request_state is None:
            # Round 2: carry the first name forward in request_state, ask last.
            return _input_required(
                {"last": _elicit_request("Last name?")},
                request_state=_answer(responses, "first"),
            )
        # Round 3: request_state holds the first name; responses holds the last.
        return f"{ctx.request_state} {_answer(responses, 'last')}"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "full_name", {})
        key1 = await _park_key(mcp, created.task_id)
        await update_task(
            mcp,
            created.task_id,
            {key1: {"action": "accept", "content": {"value": "Ada"}}},
        )
        key2 = await _park_key(mcp, created.task_id)
        assert key2 != key1
        await update_task(
            mcp,
            created.task_id,
            {key2: {"action": "accept", "content": {"value": "Lovelace"}}},
        )
        final = await wait_for_task(mcp, created.task_id)

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": "Ada Lovelace"}


async def test_non_guard_tool_runs_once():
    """A tool that never asks for input completes in a single invocation."""
    calls: list[int] = []
    mcp = FastMCP("guard")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def square(n: int) -> int:
        calls.append(n)
        return n * n

    async with running_task_server(mcp):
        created = await submit_task(mcp, "square", {"n": 6})
        final = await wait_for_task(mcp, created.task_id)

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": 36}
    assert calls == [6]


def test_reentrant_wrapper_preserves_signature():
    """The wrapper keeps the tool's parameters so Docket DI is unchanged."""
    import inspect

    from fastmcp_tasks.input_loop import reentrant_task_fn

    async def fn(n: int, ctx: Any) -> int:
        return n

    wrapped = reentrant_task_fn(fn, "fn")
    assert list(inspect.signature(wrapped).parameters) == ["n", "ctx"]


async def test_state_only_guard_round_fails_clearly():
    """A state-only guard round (request_state, no input_requests) fails loudly.

    Foreground, the client re-invokes such a round after a backoff. The tasked
    path has no self-continuation for it, so rather than silently completing with
    a wrong result it surfaces an actionable error.
    """
    mcp = FastMCP("guard-state-only")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def checkpoint(ctx: Context) -> str | mcp_types.InputRequiredResult:
        if ctx.request_state is None:
            return _input_required({}, request_state="carried")
        return "done"

    async with running_task_server(mcp):
        final = await wait_for_task(
            mcp, (await submit_task(mcp, "checkpoint", {})).task_id
        )

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["isError"] is True
    assert "state-only" in final.result["content"][0]["text"]


async def test_partial_update_keeps_task_parked_on_remaining_request():
    """SEP-2663 partial fulfillment: a leg that asked two questions stays
    `input_required` until both are answered, and each `tasks/get` in between
    surfaces only what is still outstanding."""
    mcp = FastMCP("partial")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def two_questions(ctx: Context) -> str | mcp_types.InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            return _input_required(
                {
                    "first": _elicit_request("First?"),
                    "second": _elicit_request("Second?"),
                }
            )
        return f"{_answer(responses, 'first')}+{_answer(responses, 'second')}"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "two_questions", {})
        parked = await wait_for_task(
            mcp, created.task_id, target_states=frozenset({"input_required"})
        )
        assert parked.input_requests is not None
        assert len(parked.input_requests) == 2

        # Surfaced keys are freshly minted per request, so they carry no order
        # a test can rely on. Identify each by the question it asks.
        answered = _key_asking(parked.input_requests, "First?")
        pending = _key_asking(parked.input_requests, "Second?")
        await update_task(
            mcp,
            created.task_id,
            {answered: {"action": "accept", "content": {"value": "one"}}},
        )

        still_parked = await get_task(mcp, created.task_id)
        assert still_parked.status == "input_required"
        assert still_parked.input_requests is not None
        assert list(still_parked.input_requests) == [pending]

        # Answering the last one resumes the leg, which now sees both answers.
        await update_task(
            mcp,
            created.task_id,
            {pending: {"action": "accept", "content": {"value": "two"}}},
        )
        final = await wait_for_task(mcp, created.task_id)

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["content"][0]["text"] == "one+two"


async def test_partial_update_waits_for_a_held_update_lock():
    """An update that arrives while another holds the lock must still land.

    SEP-2663 invites a client to answer a multi-request ask one key at a time,
    so two updates can be in flight carrying *different* answers. Acknowledging
    the one that loses the lock without storing its answer would leave the task
    waiting forever on a key the client believes it already sent.

    The lock is taken out of band here so the contention is deterministic rather
    than dependent on scheduling.
    """
    mcp = FastMCP("lock-contention")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def two_questions(ctx: Context) -> str | mcp_types.InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            return _input_required(
                {
                    "first": _elicit_request("First?"),
                    "second": _elicit_request("Second?"),
                }
            )
        return f"{_answer(responses, 'first')}+{_answer(responses, 'second')}"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "two_questions", {})
        parked = await wait_for_task(
            mcp, created.task_id, target_states=frozenset({"input_required"})
        )
        assert parked.input_requests is not None
        first = _key_asking(parked.input_requests, "First?")
        second = _key_asking(parked.input_requests, "Second?")

        docket = mcp._docket
        assert docket is not None
        scope = get_task_scope()

        # Simulate a concurrent update in progress.
        assert await acquire_update_lock(docket, scope, created.task_id)
        pending = asyncio.create_task(
            update_task(
                mcp,
                created.task_id,
                {first: {"action": "accept", "content": {"value": "one"}}},
            )
        )
        await asyncio.sleep(0.05)
        assert not pending.done(), "update returned while the lock was held"
        await release_update_lock(docket, scope, created.task_id)
        await pending

        # The blocked answer landed, so only the other key remains outstanding.
        still_parked = await get_task(mcp, created.task_id)
        assert still_parked.status == "input_required"
        assert still_parked.input_requests is not None
        assert list(still_parked.input_requests) == [second]

        await update_task(
            mcp,
            created.task_id,
            {second: {"action": "accept", "content": {"value": "two"}}},
        )
        final = await wait_for_task(mcp, created.task_id)

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["content"][0]["text"] == "one+two"


async def test_final_answer_keeps_task_parked_until_next_leg_is_durable():
    """The last answer must not retire its outstanding marker early.

    Outstanding requests are what make a completed-but-parked leg read as
    `input_required`. Discarding the final one before the next leg is enqueued
    would let a `tasks/get` landing in that window see a finished execution with
    no result and report the task complete.
    """
    mcp = FastMCP("durable-reentry")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def one_question(ctx: Context) -> str | mcp_types.InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            return _input_required({"only": _elicit_request("Only?")})
        return f"got {_answer(responses, 'only')}"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "one_question", {})
        key = await _park_key(mcp, created.task_id)

        await update_task(
            mcp,
            created.task_id,
            {key: {"action": "accept", "content": {"value": "answer"}}},
        )
        final = await wait_for_task(mcp, created.task_id)

    # The task must land on the real result, never on a phantom completion.
    assert final.status == "completed"
    assert final.result is not None
    assert final.result["content"][0]["text"] == "got answer"


async def test_racing_update_does_not_report_stale_leg_completed(monkeypatch):
    """A tasks/get that loaded the parked leg before an update cannot report it complete.

    update_task advances current_leg and then clears the answered leg's
    outstanding requests. A tasks/get that resolved the old leg before the swap
    and reads outstanding after the clear used to see a COMPLETED execution with
    no result and inline it as a phantom completion.
    """
    mcp = FastMCP("racing-update")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def greet(ctx: Context) -> str | mcp_types.InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            return _input_required({"name": _elicit_request("Your name?")})
        return f"Hello, {_answer(responses, 'name')}!"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "greet", {})
        key = await _park_key(mcp, created.task_id)

        real_lookup = task_handlers._lookup_task
        loaded = asyncio.Event()
        release = asyncio.Event()
        calls = 0

        async def delayed_lookup(*args: Any, **kwargs: Any):
            nonlocal calls
            calls += 1
            result = await real_lookup(*args, **kwargs)
            if calls == 1:
                loaded.set()
                await release.wait()
            return result

        monkeypatch.setattr(task_handlers, "_lookup_task", delayed_lookup)
        get_fut = asyncio.create_task(get_task(mcp, created.task_id))
        try:
            await asyncio.wait_for(loaded.wait(), timeout=5)
            await update_task(
                mcp,
                created.task_id,
                {key: {"action": "accept", "content": {"value": "Ada"}}},
            )
            release.set()
            raced = await asyncio.wait_for(get_fut, timeout=5)
        finally:
            release.set()
            await get_fut

        final = await wait_for_task(mcp, created.task_id)

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["content"][0]["text"] == "Hello, Ada!"
    if raced.status == "completed":
        assert raced.result is not None
        assert raced.result["content"][0]["text"] == "Hello, Ada!"
    else:
        assert raced.status == "working"


async def test_racing_cancel_does_not_report_stale_leg_completed(monkeypatch):
    """A tasks/get that checked cancellation before a cancel still reports cancelled.

    tasks_cancel marks the logical cancellation and clears the parked leg's
    outstanding requests. A tasks/get that already passed its is_cancelled check
    and reads outstanding after the clear used to inline the old leg's null
    result as completed instead of reporting cancelled.
    """
    mcp = FastMCP("racing-cancel")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def greet(ctx: Context) -> str | mcp_types.InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            return _input_required({"name": _elicit_request("Your name?")})
        return f"Hello, {_answer(responses, 'name')}!"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "greet", {})
        await _park_key(mcp, created.task_id)

        real_is_cancelled = task_handlers.is_cancelled
        checked = asyncio.Event()
        release = asyncio.Event()
        calls = 0

        async def delayed_is_cancelled(*args: Any, **kwargs: Any):
            nonlocal calls
            calls += 1
            result = await real_is_cancelled(*args, **kwargs)
            if calls == 1:
                checked.set()
                await release.wait()
            return result

        monkeypatch.setattr(task_handlers, "is_cancelled", delayed_is_cancelled)
        get_fut = asyncio.create_task(get_task(mcp, created.task_id))
        try:
            await asyncio.wait_for(checked.wait(), timeout=5)
            await cancel_task(mcp, created.task_id)
            release.set()
            raced = await asyncio.wait_for(get_fut, timeout=5)
        finally:
            release.set()
            await get_fut

        after = await get_task(mcp, created.task_id)

    assert raced.status == "cancelled"
    assert after.status == "cancelled"


async def test_protocol_error_fails_the_task_with_inlined_error():
    """SEP-2663 reserves `failed` for protocol faults: an `MCPError` raised by
    the body is inlined as a JSON-RPC error rather than reported as a completed
    task carrying an `isError` result (which is what a `ToolError` produces)."""
    mcp = FastMCP("protocol-fault")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def explodes() -> str:
        raise MCPError(code=INTERNAL_ERROR, message="protocol fault", data={"x": 1})

    async with running_task_server(mcp):
        created = await submit_task(mcp, "explodes", {})
        final = await wait_for_task(mcp, created.task_id)

    assert final.status == "failed"
    assert final.result is None
    assert final.error is not None
    assert final.error["code"] == INTERNAL_ERROR
    assert final.error["message"] == "protocol fault"
    assert final.error["data"] == {"x": 1}

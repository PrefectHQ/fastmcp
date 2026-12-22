"""TTL handling for SEP-2663 tasks.

Servers report `ttlMs` in the create result and in every `tasks/get` response —
while the task is working and after it completes — using Docket's default
execution TTL (900000 ms) when none is configured.
"""

from __future__ import annotations

import asyncio
from datetime import timedelta
from typing import Any

import mcp_types
from fastmcp_tasks.input_store import (
    _input_responses_key,
    _map_key,
    _request_state_key,
    _requests_key,
    store_input_responses,
    store_outstanding,
)

from fastmcp import Context, FastMCP
from fastmcp_tasks import TasksExtension
from tests.tasks.task_helpers import (
    get_task,
    running_task_server,
    submit_task,
    update_task,
    wait_for_task,
)

# Docket's default execution_ttl is 900 seconds.
DEFAULT_TTL_MS = 900000


def _ttl_server() -> FastMCP:
    mcp = FastMCP("keepalive-test")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def quick_task(value: int) -> int:
        return value * 2

    @mcp.tool(task=True)
    async def slow_task() -> str:
        # Never completes during the test; the test only checks status/TTL while
        # the task is still working, so a suspended coroutine is enough.
        await asyncio.Event().wait()
        return "done"

    return mcp


async def test_ttl_returned_while_working():
    """ttlMs is present in the create result and in tasks/get while working."""
    mcp = _ttl_server()
    async with running_task_server(mcp):
        created = await submit_task(mcp, "slow_task", {})
        assert created.ttl_ms == DEFAULT_TTL_MS
        got = await get_task(mcp, created.task_id)
        assert got.status == "working"
        assert got.ttl_ms == DEFAULT_TTL_MS


async def test_ttl_returned_after_completion():
    """ttlMs is present in tasks/get after the task completes."""
    mcp = _ttl_server()
    async with running_task_server(mcp):
        created = await submit_task(mcp, "quick_task", {"value": 5})
        final = await wait_for_task(mcp, created.task_id)
        assert final.status == "completed"
        assert final.ttl_ms == DEFAULT_TTL_MS


async def test_default_ttl_when_unspecified():
    """The server applies Docket's default TTL when none is configured."""
    mcp = _ttl_server()
    async with running_task_server(mcp):
        created = await submit_task(mcp, "quick_task", {"value": 3})
        assert created.ttl_ms == DEFAULT_TTL_MS
        got = await get_task(mcp, created.task_id)
        assert got.ttl_ms == DEFAULT_TTL_MS


async def test_configured_execution_ttl_reported():
    """A configured execution TTL reaches Docket and is reported as ttlMs."""
    mcp = FastMCP("ttl-config-test")
    mcp.add_extension(TasksExtension(execution_ttl=timedelta(hours=2)))

    @mcp.tool(task=True)
    async def quick_task(value: int) -> int:
        return value * 2

    async with running_task_server(mcp):
        created = await submit_task(mcp, "quick_task", {"value": 1})
        assert created.ttl_ms == 2 * 60 * 60 * 1000
        final = await wait_for_task(mcp, created.task_id)
        assert final.ttl_ms == 2 * 60 * 60 * 1000


def test_execution_ttl_reads_from_env(monkeypatch):
    """FASTMCP_DOCKET_EXECUTION_TTL configures the execution TTL."""
    monkeypatch.setenv("FASTMCP_DOCKET_EXECUTION_TTL", "PT2H")
    assert TasksExtension().docket_settings.execution_ttl == timedelta(hours=2)


async def test_poll_refreshes_routing_key_ttl():
    """A poll extends the current-leg pointer's TTL (sliding expiration).

    A leg that runs longer than the pointer's wall-clock TTL would otherwise
    strand `_lookup_task` on the base leg. Polling must keep the routing keys
    alive: after shrinking the pointer's TTL, a `tasks/get` restores it.
    """
    from fastmcp_tasks.input_store import _current_leg_key

    mcp = _ttl_server()
    async with running_task_server(mcp):
        created = await submit_task(mcp, "slow_task", {})
        docket = mcp._docket
        assert docket is not None
        key = _current_leg_key(docket, None, created.task_id)

        async with docket.redis() as redis:
            await redis.expire(key, 5)
            assert await redis.ttl(key) <= 5

        await get_task(mcp, created.task_id)

        async with docket.redis() as redis:
            # Refreshed well past the shrunk 5s, back toward the full window.
            assert await redis.ttl(key) > 60


async def test_poll_refreshes_args_ttl():
    """A poll extends the stored arguments' TTL alongside the routing keys.

    A re-entered leg re-reads the original arguments, and a missing args key
    loads as an empty argument dict rather than failing, so an actively polled
    task must never outlive them.
    """
    from fastmcp_tasks.input_store import _args_key

    mcp = _ttl_server()
    async with running_task_server(mcp):
        created = await submit_task(mcp, "slow_task", {})
        docket = mcp._docket
        assert docket is not None
        key = _args_key(docket, None, created.task_id)

        async with docket.redis() as redis:
            await redis.expire(key, 5)
            assert await redis.ttl(key) <= 5

        await get_task(mcp, created.task_id)

        async with docket.redis() as redis:
            assert await redis.ttl(key) > 60


async def test_poll_refreshes_snapshot_ttl():
    """A poll extends the context snapshot's TTL alongside the routing keys.

    A re-entered leg restores the submitting caller from the snapshot, so an
    actively polled task must never outlive it: without encryption an expired
    snapshot degrades the leg to an anonymous run, and with encryption it fails
    the task. After shrinking the snapshot's TTL, a `tasks/get` restores it.
    """
    from fastmcp_tasks.context import _snapshot_redis_key

    mcp = _ttl_server()
    async with running_task_server(mcp):
        created = await submit_task(mcp, "slow_task", {})
        docket = mcp._docket
        assert docket is not None
        key = _snapshot_redis_key(docket, None, created.task_id)

        async with docket.redis() as redis:
            await redis.expire(key, 5)
            assert await redis.ttl(key) <= 5

        await get_task(mcp, created.task_id)

        async with docket.redis() as redis:
            assert await redis.ttl(key) > 60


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
    result = responses[key]
    assert isinstance(result, mcp_types.ElicitResult)
    assert result.content is not None
    return str(result.content["value"])


def _key_asking(input_requests: dict[str, Any], message: str) -> str:
    for key, payload in input_requests.items():
        if payload["params"]["message"] == message:
            return key
    raise AssertionError(f"no parked request asks {message!r}")


async def test_parked_input_state_inherits_execution_ttl():
    """Input-state keys inherit the configured execution TTL instead of expiring at 1h.

    A parked guard leg's Docket execution is already COMPLETED; its outstanding
    requests key is what keeps `tasks/get` reporting `input_required` rather
    than returning `completed` with a `None` result. With a 24h `execution_ttl`,
    the requests, map, carried `request_state`, and partial `input_responses`
    keys must all outlive 24 hours rather than being capped at 3600 seconds.
    """
    mcp = FastMCP("input-ttl-inherit")
    mcp.add_extension(TasksExtension(execution_ttl=timedelta(hours=24)))

    @mcp.tool(task=True)
    async def two_questions(ctx: Context) -> str | mcp_types.InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            return mcp_types.InputRequiredResult(
                result_type="input_required",
                input_requests={
                    "first": _elicit_request("First?"),
                    "second": _elicit_request("Second?"),
                },
                request_state="step-1",
            )
        return (
            f"{ctx.request_state}:{_answer(responses, 'first')}+"
            f"{_answer(responses, 'second')}"
        )

    async with running_task_server(mcp):
        created = await submit_task(mcp, "two_questions", {})
        parked = await wait_for_task(
            mcp, created.task_id, target_states=frozenset({"input_required"})
        )
        assert parked.input_requests is not None
        docket = mcp._docket
        assert docket is not None

        requests_key = _requests_key(docket, None, created.task_id, 1)
        map_key = _map_key(docket, None, created.task_id, 1)
        state_key = _request_state_key(docket, None, created.task_id)
        responses_key = _input_responses_key(docket, None, created.task_id)

        async with docket.redis() as redis:
            assert await redis.ttl(requests_key) > 86400
            assert await redis.ttl(map_key) > 86400
            assert await redis.ttl(state_key) > 86400

        first_key = _key_asking(parked.input_requests, "First?")
        second_key = _key_asking(parked.input_requests, "Second?")
        await update_task(
            mcp,
            created.task_id,
            {first_key: {"action": "accept", "content": {"value": "one"}}},
        )

        async with docket.redis() as redis:
            assert await redis.ttl(responses_key) > 86400

        await update_task(
            mcp,
            created.task_id,
            {second_key: {"action": "accept", "content": {"value": "two"}}},
        )
        final = await wait_for_task(mcp, created.task_id)

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["content"][0]["text"] == "step-1:one+two"


async def test_poll_refreshes_input_state_ttl():
    """A poll extends every input-state key's TTL alongside the routing keys."""
    mcp = FastMCP("input-ttl-refresh")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def two_questions(ctx: Context) -> str | mcp_types.InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            return mcp_types.InputRequiredResult(
                result_type="input_required",
                input_requests={
                    "first": _elicit_request("First?"),
                    "second": _elicit_request("Second?"),
                },
                request_state="step-1",
            )
        return (
            f"{ctx.request_state}:{_answer(responses, 'first')}+"
            f"{_answer(responses, 'second')}"
        )

    async with running_task_server(mcp):
        created = await submit_task(mcp, "two_questions", {})
        parked = await wait_for_task(
            mcp, created.task_id, target_states=frozenset({"input_required"})
        )
        assert parked.input_requests is not None
        first_key = _key_asking(parked.input_requests, "First?")
        second_key = _key_asking(parked.input_requests, "Second?")

        await update_task(
            mcp,
            created.task_id,
            {first_key: {"action": "accept", "content": {"value": "one"}}},
        )

        docket = mcp._docket
        assert docket is not None
        keys = (
            _requests_key(docket, None, created.task_id, 1),
            _map_key(docket, None, created.task_id, 1),
            _request_state_key(docket, None, created.task_id),
            _input_responses_key(docket, None, created.task_id),
        )

        async with docket.redis() as redis:
            for key in keys:
                await redis.expire(key, 5)
                assert await redis.ttl(key) <= 5

        got = await get_task(mcp, created.task_id)
        assert got.status == "input_required"

        async with docket.redis() as redis:
            for key in keys:
                assert await redis.ttl(key) > 60

        await update_task(
            mcp,
            created.task_id,
            {second_key: {"action": "accept", "content": {"value": "two"}}},
        )
        final = await wait_for_task(mcp, created.task_id)

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["content"][0]["text"] == "step-1:one+two"


async def test_poll_refreshes_later_leg_input_state_ttl():
    """Sliding refresh targets the active leg's input keys and ignores missing keys."""
    mcp = FastMCP("input-ttl-multileg")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def two_rounds(ctx: Context) -> str | mcp_types.InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            return mcp_types.InputRequiredResult(
                result_type="input_required",
                input_requests={"first": _elicit_request("First?")},
            )
        if ctx.request_state is None:
            return mcp_types.InputRequiredResult(
                result_type="input_required",
                input_requests={"second": _elicit_request("Second?")},
                request_state=_answer(responses, "first"),
            )
        return f"{ctx.request_state}:{_answer(responses, 'second')}"

    async with running_task_server(mcp):
        created = await submit_task(mcp, "two_rounds", {})
        round1 = await wait_for_task(
            mcp, created.task_id, target_states=frozenset({"input_required"})
        )
        assert round1.input_requests is not None
        key1 = _key_asking(round1.input_requests, "First?")
        await update_task(
            mcp,
            created.task_id,
            {key1: {"action": "accept", "content": {"value": "Ada"}}},
        )

        round2 = await wait_for_task(
            mcp, created.task_id, target_states=frozenset({"input_required"})
        )
        assert round2.input_requests is not None
        key2 = _key_asking(round2.input_requests, "Second?")

        docket = mcp._docket
        assert docket is not None
        leg2_keys = (
            _requests_key(docket, None, created.task_id, 2),
            _map_key(docket, None, created.task_id, 2),
            _request_state_key(docket, None, created.task_id),
        )
        responses_key = _input_responses_key(docket, None, created.task_id)

        async with docket.redis() as redis:
            assert await redis.exists(responses_key) == 0
            for key in leg2_keys:
                await redis.expire(key, 5)
                assert await redis.ttl(key) <= 5

        got = await get_task(mcp, created.task_id)
        assert got.status == "input_required"

        async with docket.redis() as redis:
            for key in leg2_keys:
                assert await redis.ttl(key) > 60
            assert await redis.exists(responses_key) == 0

        await update_task(
            mcp,
            created.task_id,
            {key2: {"action": "accept", "content": {"value": "Lovelace"}}},
        )
        final = await wait_for_task(mcp, created.task_id)

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["content"][0]["text"] == "Ada:Lovelace"


async def test_input_store_defaults_and_explicit_ttl_override():
    """Direct input-store writes default to Docket's TTL and honor explicit overrides."""
    mcp = FastMCP("input-store-ttl-direct")
    mcp.add_extension(TasksExtension(execution_ttl=timedelta(hours=24)))

    @mcp.tool(task=True)
    async def noop() -> str:
        return "ok"

    async with running_task_server(mcp):
        docket = mcp._docket
        assert docket is not None

        default_task_id = "task-default-ttl"
        await store_outstanding(
            docket,
            None,
            default_task_id,
            1,
            {"q": {"method": "elicitation/create", "params": {"message": "Q?"}}},
            "state",
        )
        await store_input_responses(
            docket,
            None,
            default_task_id,
            {"q": mcp_types.ElicitResult(action="accept", content={"value": "a"})},
        )
        async with docket.redis() as redis:
            assert (
                await redis.ttl(_requests_key(docket, None, default_task_id, 1)) > 86400
            )
            assert await redis.ttl(_map_key(docket, None, default_task_id, 1)) > 86400
            assert (
                await redis.ttl(_request_state_key(docket, None, default_task_id))
                > 86400
            )
            assert (
                await redis.ttl(_input_responses_key(docket, None, default_task_id))
                > 86400
            )

        override_task_id = "task-override-ttl"
        await store_outstanding(
            docket,
            None,
            override_task_id,
            1,
            {"q": {"method": "elicitation/create", "params": {"message": "Q?"}}},
            "state",
            ttl_seconds=120,
        )
        await store_input_responses(
            docket,
            None,
            override_task_id,
            {"q": mcp_types.ElicitResult(action="accept", content={"value": "a"})},
            ttl_seconds=120,
        )
        async with docket.redis() as redis:
            for key in (
                _requests_key(docket, None, override_task_id, 1),
                _map_key(docket, None, override_task_id, 1),
                _request_state_key(docket, None, override_task_id),
                _input_responses_key(docket, None, override_task_id),
            ):
                ttl = await redis.ttl(key)
                assert 0 < ttl <= 120

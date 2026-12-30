"""Tests for dependency injection in background tasks.

These tests verify that Docket's dependency system works correctly when tool
functions are queued as background tasks. Dependencies like CurrentDocket(),
CurrentFastMCP(), and Depends() should be resolved in the worker context.

SEP-2663 is tools-only, so only tools carry a task-capable config; the removed
prompt/resource task cases are gone.
"""

from __future__ import annotations

import copy
from contextlib import asynccontextmanager
from datetime import timedelta
from types import TracebackType
from typing import Any, cast

import pytest
from docket import ExponentialRetry, Retry
from fastmcp_tasks.dependencies import CurrentDocket
from uncalled_for import Depends

from fastmcp import Context, FastMCP
from fastmcp.dependencies import CallArgument
from fastmcp.exceptions import ToolError
from fastmcp.server.auth import AccessToken
from fastmcp.server.dependencies import CurrentFastMCP
from fastmcp.server.sessions import UserSession
from fastmcp_tasks import TasksExtension
from tests.tasks.task_helpers import (
    call_tool_without_optin,
    run_task,
    running_task_server,
)


@pytest.fixture
def dependency_server() -> FastMCP:
    """A FastMCP server with dependency-using background tools."""
    mcp = FastMCP("dependency-test-server")
    mcp.add_extension(TasksExtension())

    injected_values: list[tuple[str, Any]] = []

    @mcp.tool(task=True)
    async def tool_with_docket_dependency(docket=CurrentDocket()) -> str:
        injected_values.append(("docket", docket))
        return f"Docket: {docket is not None}"

    @mcp.tool(task=True)
    async def tool_with_server_dependency(server=CurrentFastMCP()) -> str:
        injected_values.append(("server", server))
        return f"Server: {server.name}"

    @mcp.tool(task=True)
    async def tool_with_custom_dependency(
        value: int, multiplier: int = Depends(lambda: 10)
    ) -> int:
        injected_values.append(("multiplier", multiplier))
        return value * multiplier

    @mcp.tool(task=True)
    async def tool_with_multiple_dependencies(
        name: str,
        docket=CurrentDocket(),
        server=CurrentFastMCP(),
    ) -> str:
        injected_values.append(("multi_docket", docket))
        injected_values.append(("multi_server", server))
        return f"{name} on {server.name}"

    mcp._injected_values = injected_values  # type: ignore[attr-defined]  # ty:ignore[missing-attribute]

    return mcp


async def test_background_tool_receives_docket_dependency(dependency_server):
    """Background tools can use CurrentDocket() and it resolves in the worker."""
    async with running_task_server(dependency_server):
        final = await run_task(dependency_server, "tool_with_docket_dependency", {})

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": "Docket: True"}
    assert len(dependency_server._injected_values) == 1
    dep_type, dep_value = dependency_server._injected_values[0]
    assert dep_type == "docket"
    assert dep_value is not None


@pytest.mark.parametrize(
    ("policy", "explicit"),
    [
        pytest.param(Retry(attempts=2), False, id="exception"),
        pytest.param(Retry(attempts=2), True, id="retry-after"),
        pytest.param(
            ExponentialRetry(attempts=2, minimum_delay=timedelta(0)),
            False,
            id="exponential",
        ),
        pytest.param(Retry.forever(), False, id="unlimited"),
    ],
)
async def test_task_retry_recovers_from_first_attempt(policy: Retry, explicit: bool):
    server = FastMCP("retry")
    server.add_extension(TasksExtension())
    attempts = []

    @server.tool(task=True)
    async def deliver(retry: Retry = policy) -> str:
        attempts.append(retry.attempt)
        if retry.attempt == 1:
            if explicit:
                retry.after(timedelta(0))
            raise ConnectionError("service unavailable")
        return "delivered"

    async with running_task_server(server):
        final = await run_task(server, "deliver")

    assert attempts == [1, 2]
    assert final.status == "completed" and final.result is not None
    assert final.result["structuredContent"] == {"result": "delivered"}


@pytest.mark.parametrize(
    ("error_type", "expected"),
    [(ConnectionError, "Error calling tool 'deliver'"), (ToolError, "try again later")],
)
async def test_exhausted_task_retry_preserves_tool_error(error_type, expected):
    server = FastMCP("retry", mask_error_details=True)
    server.add_extension(TasksExtension())
    attempts = []

    @server.tool(task=True)
    async def deliver(retry: Retry = Retry(attempts=2)) -> str:
        attempts.append(retry.attempt)
        raise error_type("try again later")

    async with running_task_server(server):
        final = await run_task(server, "deliver")

    assert attempts == [1, 2]
    assert final.status == "completed" and final.result is not None
    assert final.result["isError"] is True
    assert final.result["content"][0]["text"] == expected


class DecliningRetry(Retry):
    async def handle_failure(self, execution, outcome):
        return False


@pytest.mark.parametrize(
    "policy",
    [Retry(attempts=2), ExponentialRetry(attempts=3), DecliningRetry(attempts=2)],
    ids=["retry", "exponential", "subclass"],
)
async def test_retry_policy_tool_runs_in_the_foreground(policy: Retry):
    server = FastMCP("retry")
    server.add_extension(TasksExtension())

    @server.tool(task=True)
    async def deliver(retry: Retry = policy) -> str:
        return f"{type(retry).__name__} attempt {retry.attempt} of {retry.attempts}"

    async with running_task_server(server):
        result = await call_tool_without_optin(server, "deliver", {})

    assert result.structured_content == {
        "result": f"{type(policy).__name__} attempt 1 of {policy.attempts}"
    }


async def test_foreground_retry_request_leaves_the_declared_policy_unchanged():
    policy = Retry(attempts=2)
    server = FastMCP("retry")
    server.add_extension(TasksExtension())

    @server.tool(task=True)
    async def later(retry: Retry = policy) -> str:
        retry.after(timedelta(hours=1))

    async with running_task_server(server):
        with pytest.raises(ToolError):
            await call_tool_without_optin(server, "later", {})

    assert policy.delay == timedelta(0)


async def test_custom_retry_hooks_run_in_the_foreground():
    calls: list[str] = []

    class StampedRetry(Retry):
        stamp = "missing"

        async def __aenter__(self):
            calls.append("enter")
            stamped = copy.copy(self)
            stamped.stamp = "entered"
            return stamped

        async def __aexit__(
            self,
            exc_type: type[BaseException] | None,
            exc_value: BaseException | None,
            traceback: TracebackType | None,
        ) -> None:
            calls.append("exit")

    server = FastMCP("custom-retry")
    server.add_extension(TasksExtension())

    @server.tool(task=True)
    async def deliver(retry: StampedRetry = StampedRetry(attempts=2)) -> str:
        calls.append("tool")
        return retry.stamp

    async with running_task_server(server):
        result = await call_tool_without_optin(server, "deliver", {})
        assert calls == ["enter", "tool", "exit"]

    assert result.structured_content == {"result": "entered"}


async def test_custom_retry_setup_error_stops_the_foreground_call():
    calls: list[str] = []

    class BrokenRetry(Retry):
        async def __aenter__(self):
            raise ValueError("no policy")

    server = FastMCP("custom-retry")
    server.add_extension(TasksExtension())

    @server.tool(task=True)
    async def deliver(retry: Retry = BrokenRetry(attempts=2)) -> str:
        calls.append("tool")
        return "ran"

    async with running_task_server(server):
        with pytest.raises(ToolError, match="Failed to resolve dependency 'retry'"):
            await call_tool_without_optin(server, "deliver", {})

    assert calls == []


async def test_call_argument_sees_the_foreground_retry_policy():
    def describe(policy: Retry) -> tuple[int, str]:
        return id(policy), f"attempt {policy.attempt} of {policy.attempts}"

    server = FastMCP("retry")
    server.add_extension(TasksExtension())

    @server.tool(task=True)
    async def deliver(
        retry: Retry = Retry(attempts=3),
        seen: tuple[int, str] = Depends(describe, policy=CallArgument("retry")),
    ) -> str:
        policy_id, description = seen
        assert policy_id == id(retry)
        return description

    async with running_task_server(server):
        result = await call_tool_without_optin(server, "deliver", {})

    assert result.structured_content == {"result": "attempt 1 of 3"}


async def test_custom_retry_can_decline_without_exposing_tool_error():
    class NoRetry(Retry):
        async def __aenter__(self):
            return self

        async def handle_failure(self, execution, outcome):
            return False

    server = FastMCP("custom-retry", mask_error_details=True)
    server.add_extension(TasksExtension())

    @server.tool(task=True)
    async def deliver(retry: Retry = NoRetry(attempts=2)) -> str:
        raise ConnectionError("internal detail")

    async with running_task_server(server):
        final = await run_task(server, "deliver")

    assert final.status == "completed" and final.result is not None
    assert final.result["isError"] is True
    assert final.result["content"][0]["text"] == "Error calling tool 'deliver'"


async def test_background_tool_receives_server_dependency(dependency_server):
    """Background tools can use CurrentFastMCP() and get the actual server."""
    dependency_server._injected_values.clear()

    async with running_task_server(dependency_server):
        final = await run_task(dependency_server, "tool_with_server_dependency", {})

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {
        "result": f"Server: {dependency_server.name}"
    }
    assert len(dependency_server._injected_values) == 1
    dep_type, dep_value = dependency_server._injected_values[0]
    assert dep_type == "server"
    assert dep_value is dependency_server  # Same instance!


async def test_background_tool_receives_custom_depends(dependency_server):
    """Background tools can use Depends() with custom functions."""
    dependency_server._injected_values.clear()

    async with running_task_server(dependency_server):
        final = await run_task(
            dependency_server, "tool_with_custom_dependency", {"value": 5}
        )

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": 50}  # 5 * 10
    assert len(dependency_server._injected_values) == 1
    dep_type, dep_value = dependency_server._injected_values[0]
    assert dep_type == "multiplier"
    assert dep_value == 10


async def test_background_tool_with_multiple_dependencies(dependency_server):
    """Background tools can have multiple dependencies injected at once."""
    dependency_server._injected_values.clear()

    async with running_task_server(dependency_server):
        final = await run_task(
            dependency_server, "tool_with_multiple_dependencies", {"name": "test"}
        )

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {
        "result": f"test on {dependency_server.name}"
    }

    dep_types = {item[0] for item in dependency_server._injected_values}
    assert "multi_docket" in dep_types
    assert "multi_server" in dep_types

    server_dep = next(
        v for t, v in dependency_server._injected_values if t == "multi_server"
    )
    assert server_dep is dependency_server


async def test_foreground_tool_dependencies_unaffected(dependency_server):
    """Synchronous tools still get their dependencies as before."""
    dependency_server._injected_values.clear()

    @dependency_server.tool
    async def sync_tool(server=CurrentFastMCP()) -> str:
        dependency_server._injected_values.append(("sync_server", server))
        return f"Sync: {server.name}"

    async with running_task_server(dependency_server):
        await call_tool_without_optin(dependency_server, "sync_tool", {})

    assert len(dependency_server._injected_values) == 1
    assert dependency_server._injected_values[0][1] is dependency_server


async def test_dependency_context_managers_cleaned_up_in_background():
    """Context-manager dependencies are cleaned up after a background task."""
    cleanup_called: list[str] = []

    mcp = FastMCP("cleanup-test")
    mcp.add_extension(TasksExtension())

    @asynccontextmanager
    async def tracked_connection():
        try:
            cleanup_called.append("enter")
            yield "connection"
        finally:
            cleanup_called.append("exit")

    @mcp.tool(task=True)
    async def use_connection(name: str, conn: str = Depends(tracked_connection)) -> str:
        assert conn == "connection"
        assert "enter" in cleanup_called
        assert "exit" not in cleanup_called  # Still open during execution
        return f"Used: {conn}"

    async with running_task_server(mcp):
        final = await run_task(mcp, "use_connection", {"name": "test"})

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": "Used: connection"}
    assert cleanup_called == ["enter", "exit"]


async def test_dependency_errors_propagate_to_task_failure():
    """If dependency resolution fails, the background task should fail."""
    mcp = FastMCP("error-test")
    mcp.add_extension(TasksExtension())

    async def failing_dependency():
        raise ValueError("Dependency failed!")

    @mcp.tool(task=True)
    async def tool_with_failing_dep(
        value: str, dep: str = cast(Any, Depends(failing_dependency))
    ) -> str:
        return f"Got: {dep}"

    async with running_task_server(mcp):
        final = await run_task(mcp, "tool_with_failing_dep", {"value": "test"})

    assert final.status == "failed"
    assert final.error is not None


async def test_user_session_state_persists_across_task_calls():
    """`session: UserSession` resolves in a worker and shares state per principal.

    A `UserSession` parameter is injected the same way in a background task as on
    a foreground call: it resolves through the task-aware `get_server()` and the
    authenticated principal restored from the task snapshot, with no live session
    needed. Two tasked calls under one principal therefore share a state bucket.
    """
    mcp = FastMCP("session-task")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def remember(fact: str, session: UserSession) -> list[str]:
        facts = await session.get("facts", default=[])
        facts.append(fact)
        await session.set("facts", facts)
        return facts

    alice = AccessToken(token="a", client_id="alice", scopes=[], claims={"sub": "u1"})
    bob = AccessToken(token="b", client_id="bob", scopes=[], claims={"sub": "u2"})

    async with running_task_server(mcp):
        first = await run_task(mcp, "remember", {"fact": "apples"}, access_token=alice)
        second = await run_task(mcp, "remember", {"fact": "pears"}, access_token=alice)
        other = await run_task(mcp, "remember", {"fact": "figs"}, access_token=bob)

    assert first.result is not None
    assert second.result is not None
    assert other.result is not None
    assert first.result["structuredContent"]["result"] == ["apples"]
    # Alice's second call sees her first call's state.
    assert second.result["structuredContent"]["result"] == ["apples", "pears"]
    # Bob is a distinct principal — isolated bucket.
    assert other.result["structuredContent"]["result"] == ["figs"]


async def test_ctx_session_state_works_in_background_task():
    """`ctx.session_id` and `ctx.get_state`/`set_state` work inside a worker.

    A worker has no live session, so the Context-level session API falls back to
    the stable session id captured in the task snapshot. Session-scoped state a
    task writes is therefore keyed to the submitting client and readable back.
    """
    mcp = FastMCP("ctx-session-task")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def stash(value: str, ctx: Context) -> dict[str, object]:
        await ctx.set_state("stashed", value)
        return {
            "session_id": ctx.session_id,
            "read_back": await ctx.get_state("stashed"),
        }

    async with running_task_server(mcp):
        final = await run_task(mcp, "stash", {"value": "hello"})

    assert final.status == "completed"
    assert final.result is not None
    structured = final.result["structuredContent"]
    assert structured["read_back"] == "hello"
    assert isinstance(structured["session_id"], str) and structured["session_id"]


async def test_background_tool_resolves_bare_call_argument():
    """A bare CallArgument resolves from the tool's arguments in a worker.

    Regression guard for the pydocket-floor split caught in #4802 review:
    pydocket 0.20.1's task resolver did not establish an uncalled-for frame, so
    CallArgument worked on foreground calls but raised in background tasks.
    The unified pydocket>=0.24.1 floor resolves it in both paths; this pins the
    background one.
    """
    mcp = FastMCP("call-argument-task")
    mcp.add_extension(TasksExtension())

    def get_greeting(name: str = CallArgument()) -> str:
        return f"Hello, {name}!"

    @mcp.tool(task=True)
    async def greet(name: str, greeting: str = Depends(get_greeting)) -> str:
        return greeting

    async with running_task_server(mcp):
        final = await run_task(mcp, "greet", {"name": "Alice"})

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": "Hello, Alice!"}


@pytest.mark.parametrize(
    ("arguments", "expected"),
    [({"workspace": "acme"}, "items in acme"), ({}, "items in default")],
)
async def test_background_tool_with_dependency_owned_argument(
    arguments: dict[str, str], expected: str
):
    """An argument only a dependency declares reaches the dependency, not the tool."""
    mcp = FastMCP("dependency-owned-argument-task")
    mcp.add_extension(TasksExtension())

    async def current_workspace(
        workspace: str | None = CallArgument(default=None),
    ) -> str:
        return workspace or "default"

    @mcp.tool(task=True)
    async def list_items(resolved: str = Depends(current_workspace)) -> str:
        return f"items in {resolved}"

    async with running_task_server(mcp):
        final = await run_task(mcp, "list_items", arguments)

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": expected}


async def test_background_tool_resolves_call_argument_binding():
    """A Depends(..., param=CallArgument("name")) binding resolves in a worker."""
    mcp = FastMCP("call-argument-binding-task")
    mcp.add_extension(TasksExtension())

    def get_account(user_id: str) -> dict[str, str]:
        return {"id": user_id, "plan": "pro"}

    @mcp.tool(task=True)
    async def show_account(
        owner: str,
        account: dict[str, str] = Depends(get_account, user_id=CallArgument("owner")),
    ) -> str:
        return f"{account['id']}:{account['plan']}"

    async with running_task_server(mcp):
        final = await run_task(mcp, "show_account", {"owner": "alice"})

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": "alice:pro"}

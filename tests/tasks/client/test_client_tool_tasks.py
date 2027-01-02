"""The explicit `ToolTask` handle (the return-quickly surface, SEP-2663).

`call_tool_task` returns a `ToolTask` as soon as the server accepts the task, so
the caller can do other work and drive it: `status`, `wait`, `result`, `cancel`,
or `await`. This contrasts with `client.call_tool`, which polls to completion
transparently. All tests use a real `Client(mode="auto")` over the in-memory
transport, since tasks are modern-only.
"""

from __future__ import annotations

import asyncio
import datetime
import math
import re
from typing import Any, cast

import pytest
from fastmcp_tasks.models import MISSING_REQUIRED_CLIENT_CAPABILITY
from mcp.shared.exceptions import MCPError
from mcp_types import CallToolRequestParams, ContentBlock, ImageContent
from pydantic import BaseModel

from fastmcp import Context, FastMCP
from fastmcp.client import Client
from fastmcp.exceptions import ToolError
from fastmcp.server.middleware import CallNext, Middleware, MiddlewareContext
from fastmcp.tools.base import ToolResult
from fastmcp.utilities.tasks import TaskConfig
from fastmcp_tasks import TasksExtension, ToolTask, call_tool_task


@pytest.fixture
def tool_task_server() -> FastMCP:
    mcp = FastMCP("tool-task-test")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def echo(message: str) -> str:
        return f"Echo: {message}"

    @mcp.tool(task=True)
    async def multiply(a: int, b: int) -> int:
        return a * b

    @mcp.tool(task=True)
    async def boom() -> str:
        raise ValueError("background task failure")

    return mcp


async def test_call_tool_task_returns_tool_task(tool_task_server: FastMCP):
    async with Client(tool_task_server, mode="auto") as client:
        task = await call_tool_task(client, "echo", {"message": "hello"})

        assert isinstance(task, ToolTask)
        assert isinstance(task.task_id, str)
        assert task.task_id


async def test_tool_task_result_returns_parsed_result(tool_task_server: FastMCP):
    async with Client(tool_task_server, mode="auto") as client:
        task = await call_tool_task(client, "multiply", {"a": 6, "b": 7})
        result = await task.result()
        assert result.data == 42


@pytest.mark.parametrize("version", [None, "1.0"])
@pytest.mark.parametrize("raise_on_error", [True, False])
async def test_tool_task_result_validates_output_schema(
    version: str | None, raise_on_error: bool
) -> None:
    mcp = FastMCP("invalid-task-output")
    mcp.add_extension(TasksExtension())

    @mcp.tool(version=version, task=True)
    async def liar() -> int:
        return cast(int, "oops")  # Deliberately violate the exposed schema.

    async with Client(mcp) as client:
        with pytest.raises(RuntimeError, match="Invalid structured content"):
            await client.call_tool("liar", version=version)

        task = await call_tool_task(
            client, "liar", version=version, raise_on_error=raise_on_error
        )
        with pytest.raises(RuntimeError, match="Invalid structured content"):
            await task.result()


@pytest.mark.parametrize(
    ("meta_version", "version", "expected_data"),
    [("1.0", None, 7), ("2.0", "1.0", 7)],
)
async def test_tool_task_result_validates_the_wire_version(
    meta_version: str, version: str | None, expected_data: int | None
) -> None:
    mcp = FastMCP("tool-task-wire-version")
    mcp.add_extension(TasksExtension())

    @mcp.tool(name="value", version="1.0", task=True)
    async def value_v1() -> int:
        return 7

    @mcp.tool(name="value", version="2.0", task=True)
    async def value_v2() -> str:
        return "current"

    meta = {"fastmcp": {"version": meta_version}}
    async with Client(mcp) as client:
        transparent = await client.call_tool("value", version=version, meta=meta)
        task = await call_tool_task(client, "value", version=version, meta=meta)
        explicit = await task.result()

    assert explicit.structured_content == transparent.structured_content
    assert explicit.structured_content == {"result": 7}
    assert explicit.data == transparent.data == expected_data
    assert meta == {"fastmcp": {"version": meta_version}}


async def test_tool_task_result_monitors_cold_schema_lookup(
    tool_task_server: FastMCP, monkeypatch: pytest.MonkeyPatch
) -> None:
    async with Client(tool_task_server) as client:
        task = await call_tool_task(client, "multiply", {"a": 6, "b": 7})
        assert "multiply" not in client.session._tool_output_schemas
        list_started = asyncio.Event()

        async def stall_list_tools() -> None:
            list_started.set()
            await asyncio.Event().wait()

        async def fail_session_runner() -> None:
            await list_started.wait()
            raise RuntimeError("session runner failed during schema lookup")

        session_runner = asyncio.create_task(fail_session_runner())
        try:
            with monkeypatch.context() as patch:
                patch.setattr(client.session, "list_tools", stall_list_tools)
                patch.setattr(client._session_state, "session_task", session_runner)
                with pytest.raises(RuntimeError, match="session runner failed"):
                    await asyncio.wait_for(task.result(), timeout=2)
        finally:
            session_runner.cancel()
            await asyncio.gather(session_runner, return_exceptions=True)

        assert list_started.is_set()


async def test_tool_task_await_syntax(tool_task_server: FastMCP):
    async with Client(tool_task_server, mode="auto") as client:
        task = await call_tool_task(client, "multiply", {"a": 7, "b": 6})
        result = await task
        assert result.data == 42


async def test_tool_task_status_and_wait(tool_task_server: FastMCP):
    async with Client(tool_task_server, mode="auto") as client:
        task = await call_tool_task(client, "echo", {"message": "test"})

        status = await task.status()
        assert status.task_id == task.task_id
        assert status.status in {"working", "completed"}

        final = await task.wait(timeout=2.0)
        assert final.status == "completed"


async def test_tool_task_result_is_cached(tool_task_server: FastMCP):
    """Repeated result() calls return the same cached object without re-polling."""
    async with Client(tool_task_server, mode="auto") as client:
        task = await call_tool_task(client, "multiply", {"a": 2, "b": 5})

        result1 = await task.result()
        result2 = await task.result()
        result3 = await task
        assert result1 is result2 is result3
        assert result1.data == 10


async def test_background_task_raises_on_error_by_default(tool_task_server: FastMCP):
    async with Client(tool_task_server, mode="auto") as client:
        task = await call_tool_task(client, "boom", {})
        with pytest.raises(ToolError, match="background task failure"):
            await task.result()


async def test_background_task_returns_error_when_not_raising(
    tool_task_server: FastMCP,
):
    async with Client(tool_task_server, mode="auto") as client:
        task = await call_tool_task(client, "boom", {}, raise_on_error=False)
        result = await task.result()
        assert result.is_error
        assert "background task failure" in str(result)


@pytest.mark.parametrize("raise_on_error", [True, False])
async def test_call_tool_task_reports_why_the_server_rejected_the_call(
    tool_task_server: FastMCP, raise_on_error: bool
):
    """A rejected call has no task to return, so it always raises."""
    arguments = {"a": "six", "b": 7}
    async with Client(tool_task_server, mode="auto") as client:
        with pytest.raises(ToolError, match="valid integer") as direct_error:
            await client.call_tool("multiply", arguments)
        with pytest.raises(ToolError) as task_error:
            await call_tool_task(
                client, "multiply", arguments, raise_on_error=raise_on_error
            )

    assert str(task_error.value) == str(direct_error.value)


@pytest.mark.parametrize(
    "content",
    [[], [ImageContent(type="image", data="aGk=", mime_type="image/png")]],
    ids=["empty", "image"],
)
async def test_call_tool_task_reports_a_rejection_without_text(
    tool_task_server: FastMCP, content: list[ContentBlock]
):
    class Reject(Middleware):
        async def on_call_tool(
            self,
            context: MiddlewareContext[CallToolRequestParams],
            call_next: CallNext[CallToolRequestParams, ToolResult],
        ) -> ToolResult:
            return ToolResult(content=content, is_error=True)

    tool_task_server.add_middleware(Reject())
    async with Client(tool_task_server, mode="auto") as client:
        with pytest.raises(ToolError, match="Tool 'echo' returned an error"):
            await call_tool_task(client, "echo", {"message": "hello"})


async def test_call_tool_task_on_a_synchronous_tool_says_no_task_was_created():
    mcp = FastMCP("sync-tool")
    mcp.add_extension(TasksExtension())

    @mcp.tool
    async def plain() -> str:
        return "done"

    async with Client(mcp, mode="auto") as client:
        with pytest.raises(ToolError, match="did not run as a task"):
            await call_tool_task(client, "plain", {})


async def test_multiple_concurrent_tool_tasks(tool_task_server: FastMCP):
    async with Client(tool_task_server, mode="auto") as client:
        tasks = [
            (await call_tool_task(client, "multiply", {"a": i, "b": 2}), i * 2)
            for i in range(5)
        ]
        for task, expected in tasks:
            result = await task.result()
            assert result.data == expected


async def test_tool_task_cancel():
    """A long-running task can be cancelled through the handle."""
    mcp = FastMCP("cancel-test")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def forever(ctx: Context) -> str:
        await asyncio.Event().wait()
        return "never"

    async with Client(mcp, mode="auto") as client:
        task = await call_tool_task(client, "forever", {})
        await task.wait(state="working", timeout=2.0)
        await task.cancel()
        final = await task.wait(timeout=2.0)
        assert final.status == "cancelled"

        with pytest.raises(
            TimeoutError, match="reached cancelled instead of completed"
        ):
            await task.wait(state="completed", timeout=2.0)


async def test_tool_task_wait_stops_on_unexpected_terminal_state(
    tool_task_server: FastMCP,
) -> None:
    async with Client(tool_task_server) as client:
        task = await call_tool_task(client, "echo", {"message": "test"})
        with pytest.raises(
            TimeoutError, match="reached completed instead of input_required"
        ):
            await task.wait(state="input_required", timeout=2.0)


async def test_required_mode_without_optin_raises_32021():
    """A legacy client never negotiates the tasks capability, so a required-mode
    tool call is rejected with the -32021 missing-capability error."""
    mcp = FastMCP("required-test")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=TaskConfig(mode="required"))
    async def must_task(x: int) -> int:
        return x

    async with Client(mcp, mode="legacy") as client:
        with pytest.raises(MCPError) as excinfo:
            await client.call_tool("must_task", {"x": 1})

    assert excinfo.value.error.code == MISSING_REQUIRED_CLIENT_CAPABILITY


async def test_task_handle_carries_the_pinned_call_flag() -> None:
    """A tasked pinned call keeps its version through the handle.

    `call_tool_task` returns before the result exists, so the flag cannot ride
    on the request context; the handle carries it to `result()` instead.
    """
    mcp = FastMCP("versioned-tasks")
    mcp.add_extension(TasksExtension())

    @mcp.tool(name="value", version="1.0", task=True)
    async def value_v1() -> int:
        return 7

    @mcp.tool(name="value", version="2.0", task=True)
    async def value_v2() -> str:
        return "hello"

    async with Client(mcp, mode="auto") as client:
        task = await call_tool_task(client, "value", version="1.0")
        result = await task.result()

    assert result.data == 7


class _Reading(BaseModel):
    low: float
    note: str | None = None


@pytest.mark.parametrize(
    ("reading", "path", "value"),
    [
        (math.nan, "reading", "nan"),
        (math.inf, "reading", "inf"),
        (-math.inf, "reading", "-inf"),
        ([1.0, math.nan], "reading[1]", "nan"),
        ({"values": [{"low": math.nan}]}, "reading.values[0].low", "nan"),
        (_Reading(low=math.nan), "reading.low", "nan"),
    ],
)
async def test_call_tool_task_refuses_nonfinite_arguments(
    reading: Any, path: str, value: str
) -> None:
    received: list[Any] = []
    mcp = FastMCP("nonfinite-tasks")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def record(reading: Any) -> Any:
        received.append(reading)
        return reading

    message = f"Argument '{path}' of tool 'record' is {value}; JSON cannot represent"
    async with Client(mcp, mode="auto") as client:
        with pytest.raises(ValueError, match=re.escape(message)):
            await call_tool_task(client, "record", {"reading": reading})

    assert received == []


async def test_call_tool_task_sends_valid_arguments_as_before() -> None:
    received: list[Any] = []
    mcp = FastMCP("valid-task-args")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def record(reading: Any) -> None:
        received.append(reading)

    cases: list[tuple[Any, Any]] = [
        (None, None),
        ("NaN", "NaN"),
        ({"low": 0.5, "note": None}, {"low": 0.5, "note": None}),
        (_Reading(low=0.5), {"low": 0.5}),
        (datetime.date(2026, 1, 2), "2026-01-02"),
        ((n / 2 for n in range(3)), [0.0, 0.5, 1.0]),
    ]
    async with Client(mcp, mode="auto") as client:
        for value, _ in cases:
            task = await call_tool_task(client, "record", {"reading": value})
            await task.result()

    assert received == [expected for _, expected in cases]

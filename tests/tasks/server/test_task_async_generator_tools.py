"""Async-generator tools run as background tasks and match their sync result.

`TaskConfig.validate_function` decided with `is_coroutine_function`, which is
False for an `async def` containing `yield`, so an async-generator tool was
rejected as a sync function. Accepting it is only half the fix: the task worker
awaits the callable's result, and calling an async-generator function returns
the generator rather than an awaitable, so every task completed with
"object async_generator can't be used in 'await' expression". The worker now
materializes the generator the same way the synchronous path does.
"""

from __future__ import annotations

import csv
from collections.abc import Iterable
from typing import Annotated, Any

import pytest
from pydantic import PlainSerializer

from fastmcp import FastMCP
from fastmcp.tools.function_tool import FunctionTool
from fastmcp_tasks import TasksExtension
from tests.tasks.task_helpers import (
    call_tool_without_optin,
    run_task,
    running_task_server,
)


def _text(content: list[Any] | None) -> str | None:
    """Content is objects on the sync path and plain dicts on the task path."""
    if not content:
        return None
    first = content[0]
    return first["text"] if isinstance(first, dict) else first.text


async def _sync_outcome(
    server: FastMCP, name: str, arguments: dict[str, Any]
) -> tuple[str | None, bool]:
    try:
        result = await call_tool_without_optin(server, name, arguments)
    except Exception as exc:  # noqa: BLE001 - a tool error is an outcome here
        return str(exc), True
    return _text(result.content), False


async def _task_outcome(
    server: FastMCP, name: str, arguments: dict[str, Any]
) -> tuple[str | None, bool]:
    task = await run_task(server, name, arguments)
    assert task.status == "completed"
    assert task.result is not None
    return _text(task.result.get("content")), bool(task.result.get("isError"))


# --- registration ---------------------------------------------------------


async def test_async_generator_tool_with_task_true_is_registered() -> None:
    mcp = FastMCP("test")

    @mcp.tool(task=True)
    async def stream():
        yield "a"

    tool = await mcp.get_tool("stream")
    assert isinstance(tool, FunctionTool)
    assert tool.task_config.mode == "optional"


async def test_async_generator_tool_with_inherited_task_true_is_registered() -> None:
    mcp = FastMCP("test", tasks=True)

    @mcp.tool
    async def stream():
        yield "a"

    tool = await mcp.get_tool("stream")
    assert isinstance(tool, FunctionTool)
    assert tool.task_config.mode == "optional"


async def test_async_coroutine_tool_with_task_true_is_registered() -> None:
    mcp = FastMCP("test")

    @mcp.tool(task=True)
    async def async_tool(x: int) -> int:
        return x * 2

    tool = await mcp.get_tool("async_tool")
    assert isinstance(tool, FunctionTool)
    assert tool.task_config.mode == "optional"


async def test_sync_generator_tool_with_task_true_still_raises() -> None:
    mcp = FastMCP("test")

    with pytest.raises(ValueError, match="uses a sync function"):

        @mcp.tool(task=True)
        def stream():
            yield "a"


async def test_sync_function_with_task_true_still_raises() -> None:
    mcp = FastMCP("test")

    with pytest.raises(ValueError, match="uses a sync function"):

        @mcp.tool(task=True)
        def sync_tool(x: int) -> int:
            return x * 2


# --- end to end -----------------------------------------------------------


def _task_server() -> FastMCP:
    mcp = FastMCP("generator-tasks")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def agen(n: int):
        for i in range(n):
            yield f"item{i}"

    # The annotation describes the materialized list this tool returns (it is
    # what the output schema is built from), not the generator object itself.
    @mcp.tool(task=True)
    async def agen_typed(n: int) -> list[int]:  # ty: ignore[invalid-generator-return-type]
        for i in range(n):
            yield i

    @mcp.tool(task=True)
    async def agen_raises(n: int):
        yield "first"
        raise ValueError("boom")

    @mcp.tool(task=True)
    async def coroutine(n: int) -> int:
        return n * 2

    @mcp.tool(task=True)
    async def returns_generator(n: int) -> Iterable[int]:
        return (i for i in range(n))

    @mcp.tool(task=True)
    async def returns_map(n: int) -> Iterable[int]:
        return map(int, range(n))

    @mcp.tool(task=True)
    async def column_names(
        n: int,
    ) -> Annotated[Any, PlainSerializer(lambda reader: reader.fieldnames)]:
        return csv.DictReader([",".join(f"c{i}" for i in range(n))])

    return mcp


@pytest.mark.parametrize(
    ("name", "arguments"),
    [
        ("agen", {"n": 3}),
        ("agen", {"n": 0}),
        ("agen_typed", {"n": 3}),
        ("agen_raises", {"n": 1}),
        ("coroutine", {"n": 3}),
    ],
)
async def test_task_result_matches_the_sync_result(
    name: str, arguments: dict[str, Any]
) -> None:
    """A task runs the generator body once and reports what the sync path does."""
    server = _task_server()

    async with running_task_server(server):
        sync = await _sync_outcome(server, name, arguments)
        task = await _task_outcome(server, name, arguments)

    assert task == sync


@pytest.mark.parametrize("name", ["returns_generator", "returns_map"])
async def test_task_collects_a_returned_iterator(name: str) -> None:
    server = _task_server()

    async with running_task_server(server):
        outcome = await _task_outcome(server, name, {"n": 3})

    assert outcome == ("[0,1,2]", False)


async def test_task_runs_an_annotated_serializer_on_the_iterator() -> None:
    server = _task_server()
    arguments = {"n": 2}

    sync = await _sync_outcome(server, "column_names", arguments)
    async with running_task_server(server):
        task = await _task_outcome(server, "column_names", arguments)

    assert task == sync == ('["c0","c1"]', False)

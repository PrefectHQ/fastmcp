"""Task submission for transformed tools (SEP-2663, tools only).

A transformed tool stays task-capable (#5780), so its arguments now reach the
task-submission path, which runs before ``TransformedTool.run`` — the only place
a transform enforces its argument contract. These tests pin the submission-time
gate: a call the synchronous path rejects must raise instead of being persisted
as a task that only fails once a worker picks it up.
"""

from __future__ import annotations

from typing import Annotated, Any

import pytest
from pydantic import Field

from fastmcp import Context, FastMCP
from fastmcp.exceptions import ToolError, ValidationError
from fastmcp.server.transforms import ToolCallIntent, ToolTransform
from fastmcp.tools.base import Tool, ToolResult
from fastmcp.tools.tool_transform import ArgTransform, ToolTransformConfig
from fastmcp.utilities.tasks import TaskConfig
from fastmcp_tasks import TasksExtension
from tests.tasks.task_helpers import (
    call_tool_without_optin,
    run_task,
    running_task_server,
    submit_task,
)


def _server() -> FastMCP:
    """A server whose only tool is task-enabled and renamed by a transform."""
    mcp = FastMCP("transformed-task-server")
    mcp.add_extension(TasksExtension())

    @mcp.tool(task=True)
    async def add(a: int, b: int = 1) -> int:
        return a + b

    mcp.add_transform(ToolTransform({"add": ToolTransformConfig(name="add_v2")}))
    return mcp


async def test_transformed_submission_rejects_missing_required():
    """A call missing a required argument raises instead of creating a task."""
    mcp = _server()
    async with running_task_server(mcp):
        with pytest.raises(ToolError):
            await call_tool_without_optin(mcp, "add_v2", {"b": 2})
        with pytest.raises(ValidationError, match="(?i)missing required argument"):
            await submit_task(mcp, "add_v2", {"b": 2})


async def test_transformed_submission_rejects_unknown_argument():
    """An argument the transform does not expose raises instead of queueing."""
    mcp = _server()
    async with running_task_server(mcp):
        with pytest.raises(ToolError):
            await call_tool_without_optin(mcp, "add_v2", {"a": 1, "c": 3})
        with pytest.raises(ValidationError, match="(?i)unexpected (keyword )?argument"):
            await submit_task(mcp, "add_v2", {"a": 1, "c": 3})


async def test_transformed_submission_accepts_omitted_default():
    """A schema default satisfies ``required`` exactly as it does for a plain tool."""
    mcp = _server()
    async with running_task_server(mcp):
        final = await run_task(mcp, "add_v2", {"a": 1})
    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": 2}


async def test_transformed_submission_accepts_an_explicit_default():
    """Passing the defaulted argument explicitly still submits."""
    mcp = _server()
    async with running_task_server(mcp):
        final = await run_task(mcp, "add_v2", {"a": 1, "b": 4})
    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": 5}


async def test_renamed_argument_submission_uses_the_transformed_name():
    """A renamed argument is accepted under its new name and rejected under the old."""

    async def scale(factor: int) -> int:
        return factor * 2

    parent = Tool.from_function(scale, name="scale", task=True)
    renamed = Tool.from_tool(
        parent,
        name="scale_v2",
        transform_args={"factor": ArgTransform(name="multiplier")},
    )

    mcp = FastMCP("renamed-arg-task-server")
    mcp.add_extension(TasksExtension())
    mcp.add_tool(renamed)

    async with running_task_server(mcp):
        with pytest.raises(ValidationError, match="(?i)unexpected (keyword )?argument"):
            await submit_task(mcp, "scale_v2", {"factor": 2})
        final = await run_task(mcp, "scale_v2", {"multiplier": 3})

    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": 6}


async def test_task_receives_tool_call_intent():
    mcp = FastMCP("intent")
    mcp.add_extension(TasksExtension())
    mcp.add_transform(ToolCallIntent())

    @mcp.tool(task=True)
    async def inspect_call(ctx: Context) -> str:
        return ctx.tool_call_intent or "no intent"

    async with running_task_server(mcp):
        final = await run_task(mcp, "inspect_call", {"intent": "Check progress"})
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": "Check progress"}


class _ProviderTool(Tool):
    """A provider-owned tool whose schema FastMCP does not interpret."""

    task_config: TaskConfig = TaskConfig(mode="optional")

    async def run(self, arguments: dict[str, Any]) -> ToolResult:
        return ToolResult(structured_content={"result": arguments})


@pytest.mark.parametrize(
    "schema",
    [
        {"type": "object", "allOf": [{"properties": {"intent": {"type": "integer"}}}]},
        {
            "type": "object",
            "properties": {"code": {"type": "string"}},
            "additionalProperties": True,
        },
    ],
    ids=["composed", "catch-all"],
)
async def test_tool_call_intent_keeps_provider_owned_task_arguments(
    schema: dict[str, Any],
):
    """A tool ToolCallIntent leaves alone accepts the same task arguments as before."""
    mcp = FastMCP("intent")
    mcp.add_extension(TasksExtension())
    mcp.add_tool(_ProviderTool(name="report", parameters=schema))
    mcp.add_transform(ToolCallIntent())

    arguments = {"code": "a", "intent": 12}
    async with running_task_server(mcp):
        final = await run_task(mcp, "report", arguments)
    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": arguments}


async def test_tool_call_intent_keeps_parent_task_validation():
    """A tool that owns `intent` still validates task submissions as itself."""
    mcp = FastMCP("intent")
    mcp.add_extension(TasksExtension())
    mcp.add_transform(ToolCallIntent())

    @mcp.tool(task=True)
    async def select(intent: int) -> int:
        return intent

    async with running_task_server(mcp):
        with pytest.raises(ValidationError):
            await submit_task(mcp, "select", {"intent": "not a number"})
        final = await run_task(mcp, "select", {"intent": 12})
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": 12}


_factory_calls: list[int] = []


def _next_seq() -> int:
    _factory_calls.append(len(_factory_calls) + 1)
    return _factory_calls[-1]


def _counting_tool_server(transform: ToolTransform | ToolCallIntent) -> FastMCP:
    """A task tool whose omitted argument comes from a counting default factory.

    It owns an `intent` argument, so `ToolCallIntent` wraps it with its schema
    unchanged.
    """
    mcp = FastMCP("default-factory")
    mcp.add_extension(TasksExtension())
    _factory_calls.clear()

    @mcp.tool(task=True)
    async def stamp(
        label: str,
        seq: Annotated[int, Field(default_factory=_next_seq)],
        intent: str = "",
    ) -> str:
        return f"{label}-{seq}"

    mcp.add_transform(transform)
    return mcp


@pytest.mark.parametrize(
    ("transform", "name"),
    [
        (ToolTransform({"stamp": ToolTransformConfig(name="stamp_v2")}), "stamp_v2"),
        (ToolCallIntent(), "stamp"),
    ],
    ids=["rename-only", "skipped-intent"],
)
async def test_unchanged_schema_evaluates_omitted_default_factory_once(
    transform: ToolTransform | ToolCallIntent, name: str
):
    """A wrapper that keeps its parent's schema runs each default factory once."""
    mcp = _counting_tool_server(transform)

    async with running_task_server(mcp):
        final = await run_task(mcp, name, {"label": "run"})
    assert final.status == "completed"
    assert final.result is not None
    assert final.result["structuredContent"] == {"result": "run-1"}
    assert _factory_calls == [1]

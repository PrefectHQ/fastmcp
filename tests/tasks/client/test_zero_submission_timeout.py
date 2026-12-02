import asyncio

import pytest
from mcp import MCPError
from mcp_types import CallToolRequestParams

from fastmcp import Client, FastMCP
from fastmcp.server.middleware import CallNext, Middleware, MiddlewareContext
from fastmcp.tools.base import ToolResult
from fastmcp_tasks import TasksExtension, call_tool_task


class SlowSubmission(Middleware):
    async def on_call_tool(
        self,
        context: MiddlewareContext[CallToolRequestParams],
        call_next: CallNext[CallToolRequestParams, ToolResult],
    ) -> ToolResult:
        await asyncio.sleep(0.2)
        return await call_next(context)


def task_server() -> FastMCP:
    server = FastMCP("zero-submission", middleware=[SlowSubmission()])
    server.add_extension(TasksExtension())

    @server.tool(task=True)
    async def echo() -> str:
        return "done"

    return server


async def test_zero_task_submission_timeout_overrides_client_default() -> None:
    async with Client(task_server(), timeout=0.1) as client:
        await client.list_tools()
        task = await call_tool_task(client, "echo", timeout=0)
        assert (await task.result()).data == "done"
        with pytest.raises(MCPError, match="timed out"):
            await call_tool_task(client, "echo")


@pytest.mark.parametrize("timeout", [None, 1])
async def test_task_submission_other_timeout_values(timeout: int | None) -> None:
    async with Client(task_server(), timeout=0.1) as client:
        await client.list_tools()
        if timeout is None:
            with pytest.raises(MCPError, match="timed out"):
                await call_tool_task(client, "echo", timeout=None)
        else:
            task = await call_tool_task(client, "echo", timeout=timeout)
            assert (await task.result()).data == "done"


async def test_zero_timeout_disables_transparent_task_resolution_deadline() -> None:
    async with Client(task_server(), timeout=0.1) as client:
        await client.list_tools()
        assert (await client.call_tool("echo", timeout=0)).data == "done"

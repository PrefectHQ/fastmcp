# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8", "fastmcp-tasks==4.2.8", "fastmcp-events==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP server for the Go client's push and task interop test.

interop/push_python_test.go runs this script with `uv run --script`. It
serves Streamable HTTP on a port the operating system picks, and prints the
port on its first line of standard output; with the argument "stdio", it
serves stdio instead, and with the argument "poll", it serves HTTP and
offers events by poll alone.

Its tools:
    work      reports progress 1 of 2 with the message "half", logs
              "working" at info, and returns "done".
    sample    asks the client's model to complete a prompt.
    ask       asks the client for a string.
    roots     lists the client's roots, as URIs joined by commas.
    grow      adds the tool "grown", tells listening clients the tool list
              changed, and returns "grew".
    total     runs as a background task: asks the client for a number with
              an elicitation, and returns the sum of it and its argument.
    fire      emits the event "tick" with the given number.
    commit    emits the event "commit" with the given repository and number.

The event type "tick" carries {"n": <number>}. The event type "commit"
carries {"repo": <name>, "n": <number>}, and a subscription to it names
one repository in its argument "repo", which travels in the header
Mcp-Param-Repo; the server checks the header against the argument.
"""

import asyncio
import sys
from typing import Annotated

import uvicorn
from fastmcp import Context, FastMCP
from fastmcp_events import EventsExtension
from fastmcp_tasks import TasksExtension
from mcp.types import (
    CreateMessageRequest,
    CreateMessageRequestParams,
    CreateMessageResult,
    ElicitRequest,
    ElicitRequestFormParams,
    InputRequiredResult,
    ListRootsRequest,
    SamplingMessage,
    TextContent,
)
from pydantic import BaseModel, Field

mcp = FastMCP("Python Push Peer")
events = EventsExtension(poll_interval_ms=1_000, push=sys.argv[1:] != ["poll"])
mcp.add_extension(events)
mcp.add_extension(TasksExtension())


@events.event("tick")
class Tick(BaseModel):
    "A tick fired by the fire tool."

    n: int


@events.event("commit")
class Commit(BaseModel):
    "A commit to a repository, fired by the commit tool."

    repo: str
    n: int

    def for_subscription(
        self, repo: Annotated[str, Field(json_schema_extra={"x-mcp-header": "Repo"})]
    ) -> "Commit | None":
        return self if self.repo == repo else None


@mcp.tool
async def work(ctx: Context) -> str:
    await ctx.report_progress(1, 2, "half")
    await ctx.info("working")
    return "done"


@mcp.tool
async def sample(ctx: Context, prompt: str) -> str | InputRequiredResult:
    responses = ctx.input_responses
    if responses is None:
        return InputRequiredResult(
            result_type="input_required",
            input_requests={
                "answer": CreateMessageRequest(
                    method="sampling/createMessage",
                    params=CreateMessageRequestParams(
                        messages=[
                            SamplingMessage(
                                role="user",
                                content=TextContent(type="text", text=prompt),
                            )
                        ],
                        max_tokens=100,
                    ),
                )
            },
        )
    answer = responses["answer"]
    if isinstance(answer, CreateMessageResult) and isinstance(answer.content, TextContent):
        return answer.content.text
    return "no completion"


@mcp.tool
async def ask(ctx: Context, question: str) -> str | InputRequiredResult:
    responses = ctx.input_responses
    if responses is None:
        return InputRequiredResult(
            result_type="input_required",
            input_requests={
                "value": ElicitRequest(
                    method="elicitation/create",
                    params=ElicitRequestFormParams(
                        message=question,
                        requested_schema={
                            "type": "object",
                            "properties": {"value": {"type": "string"}},
                            "required": ["value"],
                        },
                    ),
                )
            },
        )
    answer = responses["value"]
    content = answer.content or {}
    return f"{answer.action}: {content.get('value')}"


@mcp.tool
async def roots(ctx: Context) -> str | InputRequiredResult:
    responses = ctx.input_responses
    if responses is None:
        return InputRequiredResult(
            result_type="input_required",
            input_requests={"roots": ListRootsRequest(method="roots/list")},
        )
    answer = responses["roots"]
    return ",".join(str(root.uri) for root in answer.roots)


@mcp.tool
async def grow() -> str:
    mcp.add_tool(grown)
    await mcp.notify_tools_changed()
    return "grew"


def grown() -> str:
    return "grown"


@mcp.tool(task=True)
async def total(ctx: Context, a: int) -> int | InputRequiredResult:
    responses = ctx.input_responses
    if responses is None:
        return InputRequiredResult(
            result_type="input_required",
            input_requests={
                "value": ElicitRequest(
                    method="elicitation/create",
                    params=ElicitRequestFormParams(
                        message="Another number?",
                        requested_schema={
                            "type": "object",
                            "properties": {"value": {"type": "integer"}},
                            "required": ["value"],
                        },
                    ),
                )
            },
        )
    return a + int((responses["value"].content or {}).get("value", 0))


@mcp.tool
async def fire(n: int) -> str:
    await events.emit(Tick(n=n))
    return "fired"


@mcp.tool
async def commit(repo: str, n: int) -> str:
    await events.emit(Commit(repo=repo, n=n))
    return "committed"


async def main() -> None:
    config = uvicorn.Config(mcp.http_app(), host="127.0.0.1", port=0, log_level="warning")
    server = uvicorn.Server(config)
    serving = asyncio.create_task(server.serve())
    while not server.started:
        await asyncio.sleep(0.05)
    print(server.servers[0].sockets[0].getsockname()[1], flush=True)
    await serving


try:
    if sys.argv[1:] == ["stdio"]:
        mcp.run("stdio")
    else:
        asyncio.run(main())
except (KeyboardInterrupt, asyncio.CancelledError):
    # The test stops the server with an interrupt.
    pass

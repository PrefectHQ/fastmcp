# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP server for the Rust client interop test.

crates/fastmcp-sdk/tests/interop_client_python.rs runs this script with
`uv run --script`.  It serves Streamable HTTP on a port the operating system
picks, and prints the port on its first line of standard output.  It stops
when its standard input closes.  Every request must carry
"Authorization: Bearer s3cret".

Its tools ask the client by returning an InputRequiredResult, the form
2026-07-28 gives a server that needs input:
    sample    asks the client's model to complete a prompt, and returns the text.
    ask       asks the client for a string and returns it.
    roots     lists the client's roots, as URIs joined by commas.
"""

import asyncio
import sys
import threading

import uvicorn
from fastmcp import Context, FastMCP
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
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

TOKEN = "s3cret"

mcp = FastMCP(
    "Python Peer",
    instructions="Served by Python FastMCP.",
    auth=StaticTokenVerifier(tokens={TOKEN: {"client_id": "rust-client", "scopes": []}}),
)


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


def stop_when_stdin_closes(server: uvicorn.Server) -> None:
    """Stops the server once the test closes its end of the pipe, which also
    happens when the test fails or is killed."""

    def watch() -> None:
        sys.stdin.read()
        server.should_exit = True

    threading.Thread(target=watch, daemon=True).start()


async def main() -> None:
    config = uvicorn.Config(mcp.http_app(), host="127.0.0.1", port=0, log_level="warning")
    server = uvicorn.Server(config)
    stop_when_stdin_closes(server)
    serving = asyncio.create_task(server.serve())
    while not server.started:
        await asyncio.sleep(0.05)
    print(server.servers[0].sockets[0].getsockname()[1], flush=True)
    await serving


asyncio.run(main())

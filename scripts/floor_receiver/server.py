"""The floor receiver on Horizon: `main.handle` served as two public HTTP routes.

Horizon runs this FastMCP app. It has no tools; GitHub's webhook posts to
/github (checked against WEBHOOK_SECRET) and the Prefect Cloud automation posts
to /prefect (checked against PREFECT_TOKEN), the same as the stdlib server in
main.py. Configure the environment main.py describes on the Horizon deployment.
"""

import sys
from pathlib import Path

import anyio
from starlette.requests import Request
from starlette.responses import PlainTextResponse

from fastmcp import FastMCP

sys.path.append(str(Path(__file__).resolve().parent))
import main as receiver  # noqa: E402

mcp = FastMCP("fastmcp-floor-receiver")


async def _read(request: Request) -> bytes | None:
    """The request body, or None once it grows past the receiver's limit."""
    chunks: list[bytes] = []
    size = 0
    async for chunk in request.stream():
        size += len(chunk)
        if size > receiver.MAX_BODY:
            return None
        chunks.append(chunk)
    return b"".join(chunks)


async def _post(request: Request) -> PlainTextResponse:
    body = await _read(request)
    if body is None:
        return PlainTextResponse("", status_code=413)
    status, text = await anyio.to_thread.run_sync(
        receiver.handle, request.url.path, request.headers, body
    )
    return PlainTextResponse(text, status_code=status)


@mcp.custom_route("/github", methods=["POST"])
async def github(request: Request) -> PlainTextResponse:
    return await _post(request)


@mcp.custom_route("/prefect", methods=["POST"])
async def prefect(request: Request) -> PlainTextResponse:
    return await _post(request)


@mcp.custom_route("/health", methods=["GET"])
async def health(request: Request) -> PlainTextResponse:
    return PlainTextResponse("ok")

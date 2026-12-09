"""The contributor graph page on Horizon: `main.handle` served as plain HTTP routes.

Horizon runs this FastMCP app. It has no tools; every route main.py answers is
a public custom route here, the same as the stdlib server in main.py.
Configure the environment main.py describes on the Horizon deployment.
"""

import sys
from pathlib import Path

import anyio
from fastmcp import FastMCP
from starlette.requests import Request
from starlette.responses import Response

sys.path.append(str(Path(__file__).resolve().parent))
import main as graph  # noqa: E402

mcp = FastMCP("fastmcp-contributor-graph")
_app: graph.App | None = None


def _graph_app() -> graph.App:
    global _app
    if _app is None:
        _app = graph.build_app()
    return _app


async def _read(request: Request) -> bytes | None:
    """The request body, or None once it grows past the page's limit."""
    chunks: list[bytes] = []
    size = 0
    async for chunk in request.stream():
        size += len(chunk)
        if size > graph.MAX_BODY:
            return None
        chunks.append(chunk)
    return b"".join(chunks)


async def _serve(request: Request) -> Response:
    body = await _read(request) if request.method == "POST" else b""
    target = request.url.path
    if request.url.query:
        target += "?" + request.url.query
    reply = await anyio.to_thread.run_sync(
        graph.handle, _graph_app(), request.method, target, request.headers, body
    )
    return Response(reply.body, status_code=reply.status, headers=reply.headers)


for _path in (
    "/",
    "/health",
    "/auth/login",
    "/auth/callback",
    "/auth/logout",
    "/api/me",
    "/api/graph",
    "/api/standing",
    "/api/vouch",
    "/setup",
    "/setup/done",
):
    mcp.custom_route(_path, methods=["GET", "POST"])(_serve)

"""Regression tests for graceful streamable-HTTP shutdown (issue #3025)."""

import asyncio
from functools import partial
from unittest.mock import AsyncMock

import anyio
import pytest
from starlette.middleware import Middleware
from starlette.types import ASGIApp, Receive, Scope, Send

from fastmcp.server import FastMCP
from fastmcp.utilities.http import find_available_port
from fastmcp.utilities.tests import _wait_for_port


async def test_lifespan_terminates_active_transports_before_task_group_cancel():
    """Active streamable-HTTP transports must be terminated during lifespan
    shutdown so streaming responses end cleanly instead of being aborted by
    the session manager's task-group cancel.

    See PrefectHQ/fastmcp#3025: without graceful termination, Uvicorn logs
    "ASGI callable returned without completing response." on CTRL+C while a
    client holds an SSE GET stream open.
    """
    server = FastMCP(name="ShutdownTest")
    app = server.http_app(path="/mcp")

    fake_transport = AsyncMock()
    fake_transport.terminate = AsyncMock()

    async with app.router.lifespan_context(app):
        # The session manager is constructed inside the lifespan; once it has
        # started, register a fake active transport as if a client were
        # holding an SSE stream open.
        sm = None
        for route in app.router.routes:
            endpoint = getattr(route, "endpoint", None)
            sm = getattr(endpoint, "session_manager", None)
            if sm is not None:
                break
        assert sm is not None, "streamable-http session manager not initialised"
        sm._server_instances["fake-session"] = fake_transport

    fake_transport.terminate.assert_awaited_once()


async def test_cancelled_run_http_async_stops_listening():
    server = FastMCP(name="CancelTest")
    port = find_available_port()

    async with anyio.create_task_group() as tg:
        tg.start_soon(
            partial(
                server.run_http_async, host="127.0.0.1", port=port, show_banner=False
            )
        )
        await _wait_for_port("127.0.0.1", port)
        tg.cancel_scope.cancel()

    with pytest.raises(ConnectionRefusedError):
        await asyncio.open_connection("127.0.0.1", port)


class _HoldLifespanStartup:
    def __init__(self, app: ASGIApp, entered: anyio.Event) -> None:
        self.app = app
        self.entered = entered

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] == "lifespan":
            self.entered.set()
            await anyio.sleep_forever()
        await self.app(scope, receive, send)


async def test_cancelling_run_http_async_during_startup_preserves_cancellation():
    server = FastMCP(name="CancelDuringStartupTest")
    port = find_available_port()
    entered = anyio.Event()

    async with anyio.create_task_group() as tg:
        tg.start_soon(
            partial(
                server.run_http_async,
                host="127.0.0.1",
                port=port,
                show_banner=False,
                middleware=[Middleware(_HoldLifespanStartup, entered=entered)],
            )
        )
        await entered.wait()
        tg.cancel_scope.cancel()

    assert tg.cancel_scope.cancelled_caught

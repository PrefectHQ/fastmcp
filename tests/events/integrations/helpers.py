from collections.abc import AsyncGenerator, Callable
from contextlib import asynccontextmanager
from typing import Any

from fastmcp import Client, FastMCP
from fastmcp_events import EventsClientExtension, EventsExtension


def make_server(register: Callable[..., None], **kwargs: Any) -> FastMCP:
    mcp = FastMCP("test")
    events = EventsExtension()
    mcp.add_extension(events)
    register(events, **kwargs)
    return mcp


@asynccontextmanager
async def connect(mcp: FastMCP) -> AsyncGenerator[Client]:
    async with Client(mcp, extensions=[EventsClientExtension()]) as client:
        yield client

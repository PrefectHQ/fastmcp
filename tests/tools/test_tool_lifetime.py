"""Dropped servers must be collectable when a component closes over them.

Process-wide caches keyed on the user's callable used to pin that callable,
and the callable's closure pinned the server, for the life of the process.
"""

from __future__ import annotations

import gc
import weakref

from fastmcp import Client, FastMCP


class _ClosedOver:
    """A plain instance supports weak references; ``object()`` does not."""


def _collect() -> None:
    gc.collect()
    gc.collect()
    gc.collect()


def _registered_tool() -> weakref.ref[FastMCP]:
    mcp = FastMCP("server")

    @mcp.tool
    def name() -> str:
        return mcp.name

    return weakref.ref(mcp)


async def _called_tool() -> weakref.ref[FastMCP]:
    mcp = FastMCP("server")

    @mcp.tool
    def name() -> str:
        return mcp.name

    async with Client(mcp) as client:
        await client.call_tool("name", {})
    return weakref.ref(mcp)


async def _listed_tool() -> weakref.ref[FastMCP]:
    mcp = FastMCP("server")

    @mcp.tool
    def name() -> str:
        return mcp.name

    async with Client(mcp) as client:
        await client.list_tools()
    return weakref.ref(mcp)


async def _closed_over_object() -> weakref.ref[_ClosedOver]:
    mcp = FastMCP("server")
    payload = _ClosedOver()

    @mcp.tool
    def name() -> int:
        return id(payload)

    async with Client(mcp) as client:
        await client.call_tool("name", {})
    return weakref.ref(payload)


async def _rendered_prompt() -> weakref.ref[FastMCP]:
    mcp = FastMCP("server")

    @mcp.prompt
    def name() -> str:
        return mcp.name

    async with Client(mcp) as client:
        await client.get_prompt("name")
    return weakref.ref(mcp)


def test_server_freed_after_registration_only():
    """Registering a tool that closes over the server does not pin the server."""
    ref = _registered_tool()
    _collect()
    assert ref() is None


async def test_server_freed_after_call_tool():
    """Calling the tool does not pin the server after the server is dropped."""
    ref = await _called_tool()
    _collect()
    assert ref() is None


async def test_server_freed_after_list_tools():
    """Listing tools does not pin the server after the server is dropped."""
    ref = await _listed_tool()
    _collect()
    assert ref() is None


async def test_object_closed_over_by_tool_is_freed():
    """A value the tool closes over is collected with the tool, not process-wide."""
    ref = await _closed_over_object()
    _collect()
    assert ref() is None


async def test_prompt_closing_over_server_is_freed():
    """A prompt that closes over its server does not keep the server alive."""
    ref = await _rendered_prompt()
    _collect()
    assert ref() is None

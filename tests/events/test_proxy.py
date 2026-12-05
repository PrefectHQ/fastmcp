"""Events through a proxy: the backend's event types and polls reach the client."""

from __future__ import annotations

import pytest
from fastmcp_events._constants import NOT_FOUND
from mcp.shared.exceptions import MCPError
from pydantic import BaseModel

from fastmcp import Client, FastMCP
from fastmcp.server.providers.proxy import ProxyProvider
from fastmcp_events import (
    EventsClientExtension,
    EventsExtension,
    list_events,
    poll_events_mcp,
)


class BuildFinished(BaseModel):
    """A build finished."""

    repo: str
    status: str

    def for_subscription(self, repo: str | None = None) -> BuildFinished | None:
        return self if repo is None or self.repo == repo else None


def make_backend() -> tuple[FastMCP, EventsExtension]:
    backend = FastMCP("ci")
    events = EventsExtension(poll_interval_ms=10)
    backend.add_extension(events)
    events.event("build.finished")(BuildFinished)
    return backend, events


def make_proxy(backend: FastMCP) -> FastMCP:
    proxy = FastMCP("gateway")
    proxy.add_provider(
        ProxyProvider(
            lambda: Client(backend, extensions=[EventsClientExtension()]),
            events=True,
        )
    )
    return proxy


async def test_a_proxy_forwards_event_types_and_polls():
    backend, events = make_backend()
    async with Client(
        make_proxy(backend), extensions=[EventsClientExtension()]
    ) as client:
        listed = await list_events(client)
        assert [t.name for t in listed] == ["build.finished"]
        # The proxy forwards polls only, whatever the backend offers.
        assert listed[0].delivery == ["poll"]

        start = await poll_events_mcp(client, "build.finished")
        assert start.events == []

        await events.emit(BuildFinished(repo="a", status="ok"), event_id="1")
        await events.emit(BuildFinished(repo="b", status="ok"), event_id="2")

        # The backend applies the subscription arguments, so only repo a comes back.
        result = await poll_events_mcp(
            client, "build.finished", {"repo": "a"}, cursor=start.cursor
        )
        assert [e.event_id for e in result.events] == ["1"]
        assert result.events[0].data == {"repo": "a", "status": "ok"}


async def test_without_events_a_proxy_does_not_advertise_them():
    backend, _ = make_backend()
    proxy = FastMCP("gateway")
    proxy.add_provider(
        ProxyProvider(lambda: Client(backend, extensions=[EventsClientExtension()]))
    )
    async with Client(proxy, extensions=[EventsClientExtension()]) as client:
        with pytest.raises(RuntimeError, match="does not advertise"):
            await list_events(client)


async def test_a_backend_without_events_lists_none_and_rejects_polls():
    plain = FastMCP("plain")
    async with Client(
        make_proxy(plain), extensions=[EventsClientExtension()]
    ) as client:
        assert await list_events(client) == []
        with pytest.raises(MCPError) as error:
            await poll_events_mcp(client, "build.finished")
        assert error.value.error.code == NOT_FOUND

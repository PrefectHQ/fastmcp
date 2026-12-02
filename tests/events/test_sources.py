"""Outside streams piped in by sources, and filters declared as configuration."""

from __future__ import annotations

from typing import Literal

import anyio
import pytest
from mcp.shared.exceptions import MCPError
from mcp_types import INVALID_PARAMS
from pydantic import BaseModel, Field

from fastmcp import Client, FastMCP
from fastmcp_events import (
    EventFeed,
    EventsClientExtension,
    EventsExtension,
    list_events,
    poll_events_mcp,
    subscribe_events,
)
from fastmcp_events import source as source_module


class Commit(BaseModel):
    """A record was written."""

    did: str
    collection: str
    operation: Literal["create", "delete"] = "create"


class Mention(BaseModel):
    """An account was mentioned."""

    subject: str


def client(server: FastMCP) -> Client:
    return Client(server, extensions=[EventsClientExtension()])


@pytest.fixture(autouse=True)
def fast_restarts(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(source_module, "_FIRST_BACKOFF_S", 0.01)


async def wait_for(condition) -> None:
    with anyio.fail_after(3):
        while not condition():
            await anyio.sleep(0.01)


async def test_one_source_feeds_several_event_types_for_every_subscriber():
    server = FastMCP("network")
    events = EventsExtension()
    server.add_extension(events)
    events.event("commit", filters=["collection"])(Commit)
    events.event("mention")(Mention)
    upstream_send, upstream = anyio.create_memory_object_stream[dict](10)

    @events.source
    async def firehose(feed: EventFeed) -> None:
        async for message in upstream:
            await feed.emit(
                Commit(did=message["did"], collection=message["collection"]),
                event_id=message["id"],
                position=message["id"],
            )
            if message.get("mentions"):
                await feed.emit(Mention(subject=message["mentions"]))

    async with client(server) as c:
        posts = await poll_events_mcp(c, "commit", {"collection": "app.bsky.feed.post"})
        everything = await poll_events_mcp(c, "commit")
        mentions = await poll_events_mcp(c, "mention")
        await upstream_send.send(
            {"id": "1", "did": "did:a", "collection": "app.bsky.feed.post"}
        )
        await upstream_send.send(
            {
                "id": "2",
                "did": "did:b",
                "collection": "app.bsky.feed.like",
                "mentions": "did:a",
            }
        )
        await wait_for(lambda: events._log._positions.get("firehose") == "2")  # ty: ignore[missing-attribute]

        posts = await poll_events_mcp(
            c, "commit", {"collection": "app.bsky.feed.post"}, cursor=posts.cursor
        )
        everything = await poll_events_mcp(c, "commit", cursor=everything.cursor)
        mentions = await poll_events_mcp(c, "mention", cursor=mentions.cursor)
    assert [e.event_id for e in posts.events] == ["1"]
    assert [e.event_id for e in everything.events] == ["1", "2"]
    assert [e.data for e in mentions.events] == [{"subject": "did:a"}]


async def test_a_source_restarts_from_the_position_it_saved():
    server = FastMCP("network")
    events = EventsExtension()
    server.add_extension(events)
    events.event("commit")(Commit)
    started_from: list[str | None] = []

    @events.source
    async def flaky(feed: EventFeed) -> None:
        started_from.append(feed.position)
        if len(started_from) == 1:
            await feed.emit(Commit(did="did:a", collection="x"), position="10")
            raise ConnectionError("upstream hung up")
        await feed.save_position("11")
        await anyio.sleep_forever()

    async with client(server):
        await wait_for(lambda: len(started_from) == 2)
        assert await events._log.source_position("flaky") == "11"
    assert started_from == [None, "10"]


async def test_push_streams_receive_source_events_as_they_arrive():
    server = FastMCP("network")
    events = EventsExtension(poll_interval_ms=60_000)
    server.add_extension(events)
    events.event("commit", filters=["did"])(Commit)
    upstream_send, upstream = anyio.create_memory_object_stream[str](10)

    @events.source
    async def firehose(feed: EventFeed) -> None:
        async for did in upstream:
            await feed.emit(Commit(did=did, collection="x"), event_id=did)

    received: list[str] = []
    async with client(server) as c:
        subscription = subscribe_events(c, "commit", {"did": "did:b"}, delivery="push")

        async def consume() -> None:
            async for event in subscription:
                received.append(event.event_id)
                return

        with anyio.fail_after(3):
            async with anyio.create_task_group() as tg:
                tg.start_soon(consume)
                await wait_for(lambda: subscription.cursor is not None)
                await upstream_send.send("did:a")
                await upstream_send.send("did:b")
    assert received == ["did:b"]


async def test_sources_false_leaves_sources_to_run_sources():
    server = FastMCP("network")
    events = EventsExtension(sources=False)
    server.add_extension(events)
    events.event("commit")(Commit)
    runs = 0

    @events.source
    async def firehose(feed: EventFeed) -> None:
        nonlocal runs
        runs += 1
        await feed.emit(Commit(did="did:a", collection="x"), event_id="1")
        await anyio.sleep_forever()

    async with client(server) as c:
        start = await poll_events_mcp(c, "commit")
        await anyio.sleep(0.05)
        assert runs == 0
        async with anyio.create_task_group() as tg:
            tg.start_soon(events.run_sources)
            await wait_for(lambda: runs == 1)
            tg.cancel_scope.cancel()
        later = await poll_events_mcp(c, "commit", cursor=start.cursor)
    assert [e.event_id for e in later.events] == ["1"]


def test_a_source_must_be_an_async_function():
    events = EventsExtension()

    def blocking(feed: EventFeed) -> None: ...

    with pytest.raises(TypeError, match="async"):
        events.source(blocking)  # ty: ignore[invalid-argument-type]


class Alert(BaseModel):
    """An alert fired."""

    service: str
    severity: Literal["low", "high"] = Field(alias="level")
    message: str | None = None

    def for_subscription(self, include_message: bool = True) -> Alert:
        return self if include_message else self.model_copy(update={"message": None})


def alerts_server() -> tuple[FastMCP, EventsExtension]:
    server = FastMCP("alerts")
    events = EventsExtension()
    server.add_extension(events)
    events.event("alert", filters=["service", "severity"])(Alert)
    return server, events


async def test_filters_are_optional_arguments_listed_as_configuration():
    server, _ = alerts_server()
    async with client(server) as c:
        [event_type] = await list_events(c)
    assert event_type.input_schema is not None
    assert set(event_type.input_schema["properties"]) == {
        "service",
        "severity",
        "include_message",
    }
    assert not event_type.input_schema.get("required")
    assert event_type.meta == {
        "fastmcp": {"filters": {"service": "service", "severity": "level"}}
    }


async def test_filters_match_by_equality_before_for_subscription():
    server, events = alerts_server()
    async with client(server) as c:
        args = {"service": "api", "severity": "high", "include_message": False}
        start = await poll_events_mcp(c, "alert", args)
        await events.emit(Alert(service="api", level="low", message="m"), event_id="1")
        await events.emit(Alert(service="web", level="high", message="m"), event_id="2")
        await events.emit(Alert(service="api", level="high", message="m"), event_id="3")
        result = await poll_events_mcp(c, "alert", args, cursor=start.cursor)
    assert [(e.event_id, e.data["message"]) for e in result.events] == [("3", None)]


async def test_a_filter_argument_of_the_wrong_type_is_rejected():
    server, _ = alerts_server()
    async with client(server) as c:
        with pytest.raises(MCPError) as caught:
            await poll_events_mcp(c, "alert", {"severity": "urgent"})
    assert caught.value.error.code == INVALID_PARAMS


def test_a_filter_must_name_a_field():
    events = EventsExtension()
    with pytest.raises(ValueError, match="not a field"):
        events.event("alert", filters=["region"])(Alert)


def test_a_filter_may_not_share_a_name_with_for_subscription():
    class Clash(BaseModel):
        service: str

        def for_subscription(self, service: str | None = None) -> Clash:
            return self

    events = EventsExtension()
    with pytest.raises(ValueError, match="already filters"):
        events.event("clash", filters=["service"])(Clash)


async def test_a_log_that_fails_to_give_a_position_is_retried():
    server = FastMCP("network")
    events = EventsExtension()
    server.add_extension(events)
    events.event("commit")(Commit)
    log = events._log
    real = log.source_position
    calls = 0

    async def flaky_position(source: str) -> str | None:
        nonlocal calls
        calls += 1
        if calls == 1:
            raise ConnectionError("redis is down")
        return await real(source)

    log.source_position = flaky_position
    started = anyio.Event()

    @events.source
    async def firehose(feed: EventFeed) -> None:
        started.set()
        await anyio.sleep_forever()

    async with client(server):
        with anyio.fail_after(3):
            await started.wait()
    assert calls == 2

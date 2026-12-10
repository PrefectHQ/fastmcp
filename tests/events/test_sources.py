"""Outside streams logged by sources the extension runs."""

from __future__ import annotations

from contextlib import AsyncExitStack
from typing import Literal

import anyio
import pytest
from fastmcp_events.log import InMemoryEventLog
from pydantic import BaseModel

from fastmcp import Client, FastMCP
from fastmcp_events import (
    EventFeed,
    EventsClientExtension,
    EventsExtension,
    poll_events_mcp,
    subscribe_events,
)
from fastmcp_events import source as source_module


class Commit(BaseModel):
    """A record was written."""

    did: str
    collection: str
    operation: Literal["create", "delete"] = "create"

    def for_subscription(
        self, collection: str | None = None, did: str | None = None
    ) -> Commit | None:
        if collection is not None and self.collection != collection:
            return None
        if did is not None and self.did != did:
            return None
        return self


class Mention(BaseModel):
    """An account was mentioned."""

    subject: str


def client(server: FastMCP) -> Client:
    return Client(server, extensions=[EventsClientExtension()])


@pytest.fixture(autouse=True)
def fast_restarts(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(source_module, "_FIRST_BACKOFF_S", 0.01)
    monkeypatch.setattr(source_module, "_LEASE_S", 0.15)


async def wait_for(condition) -> None:
    with anyio.fail_after(3):
        while not condition():
            await anyio.sleep(0.01)


async def test_one_source_feeds_several_event_types_for_every_subscriber():
    server = FastMCP("network")
    events = EventsExtension()
    server.add_extension(events)
    events.event("commit")(Commit)
    events.event("mention")(Mention)
    upstream_send, upstream = anyio.create_memory_object_stream[dict](10)

    @events.source
    async def firehose(feed: EventFeed) -> None:
        async for message in upstream:
            commit = Commit(did=message["did"], collection=message["collection"])
            await events.emit(commit, event_id=message["id"])
            if message.get("mentions"):
                await events.emit(Mention(subject=message["mentions"]))
            await feed.save_position(message["id"])

    async with client(server) as c:
        posts = await poll_events_mcp(c, "commit", {"collection": "sh.tangled.repo"})
        everything = await poll_events_mcp(c, "commit")
        mentions = await poll_events_mcp(c, "mention")
        await upstream_send.send(
            {"id": "1", "did": "did:a", "collection": "sh.tangled.repo"}
        )
        await upstream_send.send(
            {
                "id": "2",
                "did": "did:b",
                "collection": "sh.tangled.feed.star",
                "mentions": "did:a",
            }
        )
        await wait_for(lambda: events._log._positions.get("firehose") == "2")  # ty: ignore[missing-attribute]

        posts = await poll_events_mcp(
            c, "commit", {"collection": "sh.tangled.repo"}, cursor=posts.cursor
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
            await events.emit(Commit(did="did:a", collection="x"))
            await feed.save_position("10")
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
    events.event("commit")(Commit)
    upstream_send, upstream = anyio.create_memory_object_stream[str](10)

    @events.source
    async def firehose(feed: EventFeed) -> None:
        async for did in upstream:
            await events.emit(Commit(did=did, collection="x"), event_id=did)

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
        await events.emit(Commit(did="did:a", collection="x"), event_id="1")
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


async def test_replicas_sharing_a_log_run_each_source_once():
    log = InMemoryEventLog()
    runs: list[str] = []
    servers = []
    for replica in ("a", "b"):
        server = FastMCP(replica)
        events = EventsExtension(log=log)
        server.add_extension(events)
        events.event("commit")(Commit)

        async def firehose(feed: EventFeed, replica: str = replica) -> None:
            runs.append(replica)
            await anyio.sleep_forever()

        firehose.__name__ = "firehose"
        events.source(firehose)
        servers.append(server)

    async with client(servers[0]), client(servers[1]):
        await wait_for(lambda: len(runs) == 1)
        await anyio.sleep(0.5)
        assert len(runs) == 1


async def test_another_replica_takes_over_when_the_holder_goes_away():
    log = InMemoryEventLog()
    runs: list[str] = []

    def make(replica: str) -> FastMCP:
        server = FastMCP(replica)
        events = EventsExtension(log=log)
        server.add_extension(events)
        events.event("commit")(Commit)

        async def firehose(feed: EventFeed) -> None:
            runs.append(replica)
            await anyio.sleep_forever()

        events.source(firehose)
        return server

    first, second = make("a"), make("b")
    async with AsyncExitStack() as stack:
        first_client = await stack.enter_async_context(client(first))
        await wait_for(lambda: runs == ["a"])
        await stack.enter_async_context(client(second))
        await anyio.sleep(0.3)
        assert runs == ["a"]
        await first_client.__aexit__(None, None, None)
        await wait_for(lambda: runs == ["a", "b"])


async def test_a_source_stops_when_its_lease_is_lost():
    server = FastMCP("network")
    log = InMemoryEventLog()
    events = EventsExtension(log=log)
    server.add_extension(events)
    events.event("commit")(Commit)
    stopped = anyio.Event()
    running = anyio.Event()

    @events.source
    async def firehose(feed: EventFeed) -> None:
        running.set()
        try:
            await anyio.sleep_forever()
        finally:
            stopped.set()

    async with client(server):
        with anyio.fail_after(3):
            await running.wait()
            # Another process takes the lease, say after a long pause here.
            log._leases["firehose"] = ("someone-else", float("inf"))
            await stopped.wait()


async def test_a_source_stops_when_its_lease_renewal_hangs():
    server = FastMCP("network")
    log = InMemoryEventLog()
    events = EventsExtension(log=log)
    server.add_extension(events)
    events.event("commit")(Commit)
    real = log.hold_source
    calls = 0

    async def hangs_on_renewal(source: str, holder: str, ttl: float) -> bool:
        nonlocal calls
        calls += 1
        if calls == 2:
            await anyio.sleep_forever()
        return await real(source, holder, ttl)

    log.hold_source = hangs_on_renewal
    running = anyio.Event()
    stopped = anyio.Event()

    @events.source
    async def firehose(feed: EventFeed) -> None:
        running.set()
        try:
            await anyio.sleep_forever()
        finally:
            stopped.set()

    async with client(server):
        with anyio.fail_after(3):
            await running.wait()
            started = anyio.current_time()
            await stopped.wait()
        # Stopped by the lease's own expiry, not left running past it.
        assert anyio.current_time() - started <= source_module._LEASE_S + 0.05


async def test_a_slow_lease_answer_does_not_let_two_replicas_run_a_source(
    monkeypatch: pytest.MonkeyPatch,
):
    # Both replicas share one event loop, so a stall between the slow answer
    # and the lease lapsing lets the second take the lease before the first
    # renews. Starting a server and client per replica caused such stalls on
    # CI, so run the supervisors directly, with a longer lease for slack.
    monkeypatch.setattr(source_module, "_LEASE_S", 0.3)
    log = InMemoryEventLog()
    real = log.hold_source
    running: set[str] = set()
    overlapped = False
    slow = True

    async def slow_first_answer(source: str, holder: str, ttl: float) -> bool:
        nonlocal slow
        held = await real(source, holder, ttl)
        if held and slow:
            # Granted, but the answer arrives with most of the lease used up:
            # past the point where a renewal timed from the answer, rather
            # than from the request, would come after the lease lapsed.
            slow = False
            await anyio.sleep(ttl * 0.8)
        return held

    log.hold_source = slow_first_answer

    def firehose(replica: str):
        async def run(feed: EventFeed) -> None:
            nonlocal overlapped
            overlapped = overlapped or bool(running)
            running.add(replica)
            try:
                await anyio.sleep_forever()
            finally:
                running.discard(replica)

        return run

    async with anyio.create_task_group() as tg:
        for replica in ("a", "b"):
            extension = EventsExtension(log=log)
            tg.start_soon(
                source_module.supervise, extension, "firehose", firehose(replica)
            )
        await anyio.sleep(source_module._LEASE_S * 4)
        tg.cancel_scope.cancel()
    assert not overlapped


def test_sources_and_log_default_from_the_environment(
    monkeypatch: pytest.MonkeyPatch,
):
    from fastmcp_events.log import InMemoryEventLog
    from fastmcp_events.redis_log import RedisEventLog

    monkeypatch.delenv("FASTMCP_EVENTS_REDIS_URL", raising=False)
    monkeypatch.delenv("FASTMCP_EVENTS_SOURCES", raising=False)
    monkeypatch.delenv("FASTMCP_EVENTS_PUSH", raising=False)
    events = EventsExtension()
    assert isinstance(events._log, InMemoryEventLog)
    assert events._run_sources is True
    assert events._push is True

    monkeypatch.setenv("FASTMCP_EVENTS_PUSH", "0")
    assert EventsExtension()._push is False
    assert EventsExtension(push=True)._push is True

    monkeypatch.setenv("FASTMCP_EVENTS_REDIS_URL", "memory://env-log")
    monkeypatch.setenv("FASTMCP_EVENTS_SOURCES", "false")
    events = EventsExtension()
    assert isinstance(events._log, RedisEventLog)
    assert events._log.url == "memory://env-log"
    assert events._log.name == "fastmcp-events"
    monkeypatch.setenv("FASTMCP_EVENTS_REDIS_NAME", "org-1:forge-events")
    events = EventsExtension()
    assert isinstance(events._log, RedisEventLog)
    assert events._log.name == "org-1:forge-events"
    assert events._run_sources is False

    # Arguments win over the environment.
    log = InMemoryEventLog()
    events = EventsExtension(log=log, sources=True)
    assert events._log is log
    assert events._run_sources is True

"""Emitted events kept in Redis, shared by every server on the same log."""

from __future__ import annotations

import uuid

import anyio
import pytest
from fastmcp_events.extension import Event
from pydantic import BaseModel

from fastmcp import Client, FastMCP
from fastmcp_events import (
    EventsClientExtension,
    EventsExtension,
    poll_events_mcp,
    subscribe_events,
)

pytest.importorskip("docket")

from fastmcp_events.redis_log import RedisEventLog, _rows  # noqa: E402


class AlertFired(BaseModel):
    """An alert fired."""

    project: str

    def for_subscription(self, project: str | None = None) -> AlertFired | None:
        return self if project is None or self.project == project else None


@pytest.fixture
def url() -> str:
    # Each test gets its own in-memory Redis, shared by the servers it builds.
    return f"memory://{uuid.uuid4().hex}"


def make_server(url: str, **extension_kwargs) -> tuple[FastMCP, EventsExtension]:
    server = FastMCP("alerts")
    events = EventsExtension(log=RedisEventLog(url), **extension_kwargs)
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    return server, events


def client(server: FastMCP) -> Client:
    return Client(server, extensions=[EventsClientExtension()])


async def test_poll_reads_what_was_emitted(url: str):
    server, events = make_server(url)
    async with client(server) as c:
        start = await poll_events_mcp(c, "alert.fired", {"project": "api"})
        await events.emit(AlertFired(project="api"), event_id="a1")
        await events.emit(AlertFired(project="web"), event_id="w1")
        await events.emit(AlertFired(project="api"), event_id="a2")
        api = await poll_events_mcp(
            c, "alert.fired", {"project": "api"}, cursor=start.cursor
        )
        again = await poll_events_mcp(c, "alert.fired", cursor=api.cursor)
    assert [e.event_id for e in api.events] == ["a1", "a2"]
    assert api.events[0].data == {"project": "api"}
    assert not api.truncated
    assert again.events == []


async def test_a_cursor_from_one_server_works_on_another(url: str):
    first, first_events = make_server(url)
    second, _ = make_server(url)
    async with client(first) as c:
        start = await poll_events_mcp(c, "alert.fired")
        await first_events.emit(AlertFired(project="api"), event_id="a1")
    async with client(second) as c:
        result = await poll_events_mcp(c, "alert.fired", cursor=start.cursor)
    assert [e.event_id for e in result.events] == ["a1"]
    assert not result.truncated


async def test_max_events_pages_through_the_log(url: str):
    server, events = make_server(url)
    async with client(server) as c:
        start = await poll_events_mcp(c, "alert.fired")
        for n in range(5):
            await events.emit(AlertFired(project="api"), event_id=str(n))
        page = await poll_events_mcp(
            c, "alert.fired", cursor=start.cursor, max_events=2
        )
        rest = await poll_events_mcp(c, "alert.fired", cursor=page.cursor)
    assert [e.event_id for e in page.events] == ["0", "1"]
    assert page.has_more
    assert [e.event_id for e in rest.events] == ["2", "3", "4"]


async def test_a_cursor_from_another_log_replays_it_as_a_gap(url: str):
    server, events = make_server(url)
    async with client(server) as c:
        await events.emit(AlertFired(project="api"), event_id="a1")
        result = await poll_events_mcp(c, "alert.fired", cursor="0123456789ab-41")
    assert result.truncated
    assert [e.event_id for e in result.events] == ["a1"]


async def test_push_wakes_on_an_emit_from_another_server(url: str):
    server, _ = make_server(url, poll_interval_ms=60_000)
    _, other_events = make_server(url)
    received = []
    async with client(server) as c:
        subscription = subscribe_events(
            c, "alert.fired", {"project": "api"}, delivery="push"
        )

        async def consume():
            async for event in subscription:
                received.append(event.event_id)
                return

        with anyio.fail_after(3):
            async with anyio.create_task_group() as tg:
                tg.start_soon(consume)
                while subscription.cursor is None:
                    await anyio.sleep(0.01)
                # The other server never started, so open its log by hand.
                async with other_events._log.lifespan():
                    await other_events.emit(AlertFired(project="api"), event_id="a1")
    assert received == ["a1"]


def test_a_log_needs_a_url_or_a_docket():
    with pytest.raises(ValueError, match="exactly one"):
        RedisEventLog()


async def test_a_source_position_outlives_the_server(url: str):
    log = RedisEventLog(url)
    async with log.lifespan():
        assert await log.source_position("firehose") is None
        await log.save_source_position("firehose", "1764700000000000")
    log = RedisEventLog(url)
    async with log.lifespan():
        assert await log.source_position("firehose") == "1764700000000000"


async def test_one_replica_at_a_time_holds_a_source(url: str):
    first_log, second_log = RedisEventLog(url), RedisEventLog(url)
    async with first_log.lifespan(), second_log.lifespan():
        assert await first_log.hold_source("firehose", "a", ttl=60)
        assert not await second_log.hold_source("firehose", "b", ttl=60)
        assert await first_log.hold_source("firehose", "a", ttl=0.05)
        await anyio.sleep(0.1)
        assert await second_log.hold_source("firehose", "b", ttl=60)
        assert not await first_log.hold_source("firehose", "a", ttl=60)


ENTRIES = [(b"1-0", {b"event": b"{}"}), (b"2-0", {b"event": b"{}"})]


@pytest.mark.parametrize(
    "response",
    [
        pytest.param([(b"events", ENTRIES)], id="resp2"),
        pytest.param({b"events": [ENTRIES]}, id="resp3"),
        pytest.param({b"events": ENTRIES}, id="resp3-unwrapped"),
    ],
)
def test_xread_replies_are_read_in_every_protocol_shape(response):
    assert _rows(response) == ENTRIES


@pytest.mark.parametrize("response", [None, [], {}])
def test_an_empty_xread_reply_has_no_rows(response):
    assert _rows(response) == []


async def test_wait_falls_back_to_stream_start_for_non_stream_id_cursor_when_empty(
    url: str,
):
    log = RedisEventLog(url)
    async with log.lifespan():
        assert await log.wait("stream", "inmemory-epoch-1", timeout=0.05) is False


async def test_wait_falls_back_to_stream_start_for_non_stream_id_cursor_with_event(
    url: str,
):
    log = RedisEventLog(url)
    async with log.lifespan():
        await log.append("stream", Event(data={"ok": True}, event_id="e1"))
        assert await log.wait("stream", "inmemory-epoch-1", timeout=0.05) is True


async def test_wait_with_none_cursor_waits_only_for_new_events(url: str):
    log = RedisEventLog(url)
    async with log.lifespan():
        await log.append("stream", Event(data={"ok": True}, event_id="e1"))
        assert await log.wait("stream", None, timeout=0.05) is False

        woken = False

        async def waiter():
            nonlocal woken
            woken = await log.wait("stream", None, timeout=2.0)

        with anyio.fail_after(3):
            async with anyio.create_task_group() as tg:
                tg.start_soon(waiter)
                await anyio.sleep(0.05)
                await log.append("stream", Event(data={"ok": True}, event_id="e2"))
        assert woken is True

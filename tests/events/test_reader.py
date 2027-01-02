"""Event types declared as a model and read from an upstream with `events.reader`."""

from __future__ import annotations

from datetime import UTC, date, datetime, timedelta
from typing import Literal

import anyio
import pytest
from mcp.shared.exceptions import MCPError
from mcp_types import INVALID_PARAMS
from pydantic import BaseModel, ConfigDict

from fastmcp import Client, FastMCP
from fastmcp_events import (
    Event,
    EventBatch,
    EventPoll,
    EventsClientExtension,
    EventsExtension,
    ListEventsResult,
    list_events,
    poll_events_mcp,
    subscribe_events,
)


class EmailReceived(BaseModel):
    """A message arrived in the mailbox."""

    message_id: str
    sender: str | None

    def for_subscription(
        self, sender: str | None = None, redact: bool = False
    ) -> EmailReceived | None:
        if sender is not None and self.sender != sender:
            return None
        if redact:
            return self.model_copy(update={"sender": None})
        return self


def make_server(
    mailbox: list[EmailReceived], **extension_kwargs
) -> tuple[FastMCP, EventsExtension, list[EventPoll]]:
    server = FastMCP("mail")
    events = EventsExtension(**extension_kwargs)
    server.add_extension(events)
    events.event("email.received")(EmailReceived)
    polls: list[EventPoll] = []

    @events.reader(EmailReceived)
    async def read_mailbox(poll: EventPoll) -> EventBatch:
        polls.append(poll)
        if poll.cursor is None:
            return EventBatch(cursor=str(len(mailbox)))
        new = mailbox[int(poll.cursor) :]
        return EventBatch(
            events=[Event(data=m.model_dump(), event_id=m.message_id) for m in new],
            cursor=str(len(mailbox)),
        )

    return server, events, polls


def client(server: FastMCP) -> Client:
    return Client(server, extensions=[EventsClientExtension()])


async def test_the_model_declares_a_read_event_type():
    server, _, _ = make_server([])
    async with client(server) as c:
        [event_type] = await list_events(c)
    assert event_type.name == "email.received"
    assert set(event_type.input_schema["properties"]) == {"sender", "redact"}


async def test_strict_reader_validates_python_dates_before_the_hook():
    server = FastMCP("dates")
    events = EventsExtension()
    server.add_extension(events)

    @events.event("day")
    class Day(BaseModel):
        model_config = ConfigDict(strict=True)
        day: date

        def for_subscription(self) -> Day:
            return self

    data: dict[str, object] = {"day": date(2026, 12, 14)}

    @events.reader(Day)
    async def read_day(poll: EventPoll) -> EventBatch:
        return EventBatch(events=[Event(data=data)], cursor="1")

    async with client(server) as c:
        result = await poll_events_mcp(c, "day", cursor="0")
        assert [e.data for e in result.events] == [{"day": "2026-12-14"}]

        data["day"] = "2026-12-14"
        with pytest.raises(MCPError) as caught:
            await poll_events_mcp(c, "day", cursor="0")
        assert caught.value.error.code == INVALID_PARAMS


async def test_the_reader_reads_and_for_subscription_shapes():
    mailbox: list[EmailReceived] = []
    server, _, polls = make_server(mailbox)
    async with client(server) as c:
        start = await poll_events_mcp(c, "email.received", {"sender": "a@x.io"})
        mailbox.append(EmailReceived(message_id="m1", sender="a@x.io"))
        mailbox.append(EmailReceived(message_id="m2", sender="b@x.io"))
        from_a = await poll_events_mcp(
            c, "email.received", {"sender": "a@x.io"}, cursor=start.cursor
        )
        redacted = await poll_events_mcp(
            c, "email.received", {"redact": True}, cursor=start.cursor
        )
    assert [e.event_id for e in from_a.events] == ["m1"]
    assert from_a.cursor == "2"
    assert [e.data["sender"] for e in redacted.events] == [None, None]
    # The reader sees the validated arguments, to narrow its query.
    assert polls[1].arguments == {"sender": "a@x.io", "redact": False}


async def test_a_read_event_that_does_not_fit_the_model_fails_the_poll():
    mailbox: list[EmailReceived] = []
    server, events, _ = make_server(mailbox)
    async with client(server) as c:
        start = await poll_events_mcp(c, "email.received")
        mailbox.append(EmailReceived.model_construct(message_id="m1"))
        with pytest.raises(MCPError):
            await poll_events_mcp(c, "email.received", cursor=start.cursor)


async def test_push_reads_on_the_interval():
    mailbox: list[EmailReceived] = []
    server, _, polls = make_server(mailbox, poll_interval_ms=50)
    received = []
    async with client(server) as c:
        subscription = subscribe_events(
            c, "email.received", cursor="0", max_age_ms=300_000, delivery="push"
        )

        async def consume():
            async for event in subscription:
                received.append(event.event_id)
                return

        with anyio.fail_after(3):
            async with anyio.create_task_group() as tg:
                tg.start_soon(consume)
                while not polls:
                    await anyio.sleep(0.01)
                mailbox.append(EmailReceived(message_id="m1", sender="a@x.io"))
    assert received == ["m1"]
    assert len(polls) >= 2
    assert polls[0].max_age_ms == 300_000
    assert all(poll.max_age_ms is None for poll in polls[1:])


@pytest.mark.parametrize("delivery", ["poll", "push"])
@pytest.mark.parametrize("max_age_ms", [None, 300_000])
async def test_reader_applies_max_age_across_backlog_pages(
    delivery: Literal["poll", "push"], max_age_ms: int | None
) -> None:
    server = FastMCP("mail")
    events = EventsExtension(poll_interval_ms=10)
    server.add_extension(events)
    events.event("email.received")(EmailReceived)
    now = datetime.now(UTC)
    timestamps = [now - timedelta(days=7), now - timedelta(days=6), now]

    @events.reader(EmailReceived)
    async def read_mailbox(poll: EventPoll) -> EventBatch:
        position = int(poll.cursor or "0")
        if position >= len(timestamps):
            return EventBatch(cursor=str(position))
        timestamp = timestamps[position]
        too_old = poll.max_age_ms is not None and timestamp < now - timedelta(
            milliseconds=poll.max_age_ms
        )
        message = EmailReceived(message_id=str(position), sender=None)
        return EventBatch(
            events=[]
            if too_old
            else [Event(data=message.model_dump(), event_id=message.message_id)],
            cursor=str(position + 1),
            has_more=position + 1 < len(timestamps),
            truncated=too_old,
        )

    received: list[str] = []
    async with client(server) as c:
        subscription = subscribe_events(
            c, "email.received", cursor="0", max_age_ms=max_age_ms, delivery=delivery
        )
        with anyio.fail_after(3):
            async for event in subscription:
                received.append(event.event_id)
                if event.event_id == "2":
                    break

    assert received == (["0", "1", "2"] if max_age_ms is None else ["2"])
    assert subscription.truncated is (max_age_ms is not None)


def test_a_read_type_is_not_emitted_into():
    _, events, _ = make_server([])
    with pytest.raises(ValueError, match="read from an upstream"):
        anyio.run(lambda: events.emit(EmailReceived(message_id="m1", sender=None)))


def test_a_reader_needs_a_registered_model():
    events = EventsExtension()
    with pytest.raises(ValueError, match="not a registered event model"):
        events.reader(EmailReceived)


def test_a_type_has_one_reader():
    _, events, _ = make_server([])
    with pytest.raises(ValueError, match="already has a reader"):

        @events.reader(EmailReceived)
        def again(poll: EventPoll) -> EventBatch:
            return EventBatch()


def test_listing_without_an_input_schema_is_accepted() -> None:
    """fastmcp-events 4.2.10 omits `inputSchema` for events with no parameters."""
    listing = {
        "events": [
            {"name": "deploy.finished", "delivery": ["poll"], "payloadSchema": {}}
        ],
    }

    [event_type] = ListEventsResult.model_validate(listing).events

    assert event_type.input_schema == {}

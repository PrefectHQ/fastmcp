"""`validate_subscription`, and the names of the two subscription hooks."""

from __future__ import annotations

from typing import Any

import anyio
import pytest
from fastmcp_events._constants import FORBIDDEN
from mcp.shared.exceptions import MCPError
from mcp_types import INVALID_PARAMS
from pydantic import BaseModel

from fastmcp import Client, FastMCP
from fastmcp.exceptions import FastMCPDeprecationWarning
from fastmcp_events import (
    EventBatch,
    EventPoll,
    EventsClientExtension,
    EventsExtension,
    poll_events_mcp,
    subscribe_events,
)


class ClockFired(BaseModel):
    """A clock went off."""

    clock: str

    @classmethod
    def validate_subscription(cls, clocks: list[str] | None, all: bool) -> None:
        if not clocks and not all:
            raise ValueError("List clocks by name, or set all=true.")
        if clocks == ["private"]:
            raise MCPError(FORBIDDEN, "That clock is private.")

    def filter_event(
        self, clocks: list[str] | None = None, all: bool = False
    ) -> ClockFired | None:
        return self if all or self.clock in (clocks or []) else None


class InheritingClockFired(ClockFired):
    """Another clock went off."""


def make_server(
    model: type[BaseModel] = ClockFired,
) -> tuple[FastMCP, EventsExtension]:
    server = FastMCP("clocks")
    events = EventsExtension()
    server.add_extension(events)
    events.event("clock.fired")(model)
    return server, events


def client(server: FastMCP) -> Client:
    return Client(server, extensions=[EventsClientExtension()])


@pytest.mark.parametrize("model", [ClockFired, InheritingClockFired])
@pytest.mark.parametrize("arguments", [None, {}, {"clocks": []}, {"all": False}])
async def test_a_poll_is_refused_with_the_message(
    model: type[BaseModel], arguments: dict[str, Any] | None
):
    server, _ = make_server(model)
    async with client(server) as c:
        with pytest.raises(MCPError) as caught:
            await poll_events_mcp(c, "clock.fired", arguments)
    assert caught.value.error.code == INVALID_PARAMS
    assert caught.value.error.message == (
        "Invalid arguments for clock.fired: List clocks by name, or set all=true."
    )


async def test_accepted_subscriptions_receive_events():
    server, events = make_server()
    async with client(server) as c:
        start = await poll_events_mcp(c, "clock.fired", {"all": True})
        await events.emit(ClockFired(clock="standup"), event_id="s1")
        await events.emit(ClockFired(clock="lunch"), event_id="l1")
        everything = await poll_events_mcp(
            c, "clock.fired", {"all": True}, cursor=start.cursor
        )
        named = await poll_events_mcp(
            c, "clock.fired", {"clocks": ["lunch"]}, cursor=start.cursor
        )
    assert [e.event_id for e in everything.events] == ["s1", "l1"]
    assert [e.event_id for e in named.events] == ["l1"]


async def test_a_push_stream_is_refused_before_it_opens():
    server, _ = make_server()
    async with client(server) as c:
        subscription = subscribe_events(c, "clock.fired", delivery="push")
        with anyio.fail_after(3):
            with pytest.raises(MCPError) as caught:
                async for _ in subscription:
                    pass
    assert caught.value.error.code == INVALID_PARAMS
    assert subscription.cursor is None


async def test_an_mcp_error_keeps_its_own_code():
    server, _ = make_server()
    async with client(server) as c:
        with pytest.raises(MCPError) as caught:
            await poll_events_mcp(c, "clock.fired", {"clocks": ["private"]})
    assert caught.value.error.code == FORBIDDEN
    assert caught.value.error.message == "That clock is private."


async def test_a_reader_is_not_called_for_a_refused_subscription():
    server, events = make_server()
    polls: list[dict[str, Any]] = []

    @events.reader(ClockFired)
    def read(poll: EventPoll) -> EventBatch:
        polls.append(poll.arguments)
        return EventBatch(cursor="0")

    async with client(server) as c:
        with pytest.raises(MCPError):
            await poll_events_mcp(c, "clock.fired")
        await poll_events_mcp(c, "clock.fired", {"all": True})
    assert polls == [{"clocks": None, "all": True}]


class InstanceMethod(ClockFired):
    def validate_subscription(self, clocks: list[str] | None, all: bool) -> None: ...


class AsyncValidator(ClockFired):
    @classmethod
    async def validate_subscription(
        cls, clocks: list[str] | None, all: bool
    ) -> None: ...  # ty: ignore[incompatible-method-override]


class MissingArgument(ClockFired):
    @classmethod
    def validate_subscription(cls, clocks: list[str] | None) -> None: ...  # ty: ignore[incompatible-method-override]


class NoArguments(BaseModel):
    clock: str

    @classmethod
    def validate_subscription(cls) -> None: ...


@pytest.mark.parametrize(
    ("model", "message"),
    [
        (InstanceMethod, "must be a class method or static method"),
        (AsyncValidator, "must not be async"),
        (MissingArgument, "must accept every filter_event argument.*'all'"),
        (NoArguments, "needs a filter_event that declares arguments"),
    ],
)
def test_a_validator_that_cannot_run_is_refused_at_registration(
    model: type[BaseModel], message: str
):
    with pytest.raises(TypeError, match=message):
        make_server(model)


async def test_the_old_name_of_filter_event_still_works():
    class LunchOnly(BaseModel):
        clock: str

        @classmethod
        def validate_subscription(cls, clocks: list[str]) -> None:
            if not clocks:
                raise ValueError("List clocks by name.")

        def for_subscription(self, clocks: list[str]) -> LunchOnly | None:
            return self if self.clock in clocks else None

    with pytest.warns(
        FastMCPDeprecationWarning, match="rename it to filter_event"
    ) as w:
        server, events = make_server(LunchOnly)
    assert w[0].filename == __file__
    async with client(server) as c:
        start = await poll_events_mcp(c, "clock.fired", {"clocks": ["lunch"]})
        await events.emit(LunchOnly(clock="standup"), event_id="s1")
        await events.emit(LunchOnly(clock="lunch"), event_id="l1")
        result = await poll_events_mcp(
            c, "clock.fired", {"clocks": ["lunch"]}, cursor=start.cursor
        )
        with pytest.raises(MCPError, match="List clocks by name"):
            await poll_events_mcp(c, "clock.fired", {"clocks": []})
    assert [e.event_id for e in result.events] == ["l1"]


def test_a_model_cannot_use_both_names():
    class Both(ClockFired):
        def for_subscription(self) -> Both:
            return self

    with pytest.raises(TypeError, match="keep only filter_event"):
        make_server(Both)

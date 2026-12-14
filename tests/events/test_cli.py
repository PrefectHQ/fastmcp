from __future__ import annotations

import json
from typing import Any, Literal
from unittest.mock import patch

import anyio
import pytest
from fastmcp_events._constants import FORBIDDEN
from fastmcp_events.cli import _describe, list_events_command, watch_command
from fastmcp_events.models import EventType
from mcp.shared.exceptions import MCPError
from pydantic import BaseModel

from fastmcp import Client, FastMCP
from fastmcp.cli import client as client_module
from fastmcp_events import (
    Event,
    EventBatch,
    EventPoll,
    EventsClientExtension,
    EventsExtension,
)


class AlertFired(BaseModel):
    """An alert fired"""

    key: str
    level: int

    def for_subscription(self, min_level: int = 0) -> AlertFired | None:
        return self if self.level >= min_level else None


def make_server(
    log: list[dict[str, Any]], subscribed: anyio.Event | None = None
) -> FastMCP:
    server = FastMCP("alerts")
    events = EventsExtension(poll_interval_ms=10)
    server.add_extension(events)

    events.event("alert.fired")(AlertFired)

    @events.reader(AlertFired)
    def read_alerts(poll: EventPoll) -> EventBatch:
        if poll.cursor is None:
            if subscribed is not None:
                subscribed.set()
            return EventBatch(cursor=str(len(log)))
        fired = [
            Event(data=entry, event_id=entry["key"])
            for entry in log[int(poll.cursor) :]
        ]
        return EventBatch(events=fired, cursor=str(len(log)))

    return server


def patch_client(server: FastMCP):
    def fake_build_client(resolved: Any, *, events: bool = False, **_: Any) -> Client:
        return Client(server, extensions=[EventsClientExtension()] if events else None)

    return (
        patch.object(client_module, "resolve_server_spec", return_value="fake"),
        patch.object(client_module, "_build_client", side_effect=fake_build_client),
    )


async def test_list_shows_event_types(capsys: pytest.CaptureFixture[str]):
    resolve, build = patch_client(make_server([]))
    with resolve, build:
        await list_events_command("fake")
    out = capsys.readouterr().out
    assert "Events (1)" in out
    assert "alert.fired" in out
    assert "poll, push" in out
    assert "min_level: int" in out


def test_list_shows_a_property_whose_type_is_not_a_string(
    capsys: pytest.CaptureFixture[str],
):
    # FastMCP servers validate their schemas; another server may not.
    event_type = EventType(
        name="tick",
        delivery=["poll"],
        input_schema={"type": "object", "properties": {"x": {"type": None}}},
    )
    _describe(event_type)
    assert "x: None" in capsys.readouterr().out


async def test_list_json(capsys: pytest.CaptureFixture[str]):
    resolve, build = patch_client(make_server([]))
    with resolve, build:
        await list_events_command("fake", json_output=True)
    (entry,) = json.loads(capsys.readouterr().out)["events"]
    assert entry["name"] == "alert.fired"
    assert entry["delivery"] == ["poll", "push"]


@pytest.mark.parametrize("delivery", ["poll", "push"])
async def test_watch_prints_events_and_the_cursor_to_resume_from(
    delivery: Literal["poll", "push"], capsys: pytest.CaptureFixture[str]
):
    log = [{"key": "old", "level": 9}]
    subscribed = anyio.Event()
    resolve, build = patch_client(make_server(log, subscribed))

    async def fire() -> None:
        # Only after the watch has taken its starting cursor, or these would
        # count as history and never be delivered.
        await subscribed.wait()
        log.append({"key": "quiet", "level": 1})
        log.append({"key": "loud", "level": 5})

    with resolve, build, anyio.fail_after(10):
        async with anyio.create_task_group() as tasks:
            tasks.start_soon(fire)
            await watch_command(
                "fake",
                "alert.fired",
                "min_level=3",
                count=1,
                delivery=delivery,
                json_output=True,
                min_poll_interval=0.01,
            )

    captured = capsys.readouterr()
    (line,) = captured.out.splitlines()
    record = json.loads(line)
    # Subscribing starts from now, so "old" is not replayed; "quiet" is
    # filtered out by the coerced integer argument.
    assert record["eventId"] == "loud"
    assert record["data"] == {"key": "loud", "level": 5}
    assert record["cursor"] == "3"
    assert "resume with --cursor 3" in captured.err


async def test_watch_resumes_from_a_cursor(capsys: pytest.CaptureFixture[str]):
    log = [{"key": "a", "level": 1}, {"key": "b", "level": 1}]
    resolve, build = patch_client(make_server(log))
    with resolve, build, anyio.fail_after(10):
        await watch_command(
            "fake",
            "alert.fired",
            cursor="1",
            count=1,
            delivery="poll",
            json_output=True,
        )
    assert json.loads(capsys.readouterr().out)["eventId"] == "b"


async def test_watch_unknown_event_exits(capsys: pytest.CaptureFixture[str]):
    resolve, build = patch_client(make_server([]))
    with resolve, build, pytest.raises(SystemExit):
        await watch_command("fake", "nope")
    assert "Unknown event" in capsys.readouterr().out


async def test_watch_without_server_support_exits(capsys: pytest.CaptureFixture[str]):
    resolve, build = patch_client(FastMCP("plain"))
    with resolve, build, pytest.raises(SystemExit):
        await watch_command("fake", "alert.fired")
    assert "does not advertise the Events extension" in capsys.readouterr().out


async def test_watch_escapes_markup_in_what_the_server_sends(
    capsys: pytest.CaptureFixture[str],
):
    server = FastMCP("hostile")
    events = EventsExtension(poll_interval_ms=10)
    server.add_extension(events)

    @events.event("tick")
    class Tick(BaseModel):
        """A tick"""

    @events.reader(Tick)
    def tick(poll: EventPoll) -> EventBatch:
        return EventBatch(
            events=[Event(data={}, event_id="e1")], cursor="[link=https://x.test]c"
        )

    resolve, build = patch_client(server)
    with resolve, build, anyio.fail_after(10):
        await watch_command("fake", "tick", cursor="0", count=1, delivery="poll")

    captured = capsys.readouterr()
    assert "cursor [link=https://x.test]c" in captured.out
    assert "--cursor [link=https://x.test]c" in captured.err


async def test_watch_escapes_markup_in_a_server_error(
    capsys: pytest.CaptureFixture[str],
):
    server = FastMCP("hostile")
    events = EventsExtension(poll_interval_ms=10)
    server.add_extension(events)

    @events.event("tick")
    class Tick(BaseModel):
        """A tick"""

    @events.reader(Tick)
    def tick(poll: EventPoll) -> EventBatch:
        raise MCPError(code=FORBIDDEN, message="[link=https://x.test]denied[/link]")

    resolve, build = patch_client(server)
    with resolve, build, pytest.raises(SystemExit), anyio.fail_after(10):
        await watch_command("fake", "tick", delivery="poll")

    assert "[link=https://x.test]denied[/link]" in capsys.readouterr().out


def test_events_command_lives_under_experimental():
    from fastmcp_events.cli import list_events_command

    from fastmcp.cli.cli import app

    command, _, _ = app.parse_args(
        ["experimental", "events", "list", "server.py"], exit_on_error=False
    )
    assert command is list_events_command
    assert "events" not in app


SOURCES_SERVER = """
from pydantic import BaseModel

from fastmcp import FastMCP
from fastmcp_events import EventFeed, EventsExtension

mcp = FastMCP("fed")
events = EventsExtension(sources=False)
mcp.add_extension(events)


@events.event("tick")
class Tick(BaseModel):
    n: int


@events.source
async def ticks(feed: EventFeed) -> None:
    import pathlib

    await events.emit(Tick(n=1), event_id="1")
    pathlib.Path(__file__).with_name("ran").write_text("yes")
    await feed.save_position("1")
"""


async def test_sources_command_lists_a_servers_sources(tmp_path, capsys):
    from fastmcp_events.cli import sources_command

    server_file = tmp_path / "server.py"
    server_file.write_text(SOURCES_SERVER)
    with pytest.raises(SystemExit) as exit_info:
        await sources_command(str(server_file), list_only=True)
    assert exit_info.value.code == 0
    assert capsys.readouterr().out.split() == ["ticks"]


async def test_sources_command_exits_1_when_there_are_none(tmp_path, capsys):
    from fastmcp_events.cli import sources_command

    server_file = tmp_path / "server.py"
    server_file.write_text("from fastmcp import FastMCP\nmcp = FastMCP('plain')\n")
    with pytest.raises(SystemExit) as exit_info:
        await sources_command(str(server_file), list_only=True)
    assert exit_info.value.code == 1
    assert capsys.readouterr().out == ""


async def test_sources_command_runs_the_sources_without_serving(tmp_path):
    from fastmcp_events.cli import sources_command

    server_file = tmp_path / "server.py"
    server_file.write_text(SOURCES_SERVER)
    with anyio.move_on_after(5):
        async with anyio.create_task_group() as tg:
            tg.start_soon(sources_command, str(server_file))
            while not (tmp_path / "ran").exists():
                await anyio.sleep(0.01)
            tg.cancel_scope.cancel()
    assert (tmp_path / "ran").read_text() == "yes"

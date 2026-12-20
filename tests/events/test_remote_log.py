"""Emitted events shared by servers through an HTTP event log."""

from __future__ import annotations

import json
from datetime import UTC, datetime
from pathlib import Path

import httpx2
import pytest
from fastmcp_events.log import InMemoryEventLog
from fastmcp_events.remote_log import RemoteEventLog
from mcp.shared.exceptions import MCPError
from pydantic import BaseModel

from fastmcp import Client, FastMCP
from fastmcp_events import (
    Event,
    EventFeed,
    EventsClientExtension,
    EventsExtension,
    poll_events_mcp,
)


class Build(BaseModel):
    """A build finished."""

    number: int
    error: str | None = None


def replica(http: httpx2.AsyncClient) -> tuple[Client, EventsExtension]:
    server = FastMCP("builds")
    log = RemoteEventLog("https://log.example/team/", client=http)
    events = EventsExtension(log=log, push=False)
    events.event("build.finished")(Build)
    server.add_extension(events)
    return Client(server, extensions=[EventsClientExtension()]), events


async def test_an_emit_on_one_server_reaches_a_poll_on_another() -> None:
    timestamp = datetime(2026, 1, 2, tzinfo=UTC)
    stored: dict[str, object] = {}

    def handle(request: httpx2.Request) -> httpx2.Response:
        if request.method == "POST":
            assert str(request.url) == "https://log.example/team/v1/events"
            stored.update(json.loads(request.content))
            assert stored.pop("name") == "build.finished"
            return httpx2.Response(201, json={"cursor": "after"})
        assert request.method == "GET"
        assert request.url.params["name"] == "build.finished"
        if request.url.path == "/team/v1/events/head":
            return httpx2.Response(200, json={"cursor": "before+/="})
        assert request.url.path == "/team/v1/events"
        assert request.url.params["cursor"] == "before+/="
        assert int(request.url.params["count"]) > 0
        return httpx2.Response(
            200,
            json={
                "entries": [{"cursor": "after", "event": stored}],
                "start": "before+/=",
                "cursor": "after",
                "more": False,
                "truncated": False,
            },
        )

    async with httpx2.AsyncClient(transport=httpx2.MockTransport(handle)) as http:
        first, events = replica(http)
        async with first:
            start = await poll_events_mcp(first, "build.finished")
            await events.emit(
                Build(number=7),
                event_id="b7",
                timestamp=timestamp,
                meta={"source": "ci"},
            )
        second, _ = replica(http)
        async with second:
            result = await poll_events_mcp(
                second, "build.finished", cursor=start.cursor
            )
        assert not http.is_closed

    assert stored == {
        "data": {"number": 7, "error": None},
        "event_id": "b7",
        "timestamp": "2026-01-02T00:00:00Z",
        "meta": {"source": "ci"},
    }
    assert result.cursor == "after"
    [event] = result.events
    assert event.data == {"number": 7, "error": None}
    assert event.event_id == "b7"
    assert datetime.fromisoformat(event.timestamp) == timestamp
    assert event.meta == {"source": "ci"}


async def test_read_preserves_page_boundaries_and_gaps() -> None:
    def handle(request: httpx2.Request) -> httpx2.Response:
        assert dict(request.url.params) == {
            "name": "build",
            "cursor": "expired",
            "count": "2",
        }
        return httpx2.Response(
            200,
            json={
                "entries": [
                    {"cursor": "a", "event": {"data": {"number": 1}}},
                    {"cursor": "b", "event": {"data": {"number": 2}}},
                ],
                "start": "oldest",
                "cursor": "b",
                "more": True,
                "truncated": True,
            },
        )

    async with httpx2.AsyncClient(transport=httpx2.MockTransport(handle)) as http:
        log = RemoteEventLog("https://log.example", client=http)
        page = await log.read("build", "expired", count=2)
    assert page.start == "oldest"
    assert page.cursor == "b"
    assert page.more and page.truncated
    assert [(cursor, event.data["number"]) for cursor, event in page.entries] == [
        ("a", 1),
        ("b", 2),
    ]


async def test_a_stalled_page_cannot_loop_forever() -> None:
    def stalled(request: httpx2.Request) -> httpx2.Response:
        return httpx2.Response(
            200,
            json={
                "entries": [],
                "start": "a",
                "cursor": "a",
                "more": True,
                "truncated": False,
            },
        )

    async with httpx2.AsyncClient(transport=httpx2.MockTransport(stalled)) as http:
        client, _ = replica(http)
        async with client:
            with pytest.raises(MCPError, match="Internal server error"):
                await poll_events_mcp(client, "build.finished", cursor="a")


async def test_a_failed_append_is_reported_to_the_emitter() -> None:
    def reject(request: httpx2.Request) -> httpx2.Response:
        assert json.loads(request.content) == {"name": "build", "data": {}}
        return httpx2.Response(403)

    async with httpx2.AsyncClient(transport=httpx2.MockTransport(reject)) as http:
        log = RemoteEventLog("https://log.example", client=http)
        with pytest.raises(httpx2.HTTPStatusError, match="403"):
            await log.append("build", Event(data={}))


async def test_without_a_client_the_log_opens_one_with_the_server() -> None:
    log = RemoteEventLog("https://log.example")
    with pytest.raises(RuntimeError, match="not open"):
        await log.head("build")
    async with log.lifespan():
        client = log.client
        assert not client.is_closed
    assert client.is_closed


@pytest.mark.parametrize(
    "url",
    [
        "relative",
        "ftp://example.com",
        "https://example.com/?x=1",
        "https://example.com/#path",
        "https://user@example.com",
    ],
)
def test_requires_an_http_base_url(url: str) -> None:
    with pytest.raises(ValueError, match="base URL"):
        RemoteEventLog(url)


def test_the_host_can_select_the_default_log(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    monkeypatch.chdir(tmp_path)
    monkeypatch.delenv("FASTMCP_EVENTS_REMOTE_URL", raising=False)
    assert isinstance(EventsExtension()._log, InMemoryEventLog)
    monkeypatch.setenv("FASTMCP_EVENTS_REMOTE_URL", "http://127.0.0.1:8787")
    assert isinstance(EventsExtension()._log, RemoteEventLog)
    monkeypatch.setenv("FASTMCP_EVENTS_REMOTE_URL", "invalid")
    explicit = InMemoryEventLog()
    assert EventsExtension(log=explicit)._log is explicit


async def test_sources_need_a_log_that_coordinates_workers() -> None:
    events = EventsExtension(log=RemoteEventLog("https://log.example"))

    @events.source
    async def builds(feed: EventFeed) -> None:
        pytest.fail("Source started without a lease")

    with pytest.raises(ExceptionGroup) as exc_info:
        await events.run_sources()

    [error] = exc_info.value.exceptions
    assert isinstance(error, ValueError)
    assert "cannot run event sources" in str(error)

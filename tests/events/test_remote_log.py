"""Emitted events kept by another service, which the server reaches over HTTP."""

from __future__ import annotations

from urllib.parse import unquote

import httpx2
import pytest
from fastmcp_events.log import InMemoryEventLog
from fastmcp_events.remote_log import RemoteEventLog
from pydantic import BaseModel, TypeAdapter

from fastmcp import Client, FastMCP
from fastmcp.client.transports import StreamableHttpTransport
from fastmcp.utilities.tests import run_server_async
from fastmcp_events import (
    Event,
    EventsClientExtension,
    EventsExtension,
    poll_events_mcp,
)

URL = "https://host.example/events"
EVENT = TypeAdapter(Event)


class AlertFired(BaseModel):
    """An alert fired."""

    project: str

    def for_subscription(self, project: str | None = None) -> AlertFired | None:
        return self if project is None or self.project == project else None


class Host:
    """The service that keeps the log, behind `httpx2.MockTransport`."""

    def __init__(self) -> None:
        self.log = InMemoryEventLog()
        self.authorizations: list[str | None] = []

    async def __call__(self, request: httpx2.Request) -> httpx2.Response:
        self.authorizations.append(request.headers.get("authorization"))
        name = unquote(request.url.raw_path.decode().split("?")[0].rsplit("/", 1)[-1])
        if request.method == "POST":
            await self.log.append(name, EVENT.validate_json(request.content))
            return httpx2.Response(204)
        cursor = request.url.params.get("cursor")
        if cursor is None:
            head = await self.log.head(name)
            return httpx2.Response(200, json={"start": head, "cursor": head})
        read = await self.log.read(name, cursor, count=int(request.url.params["count"]))
        return httpx2.Response(
            200,
            json={
                "entries": [
                    {"cursor": after, "event": EVENT.dump_python(event, mode="json")}
                    for after, event in read.entries
                ],
                "start": read.start,
                "cursor": read.cursor,
                "truncated": read.truncated,
                "more": read.more,
            },
        )

    def client(self) -> httpx2.AsyncClient:
        return httpx2.AsyncClient(transport=httpx2.MockTransport(self))


@pytest.fixture
def host() -> Host:
    return Host()


def make_server(host: Host, **log_kwargs) -> tuple[FastMCP, EventsExtension]:
    server = FastMCP("alerts")
    log = RemoteEventLog(URL, client=host.client(), **log_kwargs)
    events = EventsExtension(log=log, push=False)
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    return server, events


def client(server: FastMCP) -> Client:
    return Client(server, extensions=[EventsClientExtension()])


async def test_poll_reads_what_was_emitted_to_the_host(host: Host):
    server, events = make_server(host)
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


async def test_a_second_process_reads_what_the_first_emitted(host: Host):
    first, first_events = make_server(host)
    second, _ = make_server(host)
    async with client(first) as c:
        start = await poll_events_mcp(c, "alert.fired")
        await first_events.emit(AlertFired(project="api"), event_id="a1")
    async with client(second) as c:
        result = await poll_events_mcp(c, "alert.fired", cursor=start.cursor)
    assert [e.event_id for e in result.events] == ["a1"]
    assert not result.truncated


async def test_a_fixed_token_is_sent_as_the_bearer_token(host: Host):
    _, events = make_server(host, token="deployment-secret")
    await events.emit(AlertFired(project="api"))
    assert host.authorizations == ["Bearer deployment-secret"]


async def test_the_token_can_come_from_the_request_being_handled(host: Host):
    server, events = make_server(host, token_header="X-Events-Token")

    @server.tool
    async def fire(project: str) -> str:
        await events.emit(AlertFired(project=project))
        return "fired"

    async with run_server_async(server) as url:
        transport = StreamableHttpTransport(
            url, headers={"X-Events-Token": "for-this-request"}
        )
        async with Client(transport) as c:
            await c.call_tool("fire", {"project": "api"})

    assert host.authorizations == ["Bearer for-this-request"]


async def test_emit_outside_a_request_fails_when_the_token_comes_from_a_header(
    host: Host,
):
    _, events = make_server(host, token_header="X-Events-Token")
    with pytest.raises(RuntimeError, match="x-events-token"):
        await events.emit(AlertFired(project="api"))
    assert host.authorizations == []


def test_token_and_token_header_are_exclusive():
    with pytest.raises(ValueError, match="at most one"):
        RemoteEventLog(URL, token="a", token_header="b")


def test_the_environment_names_the_default_log(monkeypatch: pytest.MonkeyPatch):
    monkeypatch.setenv("FASTMCP_EVENTS_LOG_URL", f"{URL}/")
    monkeypatch.setenv("FASTMCP_EVENTS_LOG_TOKEN_HEADER", "X-Events-Token")
    log = EventsExtension()._log
    assert isinstance(log, RemoteEventLog)
    assert (log.url, log.token, log.token_header) == (URL, None, "x-events-token")


def test_an_explicit_log_wins_over_the_environment(monkeypatch: pytest.MonkeyPatch):
    monkeypatch.setenv("FASTMCP_EVENTS_LOG_URL", URL)
    explicit = InMemoryEventLog()
    assert EventsExtension(log=explicit)._log is explicit


def test_the_default_log_is_in_memory_without_the_environment(
    monkeypatch: pytest.MonkeyPatch,
):
    monkeypatch.delenv("FASTMCP_EVENTS_LOG_URL", raising=False)
    assert isinstance(EventsExtension()._log, InMemoryEventLog)

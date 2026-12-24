"""Evaluating an occurrence without reading or advancing any subscription."""

from __future__ import annotations

import asyncio
import json
import threading
from datetime import date, datetime
from typing import Any

import httpx2
import pytest
from fastmcp_events.log import InMemoryEventLog
from fastmcp_events.remote_log import RemoteEventLog
from mcp.shared.exceptions import MCPError
from pydantic import BaseModel, Field, ValidationError, field_serializer

from fastmcp import Client, FastMCP
from fastmcp.server.auth import AccessToken
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
from fastmcp.server.dependencies import get_access_token, get_http_headers
from fastmcp.utilities.tests import asgi_server
from fastmcp_events import (
    Event,
    EventBatch,
    EventOccurrence,
    EventPoll,
    EventsClientExtension,
    EventsExtension,
    poll_events_mcp,
)

PATH = "/_events/evaluate"


class Alert(BaseModel, extra="forbid"):
    topic: str
    fields: dict[str, str]

    def for_subscription(self, topic: str) -> Alert | None:
        if topic == "fail":
            raise RuntimeError("private diagnostics")
        if topic != self.topic:
            return None
        token = get_access_token()
        assert not get_http_headers(include_all=True)
        if token is None or "details" not in token.scopes:
            self.fields.pop("details", None)
        if token is not None:
            assert not token.token
            self.fields["name"] = token.claims["name"]
        return self


def occurrence() -> EventOccurrence:
    return EventOccurrence(
        name="alert.fired",
        eventId="a",
        timestamp="2026-12-23T12:00:00Z",
        data={"topic": "ops", "fields": {"details": "lag"}},
    )


@pytest.fixture
def server() -> FastMCP:
    auth = StaticTokenVerifier(
        tokens={"worker": {"client_id": "worker", "scopes": ["details"]}}
    )
    server = FastMCP("alerts", auth=auth)
    events = EventsExtension()
    events.event("alert.fired")(Alert)
    server.add_extension(events)
    return server


@pytest.fixture(autouse=True)
def enable_evaluator(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("FASTMCP_EVENTS_EVALUATOR_ENABLED", "true")


def evaluation(
    event: EventOccurrence, *subscriptions: dict[str, Any]
) -> dict[str, Any]:
    return {"event": event.model_dump(by_alias=True), "subscriptions": subscriptions}


def serve(events: EventsExtension) -> FastMCP:
    server = FastMCP("events")
    server.add_extension(events)
    return server


async def post(
    server: FastMCP, *evaluations: dict[str, Any], **headers: str
) -> httpx2.Response:
    async with asgi_server(server) as app, app.http_client(headers=headers) as client:
        return await client.post(PATH, json={"evaluations": evaluations})


def test_evaluate_uses_no_log_or_request_and_preserves_the_event() -> None:
    # This log is deliberately unopened. Any read, write or head request fails.
    events = EventsExtension(log=RemoteEventLog("https://log.example"))
    events.event("alert.fired")(Alert)
    event = occurrence()
    token = AccessToken(
        token="private", client_id="ci", scopes=["details"], claims={"name": "CI"}
    )
    assert events.evaluate(event, {"topic": "builds"}) is None
    redacted = events.evaluate(event, {"topic": "ops"})
    full = events.evaluate(event, {"topic": "ops"}, token)
    assert redacted is not None and redacted.data["fields"] == {}
    assert full is not None
    assert full.data["fields"] == {"name": "CI", "details": "lag"}
    assert full.event_id == "a"
    assert event.data["fields"] == {"details": "lag"}
    assert token.token == "private"
    with pytest.raises(RuntimeError, match="private diagnostics"):
        events.evaluate(event, {"topic": "fail"}, token)
    assert get_access_token() is None


def test_evaluate_rebuilds_strict_dates_and_preserves_strings() -> None:
    events = EventsExtension()

    @events.event("alert.fired")
    class Scheduled(BaseModel, strict=True):
        day: date = Field(alias="scheduledFor")
        reference: datetime | str

        def for_subscription(self) -> Scheduled | None:
            return self if self.day.weekday() < 5 else None

    event = occurrence()
    event.data = {"scheduledFor": "2026-12-23", "reference": "1234567890"}
    assert events.evaluate(event) == event


def test_evaluate_passes_unfiltered_logged_events_through_unchanged() -> None:
    events = EventsExtension()

    @events.event("alert.fired")
    class Count(BaseModel):
        total: int

    event = occurrence()
    event.data = {"total": "not a number"}
    assert events.evaluate(event) == event


@pytest.mark.parametrize("ref", ["1234567890", "2026-12-23T00:00:00Z"])
def test_reader_filter_sees_pydantics_json_types(ref: str) -> None:
    events = EventsExtension()
    seen: list[datetime | str] = []

    @events.event("alert.fired")
    class Build(BaseModel, strict=True):
        day: date
        reference: datetime | str = Field(alias="buildRef")

        def for_subscription(self) -> Build:
            seen.append(self.reference)
            return self

    @events.reader(Build)
    async def builds(poll: EventPoll) -> EventBatch:
        raise AssertionError("Evaluation must not call the reader")

    event = occurrence()
    event.data = {"day": "2026-12-23", "buildRef": ref}
    expected = Build.model_validate_json(json.dumps(event.data))
    result = events.evaluate(event)
    assert seen == [expected.reference]
    assert result is not None and result.data == expected.model_dump(
        mode="json", by_alias=True
    )


@pytest.mark.parametrize("strict", [False, True])
@pytest.mark.parametrize("ref", ["1234567890", "2026-12-23T00:00:00.000+00:00"])
async def test_evaluate_matches_poll_for_a_string_that_looks_like_a_date(
    ref: str, strict: bool
) -> None:
    events = EventsExtension()

    @events.event("build")
    class Build(BaseModel, strict=strict):
        reference: datetime | str

    @events.reader(Build)
    async def builds(poll: EventPoll) -> EventBatch:
        return EventBatch(events=[Event(data={"reference": ref})], cursor="1")

    async with Client(serve(events), extensions=[EventsClientExtension()]) as client:
        result = await poll_events_mcp(client, "build", cursor="0")

    [polled] = result.events
    assert polled.data == {"reference": ref}
    assert events.evaluate(polled) == polled


def test_reader_serialization_only_sees_the_filtered_event() -> None:
    events = EventsExtension()
    serialized: list[int] = []

    @events.event("alert.fired")
    class Balance(BaseModel):
        amount: int

        def for_subscription(self, visible: bool) -> Balance | None:
            return self if visible else None

        @field_serializer("amount")
        def cents(self, amount: int) -> int:
            serialized.append(amount)
            return amount * 100

    @events.reader(Balance)
    async def balances(poll: EventPoll) -> EventBatch:
        raise AssertionError("Evaluation must not call the reader")

    event = occurrence()
    event.data = {"amount": 5}
    assert events.evaluate(event, {"visible": False}) is None
    assert serialized == []
    result = events.evaluate(event, {"visible": True})
    assert result is not None and result.data == {"amount": 500}
    assert serialized == [5]


@pytest.mark.parametrize("fields", [{}, {"branch": "main"}, {"internal": "private"}])
async def test_evaluate_matches_poll_for_a_reader_without_a_filter(
    fields: dict[str, str],
) -> None:
    events = EventsExtension()
    reads: list[str | None] = []

    @events.event("build")
    class Build(BaseModel, strict=True):
        day: date = Field(alias="builtOn")
        reference: str
        branch: str = "main"

    row = {"reference": "1234567890", **fields}

    @events.reader(Build)
    async def builds(poll: EventPoll) -> EventBatch:
        reads.append(poll.cursor)
        event = Event(data={"builtOn": date(2026, 12, 23), **row})
        return EventBatch(events=[event], cursor="1")

    async with Client(serve(events), extensions=[EventsClientExtension()]) as client:
        result = await poll_events_mcp(client, "build", cursor="0")

    [polled] = result.events
    assert polled.data == {
        "builtOn": "2026-12-23",
        "reference": "1234567890",
        "branch": "main",
    }
    event = polled.model_copy(update={"data": {"builtOn": "2026-12-23", **row}})
    assert events.evaluate(event) == polled
    assert reads == ["0"]


def test_evaluate_rejects_invalid_reader_data_without_a_filter() -> None:
    events = EventsExtension()

    @events.event("alert.fired")
    class Count(BaseModel, strict=True):
        total: int

        @field_serializer("total")
        def as_text(self, total: int) -> str:
            return str(total)

    @events.reader(Count)
    async def counts(poll: EventPoll) -> EventBatch:
        raise AssertionError("Evaluation must not call the reader")

    event = occurrence()
    event.data = {"total": 1}
    delivered = events.evaluate(event)
    assert delivered is not None and delivered.data == {"total": "1"}
    event.data = {"total": "1"}
    with pytest.raises(ValidationError, match="total"):
        events.evaluate(event)


async def test_evaluate_applies_the_same_defaults_as_poll() -> None:
    log = InMemoryEventLog()
    events = EventsExtension(log=log)

    @events.event("build")
    class Build(BaseModel):
        branch: str = "main"

        def for_subscription(self, branch: str) -> Build | None:
            return self if self.branch == branch else None

    async with Client(serve(events), extensions=[EventsClientExtension()]) as client:
        start = await poll_events_mcp(client, "build", {"branch": "main"})
        await log.append("build", Event(data={}))
        result = await poll_events_mcp(
            client, "build", {"branch": "main"}, cursor=start.cursor
        )

    [polled] = result.events
    stored = polled.model_copy(update={"data": {}})
    assert polled.data == {"branch": "main"}
    assert events.evaluate(stored, {"branch": "main"}) == polled
    assert events.evaluate(stored, {"branch": "dev"}) is None


@pytest.mark.parametrize("enabled", [None, "false"])
async def test_route_requires_explicit_opt_in(
    server: FastMCP, monkeypatch: pytest.MonkeyPatch, enabled: str | None
) -> None:
    if enabled is None:
        monkeypatch.delenv("FASTMCP_EVENTS_EVALUATOR_ENABLED")
    else:
        monkeypatch.setenv("FASTMCP_EVENTS_EVALUATOR_ENABLED", enabled)
    async with asgi_server(server) as app, app.http_client() as client:
        assert (await client.post(PATH)).status_code == 404


async def test_route_is_not_inherited_by_mounts(server: FastMCP) -> None:
    parent = FastMCP("parent")
    parent.mount(server)
    async with asgi_server(parent) as app, app.http_client() as client:
        assert (await client.post(PATH)).status_code == 404


async def test_malformed_batches_are_rejected(server: FastMCP) -> None:
    unencodable_id = json.dumps(
        {"evaluations": [evaluation(occurrence(), {"id": "\ud800"})]}
    )
    async with asgi_server(server) as app, app.http_client() as client:
        for body in ("{", unencodable_id):
            assert (await client.post(PATH, content=body)).status_code == 400


async def test_batch_isolates_subscribers_and_errors(
    server: FastMCP, caplog: pytest.LogCaptureFixture
) -> None:
    identity = {"client_id": "ci", "scopes": ["details"], "claims": {"name": "CI"}}
    unknown = occurrence().model_copy(update={"name": "unknown"})
    response = await post(
        server,
        evaluation(
            occurrence(),
            {"id": "a", "arguments": {"topic": "ops"}},
            {"id": "b", "arguments": {"topic": "builds"}},
            {"id": "c", "arguments": {"topic": "fail"}, "identity": identity},
            {"id": "d"},
            {"id": "e", "arguments": {"topic": "ops"}, "identity": identity},
        ),
        evaluation(unknown, {"id": "f"}),
        Authorization="Bearer worker",
    )
    assert response.status_code == 200
    assert "RuntimeError" in caplog.text
    assert "private diagnostics" not in caplog.text
    assert response.json()["results"] == [
        {"id": "a", "status": "deliver", "data": {"topic": "ops", "fields": {}}},
        {"id": "b", "status": "skip"},
        {
            "id": "c",
            "status": "error",
            "error": {"code": -32603, "message": "Evaluation failed", "data": None},
        },
        {
            "id": "d",
            "status": "error",
            "error": {
                "code": -32602,
                "message": "Invalid arguments for alert.fired: topic: "
                "Missing required argument",
                "data": None,
            },
        },
        {
            "id": "e",
            "status": "deliver",
            "data": {"topic": "ops", "fields": {"details": "lag", "name": "CI"}},
        },
        {
            "id": "f",
            "status": "error",
            "error": {
                "code": -32023,
                "message": "Unknown event: unknown",
                "data": {"kind": "event"},
            },
        },
    ]


@pytest.mark.parametrize("failure", ["bad_error_data", "bad_error_text", "overflow"])
async def test_unencodable_output_fails_the_batch(
    failure: str, caplog: pytest.LogCaptureFixture
) -> None:
    events = EventsExtension()

    @events.event("reading")
    class Reading(BaseModel):
        value: float

        def for_subscription(self, mode: str) -> Reading:
            if mode == "bad_error_data":
                raise MCPError(
                    code=-32024,
                    message="private diagnostics",
                    data={"cause": ValueError()},
                )
            if mode == "bad_error_text":
                raise MCPError(code=-32024, message="invalid UTF-8: \ud800")
            if mode == "overflow":
                return Reading(value=self.value * 1e308)
            return self

    event = occurrence().model_copy(update={"name": "reading", "data": {"value": 2}})
    response = await post(
        serve(events),
        evaluation(
            event,
            {"id": "bad", "arguments": {"mode": failure}},
            {"id": "good", "arguments": {"mode": "pass"}},
        ),
    )
    assert response.status_code == 500
    assert "private diagnostics" not in response.text
    assert "private diagnostics" not in caplog.text


async def test_one_subscription_can_replay_several_events(server: FastMCP) -> None:
    first, second = occurrence(), occurrence()
    second.data["fields"] = {"region": "eu"}
    sub = {"id": "sub", "arguments": {"topic": "ops"}}
    response = await post(server, evaluation(first, sub), evaluation(second, sub))
    results = response.json()["results"]
    assert [result["id"] for result in results] == ["sub", "sub"]
    assert [result["data"]["fields"] for result in results] == [{}, {"region": "eu"}]


async def test_filter_errors_reach_the_worker_with_their_code_and_data() -> None:
    events = EventsExtension()

    @events.event("alert.fired")
    class Retired(BaseModel):
        def for_subscription(self) -> Retired | None:
            raise MCPError(
                code=-32026,
                message="No longer supported",
                data={"regions": (region for region in ["eu", "us"])},
            )

    response = await post(serve(events), evaluation(occurrence(), {"id": "a"}))
    [result] = response.json()["results"]
    assert result["error"] == {
        "code": -32026,
        "message": "No longer supported",
        "data": {"regions": ["eu", "us"]},
    }


async def test_identity_ignores_unknown_fields_and_hides_a_bearer_token(
    server: FastMCP,
) -> None:
    identity = {
        "client_id": "ci",
        "scopes": ["details"],
        "claims": {"name": "CI"},
        "tenant": "acme",
        "token": "private",
    }
    sub = {"id": "a", "arguments": {"topic": "ops"}, "identity": identity}
    response = await post(server, evaluation(occurrence(), sub))
    # The filter itself asserts that the token it sees is empty.
    [result] = response.json()["results"]
    assert result["status"] == "deliver"
    assert result["data"]["fields"] == {"details": "lag", "name": "CI"}


async def test_batch_limits_total_work_and_bytes(server: FastMCP) -> None:
    async with asgi_server(server) as app, app.http_client() as client:
        large = await client.post(PATH, content=b"x" * (1024 * 1024 + 1))
    assert large.status_code == 413
    rows = [{"id": str(i)} for i in range(101)]
    event = occurrence()
    response = await post(
        server, evaluation(event, *rows[:50]), evaluation(event, *rows[50:])
    )
    assert response.status_code == 413


async def test_filters_leave_the_server_loop_free() -> None:
    loop = asyncio.get_running_loop()
    events = EventsExtension()

    @events.event("alert.fired")
    class WaitingFilter(BaseModel):
        def for_subscription(self) -> WaitingFilter | None:
            ready = threading.Event()
            loop.call_soon_threadsafe(ready.set)
            return self if ready.wait(timeout=5) else None

    response = await post(serve(events), evaluation(occurrence(), {"id": "a"}))
    assert response.json()["results"][0]["status"] == "deliver"

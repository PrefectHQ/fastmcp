"""Evaluating an occurrence without reading or advancing any subscription."""

from __future__ import annotations

import asyncio
import json
import threading
from datetime import date
from typing import Any

import httpx2
import pytest
from fastmcp_events.remote_log import RemoteEventLog
from mcp.shared.exceptions import MCPError
from pydantic import BaseModel, Field

from fastmcp import FastMCP
from fastmcp.server.auth import AccessToken
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
from fastmcp.server.dependencies import get_access_token, get_http_headers
from fastmcp.utilities.tests import asgi_server
from fastmcp_events import EventOccurrence, EventsExtension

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


async def post(
    client: httpx2.AsyncClient, *evaluations: dict[str, Any]
) -> httpx2.Response:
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


def test_evaluate_rebuilds_strict_dates_and_serialization_aliases() -> None:
    events = EventsExtension()

    @events.event("alert.fired")
    class Scheduled(BaseModel, strict=True):
        day: date = Field(alias="scheduledFor")

        def for_subscription(self) -> Scheduled | None:
            return self if self.day.weekday() < 5 else None

    event = occurrence()
    event.data = {"scheduledFor": "2026-12-23"}
    assert events.evaluate(event) == event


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


async def test_enabled_evaluator_accepts_plain_json(server: FastMCP) -> None:
    async with asgi_server(server) as app, app.http_client() as client:
        response = await client.post(
            PATH,
            json={
                "evaluations": [
                    {
                        "event": occurrence().model_dump(by_alias=True),
                        "subscriptions": [{"id": "a", "arguments": {"topic": "ops"}}],
                    }
                ]
            },
        )
        assert response.status_code == 200
        assert response.json()["results"] == [
            {"id": "a", "status": "deliver", "data": {"topic": "ops", "fields": {}}}
        ]
        assert (await client.post(PATH, content=b"{")).status_code == 400


async def test_batch_rejects_ids_that_cannot_be_echoed(server: FastMCP) -> None:
    item = {
        "event": occurrence().model_dump(by_alias=True),
        "subscriptions": [{"id": "\ud800"}],
    }
    async with asgi_server(server) as app, app.http_client() as client:
        response = await client.post(PATH, content=json.dumps({"evaluations": [item]}))
    assert response.status_code == 400


async def test_batch_isolates_subscribers_and_errors(
    server: FastMCP, caplog: pytest.LogCaptureFixture
) -> None:
    event = occurrence().model_dump(by_alias=True)
    identity = {"client_id": "ci", "scopes": ["details"], "claims": {"name": "CI"}}
    async with (
        asgi_server(server) as app,
        app.http_client(headers={"Authorization": "Bearer worker"}) as client,
    ):
        response = await post(
            client,
            {
                "event": event,
                "subscriptions": [
                    {"id": "a", "arguments": {"topic": "ops"}},
                    {"id": "b", "arguments": {"topic": "builds"}},
                    {"id": "c", "arguments": {"topic": "fail"}, "identity": identity},
                    {"id": "d"},
                    {"id": "e", "arguments": {"topic": "ops"}, "identity": identity},
                ],
            },
            {"event": {**event, "name": "unknown"}, "subscriptions": [{"id": "f"}]},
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
async def test_invalid_output_only_fails_its_subscription(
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

    server = FastMCP("readings")
    server.add_extension(events)
    event = occurrence()
    event.name = "reading"
    event.data = {"value": 2}
    item = {
        "event": event.model_dump(by_alias=True),
        "subscriptions": [
            {"id": "bad", "arguments": {"mode": failure}},
            {"id": "good", "arguments": {"mode": "pass"}},
        ],
    }
    async with asgi_server(server) as app, app.http_client() as client:
        response = await post(client, item)
    assert response.status_code == 200
    assert "private diagnostics" not in caplog.text
    assert response.json()["results"] == [
        {
            "id": "bad",
            "status": "error",
            "error": {"code": -32603, "message": "Evaluation failed", "data": None},
        },
        {"id": "good", "status": "deliver", "data": {"value": 2.0}},
    ]


async def test_one_subscription_can_replay_several_events(server: FastMCP) -> None:
    events = [occurrence(), occurrence()]
    events[1].data["fields"] = {"region": "eu"}
    items = [
        {
            "event": event.model_dump(by_alias=True),
            "subscriptions": [{"id": "sub", "arguments": {"topic": "ops"}}],
        }
        for event in events
    ]
    async with asgi_server(server) as app, app.http_client() as client:
        response = await post(client, *items)
    results = response.json()["results"]
    assert [result["id"] for result in results] == ["sub", "sub"]
    assert [result["data"]["fields"] for result in results] == [{}, {"region": "eu"}]


async def test_filter_errors_reach_the_worker_unchanged() -> None:
    events = EventsExtension()

    @events.event("alert.fired")
    class Retired(BaseModel):
        def for_subscription(self) -> Retired | None:
            raise MCPError(code=-32026, message="No longer supported")

    server = FastMCP("events")
    server.add_extension(events)
    item = {
        "event": occurrence().model_dump(by_alias=True),
        "subscriptions": [{"id": "a"}],
    }
    async with asgi_server(server) as app, app.http_client() as client:
        response = await post(client, item)
    [result] = response.json()["results"]
    assert result["error"]["code"] == -32026
    assert result["error"]["message"] == "No longer supported"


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
    item = {
        "event": occurrence().model_dump(by_alias=True),
        "subscriptions": [
            {"id": "a", "arguments": {"topic": "ops"}, "identity": identity}
        ],
    }
    async with asgi_server(server) as app, app.http_client() as client:
        response = await post(client, item)
    # The filter itself asserts that the token it sees is empty.
    [result] = response.json()["results"]
    assert result["status"] == "deliver"
    assert result["data"]["fields"] == {"details": "lag", "name": "CI"}


async def test_batch_limits_total_work_and_bytes(server: FastMCP) -> None:
    event = occurrence().model_dump(by_alias=True)
    async with asgi_server(server) as app, app.http_client() as client:
        large = await client.post(PATH, content=b"x" * (1024 * 1024 + 1))
        assert large.status_code == 413
        rows = [{"id": str(i)} for i in range(101)]
        response = await post(
            client,
            {"event": event, "subscriptions": rows[:50]},
            {"event": event, "subscriptions": rows[50:]},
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

    server = FastMCP("events")
    server.add_extension(events)
    item = {
        "event": occurrence().model_dump(by_alias=True),
        "subscriptions": [{"id": "a"}],
    }
    async with asgi_server(server) as app, app.http_client() as client:
        response = await post(client, item)
    assert response.json()["results"][0]["status"] == "deliver"

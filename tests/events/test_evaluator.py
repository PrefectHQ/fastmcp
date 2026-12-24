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
from fastmcp_events.webhooks import signed_headers
from jsonschema import ValidationError
from pydantic import BaseModel

from fastmcp import FastMCP
from fastmcp.server.auth import AccessToken
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
from fastmcp.server.dependencies import get_access_token, get_http_headers
from fastmcp.utilities.tests import asgi_server
from fastmcp_events import EventOccurrence, EventsExtension, new_webhook_secret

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


@pytest.fixture
def secret(monkeypatch: pytest.MonkeyPatch) -> str:
    secret = new_webhook_secret()
    monkeypatch.setenv("FASTMCP_EVENTS_EVALUATOR_ENABLED", "true")
    monkeypatch.setenv("FASTMCP_EVENTS_EVALUATOR_SECRET", secret)
    return secret


async def post(
    client: httpx2.AsyncClient, secret: str, *evaluations: dict[str, Any]
) -> httpx2.Response:
    body = json.dumps({"evaluations": evaluations}, ensure_ascii=False).encode()
    headers = signed_headers(secret, "request", "unused", body)
    return await client.post(PATH, content=body, headers=headers)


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


def test_evaluate_validates_serialized_data_even_without_a_hook() -> None:
    events = EventsExtension()

    @events.event("day")
    class Day(BaseModel, strict=True, extra="forbid"):
        day: date

    event = occurrence()
    event.name = "day"
    event.data = {"day": "2026-12-23"}
    result = events.evaluate(event)
    assert result is not None and result.data == event.data
    event.data["undeclared"] = True
    with pytest.raises(ValidationError):
        events.evaluate(event)


async def test_route_is_opt_in_and_is_not_inherited_by_mounts(
    server: FastMCP, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("FASTMCP_EVENTS_EVALUATOR_SECRET", new_webhook_secret())
    async with asgi_server(server) as app, app.http_client() as client:
        assert (await client.post(PATH)).status_code == 404
    monkeypatch.setenv("FASTMCP_EVENTS_EVALUATOR_ENABLED", "true")
    parent = FastMCP("parent")
    parent.mount(server)
    async with asgi_server(parent) as app, app.http_client() as client:
        assert (await client.post(PATH)).status_code == 404


def test_opt_in_requires_a_signing_key(
    server: FastMCP, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("FASTMCP_EVENTS_EVALUATOR_ENABLED", "true")
    monkeypatch.delenv("FASTMCP_EVENTS_EVALUATOR_SECRET", raising=False)
    with pytest.raises(ValueError, match="FASTMCP_EVENTS_EVALUATOR_SECRET"):
        server.http_app()


async def test_unsigned_or_modified_requests_are_rejected(
    server: FastMCP, secret: str
) -> None:
    async with asgi_server(server) as app, app.http_client() as client:
        unsigned = await client.post(
            PATH, json={}, headers={"Authorization": "Bearer worker"}
        )
        assert unsigned.status_code == 401
        headers = signed_headers(secret, "request", "unused", b"{}")
        modified = await client.post(
            PATH, content=b'{"evaluations":[]}', headers=headers
        )
        assert modified.status_code == 401


async def test_batch_isolates_subscribers_and_errors(
    server: FastMCP, secret: str, caplog: pytest.LogCaptureFixture
) -> None:
    event = occurrence().model_dump(by_alias=True)
    identity = {"client_id": "ci", "scopes": ["details"], "claims": {"name": "CI"}}
    async with (
        asgi_server(server) as app,
        app.http_client(headers={"Authorization": "Bearer worker"}) as client,
    ):
        response = await post(
            client,
            secret,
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
        {"id": "c", "status": "error", "code": "evaluation_failed"},
        {"id": "d", "status": "error", "code": "invalid_arguments"},
        {
            "id": "e",
            "status": "deliver",
            "data": {"topic": "ops", "fields": {"details": "lag", "name": "CI"}},
        },
        {"id": "f", "status": "error", "code": "unknown_event"},
    ]


async def test_invalid_filter_output_only_fails_one_subscription(secret: str) -> None:
    events = EventsExtension()

    @events.event("reading")
    class Reading(BaseModel):
        value: float

        def for_subscription(self, scale: float) -> Reading:
            return Reading(value=self.value * scale)

    server = FastMCP("readings")
    server.add_extension(events)
    event = occurrence()
    event.name = "reading"
    event.data = {"value": 2.0}
    async with asgi_server(server) as app, app.http_client() as client:
        response = await post(
            client,
            secret,
            {
                "event": event.model_dump(by_alias=True),
                "subscriptions": [
                    {"id": "overflow", "arguments": {"scale": 1e308}},
                    {"id": "ok", "arguments": {"scale": 3}},
                ],
            },
        )
    assert response.status_code == 200
    assert response.json()["results"] == [
        {"id": "overflow", "status": "error", "code": "evaluation_failed"},
        {"id": "ok", "status": "deliver", "data": {"value": 6.0}},
    ]


async def test_batch_rejects_duplicate_ids_and_bearer_tokens(
    server: FastMCP, secret: str
) -> None:
    event = occurrence().model_dump(by_alias=True)
    item = {"event": event, "subscriptions": [{"id": "1"}]}
    identity = {"client_id": "ci", "scopes": [], "token": "private"}
    async with asgi_server(server) as app, app.http_client() as client:
        assert (await post(client, secret, item, item)).status_code == 400
        token = await post(
            client,
            secret,
            {"event": event, "subscriptions": [{"id": "1", "identity": identity}]},
        )
        assert token.status_code == 400
        assert "private" not in token.text


async def test_batch_limits_total_work_and_bytes(server: FastMCP, secret: str) -> None:
    event = occurrence().model_dump(by_alias=True)
    async with asgi_server(server) as app, app.http_client() as client:
        large = await client.post(PATH, content=b"x" * (1024 * 1024 + 1))
        assert large.status_code == 413
        rows = [{"id": str(i)} for i in range(101)]
        response = await post(
            client,
            secret,
            {"event": event, "subscriptions": rows[:50]},
            {"event": event, "subscriptions": rows[50:]},
        )
        assert response.status_code == 413


async def test_response_size_is_bounded_when_one_event_matches_many_times(
    server: FastMCP, secret: str
) -> None:
    event = occurrence()
    event.data["fields"]["summary"] = "x" * 600_000
    item = {
        "event": event.model_dump(by_alias=True),
        "subscriptions": [
            {"id": "a", "arguments": {"topic": "ops"}},
            {"id": "b", "arguments": {"topic": "ops"}},
        ],
    }
    async with asgi_server(server) as app, app.http_client() as client:
        assert (await post(client, secret, item)).status_code == 413


async def test_response_limit_counts_utf8_bytes(server: FastMCP, secret: str) -> None:
    event = occurrence()
    summary = "日" * 180_000
    event.data["fields"]["summary"] = summary
    async with asgi_server(server) as app, app.http_client() as client:
        response = await post(
            client,
            secret,
            {
                "event": event.model_dump(by_alias=True),
                "subscriptions": [{"id": "a", "arguments": {"topic": "ops"}}],
            },
        )
    assert response.status_code == 200
    assert response.json()["results"][0]["data"]["fields"]["summary"] == summary


async def test_filters_leave_the_server_loop_free(secret: str) -> None:
    loop = asyncio.get_running_loop()
    events = EventsExtension()

    @events.event("alert.fired")
    class WaitingFilter(BaseModel):
        def for_subscription(self) -> WaitingFilter | None:
            ready = threading.Event()
            loop.call_soon_threadsafe(ready.set)
            if ready.wait(timeout=1):
                return self
            return None

    server = FastMCP("events")
    server.add_extension(events)
    async with asgi_server(server) as app, app.http_client() as client:
        response = await post(
            client,
            secret,
            {
                "event": occurrence().model_dump(by_alias=True),
                "subscriptions": [{"id": "a"}],
            },
        )
    assert response.json()["results"][0]["status"] == "deliver"

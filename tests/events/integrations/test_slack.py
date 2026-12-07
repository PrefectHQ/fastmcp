import hashlib
import hmac
import json
import time
from contextlib import asynccontextmanager

import httpx2
import pytest
from fastmcp_events.integrations import slack

from fastmcp import FastMCP
from fastmcp_events import EventsExtension, poll_events_mcp
from tests.events.integrations.helpers import connect

SECRET = "s3cret"


def signed(body: dict, secret: str = SECRET, stamp: int | None = None):
    raw = json.dumps(body).encode()
    ts = str(stamp or int(time.time()))
    sig = (
        "v0="
        + hmac.new(
            secret.encode(), f"v0:{ts}:".encode() + raw, hashlib.sha256
        ).hexdigest()
    )
    return {
        "content": raw,
        "headers": {"x-slack-request-timestamp": ts, "x-slack-signature": sig},
    }


def message(i, channel, text):
    return {
        "type": "event_callback",
        "event_id": f"Ev{i}",
        "event_time": int(time.time()),
        "event": {
            "type": "message",
            "channel": channel,
            "user": "U1",
            "text": text,
            "ts": f"1.{i}",
        },
    }


@pytest.fixture
def mcp():
    mcp = FastMCP("test")
    events = EventsExtension()
    mcp.add_extension(events)
    slack.register(mcp, events, signing_secret=SECRET)
    return mcp


@asynccontextmanager
async def serve(mcp):
    app = mcp.http_app()
    async with (
        app.router.lifespan_context(app),
        httpx2.AsyncClient(
            transport=httpx2.ASGITransport(app=app), base_url="http://test"
        ) as client,
    ):
        yield client


async def test_url_verification(mcp):
    async with serve(mcp) as http:
        r = await http.post(
            "/slack/events", **signed({"type": "url_verification", "challenge": "abc"})
        )
        assert r.json() == {"challenge": "abc"}


@pytest.mark.parametrize(
    "kwargs", [{"secret": "wrong"}, {"stamp": int(time.time()) - 3600}]
)
async def test_rejects_forged_or_stale(mcp, kwargs):
    async with serve(mcp) as http:
        r = await http.post(
            "/slack/events",
            **signed({"type": "url_verification", "challenge": "x"}, **kwargs),
        )
        assert r.status_code == 401


async def test_messages_and_reactions_reach_pollers(mcp):
    async with serve(mcp) as http, connect(mcp) as c:
        start = await poll_events_mcp(c, "slack.message", {"channels": ["C1"]})
        rstart = await poll_events_mcp(c, "slack.reaction", {"reactions": ["eyes"]})
        for i, (ch, text) in enumerate(
            [("C1", "deploy failed"), ("C2", "lunch?"), ("C1", "fixed")]
        ):
            assert (
                await http.post("/slack/events", **signed(message(i, ch, text)))
            ).status_code == 200
        reaction = {
            "type": "event_callback",
            "event_id": "EvR",
            "event_time": int(time.time()),
            "event": {
                "type": "reaction_added",
                "user": "U2",
                "reaction": "eyes",
                "item": {"type": "message", "channel": "C1", "ts": "1.0"},
            },
        }
        await http.post("/slack/events", **signed(reaction))
        got = await poll_events_mcp(
            c, "slack.message", {"channels": ["C1"]}, cursor=start.cursor
        )
        assert [(e.event_id, e.data["text"]) for e in got.events] == [
            ("Ev0", "deploy failed"),
            ("Ev2", "fixed"),
        ]
        r = await poll_events_mcp(
            c, "slack.reaction", {"reactions": ["eyes"]}, cursor=rstart.cursor
        )
        assert [e.data["message_ts"] for e in r.events] == ["1.0"]


def test_requires_secret(monkeypatch):
    monkeypatch.delenv("SLACK_SIGNING_SECRET", raising=False)
    with pytest.raises(ValueError):
        slack.register(FastMCP("x"), EventsExtension())

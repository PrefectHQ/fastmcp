from __future__ import annotations

import json
import threading
from datetime import UTC, datetime, timedelta
from http.server import ThreadingHTTPServer

import httpx
import pytest

from contributor_graph import main as server
from flows.agentic_vouch import VOUCH, Graph, MemoryStore, vouch_record

NOW = datetime(2026, 12, 1, tzinfo=UTC)
ALICE = {"id": 1, "login": "alice"}
BOB = {"id": 2, "login": "bob"}


@pytest.fixture
def running(monkeypatch):
    store = MemoryStore()
    store.append(
        VOUCH, vouch_record(ALICE, "vouch", "triage", NOW, reason="3 merged PRs")
    )
    store.append(
        VOUCH,
        vouch_record(BOB, "vouch", "nate", NOW, expires=NOW + timedelta(days=1)),
    )
    monkeypatch.setenv("GATE_TOKEN", "gate")
    monkeypatch.setattr(server, "now", lambda: NOW + timedelta(hours=1))
    app = server.App(server.GraphCache(store), "http://test")
    httpd = ThreadingHTTPServer(("127.0.0.1", 0), server.make_handler(app))
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{httpd.server_port}"
    yield app, store, base
    httpd.shutdown()


def test_the_gate_needs_its_token(running):
    _, _, base = running
    assert httpx.get(f"{base}/api/standing?login=bob").status_code == 401
    found = httpx.get(
        f"{base}/api/standing?login=bob", headers={"Authorization": "Bearer gate"}
    ).json()
    assert found == {
        "login": "bob",
        "standing": "vouched",
        "until": "2026-12-02T00:00:00.000Z",
    }


def test_the_graph_is_for_signed_in_maintainers_only(running):
    app, _, base = running
    assert httpx.get(f"{base}/api/graph").status_code == 401
    sid = app.sessions.create("nate", "token")
    view = httpx.get(f"{base}/api/graph", cookies={server.COOKIE: sid}).json()
    assert [p["login"] for p in view["people"]] == ["alice", "bob"]
    bob = view["people"][1]
    assert bob["edges"][0]["state"] == "vouch"
    assert bob["until"] == "2026-12-02T00:00:00.000Z"


def test_writes_need_the_header_and_a_session(running, monkeypatch):
    app, store, base = running
    body = {"login": "carol", "kind": "vouch", "days": 7}
    assert httpx.post(f"{base}/api/vouch", json=body).status_code == 403
    assert (
        httpx.post(f"{base}/api/vouch", json=body, headers={"X-Graph": "1"}).status_code
        == 401
    )

    real_get = httpx.get

    def fake_get(url, **kwargs):
        if url.endswith("/users/carol"):
            return httpx.Response(
                200, json={"id": 3, "login": "carol"}, request=httpx.Request("GET", url)
            )
        return real_get(url, **kwargs)

    monkeypatch.setattr(server.httpx, "get", fake_get)
    sid = app.sessions.create("nate", "token")
    out = httpx.post(
        f"{base}/api/vouch",
        json=body,
        headers={"X-Graph": "1"},
        cookies={server.COOKIE: sid},
    )
    assert out.status_code == 200, out.text
    assert out.json()["person"]["standing"] == "vouched"
    assert Graph(store.records()).standing("carol", now=NOW)["vouched_by"] == ["nate"]


@pytest.mark.parametrize(
    "body",
    [
        {"login": "bad login", "kind": "vouch"},
        {"login": "carol", "kind": "vouch", "days": 3},
        {"login": "carol", "kind": "hold"},
        {"login": "carol", "kind": "denounce"},
        {"login": "nate", "kind": "vouch"},
    ],
)
def test_bad_writes_are_refused(running, body):
    app, store, base = running
    sid = app.sessions.create("nate", "token")
    out = httpx.post(
        f"{base}/api/vouch",
        content=json.dumps(body),
        headers={"X-Graph": "1"},
        cookies={server.COOKIE: sid},
    )
    assert out.status_code == 400
    assert len(store.records()) == 2


def test_setup_needs_its_key(running, monkeypatch):
    _, _, base = running
    monkeypatch.setenv("SETUP_TOKEN", "setup")
    assert httpx.get(f"{base}/setup?key=wrong").status_code == 403
    page = httpx.get(f"{base}/setup?key=setup")
    assert page.status_code == 200
    assert "github.com/settings/apps/new" in page.text

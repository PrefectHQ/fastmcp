from __future__ import annotations

import asyncio
import json
import threading
from datetime import UTC, datetime, timedelta
from http.server import ThreadingHTTPServer

import httpx
import pytest

from contributor_graph import main as server
from flows.vouch import VOUCH, Graph, MemoryStore, vouch_record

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
    assert httpx.get(f"{base}/api/standing?id=2").status_code == 401
    found = httpx.get(
        f"{base}/api/standing?id=2", headers={"Authorization": "Bearer gate"}
    ).json()
    assert found == {
        "id": 2,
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


def test_a_maintainer_can_be_skeptical_of_someone_for_a_while(running, monkeypatch):
    app, store, base = running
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
        json={"login": "carol", "kind": "skeptical", "days": 30, "reason": "farming"},
        headers={"X-Graph": "1"},
        cookies={server.COOKIE: sid},
    )
    assert out.status_code == 200, out.text
    assert out.json()["person"]["standing"] == "skeptical"
    found = Graph(store.records()).standing("carol", now=server.now())
    assert found["skeptical_by"] == ["nate"]
    assert found["until"] is not None


@pytest.mark.parametrize(
    "body",
    [
        {"login": "bad login", "kind": "vouch"},
        {"login": "carol", "kind": "vouch", "days": 3},
        {"login": "carol", "kind": "hold"},
        {"login": "carol", "kind": "denounce"},
        {"login": "carol", "kind": "skeptical"},
        {"login": "carol", "kind": "skeptical", "days": 3},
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


def test_an_expired_github_token_is_refreshed(monkeypatch):
    monkeypatch.setenv(
        "GITHUB_APP", json.dumps({"client_id": "c", "client_secret": "s"})
    )
    sessions = server.Sessions()
    sid = sessions.create(
        "nate",
        {
            "access_token": "old",
            "expires_in": 0,
            "refresh_token": "r",
            "refresh_token_expires_in": 3600,
        },
    )
    session = sessions.get(sid)
    sent = {}

    def fake_post(url, data, **kwargs):
        sent.update(data)
        return httpx.Response(200, json={"access_token": "new", "expires_in": 28800})

    monkeypatch.setattr(server.httpx, "post", fake_post)
    assert server.github_token(session) == "new"
    assert sent["refresh_token"] == "r"
    assert server.github_token(session) == "new"


def test_a_session_without_a_refresh_signs_out(monkeypatch):
    sessions = server.Sessions()
    session = sessions.get(
        sessions.create("nate", {"access_token": "t", "expires_in": 0})
    )
    with pytest.raises(server.SignedOut):
        server.github_token(session)


def test_the_space_signs_in_again_when_its_token_runs_out():
    from flows.vouch import SpaceStore, VouchConfig

    calls = {"session": 0, "list": 0}

    def handler(request: httpx.Request) -> httpx.Response:
        if request.url.path.endswith("createSession"):
            calls["session"] += 1
            return httpx.Response(200, json={"accessJwt": f"jwt{calls['session']}"})
        calls["list"] += 1
        if request.headers["Authorization"] == "Bearer jwt1":
            return httpx.Response(400, json={"error": "ExpiredToken"})
        return httpx.Response(200, json={"records": []})

    store = SpaceStore(
        VouchConfig(
            mode="on", pds="https://pds.test", authority="did:plc:x", handle="h"
        ),
        lambda: "pw",
        client=httpx.Client(transport=httpx.MockTransport(handler)),
    )
    assert store.records() == []
    assert calls["session"] == 2


def test_losing_write_access_ends_the_session(running, monkeypatch):
    app, _, base = running
    sid = app.sessions.create("nate", "token")
    app.sessions.items[sid]["checked"] = 0
    monkeypatch.setattr(server, "can_write", lambda token, login: False)
    assert (
        httpx.get(f"{base}/api/graph", cookies={server.COOKIE: sid}).status_code == 401
    )
    assert app.sessions.get(sid) is None


def test_keeping_write_access_keeps_the_session(running, monkeypatch):
    app, _, base = running
    sid = app.sessions.create("nate", "token")
    app.sessions.items[sid]["checked"] = 0
    monkeypatch.setattr(server, "can_write", lambda token, login: True)
    assert (
        httpx.get(f"{base}/api/graph", cookies={server.COOKIE: sid}).status_code == 200
    )
    assert app.sessions.get(sid)["checked"] > 0


def test_the_gate_asks_by_account_id_not_login(running):
    _, store, base = running
    # someone else now holds the login "bob"; bob's vouch must not follow it
    store.append(
        VOUCH, vouch_record({"id": 99, "login": "bob"}, "retract", "nate", NOW)
    )
    gate = {"Authorization": "Bearer gate"}
    assert (
        httpx.get(f"{base}/api/standing?id=99", headers=gate).json()["standing"]
        == "unknown"
    )
    assert (
        httpx.get(f"{base}/api/standing?id=2", headers=gate).json()["standing"]
        == "vouched"
    )
    assert httpx.get(f"{base}/api/standing?login=bob", headers=gate).status_code == 400


def test_a_retract_by_id_reaches_the_account_shown_after_login_reuse(
    running, monkeypatch
):
    app, store, base = running
    # bob (id 2) renamed to bobby; a new account (id 99) took the login "bob"
    store.append(VOUCH, vouch_record({"id": 99, "login": "bob"}, "hold", "triage", NOW))
    real_get = httpx.get

    def fake_get(url, **kwargs):
        if url.endswith("/user/2"):
            return httpx.Response(
                200, json={"id": 2, "login": "bobby"}, request=httpx.Request("GET", url)
            )
        return real_get(url, **kwargs)

    monkeypatch.setattr(server.httpx, "get", fake_get)
    sid = app.sessions.create("nate", "token")
    view = httpx.get(f"{base}/api/graph", cookies={server.COOKIE: sid}).json()
    assert {p["id"] for p in view["people"]} == {1, 2, 99}
    out = httpx.post(
        f"{base}/api/vouch",
        json={"login": "bob", "id": 2, "kind": "retract"},
        headers={"X-Graph": "1"},
        cookies={server.COOKIE: sid},
    )
    assert out.status_code == 200, out.text
    assert out.json()["person"]["id"] == 2
    graph = Graph(store.records())
    assert graph.standing("", now=NOW, person_id=2)["standing"] == "unknown"


def test_the_page_and_the_gate_agree_after_login_reuse(running):
    app, store, base = running
    # bob (id 2) is denounced; a newer account (id 99) took "bob" and is vouched
    store.append(VOUCH, vouch_record(BOB, "denounce", "nate", NOW, reason="spam"))
    store.append(
        VOUCH, vouch_record({"id": 99, "login": "bob"}, "vouch", "jlowin", NOW)
    )
    sid = app.sessions.create("nate", "token")
    view = httpx.get(f"{base}/api/graph", cookies={server.COOKIE: sid}).json()
    gate = {"Authorization": "Bearer gate"}
    for person in view["people"]:
        asked = httpx.get(f"{base}/api/standing?id={person['id']}", headers=gate).json()
        assert (person["standing"], person["until"]) == (
            asked["standing"],
            asked["until"],
        )
    assert {p["id"]: p["standing"] for p in view["people"]}[2] == "denounced"


def test_horizon_app_serves_the_same_routes(running, monkeypatch):
    app, _, _ = running
    from contributor_graph import server as horizon

    # server.py imports main.py as `main`, a second copy of this module
    monkeypatch.setattr(horizon, "_app", app)
    monkeypatch.setattr(horizon.graph, "now", server.now)
    sid = app.sessions.create("nate", "token")
    transport = httpx.ASGITransport(app=horizon.mcp.http_app())

    async def calls() -> None:
        await _horizon_calls(transport, sid, horizon, monkeypatch)

    asyncio.run(calls())


async def _horizon_calls(transport, sid, horizon, monkeypatch) -> None:
    async with httpx.AsyncClient(transport=transport, base_url="http://test") as client:
        assert (await client.get("/health")).json() == {"ok": True}
        page = await client.get("/")
        assert page.headers["content-type"].startswith("text/html")
        assert (await client.get("/api/standing?id=2")).status_code == 401
        found = await client.get(
            "/api/standing?id=2", headers={"Authorization": "Bearer gate"}
        )
        assert found.json()["standing"] == "vouched"
        view = await client.get("/api/graph", cookies={server.COOKIE: sid})
        assert [p["login"] for p in view.json()["people"]] == ["alice", "bob"]
        assert view.headers["cache-control"] == "no-store"
        assert (await client.post("/api/vouch", json={})).status_code == 403
        monkeypatch.setattr(horizon.graph, "MAX_BODY", 10)
        big = await client.post(
            "/api/vouch", content=b"x" * 20, headers={"X-Graph": "1"}
        )
        assert big.status_code == 413

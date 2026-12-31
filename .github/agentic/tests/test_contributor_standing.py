"""Exercise the memory tool through MCP and the graph's actual gate handler."""

import asyncio
from datetime import UTC, datetime

import httpx
import pytest
from fastmcp import Client

import memory_server
from contributor_graph import main as graph
from flows.vouch import VOUCH, MemoryStore, vouch_record


@pytest.fixture
def requests_seen(monkeypatch):
    monkeypatch.setenv("GITHUB_TOKEN", "github-only")
    monkeypatch.setenv("CONTRIBUTOR_GRAPH_URL", "https://graph.example/")
    monkeypatch.setenv("CONTRIBUTOR_GRAPH_TOKEN", "gate-only")
    seen = []
    real = httpx.Client

    def client(**kwargs):
        def send(request):
            seen.append(request)
            return replies.pop(0)(request)

        return real(transport=httpx.MockTransport(send), **kwargs)

    replies = []
    monkeypatch.setattr(memory_server.httpx, "Client", client)
    return seen, replies


def lookup(login):
    async def call():
        async with Client(memory_server.mcp) as client:
            tools = {t.name: t for t in await client.list_tools()}
            tool = tools["contributor_standing"]
            assert tool.annotations.read_only_hint
            return await client.call_tool(
                tool.name, {"login": login}, raise_on_error=False
            )

    return asyncio.run(call())


@pytest.mark.parametrize(
    "kind,expected",
    [
        ("vouch", "vouched"),
        ("skeptical", "skeptical"),
        ("denounce", "denounced"),
        (None, "unknown"),
    ],
)
def test_lookup_uses_current_account_id(requests_seen, monkeypatch, kind, expected):
    seen, replies = requests_seen
    monkeypatch.setenv("GATE_TOKEN", "gate-only")
    now = datetime(2026, 1, 1, tzinfo=UTC)
    monkeypatch.setattr(graph, "now", lambda: now)
    store = MemoryStore()
    # The current login used to belong to someone else.
    store.append(
        VOUCH, vouch_record({"id": 1, "login": "Alice"}, "denounce", "reviewer", now)
    )
    if kind:
        store.append(
            VOUCH,
            vouch_record(
                {"id": 2, "login": "old-name"},
                kind,
                "reviewer",
                now,
                reason="private reason",
                expires=datetime(2026, 2, 1, tzinfo=UTC),
            ),
        )
    app = graph.App(graph.GraphCache(store), "https://graph.example")

    def gate(request):
        result = graph.handle(
            app, request.method, request.url.raw_path.decode(), request.headers
        )
        return httpx.Response(result.status, content=result.body)

    replies.extend(
        [lambda _: httpx.Response(200, json={"login": "Alice", "id": 2}), gate]
    )
    result = lookup("alice")
    assert not result.is_error
    assert result.structured_content == {
        "id": 2,
        "login": "Alice",
        "standing": expected,
        "until": "2026-02-01T00:00:00.000Z" if kind else None,
    }
    assert "private reason" not in str(result.content)
    assert [(r.method, str(r.url), r.headers["Authorization"]) for r in seen] == [
        ("GET", "https://api.github.com/users/alice", "Bearer github-only"),
        ("GET", "https://graph.example/api/standing?id=2", "Bearer gate-only"),
    ]


@pytest.mark.parametrize("login", ["", "../users/other", "bob?x=1", "alice#bob"])
def test_invalid_login_never_leaves_server(requests_seen, login):
    assert lookup(login).is_error
    assert not requests_seen[0]


@pytest.mark.parametrize(
    "origin",
    [
        "http://graph.example",
        "https://graph.example@other.example",
        "https://graph.example/path",
    ],
)
def test_invalid_origin(requests_seen, monkeypatch, origin):
    monkeypatch.setenv("CONTRIBUTOR_GRAPH_URL", origin)
    assert lookup("alice").is_error
    assert not requests_seen[0]


@pytest.mark.parametrize("key", ["CONTRIBUTOR_GRAPH_URL", "CONTRIBUTOR_GRAPH_TOKEN"])
def test_unconfigured(requests_seen, monkeypatch, key):
    monkeypatch.delenv(key)
    result = lookup("alice")
    assert result.is_error and "configured" in str(result.content)
    assert not requests_seen[0]


@pytest.mark.parametrize(
    "source,status,body",
    [
        ("GitHub", 404, {}),
        ("GitHub", 429, {}),
        ("GitHub", 200, {"id": True, "login": "alice"}),
        ("GitHub", 200, {"id": 1, "login": "other"}),
        ("graph", 401, {}),
        ("graph", 503, {}),
        ("graph", 302, {}),
        ("graph", 200, {"id": 2, "standing": "vouched", "until": None}),
        ("graph", 200, {"id": True, "standing": "vouched", "until": None}),
        ("graph", 200, {"id": 1, "standing": "invalid", "until": None}),
        ("graph", 200, {"id": 1, "standing": "vouched", "until": "private reason"}),
        ("graph", 200, None),
        ("graph", 0, None),
    ],
)
def test_lookup_failure_is_not_unknown(requests_seen, source, status, body):
    seen, replies = requests_seen
    if source == "graph":
        replies.append(lambda _: httpx.Response(200, json={"login": "alice", "id": 1}))

    def error(request):
        if not status:
            raise httpx.ReadTimeout("gate-only")
        if body is None:
            return httpx.Response(status, text="gate-only")
        return httpx.Response(
            status,
            json={**body, "detail": "gate-only"},
            headers={"Location": "https://elsewhere.example/"},
        )

    replies.append(error)
    result = lookup("alice")
    assert result.is_error and source in str(result.content)
    assert "gate-only" not in str(result.content)
    assert len(seen) == (2 if source == "graph" else 1)

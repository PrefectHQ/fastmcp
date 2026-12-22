from __future__ import annotations

import pytest

from flows import runtime
from flows.memory import (
    MemoryConfig,
    best_per_item,
    documents,
    join_windows,
    memory_config,
    related,
    render,
    sync,
    windows,
)


def issue(number: int = 7, **extra) -> dict:
    return {
        "number": number,
        "title": "Client hangs on stdio exit",
        "state": "closed",
        "state_reason": "completed",
        "body": "Traceback: anyio.ClosedResourceError",
        "labels": [{"name": "bug"}],
        "user": {"login": "reporter", "type": "User"},
        "updated_at": "2026-11-20T00:00:00Z",
        "comments": 2,
        **extra,
    }


COMMENTS = [
    {
        "body": "same here on 4.2",
        "user": {"login": "someone", "type": "User"},
        "created_at": "2026-11-19T00:00:00Z",
    },
    {
        "body": "Found 1 possible duplicate issue",
        "user": {"login": "triage[bot]", "type": "Bot"},
        "created_at": "2026-11-19T01:00:00Z",
    },
]


def test_render_keeps_people_and_drops_bots():
    text = render(issue(), COMMENTS)
    assert text.startswith("#7: Client hangs on stdio exit")
    assert "State: closed (completed)" in text and "Labels: bug" in text
    assert "anyio.ClosedResourceError" in text
    assert "**someone** (2026-11-19): same here" in text
    assert "possible duplicate" not in text


def test_render_carries_what_triage_settled_on():
    outcome = {
        "destination": "decisions",
        "result": {
            "decision": "maintainer",
            "adversarial_review": {"decision": "maintainer"},
            "next_step": "Decide whether stdio exit should drain pending writes",
        },
    }
    text = render(issue(), COMMENTS, outcome)
    assert text.endswith(
        "Triage outcome: bin decisions, decision maintainer, reviewer maintainer. "
        "Decide whether stdio exit should drain pending writes"
    )
    # Its own notices still stay out, and no outcome means no line.
    assert "possible duplicate" not in text
    assert "Triage outcome" not in render(issue(), COMMENTS)


def test_sync_renders_each_item_with_its_outcome():
    written = []
    outcomes = {7: {"destination": "unchanged", "result": {"reason": "Closed"}}}
    sync([issue(comments=0)], lambda _: [], written.extend, outcome_of=outcomes.get)
    assert written[0]["text"].endswith("Triage outcome: bin unchanged. Closed")


def test_merged_pr_state_and_kind():
    pr = issue(pull_request={"merged_at": "2026-11-01T00:00:00Z"})
    doc = documents(pr, [])[0]
    assert doc["kind"] == "pr" and doc["state"] == "merged"
    assert doc["text"].startswith("fastmcp #7 (pr, merged): Client hangs")


def test_windows_overlap_and_cover_the_text():
    assert windows("short") == ["short"]
    text = " ".join(f"word{i}" for i in range(2000))
    parts = windows(text)
    assert len(parts) > 1
    assert all(len(part) <= 1000 for part in parts)
    assert parts[0][-100:] in parts[1]  # 200 characters of overlap
    assert parts[-1].endswith("word1999")


def test_windows_join_back_into_the_text():
    text = " ".join(f"word{i}" for i in range(2000))
    assert len(windows(text)) > 5
    assert join_windows(windows(text)) == text
    assert join_windows(windows("short")) == "short"


def test_documents_have_stable_ids_and_hash():
    first = documents(issue(body="x " * 2000), COMMENTS)
    again = documents(issue(body="x " * 2000), COMMENTS)
    assert [d["id"] for d in first] == [f"7:{i}" for i in range(len(first))]
    assert {d["content_hash"] for d in first} == {again[0]["content_hash"]}
    assert (
        documents(issue(body="changed"), COMMENTS)[0]["content_hash"]
        != first[0]["content_hash"]
    )


def test_best_per_item_keeps_first_chunk_of_each():
    rows = [{"number": 1}, {"number": 1}, {"number": 2}, {"number": 3}]
    assert [r["number"] for r in best_per_item(rows, 2)] == [1, 2]


def test_related_ranks_kinds_separately_and_excludes_itself():
    calls = []

    def search(text, kind, exclude, limit):
        calls.append((kind, exclude))
        base = 100 if kind == "issue" else 200
        return [
            {"number": base + n, "title": f"t{n}", "state": "open"} for n in (1, 1, 2)
        ]

    found = related(search, issue(), top_k=5)
    assert [c[0] for c in calls] == ["issue", "pr"]
    assert all(exclude == {7} for _, exclude in calls)
    assert [i["number"] for i in found["issues"]] == [101, 102]
    assert found["prs"][0]["url"] == "https://github.com/PrefectHQ/fastmcp/pull/201"
    assert "leads, not findings" in found["policy"]


def test_config_defaults_to_off():
    assert memory_config(None).mode == "off"
    assert memory_config({"memory": {"mode": "on"}}).mode == "on"
    assert memory_config({"memory": {"mode": "maybe"}}) == MemoryConfig()
    assert memory_config({"memory": {"top_k": 50}}) == MemoryConfig()


def test_sync_reads_comments_only_when_there_are_some():
    asked, written = [], []
    items = [issue(1), issue(2, comments=0), issue(3)]
    count = sync(
        items, lambda n: asked.append(n) or COMMENTS, written.append, batch_items=2
    )
    assert count == 3
    assert asked == [1, 3]
    assert [sorted({d["number"] for d in batch}) for batch in written] == [[1, 2], [3]]


@pytest.fixture
def config(monkeypatch):
    def use(value):
        monkeypatch.setattr(
            runtime.Variable, "get", staticmethod(lambda *a, **k: value)
        )

    return use


def test_assessment_is_unchanged_while_memory_is_off(config):
    config({})
    assert runtime.with_related({"evidence": {}}, issue()) == {"evidence": {}}


def test_memory_failure_never_stops_triage(config, monkeypatch):
    config({"memory": {"mode": "on"}})

    def broken(name):
        raise RuntimeError("no such block")

    monkeypatch.setattr(runtime, "secret_sync", broken)
    projected = runtime.with_related({"evidence": {}}, issue())
    assert projected["evidence"] == {}
    assert projected["related"] == {"unavailable": "RuntimeError: no such block"}


def test_assess_plan_gets_memory_tools_only_when_a_server_is_configured(tmp_path):
    import json
    from pathlib import Path

    from flows.plans import build_plans

    source = Path(__file__).resolve().parents[1] / "workflows"
    models = json.loads((source / "stack-models.json").read_text())
    models.pop("memory_server", None)
    (tmp_path / "stack-models.json").write_text(json.dumps(models))
    plain = build_plans(tmp_path)["assess"]["nodes"]["assess"]
    assert "mcp" not in plain and "triage_memory" not in plain["objective"]

    models["memory_server"] = {
        "url": "https://memory.example/mcp",
        "header_block_id": "b1",
    }
    (tmp_path / "stack-models.json").write_text(json.dumps(models))
    plans = build_plans(tmp_path)
    server = plans["assess"]["nodes"]["assess"]["mcp"]["mcpServers"]["triage_memory"]
    assert server["url"] == "https://memory.example/mcp"
    assert server["headers"]["Authorization"] == {"$ref": {"block_document_id": "b1"}}
    assert server["tools"] == ["search", "read"]
    assert "triage_memory search" in plans["assess"]["nodes"]["assess"]["objective"]
    assert "mcp" not in plans["reproduce"]["nodes"]["reproduce"]
    haiku = build_plans(tmp_path, "haiku")["assess"]["nodes"]["assess"]
    assert haiku["mcp"] == plans["assess"]["nodes"]["assess"]["mcp"]


def test_memory_server_search_and_read(monkeypatch):
    import asyncio

    import httpx
    from fastmcp import Client

    import memory_server

    class FakeIndex:
        def search(self, text, kind, exclude, limit):
            assert kind == "pr" and exclude == {7}
            return [
                {
                    "number": 9,
                    "title": "fix",
                    "state": "merged",
                    "text": "x" * 900,
                    "outcome": "Triage outcome: bin evidence.",
                },
                {"number": 9, "title": "fix", "state": "merged", "text": "y"},
                {"number": 10, "title": "other", "state": "open", "text": "z"},
            ]

        def outcome(self, number):
            return "Triage outcome: bin decisions." if number == 7 else ""

    monkeypatch.setattr(memory_server, "_index", FakeIndex())

    def handler(request: httpx.Request) -> httpx.Response:
        if request.url.path.endswith("/comments"):
            page = int(request.url.params["page"])
            later = {**COMMENTS[0], "body": "maintainer: decided"}
            return httpx.Response(200, json=COMMENTS * 50 if page == 1 else [later])
        return httpx.Response(200, json=issue())

    real = httpx.Client
    monkeypatch.setattr(
        memory_server.httpx,
        "Client",
        lambda **kw: real(transport=httpx.MockTransport(handler), **kw),
    )

    async def calls():
        async with Client(memory_server.mcp) as client:
            hits = (
                await client.call_tool(
                    "search", {"query": "hang", "kind": "pr", "exclude": [7]}
                )
            ).structured_content["result"]
            assert [h["number"] for h in hits] == [9, 10]
            assert len(hits[0]["snippet"]) == 600
            assert hits[0]["url"].endswith("/pull/9")
            assert hits[0]["triage_outcome"] == "Triage outcome: bin evidence."
            item = (await client.call_tool("read", {"number": 7})).structured_content
            assert item["state"] == "closed (completed)"
            assert item["triage_outcome"] == "Triage outcome: bin decisions."
            assert (
                "same here" in item["text"] and "possible duplicate" not in item["text"]
            )

    asyncio.run(calls())


@pytest.mark.parametrize("status", [403, 429])
def test_read_uses_the_index_when_github_is_rate_limited(monkeypatch, status):
    import asyncio

    import httpx
    from fastmcp import Client
    from fastmcp.exceptions import ToolError

    import memory_server

    item = issue(body=" ".join(f"word{i}" for i in range(1500)))
    rows = [
        {key: doc[key] for key in ("id", "text", "kind", "state")}
        for doc in documents(item, COMMENTS)
    ]

    class Row:
        def __init__(self, value):
            self.value = value

        def to_dict(self):
            return self.value

    class Namespace:
        def query(self, *, filters, include_attributes, **_):
            class Response:
                pass

            response = Response()
            # Ids sort as strings, so "7:10" comes before "7:2".
            found = sorted(rows, key=lambda row: row["id"]) if filters[2] == 7 else []
            response.rows = [Row({**row, "outcome": "settled"}) for row in found]
            return response

    index = object.__new__(memory_server.Index)
    index.namespace = Namespace()
    monkeypatch.setattr(memory_server, "_index", index)
    real = httpx.Client
    monkeypatch.setattr(
        memory_server.httpx,
        "Client",
        lambda **kw: real(
            transport=httpx.MockTransport(lambda request: httpx.Response(status)), **kw
        ),
    )

    async def calls():
        async with Client(memory_server.mcp) as client:
            found = (await client.call_tool("read", {"number": 7})).structured_content
            assert found["text"] == render(item, COMMENTS)
            assert found["state"] == "closed (completed)"
            assert found["url"].endswith("/issues/7")
            assert found["triage_outcome"] == "settled"
            assert "rate limit" in found["note"]
            with pytest.raises(ToolError):
                await client.call_tool("read", {"number": 8})

    asyncio.run(calls())
    assert len(rows) > 10


def test_committed_plans_match_the_generator():
    import json
    from pathlib import Path

    from flows.plans import CODE_PLAN_ROLES, TRIAGE_PLAN_ROLES, build_plans

    directory = Path(__file__).resolve().parents[1] / "workflows"
    for role, plan in build_plans(directory).items():
        if role in CODE_PLAN_ROLES | TRIAGE_PLAN_ROLES:
            assert not (directory / f"fastmcp-stack-{role}.plan.json").exists()
            continue
        committed = directory / f"fastmcp-stack-{role}.plan.json"
        assert json.loads(committed.read_text()) == plan, role


def test_triage_reviewer_checks_outcomes_against_memory():
    import json
    from pathlib import Path

    directory = Path(__file__).resolve().parents[1] / "workflows"
    plan = json.loads((directory / "fastmcp-stack-triage_review.plan.json").read_text())
    (node,) = plan["nodes"].values()
    assert node["mcp"]["mcpServers"]["triage_memory"]["tools"] == ["search", "read"]
    assert "maintainer decision it contradicts" in node["objective"]

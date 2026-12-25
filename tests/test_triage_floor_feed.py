import importlib.util
import json
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest

spec = importlib.util.spec_from_file_location(
    "triage_floor_feed", Path(__file__).parents[1] / "scripts" / "triage_floor_feed.py"
)
assert spec and spec.loader
feed = importlib.util.module_from_spec(spec)
spec.loader.exec_module(feed)

NOW = datetime(2026, 11, 22, 6, 0, tzinfo=UTC)


def test_merged_pull_request_is_merged():
    payload = {
        "action": "closed",
        "pull_request": {"number": 7, "title": "fix", "merged": True, "html_url": "u"},
        "sender": {"login": "jane", "type": "User"},
    }
    event = feed.to_event("pull_request_target", payload, NOW)
    assert event["kind"] == "merged"
    assert event["pr"] is True
    assert event["bot"] is False


def test_gate_label_is_gated():
    payload = {
        "action": "labeled",
        "label": {"name": feed.GATE_LABEL},
        "pull_request": {"number": 8, "title": "x"},
        "sender": {"login": "marvin[bot]", "type": "Bot"},
    }
    event = feed.to_event("pull_request_target", payload, NOW)
    assert event["kind"] == "gated"
    assert event["bot"] is True


def test_bot_comment_and_release():
    comment = {
        "action": "created",
        "issue": {"number": 3, "title": "q", "pull_request": {}},
        "sender": {"login": "triage[bot]", "type": "Bot"},
    }
    assert feed.to_event("issue_comment", comment, NOW)["kind"] == "botcomment"
    release = {
        "action": "published",
        "release": {"tag_name": "v4.2.4", "html_url": "r"},
        "sender": {"login": "nate"},
    }
    event = feed.to_event("release", release, NOW)
    assert event["kind"] == "release"
    assert "number" not in event


def test_opened_carries_the_authors_association():
    payload = {
        "action": "opened",
        "issue": {"number": 9, "title": "x", "author_association": "FIRST_TIMER"},
        "sender": {"login": "new", "type": "User"},
    }
    assert feed.to_event("issues", payload, NOW)["association"] == "FIRST_TIMER"


def test_closed_issue_carries_its_reason():
    payload = {
        "action": "closed",
        "issue": {"number": 9, "title": "x", "state_reason": "not_planned"},
        "sender": {"login": "nate", "type": "User"},
    }
    event = feed.to_event("issues", payload, NOW)
    assert event["kind"] == "closed"
    assert event["reason"] == "not_planned"


def test_gate_release_is_ungated_and_other_unlabels_are_recorded():
    gate = {
        "action": "unlabeled",
        "label": {"name": feed.GATE_LABEL},
        "pull_request": {"number": 8, "title": "x"},
        "sender": {"login": "marvin[bot]", "type": "Bot"},
    }
    assert feed.to_event("pull_request_target", gate, NOW)["kind"] == "ungated"
    other = {**gate, "label": {"name": "bug"}}
    event = feed.to_event("pull_request_target", other, NOW)
    assert event["kind"] == "unlabeled"
    assert event["label"] == "bug"


def test_opened_pr_carries_the_issues_it_closes():
    payload = {
        "action": "opened",
        "pull_request": {
            "number": 12,
            "title": "x",
            "body": "Fixes #6100, and closes: #6101. see #7",
        },
        "sender": {"login": "jane", "type": "User"},
    }
    assert feed.to_event("pull_request_target", payload, NOW)["links"] == [6100, 6101]
    payload["pull_request"]["body"] = "no links"
    assert "links" not in feed.to_event("pull_request_target", payload, NOW)


def test_uninteresting_actions_are_skipped():
    assert (
        feed.to_event("issues", {"action": "edited", "issue": {"number": 1}}, NOW)
        is None
    )
    assert feed.to_event("schedule", {}, NOW) is None


def test_fresh_cached_session_skips_login(tmp_path, monkeypatch):
    path = tmp_path / "s.json"
    path.write_text(
        json.dumps(
            {
                "did": "did:plc:x",
                "accessJwt": "a",
                "refreshJwt": "r",
                "at": (NOW - timedelta(minutes=5)).isoformat(),
            }
        )
    )
    monkeypatch.setattr(
        feed,
        "xrpc",
        lambda *a, **k: (_ for _ in ()).throw(AssertionError("no network")),
    )
    assert feed.session("https://pds", str(path), NOW) == ("did:plc:x", "a")


def test_stale_session_refreshes(tmp_path, monkeypatch):
    path = tmp_path / "s.json"
    path.write_text(
        json.dumps(
            {
                "did": "did:plc:x",
                "accessJwt": "a",
                "refreshJwt": "r",
                "at": (NOW - timedelta(hours=3)).isoformat(),
            }
        )
    )
    calls = []

    def fake(pds, method, body, token=None):
        calls.append(method)
        return {"did": "did:plc:x", "accessJwt": "a2", "refreshJwt": "r2"}

    monkeypatch.setattr(feed, "xrpc", fake)
    monkeypatch.delenv("GITHUB_OUTPUT", raising=False)
    assert feed.session("https://pds", str(path), NOW) == ("did:plc:x", "a2")
    assert calls == ["com.atproto.server.refreshSession"]
    assert json.loads(path.read_text())["refreshJwt"] == "r2"


def test_weekly_counts_cover_exactly_seven_days(monkeypatch):
    paths = []

    def fake(path, paginate=False):
        paths.append(path)
        return {"total_count": 0} if path.startswith("search/") else []

    monkeypatch.setattr(feed, "gh", fake)
    feed.snapshot(NOW)
    searches = [p for p in paths if p.startswith("search/")]
    assert searches
    assert all(">=2026-11-15T06:00:00Z" in p for p in searches)


def test_a_refused_search_publishes_the_open_list_with_the_last_counts(monkeypatch):
    def fake(path, paginate=False):
        if path.startswith("search/"):
            raise feed.RateLimited(1, "gh")
        return []

    week = {"opened": 9, "closed": 8, "merged": 7}
    stored = {"cid": "c", "value": {"updatedAt": "2026-11-22T05:00:00Z", "week": week}}
    bodies = []
    monkeypatch.setattr(feed, "gh", fake)
    monkeypatch.setattr(feed, "xrpc_get", lambda *a, **k: stored)
    monkeypatch.setattr(
        feed, "xrpc", lambda pds, method, body, token=None: bodies.append(body) or {}
    )
    snap = feed.snapshot(NOW)
    assert feed.put_snapshot("https://pds", "did:plc:x", "t", snap)[0]
    assert bodies[0]["record"]["week"] == week

    stored["value"] = {"updatedAt": "2026-11-22T05:00:00Z", **week, "flow": {}}
    feed.put_day("https://pds", "did:plc:x", "t", feed.day_record(snap, NOW), None)
    assert week.items() <= bodies[1]["record"].items()


def test_a_lost_swap_reads_the_last_counts_again(monkeypatch):
    first = {"opened": 1, "closed": 1, "merged": 1}
    second = {"opened": 2, "closed": 2, "merged": 2}
    reads = [
        {"cid": "c1", "value": {"updatedAt": "2026-11-22T05:00:00Z", "week": first}},
        {"cid": "c2", "value": {"updatedAt": "2026-11-22T05:30:00Z", "week": second}},
    ]
    bodies = []

    def write(pds, method, body, token=None):
        bodies.append(body)
        if len(bodies) == 1:
            raise RuntimeError("putRecord failed with HTTP 400")
        return {}

    monkeypatch.setattr(feed, "xrpc_get", lambda *a, **k: reads.pop(0))
    monkeypatch.setattr(feed, "xrpc", write)
    snap = {"updatedAt": "2026-11-22T06:00:00.000Z"}
    assert feed.put_snapshot("https://pds", "did:plc:x", "t", snap)[0]
    assert [body["record"]["week"] for body in bodies] == [first, second]


def test_only_a_rate_limit_is_let_through(monkeypatch):
    def failing(stderr):
        done = feed.subprocess.CompletedProcess([], 1, stdout="", stderr=stderr)
        monkeypatch.setattr(feed.subprocess, "run", lambda *a, **k: done)

    failing("gh: API rate limit exceeded for installation (HTTP 403)")
    assert feed.counts("2026-11-22") is None
    failing("gh: Bad credentials (HTTP 401)")
    with pytest.raises(feed.subprocess.CalledProcessError):
        feed.counts("2026-11-22")


def test_snapshot_gives_way_to_a_newer_one(monkeypatch):
    newer = {"cid": "c1", "value": {"updatedAt": "2026-11-22T06:00:05.000Z"}}
    monkeypatch.setattr(feed, "xrpc_get", lambda *a, **k: newer)
    monkeypatch.setattr(
        feed,
        "xrpc",
        lambda *a, **k: (_ for _ in ()).throw(AssertionError("must not write")),
    )
    assert feed.put_snapshot(
        "https://pds", "did:plc:x", "t", {"updatedAt": "2026-11-22T06:00:00.000Z"}
    ) == (False, None)


def test_snapshot_swaps_on_the_cid_it_read(monkeypatch):
    older = {"cid": "c1", "value": {"updatedAt": "2026-11-22T05:00:00.000Z"}}
    bodies = []
    monkeypatch.setattr(feed, "xrpc_get", lambda *a, **k: older)
    monkeypatch.setattr(
        feed, "xrpc", lambda pds, method, body, token=None: bodies.append(body) or {}
    )
    assert feed.put_snapshot(
        "https://pds", "did:plc:x", "t", {"updatedAt": "2026-11-22T06:00:00.000Z"}
    ) == (True, older["value"])
    assert bodies[0]["swapRecord"] == "c1"


def test_events_without_a_snapshot_publish_nothing(monkeypatch, capsys):
    monkeypatch.setenv("GITHUB_EVENT_NAME", "issue_comment")
    monkeypatch.setattr("sys.argv", ["feed", "--dry-run"])
    assert feed.main() == 0
    assert "nothing to publish" in capsys.readouterr().out


def row(n, *, pr=True, labels=(), draft=False, bot=False, days=10, idle=1):
    return {
        "n": n,
        "pr": pr,
        "labels": list(labels),
        "draft": draft,
        "bot": bot,
        "created": (NOW - timedelta(days=days)).isoformat(),
        "updated": (NOW - timedelta(days=idle)).isoformat(),
    }


def test_day_counts_match_the_floors_buckets():
    items = [
        row(1, pr=False, idle=40),
        row(2, labels=["missing-issue-link"], bot=True),
        row(3, bot=True),
        row(4, draft=True),
        row(5, days=10),
        row(6, days=30),
        row(7, days=50),
    ]
    counts = feed.day_counts(items, NOW)
    assert counts == {
        "issues": 1,
        "ready": 3,
        "gated": 1,
        "drafts": 1,
        "bots": 1,
        "readyWaitDays": 30,
        "stalePermille": 143,
    }


def test_flow_counts_moves_between_stages():
    before = [row(1, labels=["missing-issue-link"]), row(2), row(3, pr=False)]
    after = [row(1), row(4, labels=["missing-issue-link"]), row(3, pr=False)]
    assert feed.flow(before, after) == {
        "issues": {"in": 0, "out": 0},
        "gate": {"in": 1, "out": 1},
        "ready": {"in": 1, "out": 1},
    }


def test_day_record_adds_this_runs_moves_to_the_days(monkeypatch):
    stored = {
        "cid": "c1",
        "value": {"flow": {"ready": {"in": 2, "out": 5}}},
    }
    bodies = []
    monkeypatch.setattr(feed, "xrpc_get", lambda *a, **k: stored)
    monkeypatch.setattr(
        feed, "xrpc", lambda pds, method, body, token=None: bodies.append(body) or {}
    )
    moved = {"ready": {"in": 1, "out": 0}, "gate": {"in": 0, "out": 1}}
    feed.put_day("https://pds", "did:plc:x", "t", {"day": "2026-11-22"}, moved)
    assert bodies[0]["rkey"] == "prefecthq.fastmcp:2026-11-22"
    assert bodies[0]["swapRecord"] == "c1"
    assert bodies[0]["record"]["flow"] == {
        "issues": {"in": 0, "out": 0},
        "gate": {"in": 0, "out": 1},
        "ready": {"in": 3, "out": 5},
    }


def test_comment_carries_an_excerpt_and_the_items_author():
    payload = {
        "action": "created",
        "issue": {"number": 5, "title": "t", "user": {"login": "reporter"}},
        "comment": {"body": "Thanks!\n\nCan you try " + "x" * 300},
        "sender": {"login": "nate", "type": "User"},
    }
    event = feed.to_event("issue_comment", payload, NOW)
    assert event["author"] == "reporter"
    assert event["excerpt"].startswith("Thanks! Can you try")
    assert len(event["excerpt"]) == 160


def test_new_commits_are_pushed_not_updated():
    payload = {
        "action": "synchronize",
        "pull_request": {"number": 7, "title": "fix"},
        "sender": {"login": "jane", "type": "User"},
    }
    assert feed.to_event("pull_request_target", payload, NOW)["kind"] == "pushed"


def test_an_older_run_keeps_the_newer_counts(monkeypatch):
    stored = {
        "cid": "c1",
        "value": {
            "day": "2026-11-22",
            "ready": 9,
            "updatedAt": "2026-11-22T06:00:00.000Z",
        },
    }
    bodies = []
    monkeypatch.setattr(feed, "xrpc_get", lambda *a, **k: stored)
    monkeypatch.setattr(
        feed, "xrpc", lambda pds, method, body, token=None: bodies.append(body) or {}
    )
    older = {"day": "2026-11-22", "ready": 4, "updatedAt": "2026-11-22T05:00:00.000Z"}
    feed.put_day("https://pds", "did:plc:x", "t", older, {"ready": {"in": 1, "out": 0}})
    assert bodies[0]["record"]["ready"] == 9
    assert bodies[0]["record"]["flow"]["ready"] == {"in": 1, "out": 0}


def test_pr_events_carry_size_reviewer_assignee_and_draft():
    pull = {
        "number": 4,
        "title": "x",
        "additions": 10,
        "deletions": 2,
        "changed_files": 3,
    }
    sender = {"login": "jane", "type": "User"}
    reopened = feed.to_event(
        "pull_request_target",
        {"action": "reopened", "pull_request": pull, "sender": sender},
        NOW,
    )
    assert reopened["kind"] == "reopened"
    assert (reopened["additions"], reopened["deletions"], reopened["files"]) == (
        10,
        2,
        3,
    )
    requested = {
        "action": "review_requested",
        "pull_request": pull,
        "requested_team": {"slug": "maintainers"},
        "sender": sender,
    }
    assert (
        feed.to_event("pull_request_target", requested, NOW)["reviewer"]
        == "maintainers"
    )
    assigned = {
        "action": "assigned",
        "issue": {"number": 5},
        "assignee": {"login": "nate"},
        "sender": sender,
    }
    event = feed.to_event("issues", assigned, NOW)
    assert (event["kind"], event["assignee"]) == ("assigned", "nate")
    drafted = {"action": "converted_to_draft", "pull_request": pull, "sender": sender}
    assert feed.to_event("pull_request_target", drafted, NOW)["kind"] == "drafted"


LEXICONS = Path(__file__).parents[1] / "scripts" / "lexicons"


def lexicon(nsid: str) -> dict:
    path = LEXICONS.joinpath(*nsid.split(".")).with_suffix(".json")
    doc = json.loads(path.read_text())
    assert doc["id"] == nsid
    return doc["defs"]["main"]["record"]


def assert_fits(record: dict) -> None:
    """The record's $type has a lexicon, and the record stays inside it."""
    schema = lexicon(record["$type"])
    assert set(schema["required"]) <= set(record)
    assert set(record) - {"$type"} <= set(schema["properties"])
    assert record["repo"] == feed.REPO


def test_floor_records_fit_their_lexicons():
    sender = {"login": "jane", "type": "User"}
    pull = {"number": 7, "title": "fix", "html_url": "u", "body": "fixes #3"}
    events = [
        ("pull_request", {"action": "opened", "pull_request": pull, "sender": sender}),
        ("issues", {"action": "labeled", "issue": pull, "label": {"name": "bug"}}),
        (
            "issue_comment",
            {"action": "created", "issue": pull, "comment": {"body": "hi"}},
        ),
        (
            "pull_request_review",
            {"pull_request": pull, "review": {"body": "ok", "state": "APPROVED"}},
        ),
        ("release", {"action": "published", "release": {"tag_name": "v1"}}),
    ]
    for name, payload in events:
        assert_fits(feed.to_event(name, {**payload, "sender": sender}, NOW))
    run = {
        "id": 123,
        "head_branch": "main",
        "event": "push",
        "status": "completed",
        "conclusion": "success",
        "name": "Tests",
        "updated_at": "2026-11-23T07:09:00Z",
    }
    assert_fits(feed.to_ci({"workflow_run": run})[1])
    flow_run = {
        "event": "prefect.flow-run.Running",
        "occurred": "2026-11-23T07:35:20+00:00",
        "id": "0b6a8d2e-1111-4222-8333-444455556666",
        "flow": "fastmcp-triage-intake",
        "created": "2026-11-23T07:35:12+00:00",
    }
    assert_fits(feed.to_run(flow_run)[1])
    stage = {
        "event": "fastmcp.triage.stage",
        "id": "1c2d3e4f-1111-4222-8333-444455556666",
        "occurred": "2026-11-24T06:00:00+00:00",
        "payload": {"number": 1, "stage": "verify", "outcome": "fixed"},
    }
    assert_fits(feed.to_stage(stage)[1])


def test_every_lexicon_is_named_for_its_path():
    for path in LEXICONS.rglob("*.json"):
        doc = json.loads(path.read_text())
        assert path.relative_to(LEXICONS).with_suffix("").parts == tuple(
            doc["id"].split(".")
        )
        assert doc["id"].startswith(
            (
                "io.prefect.security.",
                "io.prefect.triage.floor.",
                "io.prefect.triage.work.",
            )
        )


def test_slim_keeps_assignees_and_the_issues_a_pr_closes():
    base = {
        "number": 9,
        "user": {"login": "jane", "type": "User"},
        "labels": [],
        "assignees": [{"login": "kim"}],
        "created_at": "2026-12-01T00:00:00Z",
        "updated_at": "2026-12-01T00:00:00Z",
    }
    pr = feed.slim(
        base
        | {
            "pull_request": {},
            "body": "Fixes #12, closes PrefectHQ/fastmcp#13 and "
            "resolves https://github.com/PrefectHQ/fastmcp/issues/14; see #15",
        }
    )
    assert pr["asg"] == ["kim"]
    assert pr["links"] == [12, 13, 14]
    issue = feed.slim(base | {"body": "fixes #12"})
    assert issue["links"] == []


def test_plan_record_is_the_item_plan_shape_without_scripts():
    published = json.loads(
        (Path(__file__).parents[1] / ".github/agentic/code-plans/item.json").read_text()
    )
    record = feed.plan_record(published, datetime(2026, 12, 18, tzinfo=UTC))
    ids = [node["id"] for node in record["nodes"]]
    assert ids[0] == "prepare" and ids[-1] == "deliver"
    assert {"from": "review", "to": "deliver"} in record["edges"]
    text = json.dumps(record)
    assert "script" not in text and "connection" not in text and "__" not in text

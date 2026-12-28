from datetime import UTC, datetime, timedelta

import pytest
from pydantic import ValidationError

import flows.audit as audit
import flows.digest as digest
from flows.plans import OUTPUTS, Digest

NOW = datetime(2026, 11, 24, 13, tzinfo=UTC)
BOT = {"login": "fastmcp-triage-reviewer[bot]", "type": "Bot"}
NATE = {"login": "zzstoatzz", "type": "User"}


def at(hours: float) -> str:
    return (NOW - timedelta(hours=hours)).isoformat().replace("+00:00", "Z")


def event(kind: str, number: int, hours: float, actor=BOT, label="", pr=False) -> dict:
    issue = {"number": number}
    if pr:
        issue["pull_request"] = {}
    return {
        "event": kind,
        "issue": issue,
        "actor": actor,
        "label": {"name": label} if label else None,
        "created_at": at(hours),
    }


@pytest.fixture(autouse=True)
def no_earlier_report(monkeypatch):
    monkeypatch.setattr(audit, "last_report", lambda: None)


def test_morning_digest_keeps_the_audit_report_and_posts_once(monkeypatch):
    sent, kept = [], []
    monkeypatch.setattr(digest, "post", lambda text, asks: sent.append(text))
    monkeypatch.setattr(audit, "retain", kept.append)
    mistake = {
        "number": 7,
        "write": "needs MRE",
        "why": "it reproduced",
        "undo": "remove it",
    }
    decision = {"mistakes": [mistake], "post": True, "text": "#7", "why": "one"}
    context = {"mode": "morning", "audit": {"decision_outcomes": {}}}

    delivery = digest.deliver(decision, context)["delivery"]

    assert sent == ["#7"]
    assert kept[0]["mistakes"] == [mistake]
    assert delivery == {"posted": True, "mistakes": [7], "why": "one"}


def test_check_digest_keeps_no_audit_report(monkeypatch):
    kept = []
    monkeypatch.setattr(digest, "post", lambda text, asks: None)
    monkeypatch.setattr(audit, "retain", kept.append)
    decision = {"post": False, "text": "", "why": "nothing new"}

    digest.deliver(decision, {"mode": "check", "audit": None, "recent": []})

    assert kept == []


def test_recent_events_stop_at_the_window():
    pages = {1: [event("labeled", 1, 1, label="needs MRE"), event("closed", 2, 30)]}
    found = audit.recent_events(
        lambda path: pages[int(path.rsplit("=", 1)[1])], NOW - timedelta(hours=26)
    )
    assert [e["issue"]["number"] for e in found] == [1]


def test_automated_writes_are_clock_labels_and_closures_on_issues():
    events = [
        event("labeled", 1, 1, label="needs MRE"),
        event("labeled", 2, 1, label="needs:triage"),
        event("labeled", 3, 1, label="needs MRE", actor=NATE),
        event("closed", 4, 2, actor={"login": "github-actions[bot]", "type": "Bot"}),
        event("closed", 5, 2, pr=True),
    ]
    writes = audit.automated_writes(events)
    assert [(w["number"], w["write"]) for w in writes] == [
        (1, "added needs MRE"),
        (4, "closed"),
    ]


def test_reversals_are_people_undoing_automation():
    # #6630: the triage app added needs MRE, and a maintainer took it off.
    events = [
        event("unlabeled", 6630, 1, actor=NATE, label="needs MRE"),
        event("unlabeled", 7, 1, actor=NATE, label="needs MRE"),
        event("reopened", 8, 1, actor=NATE),
        event("unlabeled", 9, 1, actor=NATE, label="server"),
    ]
    history = {
        6630: [event("labeled", 6630, 50, label="needs MRE")],
        7: [event("labeled", 7, 50, actor=NATE, label="needs MRE")],
        8: [
            event(
                "closed", 8, 50, actor={"login": "github-actions[bot]", "type": "Bot"}
            )
        ],
        9: [],
    }
    found = audit.reversals(events, history.__getitem__)
    assert [(r["number"], r["write"], r["undone_by"]) for r in found] == [
        (6630, "added needs MRE", "zzstoatzz"),
        (8, "closed", "zzstoatzz"),
    ]


def test_clocks_list_open_issues_by_label():
    def pages(path):
        if "needs%20MRE" in path:
            return [{"number": 3}, {"number": 1, "pull_request": {}}]
        if "potential-duplicate" in path:
            return [{"number": 3}, {"number": 2}]
        return []

    assert audit.clocks(pages) == [
        {"number": 2, "labels": ["potential-duplicate"]},
        {"number": 3, "labels": ["needs MRE", "potential-duplicate"]},
    ]


def test_subject_keeps_the_latest_human_comments():
    def request(path):
        return {
            "title": "t",
            "state": "open",
            "user": NATE,
            "labels": [{"name": "bug"}],
            "body": "b",
        }

    def pages(path):
        assert path.endswith("/comments")
        older = [{"user": NATE, "body": f"old {n}"} for n in range(120)]
        return older + [
            {"user": BOT, "body": "Thanks for the report."},
            {"user": NATE, "author_association": "MEMBER", "body": "real bug"},
        ]

    item = audit.subject(request, pages, 5)
    assert len(item["comments"]) == 5
    assert item["comments"][-1] == {
        "author": "zzstoatzz",
        "association": "MEMBER",
        "body": "real bug",
    }
    assert item["labels"] == ["bug"]


def test_audit_verdicts_ride_on_the_digest():
    assert "audit" not in OUTPUTS
    Digest.model_validate(
        {"mistakes": [], "decisions": [], "post": False, "text": "", "why": "checked 4"}
    )
    with pytest.raises(ValidationError):
        Digest.model_validate({"mistakes": [], "post": False, "text": "", "why": ""})


def test_keep_carries_the_gathered_decision_outcomes(monkeypatch):
    """The report carries the outcomes gather counted, not only the verdicts."""
    kept = []
    monkeypatch.setattr(audit, "retain", kept.append)
    context = {
        "decision_outcomes": {"open": 1},
        "decisions": [
            {
                "issue_number": 7268,
                "pr_number": 7269,
                "action": "assign_issue",
                "assignee": "anh-nguyenn",
                "outcome": "open",
                "days": 1,
                "pr_body": "long",
            }
        ],
    }
    audit.keep([], [], "none", context)

    assert kept[0]["decision_outcomes"] == {"open": 1}
    assert kept[0]["decision_records"] == [
        {
            "issue_number": 7268,
            "pr_number": 7269,
            "action": "assign_issue",
            "assignee": "anh-nguyenn",
            "outcome": "open",
            "days": 1,
        }
    ]


def test_bypassed_pr_is_followed_without_an_assignee():
    record = {
        "action": "assign_issue",
        "issue_number": 7244,
        "pr_number": 7247,
        "assignee": "PHLIH",
        "assigned": False,
        "bypassed": True,
        "at": "2026-12-13T00:00:00+00:00",
    }
    pages = {
        "repos/PrefectHQ/fastmcp/issues/7244": {"assignees": []},
        "repos/PrefectHQ/fastmcp/pulls/7247": {"state": "open", "merged_at": None},
    }
    found = audit.outcome(
        pages.get, record, audit.datetime(2026, 12, 14, tzinfo=audit.UTC)
    )
    assert found == {"outcome": "open", "days": 1}

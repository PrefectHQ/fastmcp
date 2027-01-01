"""Closing toward the goal, and hearing it when a close was wrong."""

from __future__ import annotations

import base64
from datetime import UTC, datetime, timedelta
from email.message import Message
from types import SimpleNamespace
from urllib.error import HTTPError

import pytest

from flows.backlog import (
    ASK_US,
    CANNOT_REOPEN,
    ROOT,
    WAY_BACK,
    BacklogConfig,
    asks,
    deliver_plans,
    due,
    gather,
    plan_writes,
    question_to_author,
    without_writes,
)
from flows.plans import Challenges, Dispositions
from flows.pressure import measure, per_run, pushed_back, releases, revisit_after

NOW = datetime(2026, 12, 29, 12, tzinfo=UTC)
OLD = "2026-12-28T00:00:00Z"
GOALS = {"issues": {"goal": 100, "slack": 0}, "prs": {"goal": 10, "slack": 2}}


def item(number: int, *, pr: bool = False, **extra) -> dict:
    return {
        "number": number,
        "state": "open",
        "title": f"item {number}",
        "body": "",
        "user": {"login": "someone", "type": "User"},
        "author_association": "NONE",
        "labels": [],
        "assignees": [],
        "created_at": OLD,
        "updated_at": OLD,
        **({"pull_request": {"merged_at": None}} if pr else {}),
        **extra,
    }


def open_items(issues: int, prs: int) -> list[dict]:
    return [item(n) for n in range(issues)] + [
        item(1000 + n, pr=True) for n in range(prs)
    ]


def pressure(issues: int, prs: int, records: dict | None = None) -> dict:
    return measure(GOALS, open_items(issues, prs), records or {})


def closed_record(number: int, reason: str = "not_now", **extra) -> dict:
    return {
        "number": number,
        "verdict": "CLOSE",
        "close_reason": reason,
        "act": "close",
        "done": True,
        "at": "2026-12-28T06:00:00+00:00",
        "item_updated_at": OLD,
        **extra,
    }


def judged(
    targets: list[dict],
    goals: dict | None,
    *,
    upheld: bool = True,
    evidence: dict | None = None,
    **proposal,
) -> list[dict]:
    """plan_writes over a not_now close of each item."""
    context = {
        "items": [
            {
                "number": target["number"],
                "kind": "pr" if "pull_request" in target else "issue",
                "state": target["state"],
                "updated_at": target["updated_at"],
                **(evidence or {}),
            }
            for target in targets
        ],
        **({"pressure": goals} if goals else {}),
        "main_sha": "d" * 40,
    }
    proposed = {
        "verdict": "CLOSE",
        "confidence": "high",
        "why": "nobody has hit it",
        "close_reason": "not_now",
        "public_note": "Nothing shows this is needed right now.",
        **proposal,
    }
    state = {f"{ROOT}/issues/{t['number']}": t for t in targets}
    state |= {f"{ROOT}/pulls/{t['number']}": {**t, "draft": False} for t in targets}
    return plan_writes(
        context,
        Dispositions.model_validate(
            {
                "items": [{"number": t["number"], **proposed} for t in targets],
                "why": "checked",
            }
        ),
        Challenges.model_validate(
            {
                "items": [
                    {"number": t["number"], "upheld": upheld, "why": "tried"}
                    for t in targets
                ],
                "why": "checked",
            }
        ),
        state.get,
        lambda *_: "not used",
        set(),
        NOW,
    )


def test_pace_follows_how_far_over_the_goal_each_kind_is():
    config = BacklogConfig(per_run=2, revisit_days=12)
    assert per_run(config, None) == 2
    assert per_run(config, pressure(50, 5)) == 2
    assert per_run(config, pressure(50, 25)) == 5
    # One agent call judges at most eight items.
    assert per_run(config, pressure(50, 100)) == 8
    over = pressure(100, 30)
    assert revisit_after(config, over, "pr") == timedelta(days=4)
    assert revisit_after(config, over, "issue") == timedelta(days=12)


def test_going_over_the_goal_does_not_undo_verdicts_that_stand():
    record = {
        "number": 1,
        "verdict": "KEEP",
        "confidence": "high",
        "why": "waiting on a release",
        "needed_by": "#5",
        "change": "Wait for the release.",
        "waits": True,
        "code": [{"path": "a.py", "line": "def title():", "shows": "It is kept here."}],
        "upheld": True,
        "done": True,
        "item_updated_at": OLD,
        "at": "2026-12-29T00:00:00+00:00",
    }
    assert not due(item(1), record, BacklogConfig(), NOW, pressure(101, 0))
    # Nobody was told about a KEEP, so one that lacks what a KEEP needs now is judged
    # again. What an author was told stands.
    del record["waits"]
    assert due(item(1), record, BacklogConfig(), NOW, pressure(101, 0))
    record["verdict"] = "ASSIGN"
    assert not due(item(1), record, BacklogConfig(), NOW, pressure(101, 0))


@pytest.mark.parametrize("pr", [False, True])
def test_not_now_closes_stop_at_the_goal(pr):
    targets = [item(n, pr=pr) for n in (1, 2, 3)]
    goals = pressure(102, 5) if not pr else pressure(5, 12)
    plans = judged(targets, goals)
    assert [plan["act"] for plan in plans] == ["close", "close", None]
    assert "than the goal allows" in plans[2]["held"]


def test_other_closes_use_up_the_room_first():
    not_now, worthless = item(1), item(2)
    context = {
        "items": [
            {
                "number": target["number"],
                "kind": "issue",
                "state": "open",
                "updated_at": OLD,
            }
            for target in (not_now, worthless)
        ],
        "pressure": pressure(101, 0),
        "main_sha": "d" * 40,
    }
    items = [
        {
            "number": number,
            "verdict": "CLOSE",
            "confidence": "high",
            "why": "checked",
            "close_reason": reason,
            "public_note": "Nothing here is a report about the library.",
        }
        for number, reason in ((1, "not_now"), (2, "low_value"))
    ]
    plans = plan_writes(
        context,
        Dispositions.model_validate({"items": items, "why": "checked"}),
        Challenges.model_validate(
            {
                "items": [
                    {"number": n, "upheld": True, "why": "tried"} for n in (1, 2)
                ],
                "why": "checked",
            }
        ),
        {f"{ROOT}/issues/{t['number']}": t for t in (not_now, worthless)}.get,
        lambda *_: "not used",
        set(),
        NOW,
    )
    assert {p["disposition"].number: p["act"] for p in plans} == {1: None, 2: "close"}


def test_a_close_counts_again_what_other_runs_closed():
    targets = [item(1), item(2)]
    state = {f"{ROOT}/issues/{t['number']}": t for t in targets}
    left = [102]

    def request(path, body=None, *, method=None):
        if method == "PATCH":
            state[path] = {**state[path], **body}
            left[0] -= 1
            # Another run closes one at the same time.
            left[0] -= 1

    plans = judged(targets, pressure(102, 0))
    assert [plan["act"] for plan in plans] == ["close", "close"]
    records, decisions = deliver_plans(
        plans,
        "on",
        request,
        state.get,
        {1: "issue", 2: "issue"},
        NOW,
        lambda kind: left[0] > 100,
    )
    assert [r["done"] for r in records] == [True, None] and len(decisions) == 1
    assert "than the goal allows" in records[1]["held"]
    assert state[f"{ROOT}/issues/2"]["state"] == "open"


def test_a_reply_waits_while_writes_are_off():
    plans = [
        *judged([item(1, state="closed")], None),
        *judged([item(2, state="closed")], None, upheld=False),
        *judged([item(3)], pressure(900, 0)),
    ]
    kept = without_writes(plans)
    assert [e["disposition"].number for e in kept] == [3]
    assert kept[0]["act"] is None


def test_nothing_closes_as_not_now_until_the_setting_is_on():
    [plan] = judged([item(1)], None)
    assert plan["act"] is None and "than the goal allows" in plan["held"]


@pytest.mark.parametrize(
    "extra, evidence, proposal, held",
    [
        ({}, {"came_back": "not_now"}, {}, "came back"),
        ({}, {"came_back": "not_now"}, {"close_reason": "low_value"}, "came back"),
        ({"labels": [{"name": "breaking change"}]}, {}, {}, "breaking change"),
        ({"title": "[DNM] try this"}, {}, {}, "holding it back"),
        ({"author_association": "MEMBER"}, {}, {}, "a maintainer opened it"),
        ({"body": "a vulnerability"}, {}, {}, "security"),
    ],
)
def test_pressure_never_overrides_what_protects_an_item(
    extra, evidence, proposal, held
):
    target = item(1, pr="DNM" in extra.get("title", ""), **extra)
    [plan] = judged([target], pressure(900, 90), evidence=evidence, **proposal)
    assert plan["act"] is None and held in plan["held"]


def test_a_reply_from_a_person_after_the_close_brings_an_item_back():
    def comment(number: int, at: str, kind: str = "User") -> dict:
        return {
            "issue_url": f"https://api.github.com/{ROOT}/issues/{number}",
            "created_at": at,
            "user": {"login": "ada", "type": kind},
        }

    records = {
        1: closed_record(1),
        2: closed_record(2, "superseded"),
        3: closed_record(3),
        4: closed_record(4, done=False),
        5: {**closed_record(5), "act": "keep"},
    }
    late, early = "2026-12-29T09:00:00Z", "2026-12-28T01:00:00Z"
    comments = [
        comment(1, late),
        comment(1, "2026-12-29T10:00:00Z"),
        comment(2, "2026-12-29T08:00:00Z"),
        comment(3, early),
        comment(3, late, "Bot"),
        comment(4, late),
        comment(5, late),
        comment(6, late),
    ]
    assert pushed_back(comments, records) == [2, 1]


def test_what_came_back_is_judged_first_and_remembered():
    closed = item(1, state="closed")
    reopened = item(2, updated_at="2026-12-29T08:00:00Z")
    state = {f"{ROOT}/issues/1": closed}

    def read(path: str) -> object:
        if "/contents/" in path:
            return {"content": base64.b64encode(b"rules").decode()}
        return state.get(path)

    found = gather(
        read,
        lambda path: [reopened, item(3)] if "state=open" in path else [],
        NOW,
        BacklogConfig(per_run=3),
        {1: closed_record(1), 2: closed_record(2, "low_value")},
        set(),
        lambda number: None,
        lambda target: [],
        returned=[1],
    )
    assert [(i["number"], i["came_back"]) for i in found["items"]] == [
        (1, "not_now"),
        (3, None),
        (2, "low_value"),
    ]


@pytest.mark.parametrize(
    "proposal, upheld, act",
    [
        ({}, True, "stay_closed"),
        ({}, False, "reopen"),
        (
            {
                "verdict": "KEEP",
                "close_reason": None,
                "needed_by": "#5",
                "change": "Keep the title.",
                "waits": False,
                "code": [
                    {
                        "path": "a.py",
                        "line": "def title():",
                        "shows": "It is kept here.",
                    }
                ],
            },
            True,
            "reopen",
        ),
    ],
)
def test_a_closed_item_reopens_unless_both_agents_agree_it_should_not(
    proposal, upheld, act
):
    closed = item(1, state="closed")
    state = {f"{ROOT}/issues/1": closed}
    sent = []

    def request(path, body=None, *, method=None):
        sent.append((path, body, method))
        state[path] = {**closed, **body}

    plans = judged(
        [closed],
        pressure(900, 90),
        upheld=upheld,
        evidence={"came_back": "not_now"},
        **proposal,
    )
    records, decisions = deliver_plans(
        plans, "on", request, state.get, {1: "issue"}, NOW
    )
    assert plans[0]["act"] == act and records[0]["done"] and not decisions
    if act == "reopen":
        assert sent == [(f"{ROOT}/issues/1", {"state": "open"}, "PATCH")]
        assert records[0]["came_back"] == "not_now"
        assert measure(GOALS, [], {1: records[0]})["came_back_after_not_now"] == 1
    else:
        assert not sent and records[0]["came_back"] is None
        assert measure(GOALS, [], {1: records[0]})["closed_as_not_now"] == 1


def test_a_reply_after_the_evidence_was_read_is_not_lost():
    closed = item(1, state="closed")
    plans = judged([closed], pressure(900, 90), evidence={"came_back": "not_now"})
    replied = {**closed, "updated_at": "2026-12-28T23:59:00Z"}
    read = {f"{ROOT}/issues/1": replied}.get

    def request(*_args, **_kwargs):
        raise AssertionError("nothing to write")

    records, _ = deliver_plans(plans, "on", request, read, {1: "issue"}, NOW)
    # The record of the close stands, so the next run reads the new reply.
    assert records == []


def test_a_reopen_that_failed_is_tried_again():
    def request(path, body=None, *, method=None):
        raise OSError("GitHub is down")

    plans = judged([item(1, state="closed")], None, upheld=False)
    records, _ = deliver_plans(plans, "on", request, {}.get, {1: "issue"}, NOW)
    # The record of the close stands, so the reply still counts as unanswered.
    assert records == []


def test_a_pull_request_github_wont_reopen_gets_an_answer():
    sent = []

    def request(path, body=None, *, method=None):
        if method == "PATCH":
            raise HTTPError(path, 422, "Unprocessable", Message(), None)
        sent.append(body["body"])

    plans = judged([item(1, pr=True, state="closed")], None, upheld=False)
    records, _ = deliver_plans(plans, "on", request, {}.get, {1: "pr"}, NOW)
    assert sent == [CANNOT_REOPEN] and records[0]["done"]


def test_a_close_says_how_to_undo_it_and_takes_the_note_back_if_it_fails():
    sent = []

    def request(path, body=None, *, method=None):
        sent.append((path, body, method))
        if method == "PATCH":
            raise OSError("GitHub is down")
        return {"id": 77}

    plans = judged([item(1)], pressure(200, 0))
    records, _ = deliver_plans(
        plans, "on", request, {}.get, {1: "issue"}, NOW, lambda kind: True
    )
    assert WAY_BACK in sent[0][1]["body"]
    assert sent[-1] == (f"{ROOT}/issues/comments/77", None, "DELETE")
    assert records[0]["done"] is False


@pytest.mark.parametrize("reason", ["not_now", "not_shown"])
def test_a_close_for_want_of_need_is_never_the_maintainers_question(reason):
    record = closed_record(
        1, reason, done=False, upheld=True, held="someone is assigned to it"
    )
    assert asks({1: record}, [item(1)], set(), {}) == []


def test_releases_show_the_newest_of_each_line_and_what_opened_since():
    def release(tag: str, day: int, **extra) -> dict:
        return {"tag_name": tag, "published_at": f"2026-12-{day:02}T00:00:00Z", **extra}

    listed = [
        release("v4.2.13a1", 28, prerelease=True),
        release("v4.2.12", 27),
        release("v3.4.18", 27),
        release("@prefecthq/fastmcp-ts@1.21.0", 23),
        release("v4.2.11", 20),
    ]
    found = releases(
        listed,
        [
            item(1, created_at="2026-12-22T00:00:00Z"),
            item(2, created_at="2026-12-24T00:00:00Z"),
            item(3, created_at="2026-12-24T00:00:00Z", pr=True),
        ],
    )
    assert [r["tag"] for r in found["current"]] == [
        "v4.2.12",
        "v3.4.18",
        "@prefecthq/fastmcp-ts@1.21.0",
    ]
    assert [i["number"] for i in found["opened_since"]] == [2]


@pytest.mark.parametrize("allowed", [True, False])
def test_a_reply_reopens_a_pull_request_only_when_that_is_switched_on(allowed):
    closed = item(1, state="closed", pull_request={})
    contents = {"content": base64.b64encode(b"rules").decode()}

    def read(path: str) -> object:
        if path == f"{ROOT}/issues/1":
            return closed
        return contents if "/contents/" in path else None

    found = gather(
        read,
        lambda path: [],
        NOW,
        BacklogConfig(reopen_pull_requests=allowed),
        {1: closed_record(1)},
        set(),
        lambda number: None,
        lambda target: [],
        returned=[1],
    )
    assert [i["number"] for i in found["items"]] == ([1] if allowed else [])
    assert not BacklogConfig().reopen_pull_requests


def test_a_closed_pull_request_isnt_told_a_reply_reopens_it_while_that_is_off():
    sent = []

    def request(path, body=None, *, method=None):
        sent.append(body)
        return {"id": 77}

    plans = judged([item(1, pr=True)], pressure(200, 200))
    deliver_plans(
        plans, "on", request, {}.get, {1: "pr"}, NOW, lambda kind: True, reopening=False
    )
    assert ASK_US in sent[0]["body"] and WAY_BACK not in sent[0]["body"]

    ask = SimpleNamespace(public_note="The empty case still fails.")
    assert "a maintainer can reopen it" in question_to_author(
        ask, "ada", "", reopening=False
    )
    assert "a later reply opens it again" in question_to_author(ask, "ada", "")

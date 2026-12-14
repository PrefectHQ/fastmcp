from __future__ import annotations

from datetime import UTC, datetime, timedelta

import pytest
from pydantic import ValidationError

from flows.agentic_audit import outcome
from flows.agentic_backlog_pass import (
    MAX_WRITES,
    BacklogConfig,
    deliver_plans,
    plan_writes,
    select,
    summary,
)
from flows.agentic_code_nodes import AGENTIC_DIR, build_code_plans
from flows.agentic_stack_plans import (
    CODE_PLAN_ROLES,
    OUTPUTS,
    STANDALONE_ROLES,
    Challenges,
    Disposition,
    Dispositions,
)

NOW = datetime(2026, 12, 14, 12, tzinfo=UTC)
OLD = "2026-11-01T00:00:00Z"
ROOT = "repos/PrefectHQ/fastmcp"


def issue(number: int, **overrides) -> dict:
    return {
        "number": number,
        "state": "open",
        "title": f"item {number}",
        "body": "",
        "user": {"login": "someone", "type": "User"},
        "author_association": "NONE",
        "labels": [],
        "assignees": [],
        "updated_at": OLD,
        "created_at": OLD,
        **overrides,
    }


def disposition(number: int = 10, **overrides) -> dict:
    return {
        "number": number,
        "verdict": "CLOSE",
        "confidence": "high",
        "why": "repeats #5",
        "close_reason": "duplicate",
        "canonical": 5,
        "public_note": "Closing as a duplicate of #5.",
        **overrides,
    }


def batch(*items: dict) -> Dispositions:
    return Dispositions.model_validate({"items": list(items), "why": "checked"})


def challenges(*numbers: int, upheld: bool = True) -> Challenges:
    return Challenges.model_validate(
        {
            "items": [{"number": n, "upheld": upheld, "why": "tried"} for n in numbers],
            "why": "checked",
        }
    )


def context(*items: dict) -> dict:
    return {
        "items": [
            {
                "number": i["number"],
                "kind": "pr" if "pull_request" in i else "issue",
                "updated_at": i["updated_at"],
                **({"pull": i["_pull"]} if "_pull" in i else {}),
            }
            for i in items
        ]
    }


def reader(state: dict):
    return lambda path: state.get(path)


def never_assign(disposition, evidence):
    return "not used"


def test_backlog_roles_run_only_inside_their_code_plan():
    assert OUTPUTS["backlog"] is Dispositions
    assert OUTPUTS["backlog_challenge"] is Challenges
    assert {"backlog", "backlog_challenge"} <= STANDALONE_ROLES & CODE_PLAN_ROLES
    plan = build_code_plans(AGENTIC_DIR / "workflows")["backlog"]["plan"]
    assert list(plan["nodes"]) == ["gather", "backlog", "backlog_challenge", "deliver"]
    assert set(plan["nodes"]["backlog_challenge"]["inputs"]) == {
        "context",
        "dispositions",
    }
    assert set(plan["nodes"]["deliver"]["inputs"]) == {
        "context",
        "dispositions",
        "challenges",
    }


def test_dispositions_must_name_what_a_close_or_assignment_rests_on():
    with pytest.raises(ValidationError):
        Disposition.model_validate(disposition(close_reason=None))
    with pytest.raises(ValidationError):
        Disposition.model_validate(disposition(canonical=None))
    with pytest.raises(ValidationError):
        Disposition.model_validate(disposition(canonical=10))
    with pytest.raises(ValidationError):
        Disposition.model_validate(disposition(verdict="ASSIGN", close_reason=None))
    with pytest.raises(ValidationError):
        Disposition.model_validate(
            disposition(verdict="DECIDE", close_reason=None, canonical=None)
        )
    Disposition.model_validate(
        disposition(close_reason="abandoned", canonical=None, public_note="")
    )


def test_select_takes_the_longest_waiting_items_with_no_current_verdict():
    items = [
        issue(1, updated_at="2026-12-01T00:00:00Z"),
        issue(2, updated_at="2026-10-01T00:00:00Z"),
        issue(3, user={"login": "renovate[bot]", "type": "Bot"}),
        issue(4, labels=[{"name": "security"}]),
        issue(5, body="see GHSA-xxxx-yyyy"),
        issue(6),
        issue(7),
        issue(8, updated_at="2026-09-01T00:00:00Z"),
    ]
    records = {
        # unchanged since its verdict, and recent: skipped
        6: {"item_updated_at": OLD, "at": "2026-12-10T00:00:00Z"},
        # changed since: due again
        1: {"item_updated_at": OLD, "at": "2026-12-10T00:00:00Z"},
        # unchanged but past revisit_days: due again
        8: {"item_updated_at": "2026-09-01T00:00:00Z", "at": "2026-11-01T00:00:00Z"},
    }
    chosen = select(items, records, {7}, BacklogConfig(per_run=8), NOW)
    assert [i["number"] for i in chosen] == [8, 2, 1]
    assert len(select(items, {}, set(), BacklogConfig(per_run=1), NOW)) == 1


def test_upheld_duplicate_close_with_a_live_canonical_is_carried_out():
    target = issue(10)
    state = {f"{ROOT}/issues/10": target, f"{ROOT}/issues/5": issue(5)}
    plans = plan_writes(
        context(target),
        batch(disposition()),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    assert plans[0]["act"] == "close" and plans[0]["held"] is None


@pytest.mark.parametrize(
    "change, held",
    [
        ({"upheld": False}, "the challenger didn't uphold it"),
        ({"note": "Closing, see Horizon."}, "the public note"),
        ({"note": ""}, "the public note"),
        ({"author": "MEMBER"}, "a maintainer opened it"),
        ({"label": "breaking change"}, "`breaking change`"),
        ({"moved": True}, "changed since the evidence"),
        ({"held": True}, "someone else claimed it"),
        ({"canonical_closed": True}, "closed without landing"),
        ({"reason": "not_planned"}, "maintainer's call"),
        ({"security": True}, "security"),
    ],
)
def test_closes_are_held_unless_every_check_passes(change, held):
    target = issue(
        10,
        author_association="MEMBER" if change.get("author") else "NONE",
        labels=[{"name": change["label"]}] if change.get("label") else [],
        body="CVE-2026-1 details" if change.get("security") else "",
    )
    canonical = issue(5)
    if change.get("canonical_closed"):
        canonical = issue(5, state="closed", state_reason="not_planned")
    state = {
        f"{ROOT}/issues/10": {**target, "updated_at": "2026-12-13T00:00:00Z"}
        if change.get("moved")
        else target,
        f"{ROOT}/issues/5": canonical,
    }
    proposal = disposition(
        public_note=change.get("note", "Closing as a duplicate of #5."),
        close_reason=change.get("reason", "duplicate"),
    )
    plans = plan_writes(
        context(target),
        batch(proposal),
        challenges(10, upheld=change.get("upheld", True)),
        reader(state),
        never_assign,
        {10} if change.get("held") else set(),
        NOW,
    )
    assert plans[0]["act"] is None
    assert held in plans[0]["held"]


def test_already_fixed_needs_a_merged_fix():
    target = issue(10)
    fix = issue(5, pull_request={"merged_at": None})
    state = {f"{ROOT}/issues/10": target, f"{ROOT}/issues/5": fix}
    proposal = disposition(close_reason="already_fixed")
    args = (context(target), batch(proposal), challenges(10))
    plans = plan_writes(*args, reader(state), never_assign, set(), NOW)
    assert "hasn't merged" in plans[0]["held"]
    state[f"{ROOT}/issues/5"] = issue(5, pull_request={"merged_at": OLD})
    plans = plan_writes(*args, reader(state), never_assign, set(), NOW)
    assert plans[0]["act"] == "close"


def test_abandoned_close_is_only_for_idle_drafts_and_unlinked_prs():
    pull = issue(
        10, pull_request={"merged_at": None}, labels=[{"name": "missing-issue-link"}]
    )
    state = {
        f"{ROOT}/issues/10": pull,
        f"{ROOT}/pulls/10": {"draft": False, "labels": pull["labels"], "title": "x"},
    }
    proposal = disposition(
        close_reason="abandoned", canonical=None, public_note="Closing; idle."
    )
    plans = plan_writes(
        context(pull),
        batch(proposal),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    assert plans[0]["act"] == "close"
    recent = {**pull, "updated_at": (NOW - timedelta(days=2)).isoformat()}
    state[f"{ROOT}/issues/10"] = recent
    plans = plan_writes(
        context(recent),
        batch(proposal),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    assert "active in the last" in plans[0]["held"]
    state[f"{ROOT}/pulls/10"]["title"] = "[DNM] keep"
    state[f"{ROOT}/issues/10"] = pull
    plans = plan_writes(
        context(pull),
        batch(proposal),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    assert "holding it back" in plans[0]["held"]


def test_writes_stop_at_the_run_bound_and_other_verdicts_are_never_carried_out():
    numbers = list(range(10, 15))
    state = {f"{ROOT}/issues/5": issue(5)}
    targets = []
    for n in numbers:
        state[f"{ROOT}/issues/{n}"] = issue(n)
        targets.append(issue(n))
    proposals = [disposition(n) for n in numbers] + [
        disposition(
            20,
            verdict="MERGE",
            close_reason=None,
            canonical=None,
            public_note="",
        )
    ]
    plans = plan_writes(
        context(*targets, issue(20)),
        batch(*proposals),
        challenges(*numbers, 20),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    assert sum(1 for p in plans if p["act"]) == MAX_WRITES
    assert plans[-1]["act"] is None and plans[-1]["held"] is None


def test_assignments_use_intakes_checks():
    target = issue(10)
    state = {f"{ROOT}/issues/10": target}
    proposal = disposition(
        verdict="ASSIGN",
        close_reason=None,
        canonical=None,
        pr=11,
        assignee="dev",
        public_note="Assigned @dev; their PR reopens for review.",
    )
    seen = []

    def check(d, evidence):
        seen.append((d.pr, d.assignee))
        return None

    plans = plan_writes(
        context(target),
        batch(proposal),
        challenges(10),
        reader(state),
        check,
        set(),
        NOW,
    )
    assert plans[0]["act"] == "assign" and seen == [(11, "dev")]


def test_dry_run_records_every_verdict_and_writes_nothing():
    target = issue(10)
    state = {f"{ROOT}/issues/10": target, f"{ROOT}/issues/5": issue(5)}
    plans = plan_writes(
        context(target),
        batch(disposition()),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    records, decisions = deliver_plans(
        plans, "dry_run", None, reader(state), {10: "issue"}, NOW
    )
    assert decisions == []
    assert records[0]["act"] == "close" and records[0]["done"] is None
    assert records[0]["item_updated_at"] == OLD


def test_on_comments_closes_and_records_a_decision():
    target = issue(10)
    state = {f"{ROOT}/issues/10": target, f"{ROOT}/issues/5": issue(5)}
    calls = []

    def request(path, body, method=None):
        calls.append((path, body, method))
        if method == "PATCH":
            state[path] = {**state[path], "state": "closed"}

    plans = plan_writes(
        context(target),
        batch(disposition()),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    records, decisions = deliver_plans(
        plans, "on", request, reader(state), {10: "issue"}, NOW
    )
    assert calls[0] == (
        f"{ROOT}/issues/10/comments",
        {"body": "Closing as a duplicate of #5."},
        None,
    )
    assert calls[1] == (
        f"{ROOT}/issues/10",
        {"state": "closed", "state_reason": "duplicate"},
        "PATCH",
    )
    assert records[0]["done"] is True
    assert decisions[0]["action"] == "close" and decisions[0]["closed"] is True


def test_dropped_assignment_posts_nothing():
    target = issue(10)
    state = {f"{ROOT}/issues/10": target}
    calls = []
    plans = plan_writes(
        context(target),
        batch(
            disposition(
                verdict="ASSIGN",
                close_reason=None,
                canonical=None,
                pr=11,
                assignee="dev",
                public_note="Assigned @dev.",
            )
        ),
        challenges(10),
        reader(state),
        lambda d, e: None,
        set(),
        NOW,
    )
    records, decisions = deliver_plans(
        plans,
        "on",
        lambda path, body, method=None: calls.append(path),
        reader(state),
        {10: "issue"},
        NOW,
    )
    assert calls == [f"{ROOT}/issues/10/assignees"]
    assert decisions[0]["assigned"] is False


def test_summary_lists_what_waits_on_the_maintainer():
    text = summary(
        [
            {"number": 3, "verdict": "MERGE", "confidence": "high", "upheld": True},
            {
                "number": 4,
                "verdict": "DECIDE",
                "confidence": "medium",
                "upheld": True,
                "question": "Support X?",
            },
            {"number": 5, "verdict": "CLOSE", "done": True, "upheld": True},
        ]
    )
    assert "## Merge (sound, CI green) (1)" in text
    assert "Support X?" in text
    assert "#5" not in text


def test_audit_counts_a_reopened_close_as_overruled():
    record = {"action": "close", "issue_number": 10, "closed": True, "at": OLD}
    state = {f"{ROOT}/issues/10": issue(10)}
    assert outcome(reader(state), record, NOW)["outcome"] == "reopened"
    state[f"{ROOT}/issues/10"] = issue(10, state="closed")
    assert outcome(reader(state), record, NOW)["outcome"] == "closed"
    assert outcome(reader(state), {**record, "closed": False}, NOW) == {
        "outcome": "not_closed"
    }

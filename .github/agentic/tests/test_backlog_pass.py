from __future__ import annotations

import base64
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest
from pydantic import ValidationError

from flows import backlog
from flows.audit import outcome
from flows.backlog import (
    GATE_BYPASS,
    POLICY_FILES,
    WAY_BACK,
    BacklogConfig,
    accounts,
    asks,
    assign_checker,
    bundle,
    checks,
    deliver_plans,
    due,
    gather,
    machines,
    plan_writes,
    policy,
    record,
    select,
    summary,
    usable,
)
from flows.github import BurstConfig
from flows.plans import (
    AGENTIC_DIR,
    OUTPUTS,
    WORTH_DOING,
    Challenges,
    Disposition,
    Dispositions,
    build_code_plans,
)
from flows.triage import GATE_LABEL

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


CASE = {
    "ask": "Stop calls from failing?",
    "today": "Calls fail.",
    "after": "They work.",
    "pick": "yes",
    "because": "Someone hit it.",
    "noticeable": False,
    "attacked": "Tried an unset name; it still works.",
}


def disposition(number: int = 10, **overrides) -> dict:
    needed = overrides.get("verdict") in WORTH_DOING
    return {
        "needed_by": "#5: hit it running a weather server." if needed else "",
        "number": number,
        "verdict": "CLOSE",
        "confidence": "high",
        "why": "repeats #5",
        "close_reason": "duplicate",
        "canonical": 5,
        "public_note": "Closing as a duplicate of #5.",
        **overrides,
    }


def decided(number: int, verdict: str = "WAIT", **changes) -> dict:
    """A verdict with everything one of its kind needs."""
    needs = {"close_reason": None, "canonical": None, "pr": 11, "assignee": "dev"}
    return disposition(number, verdict=verdict, case=CASE, **needs) | changes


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


def never_assign(disposition, evidence, pending):
    return "not used"


def test_backlog_roles_run_only_inside_their_code_plan():
    assert OUTPUTS["backlog"] is Dispositions
    assert OUTPUTS["backlog_challenge"] is Challenges
    plan = build_code_plans(AGENTIC_DIR / "workflows")["backlog"]["plan"]
    assert list(plan["nodes"]) == [
        "gather",
        "backlog",
        "backlog_challenge",
        "prove",
        "deliver",
    ]
    # It runs contributors' code.
    assert plan["nodes"]["prove"]["runtime"]["env"] == {}
    assert set(plan["nodes"]["backlog_challenge"]["inputs"]) == {
        "context",
        "dispositions",
    }
    assert set(plan["nodes"]["deliver"]["inputs"]) == {
        "context",
        "dispositions",
        "challenges",
        "proofs",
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
        6: decided(6, item_updated_at=OLD, at="2026-12-10T00:00:00Z"),
        # changed since: due again
        1: decided(1, item_updated_at=OLD, at="2026-12-10T00:00:00Z"),
        # unchanged but past revisit_days: due again
        8: decided(
            8, item_updated_at="2026-09-01T00:00:00Z", at="2026-11-01T00:00:00Z"
        ),
    }
    chosen = select(items, records, {7}, BacklogConfig(per_run=8), NOW)
    assert [i["number"] for i in chosen] == [8, 2, 1]


def test_the_kind_furthest_over_its_goal_goes_first():
    items = [
        issue(1, updated_at=(NOW - timedelta(days=8)).isoformat()),
        issue(2, updated_at=(NOW - timedelta(days=20)).isoformat()),
        issue(3, updated_at=(NOW - timedelta(days=3)).isoformat(), pull_request={}),
    ]
    goals = {"issue": {"times_goal": 1.0}, "pr": {"times_goal": 5.0}}
    chosen = select(items, {}, set(), BacklogConfig(), NOW, goals)
    assert [i["number"] for i in chosen] == [2, 3, 1]


def test_a_flagged_duplicate_is_left_to_its_clock():
    # One reporter got the same notice twice, an hour apart (#7898).
    flagged = issue(1, labels=[{"name": "potential-duplicate"}])
    chosen = select([flagged, issue(2)], {}, set(), BacklogConfig(), NOW)
    assert [i["number"] for i in chosen] == [2]


def test_a_verdict_that_lacks_what_one_needs_now_is_judged_again_once():
    judged = {"at": NOW.isoformat(), "item_updated_at": OLD, "upheld": True}
    whole = decided(10, "FIX", change="Keep the title.")
    # Judged before a fix had to say who needs it, and before a question had a case.
    nobody = {**whole, "needed_by": "", "question": ""}
    asked = {**nobody, "verdict": "DECIDE", "question": "Should X?", "case": None}

    def again(verdict: dict, **changes) -> bool:
        record = {**verdict, **judged, **changes}
        return due(issue(10), record, BacklogConfig(), NOW)

    assert not again({**whole, "question": ""})
    assert again(nobody) and again(asked)
    # Its author was already told what to change.
    assert not again({**nobody, "verdict": "GUIDE"}, done=True)


def test_an_answered_question_is_picked_up_before_older_items():
    question = {
        **decided(2, "DECIDE"),
        "upheld": True,
        "item_updated_at": OLD,
        "at": "2026-12-10T00:00:00Z",
    }
    items = [issue(1), issue(2, updated_at="2026-12-13T00:00:00Z"), issue(3)]
    chosen = select(items, {2: question, 3: question}, set(), BacklogConfig(), NOW)
    assert [i["number"] for i in chosen] == [2, 1]


def test_upheld_duplicate_with_a_live_canonical_is_flagged_not_closed():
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
    assert plans[0]["act"] == "flag_duplicate" and plans[0]["held"] is None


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


@pytest.mark.parametrize("reason", ["not_planned", "low_value"])
@pytest.mark.parametrize(
    "proposed, item, gathered, held",
    [
        ({}, {}, {}, None),
        ({}, {}, {"maintainer_commented": False}, None),
        ({}, {}, {"linked": [{"kind": "pr", "state": "closed"}]}, None),
        ({"confidence": "medium"}, {}, {}, "high confidence"),
        ({}, {"pull_request": {"merged_at": None}}, {}, "maintainer's call"),
        ({}, {"assignees": [{"login": "someone"}]}, {}, "assigned"),
        ({}, {"author_association": "MEMBER"}, {}, "a maintainer opened it"),
        ({}, {}, {"maintainer_commented": True}, "has commented"),
        ({}, {}, {"linked": [{"kind": "pr", "state": "open"}]}, "open pull request"),
    ],
)
def test_judgment_closes_are_only_for_issues_nobody_took_up(
    reason, proposed, item, gathered, held
):
    target = issue(10, **item)
    evidence = context(target)
    evidence["items"][0].update(gathered)
    state = {
        f"{ROOT}/issues/10": target,
        f"{ROOT}/pulls/10": {"draft": False, "labels": [], "title": "x"},
    }
    proposal = disposition(
        close_reason=reason,
        canonical=None,
        public_note="FastMCP already rejects this input.",
        **proposed,
    )
    [plan] = plan_writes(
        evidence,
        batch(proposal),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    if held is None:
        assert plan["act"] == "close" and plan["held"] is None
    else:
        assert plan["act"] is None and held in plan["held"]


def test_an_early_maintainer_comment_counts_after_it_leaves_the_evidence():
    target = issue(10)
    talk = [{"author_association": "MEMBER", "body": "Confirmed."}] + [
        {"author_association": "NONE", "body": f"me too {n}"} for n in range(30)
    ]
    rows = {f"{ROOT}/issues/10/comments": talk}
    evidence = bundle(reader({}), lambda path: rows.get(path, []), target, None, [])
    assert all(c["association"] == "NONE" for c in evidence["comments"])
    assert evidence["maintainer_commented"]


@pytest.mark.parametrize(
    "item, gathered, held",
    [
        ({}, {}, None),
        ({"pull_request": {"merged_at": None}}, {}, None),
        ({"assignees": [{"login": "someone"}]}, {}, None),
        ({}, {"linked": [{"kind": "pr", "state": "open"}]}, None),
        ({}, {"came_back": "nobody_hit"}, "came back"),
        ({}, {"maintainer_commented": True}, "has commented"),
        ({"author_association": "MEMBER"}, {}, "a maintainer opened it"),
        ({"labels": [{"name": "security"}]}, {}, "security"),
    ],
)
def test_a_bug_nobody_hit_closes_with_its_pull_request_at_any_backlog(
    item, gathered, held
):
    target = issue(10, **item)
    evidence = context(target)
    evidence["items"][0].update(gathered)
    state = {
        f"{ROOT}/issues/10": target,
        f"{ROOT}/pulls/10": {"draft": False, "labels": [], "title": "x"},
    }
    proposal = disposition(
        close_reason="nobody_hit",
        canonical=None,
        public_note="We wait until someone runs into this.",
    )
    [plan] = plan_writes(
        evidence,
        batch(proposal),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    if held is None:
        assert plan["act"] == "close"
    else:
        assert plan["act"] is None
        assert held in plan["held"]


@pytest.mark.parametrize("verdict", sorted(WORTH_DOING))
def test_nothing_is_worth_work_until_it_names_who_needs_it(verdict):
    proposal = disposition(
        verdict=verdict, close_reason=None, pr=11, assignee="dev", case=CASE
    )
    batch(proposal)
    with pytest.raises(ValidationError, match="needs the person who needs it"):
        batch({**proposal, "needed_by": " "})


def test_low_value_close_tells_github_it_is_not_planned():
    target = issue(10)
    state = {f"{ROOT}/issues/10": target}
    sent = []

    def request(path, body, method="POST"):
        sent.append((path, body))
        if method == "PATCH":
            state[path] = {**target, **body}

    proposal = disposition(
        close_reason="low_value", canonical=None, public_note="Nothing to change here."
    )
    plans = plan_writes(
        context(target),
        batch(proposal),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    records, _ = deliver_plans(plans, "on", request, reader(state), {10: "issue"}, NOW)
    assert records[0]["done"]
    assert sent == [
        (
            f"{ROOT}/issues/10/comments",
            {"body": f"Nothing to change here.\n\n{WAY_BACK}"},
        ),
        (f"{ROOT}/issues/10", {"state": "closed", "state_reason": "not_planned"}),
    ]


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


def test_superseded_close_waits_for_the_replacement_to_merge():
    target = issue(10)
    replacement = issue(5, pull_request={"merged_at": None})
    state = {f"{ROOT}/issues/10": target, f"{ROOT}/issues/5": replacement}
    proposal = disposition(
        close_reason="superseded", public_note="Superseded by #5, which carries it."
    )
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


def test_every_upheld_close_is_carried_out_and_other_verdicts_never_are():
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
            case=CASE,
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
    assert all(plan["act"] for plan in plans[:-1])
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

    def check(d, evidence, pending):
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
    assert records[0]["act"] == "flag_duplicate" and records[0]["done"] is None
    assert records[0]["item_updated_at"] == OLD


def test_on_hands_a_duplicate_to_the_duplicate_lifecycle():
    target = issue(10)
    state = {f"{ROOT}/issues/10": target, f"{ROOT}/issues/5": issue(5)}
    calls = []

    def request(path, body, method=None):
        calls.append((path, body, method))
        if path.endswith("/labels"):
            issue_path = path.removesuffix("/labels")
            state[issue_path] = {
                **state[issue_path],
                "labels": [{"name": name} for name in body["labels"]],
            }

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
    path, body, method = calls[0]
    assert path == f"{ROOT}/issues/10/comments" and method is None
    # the phrase scripts/close_unanswered_issues.py looks for, then the note
    assert body["body"].lower().startswith("possible duplicate issue: #5")
    assert "Closing as a duplicate of #5." in body["body"]
    assert calls[1] == (
        f"{ROOT}/issues/10/labels",
        {"labels": ["potential-duplicate"]},
        None,
    )
    assert not any(method == "PATCH" for _, _, method in calls)
    assert records[0]["done"] is True
    assert decisions[0]["action"] == "close"
    assert decisions[0]["via"] == "potential-duplicate"


def test_on_comments_closes_and_records_a_decision():
    target = issue(10)
    fix = issue(5, pull_request={"merged_at": "2026-12-01T00:00:00Z"})
    state = {f"{ROOT}/issues/10": target, f"{ROOT}/issues/5": fix}
    calls = []

    def request(path, body, method=None):
        calls.append((path, body, method))
        if method == "PATCH":
            state[path] = {**state[path], "state": "closed"}

    plans = plan_writes(
        context(target),
        batch(
            disposition(
                close_reason="already_fixed",
                public_note="Fixed by #5, which has merged.",
            )
        ),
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
        {"body": f"Fixed by #5, which has merged.\n\n{WAY_BACK}"},
        None,
    )
    assert calls[1] == (
        f"{ROOT}/issues/10",
        {"state": "closed", "state_reason": "completed"},
        "PATCH",
    )
    assert records[0]["done"] is True
    assert decisions[0]["action"] == "close" and decisions[0]["closed"] is True
    assert "via" not in decisions[0]


def test_duplicate_pull_requests_are_not_flagged():
    target = issue(10, pull_request={"url": "x"})
    state = {
        f"{ROOT}/issues/10": target,
        f"{ROOT}/issues/5": issue(5),
        f"{ROOT}/pulls/10": {"number": 10, "draft": False, "title": "t", "body": ""},
    }
    plans = plan_writes(
        context(target),
        batch(disposition()),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    assert plans[0]["act"] is None
    assert "duplicate pull request" in plans[0]["held"]


def test_dropped_assignment_posts_nothing():
    target = issue(10)
    closed = {"state": "closed", "head": {"sha": "a" * 40}, "labels": []}
    state = {f"{ROOT}/issues/10": target, f"{ROOT}/pulls/11": closed}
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
        lambda d, e, pending: None,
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
    assert f"{ROOT}/issues/10/comments" not in calls
    assert decisions[0]["assigned"] is False
    assert "refused the assignment" in records[0]["held"]


def test_summary_lists_what_waits_on_the_maintainer():
    text = summary(
        [
            {"number": 3, "verdict": "MERGE", "confidence": "high", "upheld": True},
            {
                "number": 4,
                "verdict": "DECIDE",
                "confidence": "medium",
                "upheld": True,
                "case": {**CASE, "ask": "Support X?"},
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


def test_audit_follows_a_flagged_duplicate_through_its_cooldown():
    record = {
        "action": "close",
        "issue_number": 10,
        "closed": True,
        "via": "potential-duplicate",
        "at": OLD,
    }
    flagged = issue(10, labels=[{"name": "potential-duplicate"}])
    state = {f"{ROOT}/issues/10": flagged}
    assert outcome(reader(state), record, NOW)["outcome"] == "flagged"
    state[f"{ROOT}/issues/10"] = issue(10)
    assert outcome(reader(state), record, NOW)["outcome"] == "vetoed"
    state[f"{ROOT}/issues/10"] = issue(10, state="closed")
    assert outcome(reader(state), record, NOW)["outcome"] == "closed"


def assign_proposal(number: int, pr: int, assignee: str = "dev") -> dict:
    return disposition(
        number,
        verdict="ASSIGN",
        close_reason=None,
        canonical=None,
        pr=pr,
        assignee=assignee,
        public_note=f"Assigned @{assignee}; their PR reopens for review.",
    )


def test_assignments_count_this_runs_earlier_assignments_to_the_same_author():
    targets = [issue(n) for n in (10, 11, 12)]
    state = {f"{ROOT}/issues/{t['number']}": t for t in targets}
    seen = []

    def check(d, evidence, pending):
        seen.append((d.number, pending))
        return None

    plans = plan_writes(
        context(*targets),
        batch(
            assign_proposal(10, 20, "Dev"),
            assign_proposal(11, 21, "other"),
            assign_proposal(12, 22, "dev"),
        ),
        challenges(10, 11, 12),
        reader(state),
        check,
        set(),
        NOW,
    )
    assert [p["act"] for p in plans] == ["assign"] * 3
    assert seen == [(10, 0), (11, 0), (12, 1)]


def gated_pull(number: int, head: str, login: str = "dev") -> dict:
    return {
        "number": number,
        "state": "closed",
        "merged_at": None,
        "labels": [{"name": GATE_LABEL}],
        "user": {"login": login, "type": "User"},
        "head": {"sha": head},
        "body": "Fixes #10",
        "closed_at": OLD,
    }


def assign_state(head: str) -> dict:
    return {
        f"{ROOT}/issues/10": issue(10),
        f"{ROOT}/pulls/20": gated_pull(20, head),
    }


def run_checker(state: dict, evidence: dict, pending: int = 0) -> str | None:
    def read(path):
        # The PR's files, comments and reviews are all empty lists.
        return state.get(path, [])

    check = assign_checker(read, lambda login: "vouched", BurstConfig(), NOW)
    proposal = Disposition.model_validate(assign_proposal(10, 20))
    return check(proposal, evidence, pending)


def test_assignment_checks_the_head_the_agents_reviewed():
    reviewed = {"kind": "issue", "fix_pulls": {"20": {"head_sha": "aaa"}}}
    assert run_checker(assign_state("aaa"), reviewed) is None
    assert run_checker(assign_state("bbb"), reviewed) == (
        "the PR changed since the review"
    )
    unreviewed = {"kind": "issue", "fix_pulls": {}, "linked": [{"number": 20}]}
    assert run_checker(assign_state("aaa"), unreviewed) == (
        "the PR wasn't in the evidence"
    )


def test_assignment_checks_pass_this_runs_pending_count_to_intakes_checks(
    monkeypatch,
):
    calls = []
    monkeypatch.setattr(
        backlog,
        "live_refusal",
        lambda *args, **kwargs: calls.append(kwargs) or None,
    )
    reviewed = {"kind": "issue", "fix_pulls": {"20": {"head_sha": "aaa"}}}
    assert run_checker({}, reviewed, pending=2) is None
    assert calls[0]["pending"] == 2 and calls[0]["head_sha"] == "aaa"


def test_backlog_code_nodes_install_the_client_work_claims_use():
    plans = build_code_plans(AGENTIC_DIR / "workflows")
    nodes = plans["backlog"]["plan"]["nodes"]
    for name in ("gather", "deliver"):
        assert "__LOCKED_REQUIREMENTS_memory-server__" in nodes[name]["script"]
    digest = plans["digest"]["plan"]["nodes"]["gather"]["script"]
    assert "__LOCKED_REQUIREMENTS__" in digest


def test_a_note_that_links_this_repo_is_posted_with_short_links():
    target = issue(10)
    fix = issue(5, pull_request={"merged_at": "2026-12-01T00:00:00Z"})
    state = {f"{ROOT}/issues/10": target, f"{ROOT}/issues/5": fix}
    calls = []

    def request(path, body, method=None):
        calls.append((path, body, method))
        if method == "PATCH":
            state[path] = {**state[path], "state": "closed"}

    plans = plan_writes(
        context(target),
        batch(
            disposition(
                close_reason="already_fixed",
                public_note="Fixed by https://github.com/PrefectHQ/fastmcp/pull/5.",
            )
        ),
        challenges(10),
        reader(state),
        never_assign,
        set(),
        NOW,
    )
    assert plans[0]["held"] is None
    deliver_plans(plans, "on", request, reader(state), {10: "issue"}, NOW)
    assert calls[0][1] == {"body": f"Fixed by #5.\n\n{WAY_BACK}"}


def test_a_note_naming_the_company_is_still_held():
    target = issue(10)
    fix = issue(5, pull_request={"merged_at": "2026-12-01T00:00:00Z"})
    plans = plan_writes(
        context(target),
        batch(
            disposition(
                close_reason="already_fixed",
                public_note="Fixed by #5, see prefect.io for more.",
            )
        ),
        challenges(10),
        reader({f"{ROOT}/issues/10": target, f"{ROOT}/issues/5": fix}),
        never_assign,
        set(),
        NOW,
    )
    assert plans[0]["held"] == "the public note is empty, too long or not plain"


def test_a_huge_pull_request_gives_bounded_evidence():
    # 12-20: a 1,257-file PR made every hourly backlog run fail on its file list.
    pull = {"head": {"sha": "abc"}, "base": {"ref": "main"}, "changed_files": 1257}
    files = [{"filename": f"go/{n}.go", "patch": "+x"} for n in range(100)]

    def read(path):
        if path.endswith("/pulls/7558"):
            return pull
        if "/pulls/7558/files" in path:
            return files
        return None

    def pages(path):
        if path.endswith("/files"):
            raise AssertionError("the file list is read one page at a time")
        return []

    evidence = backlog.pull_evidence(read, pages, 7558)
    assert len(evidence["files"]) == 60
    assert evidence["files_left_out"] == 1197


REPOSITORY_ROOT = Path(__file__).resolve().parents[3]


def repository_files(path: str) -> dict | None:
    """GitHub's answer for a file in this checkout, and nothing for anything else."""
    name, found, _ = path.removeprefix(f"{ROOT}/contents/").partition("?ref=")
    if not found:
        return None
    return {"content": base64.b64encode((REPOSITORY_ROOT / name).read_bytes()).decode()}


def test_the_judge_reads_every_rule_whole():
    # The guide outgrew a length limit on 2026-12-24, and its last section, the rules
    # for deciding whether FastMCP wants a change, stopped reaching the judge.
    texts = policy(repository_files, "main")
    assert texts == {
        name: (REPOSITORY_ROOT / path).read_text()
        for name, path in POLICY_FILES.items()
    }
    # The prompts send both agents to this section by name.
    assert "### Triage and merge decisions" in texts["contributing"]


def test_the_judge_never_runs_without_its_rules():
    with pytest.raises(RuntimeError, match="contributing.mdx"):
        policy(lambda path: None, "main")


def test_the_pass_leaves_out_what_something_else_decides():
    fix = issue(1, pull_request={}, body="Fixes #2")
    items = [fix, issue(2), issue(3), issue(4, pull_request={}), issue(5)]
    config = BacklogConfig(per_run=2)
    # 2 follows its fix PR and 3 is on hold.
    chosen = select(items, {}, {3}, config, NOW)
    assert [i["number"] for i in chosen] == [1, 4, 5]
    found = gather(
        repository_files,
        lambda path: items if "state=open" in path else [],
        NOW,
        config,
        {},
        {3},
        lambda number: None,
        lambda item: [],
        not_ready=lambda evidence: "CI isn't green",
    )
    assert [i["number"] for i in found["items"]] == [1, 4]
    assert found["items"][0]["not_ready"] == "CI isn't green"


def test_the_judge_sees_which_authors_cannot_be_assigned_before_it_decides():
    pull = {"user": {"login": "sam"}, "head": {"sha": "a" * 40}, "state": "closed"}
    fix = issue(2, pull_request={}, state="closed")
    linked = {"event": "cross-referenced", "source": {"issue": fix}}
    asked = []

    def read(path: str) -> dict | None:
        found = {f"{ROOT}/issues/2": fix, f"{ROOT}/pulls/2": pull}
        return found.get(path) or repository_files(path)

    def pages(path: str) -> list[dict]:
        if "state=open" in path:
            return [issue(1)]
        return [linked] if path.endswith("/issues/1/timeline") else []

    def cannot_assign(number: int, pr: str, evidence: dict) -> str:
        asked.append((number, pr, evidence["author"], evidence["head_sha"]))
        return "the author already holds 3 open assignments"

    found = gather(
        read,
        pages,
        NOW,
        BacklogConfig(),
        {},
        set(),
        lambda number: None,
        lambda item: [],
        cannot_assign=cannot_assign,
    )
    assert asked == [(1, "2", "sam", "a" * 40)]
    told = found["items"][0]["fix_pulls"]["2"]["cannot_assign"]
    assert told == "the author already holds 3 open assignments"


def test_a_verdict_nothing_came_of_is_judged_again_with_what_stopped_it():
    def verdict(number: int, kind: str, days: float, **changes) -> dict:
        return {
            **decided(number, kind),
            "upheld": True,
            "at": (NOW - timedelta(days=days)).isoformat(),
            "item_updated_at": issue(number)["updated_at"],
            **changes,
        }

    stopped = verdict(1, "ASSIGN", 3, held="the author is in a burst", why="private")
    records = {
        1: stopped,
        2: verdict(2, "GUIDE", 3),
        3: verdict(3, "FIX", 3, upheld=False),
        # Too recent, carried out, a person's to answer and a fix to write.
        4: verdict(4, "ASSIGN", 1, held="the author is in a burst"),
        5: verdict(5, "GUIDE", 3, done=True),
        6: verdict(6, "DECIDE", 3),
        7: verdict(7, "FIX", 3),
        # The author of an open pull request has its review already.
        8: verdict(8, "GUIDE", 3),
    }
    items = [issue(n) for n in range(1, 8)] + [issue(8, pull_request={})]
    found = gather(
        repository_files,
        lambda path: items if "state=open" in path else [],
        NOW,
        BacklogConfig(per_run=8),
        records,
        set(),
        lambda number: None,
        lambda item: [],
    )
    assert [i["number"] for i in found["items"]] == [1, 2, 3]
    last = found["items"][0]["last_verdict"]
    assert (last["verdict"], last["held"]) == ("ASSIGN", "the author is in a burst")
    assert "why" not in last


def test_guidance_with_nobody_to_tell_says_so():
    gathered, state = guided_issue([])
    nobody = {**GUIDE, "pr": None, "assignee": None}
    arguments = (batch(nobody), challenges(10), reader(state))
    (plan,) = plan_writes(gathered, *arguments, lambda *_: None, set(), NOW)
    assert plan["act"] is None
    assert plan["held"] == "it names no pull request whose author to tell"


def test_asks_are_upheld_open_and_decided_nowhere_else():
    def verdict(number: int, **changes) -> dict:
        return {
            "number": number,
            "verdict": "DECIDE",
            "upheld": True,
            "case": CASE,
            "why": "it depends",
            "at": f"2026-12-{number:02}T00:00:00+00:00",
            **changes,
        }

    records = {
        1: verdict(1),
        2: verdict(2, upheld=False),
        3: verdict(3, verdict="WAIT"),
        4: verdict(4, verdict="CLOSE", done=True),
        5: verdict(5),
        6: verdict(6, verdict="MERGE", head_sha="new"),
        7: verdict(7),
        8: verdict(8),
    }
    items = [issue(n) for n in (1, 2, 3, 4, 5, 7)]
    items.append(issue(6, pull_request={}, body="Fixes #7"))
    # 5 is on hold, 7 follows its PR and 8 is closed.
    heads = {6: "new"}
    found = asks(records, items, {5}, heads)
    assert [(a["number"], a["kind"]) for a in found] == [(1, "issue"), (6, "pr")]
    # A push after the verdict, or a check that failed, takes the merge back.
    assert [a["number"] for a in asks(records, items, {5}, {6: "newer"})] == [1]
    records[6]["held"] = "none of its tests fail on main, so no bug shown"
    assert [a["number"] for a in asks(records, items, {5}, heads)] == [1]


def guided_issue(comments: list[dict]) -> tuple[dict, dict]:
    target = issue(10)
    target_context = context(target)
    target_context["items"][0]["fix_pulls"] = {"11": {"head_sha": "a" * 40}}
    state = {
        f"{ROOT}/issues/10": target,
        f"{ROOT}/issues/11/comments?per_page=100": comments,
    }
    return target_context, state


GUIDE = disposition(
    verdict="GUIDE",
    close_reason=None,
    canonical=None,
    pr=11,
    assignee="dev",
    public_note="Keep the retry when the timeout is unset, and test that case.",
)


def test_the_author_of_a_gate_closed_fix_is_told_what_to_change_once():
    gathered, state = guided_issue([])
    arguments = (batch(GUIDE), challenges(10), reader(state))
    plans = plan_writes(gathered, *arguments, lambda *_: None, set(), NOW)
    calls = []
    records, decisions = deliver_plans(
        plans,
        "on",
        lambda path, body, method=None: calls.append((path, body)),
        reader(state),
        {10: "issue"},
        NOW,
    )
    ((path, posted),) = calls
    # On the pull request: its author is notified, and the issue doesn't look changed.
    assert path == f"{ROOT}/issues/11/comments"
    assert posted["body"].startswith("@dev ")
    assert "Keep the retry when the timeout is unset" in posted["body"]
    assert records[0]["done"] is True and decisions == []

    gathered, state = guided_issue([posted])
    arguments = (batch(GUIDE), challenges(10), reader(state))
    (plan,) = plan_writes(gathered, *arguments, lambda *_: None, set(), NOW)
    assert (plan["act"], plan["held"]) == (None, "its author was already told")
    # Still carried out, so the floor keeps waiting on the author.
    (kept,), _ = deliver_plans([plan], "on", None, reader(state), {10: "issue"}, NOW)
    assert kept["done"] is True


def test_the_author_of_an_unfinished_pull_request_is_asked_once():
    verdict = disposition(
        verdict="TAKEOVER",
        close_reason=None,
        canonical=None,
        public_note="The new option needs a test.",
    )
    author = {"login": "dev", "id": 7, "type": "User"}
    target = issue(10, pull_request={}, user=author)
    gathered = context(target)
    gathered["items"][0].update(kind="pr", pull={"head_sha": "a" * 40})
    comments: list[dict] = []
    state = {
        f"{ROOT}/issues/10": target,
        f"{ROOT}/issues/10/comments?per_page=100": comments,
    }
    arguments = (batch(verdict), challenges(10), reader(state))

    def run() -> list[dict]:
        plans = plan_writes(gathered, *arguments, lambda *_: None, set(), NOW)
        calls = []
        ((kept,), decisions) = deliver_plans(
            plans,
            "on",
            lambda path, body, method=None: calls.append((path, body)),
            reader(state),
            {10: "pr"},
            NOW,
        )
        assert decisions == []
        return [kept, *calls]

    kept, (path, posted) = run()
    assert kept["done"] is True and path == f"{ROOT}/issues/10/comments"
    assert posted["body"].startswith("@dev ")
    assert "The new option needs a test." in posted["body"]

    bot = {"login": "marvin[bot]", "id": 1, "type": "Bot"}
    asked = {"user": bot, "created_at": "2026-12-12T00:00:00Z", **posted}
    comments.append(asked)
    (kept,) = run()
    assert (kept["done"], kept["held"]) == (True, "its author was already told")
    # Three days without an answer: judged again, and left open for a maintainer.
    assert due(target, kept, BacklogConfig(), NOW + timedelta(days=4))
    asked["created_at"] = "2026-12-01T00:00:00Z"
    (kept,) = run()
    assert (kept["done"], kept["held"]) == (None, "its author didn't answer")
    # They answered and went quiet again, so they are asked again.
    later = "2026-12-02T00:00:00Z"
    comments.append({"user": author, "created_at": later, "body": "On it"})
    assert len(run()) == 2

    target["author_association"] = "MEMBER"
    (kept,) = run()
    assert kept["held"] == "its author maintains the project"


def account(login: str, **known) -> dict:
    return {"login": login, "standing": "unknown", "merged_here": 0, **known}


@pytest.mark.parametrize(
    "known, contradicted",
    [
        ({}, False),
        ({"standing": "vouched"}, True),
        ({"merged_here": 1}, True),
        ({"unavailable": "HTTPError"}, True),
    ],
)
def test_an_account_we_know_or_cannot_look_up_is_never_a_machine(known, contradicted):
    verdict = batch(disposition(machines=["a", "elsewhere"])).items[0]
    found = machines(verdict, {"accounts": [account("a", **known), account("b")]})
    assert found == (set() if contradicted else {"a"})


def machine_pull(verdict: dict, others: list[dict]) -> dict:
    """What is planned for a pull request two accounts are on."""
    target = issue(10, pull_request={}, user={"login": "a", "id": 7, "type": "User"})
    gathered = context(target)
    gathered["items"][0].update(
        author="a", pull={"head_sha": "a" * 40}, accounts=[account("a"), *others]
    )
    state = {
        f"{ROOT}/issues/10": target,
        f"{ROOT}/issues/10/comments?per_page=100": [],
        f"{ROOT}/pulls/10": {"title": "x", "labels": [], "body": ""},
    }
    arguments = (batch(verdict), challenges(10), reader(state))
    (plan,) = plan_writes(gathered, *arguments, lambda *_: None, set(), NOW)
    return plan


def test_pull_requests_of_several_machines_close_or_wait_without_asking():
    close = disposition(
        close_reason="competing",
        canonical=None,
        public_note="Several pull requests for this overlap and none is ready.",
        machines=["a", "b"],
    )
    take = disposition(
        verdict="TAKEOVER",
        close_reason=None,
        canonical=None,
        public_note="It needs a test.",
        machines=["a", "b"],
    )
    both = [account("b")]
    assert machine_pull(close, both)["act"] == "close"
    assert machine_pull(take, both)["act"] is None
    # One machine on its own is asked like anyone, and so is a person among them.
    for others in ([], [account("b", merged_here=2)]):
        assert machine_pull(close, others)["act"] is None
        assert machine_pull(take, others)["act"] == "takeover"


def test_an_account_the_second_agent_takes_for_a_person_is_one():
    target = issue(10, pull_request={}, user={"login": "a", "id": 7, "type": "User"})
    gathered = context(target)
    gathered["items"][0].update(author="a", accounts=[account("a"), account("b")])
    verdict = disposition(
        verdict="MERGE",
        close_reason=None,
        canonical=None,
        case=CASE,
        machines=["a", "b"],
    )
    doubted = {"number": 10, "upheld": True, "why": "tried", "people": ["a"]}
    second = Challenges.model_validate({"items": [doubted], "why": "checked"})
    rest = (reader({}), lambda *_: None, set(), NOW)
    (plan,) = plan_writes(gathered, batch(verdict), second, *rest)
    assert plan["upheld"] and plan["disposition"].machines == ["b"]


def test_checks_that_say_nothing_about_the_code_are_left_out():
    failed = [
        {"name": name, "conclusion": "failure"}
        for name in ("check-issue-link", "label", "Tests")
    ]
    path = f"{ROOT}/commits/abc/check-runs?per_page=100"
    read = reader({path: {"check_runs": failed}})
    assert checks(read, "abc", {GATE_BYPASS})["failing"] == ["Tests"]
    assert checks(read, "abc", set())["failing"] == ["check-issue-link", "Tests"]


def test_machines_share_one_clock_on_an_issue():
    def assigned(login: str, day: int) -> dict:
        at = (NOW - timedelta(days=day)).isoformat()
        return {"event": "assigned", "assignee": {"login": login}, "created_at": at}

    def released(
        events: list[dict], assignees: list[str], linked=(), pulls=(), **live
    ) -> list[str]:
        verdict = disposition(
            verdict="FIX", close_reason=None, canonical=None, machines=["a", "b"]
        )
        target = issue(10)
        gathered = context(target)
        gathered["items"][0].update(
            assignees=assignees,
            linked=list(linked),
            accounts=[account("a"), account("b"), account("kim")],
        )
        latest = f"{ROOT}/pulls?state=open&sort=updated&direction=desc&per_page=100"
        state = {
            f"{ROOT}/issues/10/events?per_page=100": events,
            f"{ROOT}/issues/10": {**target, **live},
            latest: None if pulls is None else list(pulls),
        }
        arguments = (batch(verdict), challenges(10), reader(state))
        (plan,) = plan_writes(gathered, *arguments, lambda *_: None, set(), NOW)
        return plan["release"]

    # The second one turned up yesterday. That doesn't start the time over.
    assert released([assigned("a", 6), assigned("b", 1)], ["b"]) == ["b"]
    assert released([assigned("b", 4)], ["b"]) == []
    assert released([assigned("kim", 9), assigned("b", 1)], ["b"]) == []
    assert released([assigned("a", 6)], ["a", "kim"]) == []
    work = {"kind": "pr", "state": "open", "number": 11}
    assert released([assigned("a", 6)], ["a"], [work]) == []
    # What happened after the agents read it counts too, and so does not knowing.
    pull = {"user": {"login": "a"}, "body": "Fixes #10"}
    assert released([assigned("a", 6)], ["a"], pulls=[pull]) == []
    assert released([assigned("a", 6)], ["a"], pulls=None) == []
    assert released([assigned("a", 6)], ["a"], updated_at="2027-01-01") == []


def test_a_machine_that_did_the_work_is_assigned_whenever_its_time_began():
    verdict = disposition(
        verdict="ASSIGN",
        close_reason=None,
        canonical=None,
        pr=11,
        assignee="a",
        public_note="This is a sound fix, so it's yours.",
        machines=["a"],
    )
    target = issue(10)
    gathered = context(target)
    gathered["items"][0].update(accounts=[account("a")])
    began = {
        "event": "assigned",
        "assignee": {"login": "a"},
        "created_at": (NOW - timedelta(days=30)).isoformat(),
    }
    state = {
        f"{ROOT}/issues/10": target,
        f"{ROOT}/issues/10/events?per_page=100": [began],
    }
    arguments = (batch(verdict), challenges(10), reader(state))
    (plan,) = plan_writes(gathered, *arguments, lambda *_: None, set(), NOW)
    assert (plan["act"], plan["held"]) == ("assign", None)


def test_everyone_on_an_item_is_looked_up_with_their_part():
    evidence = {
        "kind": "issue",
        "author": "kim",
        "assignees": ["a"],
        "linked": [
            {
                "kind": "pr",
                "merged": False,
                "number": 11,
                "state": "closed",
                "author": "a",
            },
            {
                "kind": "pr",
                "merged": True,
                "number": 12,
                "state": "closed",
                "author": "x",
            },
        ],
        "people": ["nate", "b"],
    }
    found = accounts(evidence, lambda login: account(login, maintainer=login == "nate"))
    assert {a["login"]: a["part"] for a in found} == {
        "kim": ["wrote it"],
        "a": ["is assigned", "opened #11, closed"],
        "b": ["commented"],
    }


ASK = disposition(
    verdict="ASK",
    close_reason=None,
    canonical=None,
    public_note="Which transport is this on, and what does the server log?",
)


def test_a_reporter_is_asked_once_and_the_clock_starts():
    target = issue(10)
    state = {
        f"{ROOT}/issues/10": target,
        f"{ROOT}/issues/10/events?per_page=100": [],
        f"{ROOT}/issues/10/comments?per_page=100": [],
    }
    arguments = (batch(ASK), challenges(10), reader(state))
    plans = plan_writes(context(target), *arguments, lambda *_: None, set(), NOW)
    calls = []

    def request(path, body, method=None):
        calls.append((path, body))
        if path.endswith("/labels"):
            state[f"{ROOT}/issues/10"] = {**target, "labels": [{"name": "needs MRE"}]}

    records, decisions = deliver_plans(
        plans, "on", request, reader(state), {10: "issue"}, NOW
    )
    (_, posted), (path, labels) = calls
    assert "Which transport is this on" in posted["body"]
    assert "closes in seven days" in posted["body"]
    assert (path, labels) == (f"{ROOT}/issues/10/labels", {"labels": ["needs MRE"]})
    assert records[0]["done"] is True and decisions == []


def test_a_question_whose_label_failed_is_not_posted_again():
    target = issue(10)
    comments = []
    state = {
        f"{ROOT}/issues/10": target,
        f"{ROOT}/issues/10/events?per_page=100": [],
        f"{ROOT}/issues/10/comments?per_page=100": comments,
    }
    down = True

    def request(path, body, method=None):
        if path.endswith("/comments"):
            comments.append(body)
        elif down:
            raise RuntimeError("502")
        else:
            state[f"{ROOT}/issues/10"] = {**target, "labels": [{"name": "needs MRE"}]}

    done = []
    for down in (True, False):
        arguments = (batch(ASK), challenges(10), reader(state))
        plans = plan_writes(context(target), *arguments, lambda *_: None, set(), NOW)
        records, _ = deliver_plans(
            plans, "on", request, reader(state), {10: "issue"}, NOW
        )
        done.append(records[0]["done"])
    assert done == [False, True] and len(comments) == 1


@pytest.mark.parametrize(
    ("change", "events", "why"),
    [
        ({"labels": [{"name": "needs MRE"}]}, [], "its reporter was already asked"),
        ({}, [{"label": {"name": "needs MRE"}}], "its reporter was asked before"),
        ({"author_association": "MEMBER"}, [], "a maintainer opened it"),
        ({"assignees": [{"login": "dev"}]}, [], "someone is assigned to it"),
    ],
)
def test_a_reporter_is_left_alone(change: dict, events: list, why: str):
    target = issue(10, **change)
    state = {
        f"{ROOT}/issues/10": target,
        f"{ROOT}/issues/10/events?per_page=100": events,
    }
    arguments = (batch(ASK), challenges(10), reader(state))
    (plan,) = plan_writes(context(target), *arguments, lambda *_: None, set(), NOW)
    assert (plan["act"], plan["held"]) == (None, why)


def test_guidance_passes_the_checks_an_assignment_does():
    gathered, state = guided_issue([])
    arguments = (batch(GUIDE), challenges(10), reader(state))
    (plan,) = plan_writes(
        gathered, *arguments, lambda *_: "the PR changed since the review", set(), NOW
    )
    assert (plan["act"], plan["held"]) == (None, "the PR changed since the review")


@pytest.mark.parametrize(
    ("not_ready", "proofs", "held", "shown"),
    [
        (None, {"10": {"ok": True, "why": "2 tests"}}, None, "2 tests"),
        (None, {"10": {"ok": False, "why": "no bug shown"}}, "no bug shown", None),
        ("CI isn't green", {}, "CI isn't green", None),
        # Nothing to prove, such as a docs change.
        (None, {}, None, None),
    ],
)
def test_a_merge_stands_only_when_code_agrees(not_ready, proofs, held, shown):
    target = issue(10, pull_request={})
    gathered = context(target)
    gathered["items"][0].update(not_ready=not_ready, pull={"head_sha": "a" * 40})
    merge = disposition(verdict="MERGE", close_reason=None, canonical=None, case=CASE)
    rest = (challenges(10), reader({}), never_assign, set(), NOW, proofs)
    (plan,) = plan_writes(gathered, batch(merge), *rest)
    kept = record(plan, "on", NOW, None)
    assert (kept["held"], kept["proof"], kept["head_sha"]) == (held, shown, "a" * 40)
    # One that was held back comes up again without waiting for a change.
    later = NOW + timedelta(days=3)
    fresh = {**target, "updated_at": kept["item_updated_at"]}
    assert due(fresh, kept, BacklogConfig(), later) == bool(held)


@pytest.mark.parametrize("not_ready", ["CI isn't green (Tests: in_progress)", None])
def test_a_wait_for_ci_comes_up_again_soon(not_ready):
    target = issue(10, pull_request={})
    gathered = context(target)
    gathered["items"][0].update(not_ready=not_ready, pull={"head_sha": "a" * 40})
    wait = disposition(verdict="WAIT", close_reason=None, canonical=None)
    rest = (challenges(10), reader({}), never_assign, set(), NOW)
    (plan,) = plan_writes(gathered, batch(wait), *rest)
    kept = record(plan, "on", NOW, None)
    fresh = {**target, "updated_at": kept["item_updated_at"]}
    later = NOW + timedelta(days=3)
    assert due(fresh, kept, BacklogConfig(), later) == bool(not_ready)


def test_a_merge_says_why_we_want_it():
    with pytest.raises(ValueError, match="needs its case"):
        batch(disposition(verdict="MERGE", close_reason=None, canonical=None))


def test_one_unusable_verdict_leaves_the_rest_of_the_batch_standing():
    nobody = disposition(11, verdict="FIX", close_reason=None, needed_by="")
    answer = {"items": [disposition(10), nobody], "why": "read"}
    assert [d.number for d in usable(answer).items] == [10]
    with pytest.raises(ValidationError, match="the person who needs it"):
        usable({**answer, "items": [nobody]})

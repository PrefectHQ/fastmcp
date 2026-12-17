from __future__ import annotations

from datetime import UTC, datetime

from flows.agentic_assign import (
    apply_assignments,
    failed_gate_runs,
    next_step,
    plan_assignments,
)
from flows.agentic_backlog import addressed, gated_pulls, handoff_revision
from flows.agentic_burst import BurstConfig

NOW = datetime(2026, 12, 12, 20, tzinfo=UTC)
HEAD = "a" * 40
CHECKS = ["scope_contract", "prior_discussion", "public_history", "bot_feedback"]


def recommendation(**overrides) -> dict:
    return {
        "action": "assign_issue",
        "target_number": 7274,
        "related_pr": 7275,
        "assignee": "yosefther",
        "head_sha": HEAD,
        "norm_evidence": [
            {"check": check, "satisfied": True, "summary": "ok"} for check in CHECKS
        ],
        **overrides,
    }


def review(rec: dict, decision: str = "review_existing") -> dict:
    return {
        "bins": {
            "existing_review": [
                {
                    "issue_number": 7274,
                    "adversarial_review": {
                        "decision": decision,
                        "recommendations": [rec],
                    },
                }
            ]
        }
    }


def github(**overrides) -> dict:
    state = {
        "repos/PrefectHQ/fastmcp/issues/7274": {
            "number": 7274,
            "state": "open",
            "user": {"login": "yosefther", "type": "User"},
            "assignees": [],
            "labels": [],
        },
        "repos/PrefectHQ/fastmcp/pulls/7275": {
            "number": 7275,
            "state": "closed",
            "merged_at": None,
            "closed_at": "2026-12-12T18:02:35Z",
            "labels": [{"name": "missing-issue-link"}],
            "user": {"login": "yosefther", "type": "User"},
            "head": {"sha": HEAD},
            "body": "Fixes #7274",
            "title": "Resolve $ref parameters",
        },
        "repos/PrefectHQ/fastmcp/pulls/7275/files?per_page=100&page=1": [
            {"filename": "fastmcp_slim/fastmcp/cli/client.py"}
        ],
        "repos/PrefectHQ/fastmcp/issues/7275/comments?per_page=100": [],
        "repos/PrefectHQ/fastmcp/issues?assignee=yosefther&state=open&per_page=100": [],
        "users/yosefther": {"created_at": "2024-01-01T00:00:00Z"},
    }
    state.update(overrides)
    return state


def reader(state: dict):
    def read(path: str) -> object:
        if path.startswith("search/issues"):
            return {"items": []}
        return state[path]

    return read


def plan(rec: dict, state: dict | None = None, standing: str = "unknown", **kw):
    return plan_assignments(
        review(rec, **kw),
        reader(state or github()),
        lambda login: standing,
        BurstConfig(),
        NOW,
    )


def test_assigns_author_of_checked_gate_closed_pr() -> None:
    ready, held = plan(recommendation())
    assert held == []
    assert [
        {k: r[k] for k in ("issue_number", "pr_number", "assignee")} for r in ready
    ] == [{"issue_number": 7274, "pr_number": 7275, "assignee": "yosefther"}]
    assert ready[0]["evidence"]["head_sha"] == HEAD
    assert ready[0]["evidence"]["checks"] == sorted(CHECKS)


def test_holds_fresh_unvouched_accounts() -> None:
    fresh = github(**{"users/yosefther": {"created_at": "2026-12-01T00:00:00Z"}})
    assert "days old" in held_reason(recommendation(), fresh)
    ready, _ = plan(recommendation(), fresh, standing="vouched")
    assert ready


def held_reason(rec: dict, state: dict | None = None, **kw) -> str:
    ready, held = plan(rec, state, **kw)
    assert ready == []
    return held[0]["reason"] if held else "not proposed"


def test_holds_when_a_check_failed_or_is_missing() -> None:
    failed = recommendation()
    failed["norm_evidence"][2]["satisfied"] = False
    assert "checks" in held_reason(failed)
    missing = recommendation(norm_evidence=[])
    assert "checks" in held_reason(missing)


def test_only_review_existing_counts() -> None:
    assert held_reason(recommendation(), decision="maintainer") == "not proposed"


def test_holds_when_pr_moved_or_isnt_the_authors() -> None:
    assert "changed" in held_reason(recommendation(head_sha="b" * 40))
    assert "didn't write" in held_reason(recommendation(assignee="someone-else"))


def test_holds_when_issue_already_assigned() -> None:
    state = github()
    state["repos/PrefectHQ/fastmcp/issues/7274"]["assignees"] = [{"login": "x"}]
    assert "already assigned" in held_reason(recommendation(), state)


def test_holds_when_pr_touches_workflows() -> None:
    state = github(
        **{
            "repos/PrefectHQ/fastmcp/pulls/7275/files?per_page=100&page=1": [
                {"filename": ".github/workflows/run-tests.yml"}
            ]
        }
    )
    assert ".github" in held_reason(recommendation(), state)
    renamed = github(
        **{
            "repos/PrefectHQ/fastmcp/pulls/7275/files?per_page=100&page=1": [
                {
                    "filename": "scripts/run-tests.yml",
                    "previous_filename": ".github/workflows/run-tests.yml",
                }
            ]
        }
    )
    assert ".github" in held_reason(recommendation(), renamed)


def test_holds_when_maintainer_answered_on_pr() -> None:
    state = github(
        **{
            "repos/PrefectHQ/fastmcp/issues/7275/comments?per_page=100": [
                {
                    "user": {"login": "zzstoatzz", "type": "User"},
                    "author_association": "MEMBER",
                    "created_at": "2026-12-12T19:00:00Z",
                }
            ]
        }
    )
    assert "maintainer" in held_reason(recommendation(), state)


def test_holds_denounced_and_busy_authors_but_not_vouched_ones() -> None:
    assert "denounces" in held_reason(recommendation(), standing="denounced")
    assert "skeptical" in held_reason(recommendation(), standing="skeptical")
    busy = github(
        **{
            "repos/PrefectHQ/fastmcp/issues?assignee=yosefther&state=open&per_page=100": [
                {"number": n} for n in (1, 2, 3)
            ]
        }
    )
    assert "open assignments" in held_reason(recommendation(), busy)
    ready, _ = plan(recommendation(), busy, standing="vouched")
    assert ready


def test_apply_reads_back_assignment() -> None:
    entry = {"issue_number": 7274, "pr_number": 7275, "assignee": "yosefther"}
    posted = []
    state = github()
    state["repos/PrefectHQ/fastmcp/issues/7274"]["assignees"] = [{"login": "Yosefther"}]
    made = apply_assignments(
        [entry], lambda path, body=None, **kw: posted.append(path), reader(state)
    )
    assert posted == ["repos/PrefectHQ/fastmcp/issues/7274/assignees"]
    assert made[0]["assigned"] is True
    assert next_step(made[0]) == "assigned @yosefther, PR #7275 reopens: review it"


def test_refused_assignment_reopens_the_pr_with_the_gate_bypass() -> None:
    """GitHub drops an assignee who never commented on the issue (PHLIH, #7244):
    the App reopens the PR with the gate's bypass label, as a maintainer would."""
    entry = {"issue_number": 7274, "pr_number": 7275, "assignee": "yosefther"}
    state = github()
    pull = state["repos/PrefectHQ/fastmcp/pulls/7275"]
    pull["head"] = {"sha": HEAD}
    calls, reran = [], []

    def request(path, body=None, *, method=None):
        calls.append((method or "POST", path, body))
        if path.endswith("/labels"):
            pull["labels"].append({"name": "bypass-issue-check"})
        elif method == "DELETE":
            name = path.rsplit("/", 1)[1]
            pull["labels"] = [x for x in pull["labels"] if x["name"] != name]
        elif method == "PATCH":
            pull["state"] = "open"

    made = apply_assignments([entry], request, reader(state), reran.append)
    labels = "repos/PrefectHQ/fastmcp/issues/7275/labels"
    assert calls[1:] == [
        ("POST", labels, {"labels": ["bypass-issue-check"]}),
        ("PATCH", "repos/PrefectHQ/fastmcp/pulls/7275", {"state": "open"}),
        ("DELETE", f"{labels}/missing-issue-link", None),
    ]
    assert reran == [HEAD]
    assert made[0]["assigned"] is False and made[0]["bypassed"] is True
    assert "reopened PR #7275" in next_step(made[0])


def test_failed_reopen_leaves_the_gate_marker() -> None:
    """A reopen that fails takes the bypass label back off and keeps the gate's
    label, so the PR still reads as gate-closed and the next intake retries."""
    entry = {"issue_number": 7274, "pr_number": 7275, "assignee": "yosefther"}
    state = github()
    pull = state["repos/PrefectHQ/fastmcp/pulls/7275"]
    calls = []

    def request(path, body=None, *, method=None):
        calls.append((method or "POST", path))
        if method == "PATCH":
            raise RuntimeError("422 head branch deleted")

    made = apply_assignments([entry], request, reader(state))
    assert calls[-1] == (
        "DELETE",
        "repos/PrefectHQ/fastmcp/issues/7275/labels/bypass-issue-check",
    )
    assert made[0]["bypassed"] is False
    assert pull["labels"] == [{"name": "missing-issue-link"}]


def test_failed_gate_runs_on_the_head() -> None:
    runs = {
        "workflow_runs": [
            {"id": 1, "status": "completed", "conclusion": "failure"},
            {"id": 2, "status": "completed", "conclusion": "success"},
            {"id": 3, "status": "in_progress", "conclusion": None},
        ]
    }
    assert failed_gate_runs(lambda path: runs, HEAD) == [1]


def test_failed_bypass_is_reported_not_raised() -> None:
    entry = {"issue_number": 7274, "pr_number": 7275, "assignee": "yosefther"}

    def request(path, body=None, *, method=None):
        if not path.endswith("/assignees"):
            raise RuntimeError("403")

    made = apply_assignments([entry], request, reader(github()))
    assert made[0]["bypassed"] is False
    assert "didn't take" in next_step(made[0])


def test_gate_closed_pr_changes_the_issue_handoff() -> None:
    """A PR the gate closes within seconds still counts as arriving on its issue."""
    closed = {
        "number": 7271,
        "state": "closed",
        "closed_at": "2026-12-12T04:40:12Z",
        "pull_request": {"merged_at": None},
        "labels": [{"name": "missing-issue-link"}],
        "user": {"login": "kodespire", "type": "User"},
        "author_association": "NONE",
        "body": "Closes #7240",
        "comments": 1,
    }
    old = dict(closed, number=6000, closed_at="2026-10-01T00:00:00Z")
    merged = dict(closed, number=6001, pull_request={"merged_at": "2026-12-12"})
    rows = {
        "repos/PrefectHQ/fastmcp/issues?state=closed&labels=missing-issue-link"
        "&sort=updated&direction=desc&per_page=100&page=1": [closed, old, merged]
    }
    rows["repos/PrefectHQ/fastmcp/pulls/7271"] = {"head": {"sha": HEAD}}
    pulls = gated_pulls(lambda path: rows[path], NOW)
    assert [p["number"] for p in pulls] == [7271]
    assert addressed(pulls) == {7240: [{**closed, "head": {"sha": HEAD}}]}
    issue = {"number": 7240, "state": "open", "labels": [], "assignees": []}
    assert handoff_revision(issue, pulls) != handoff_revision(issue, [])
    # A push to the closed PR changes the hand-off too.
    rows["repos/PrefectHQ/fastmcp/pulls/7271"] = {"head": {"sha": "c" * 40}}
    pushed = gated_pulls(lambda path: rows[path], NOW)
    assert handoff_revision(issue, pushed) != handoff_revision(issue, pulls)


def test_pending_assignments_count_toward_the_limit() -> None:
    """Two proposals for one author in a run can't push them past the limit."""
    second = recommendation(target_number=7300, related_pr=7301)
    state = github(
        **{
            "repos/PrefectHQ/fastmcp/issues?assignee=yosefther&state=open&per_page=100": [
                {"number": n} for n in (1, 2)
            ],
            "repos/PrefectHQ/fastmcp/issues/7300": {
                "number": 7300,
                "state": "open",
                "user": {"login": "someone", "type": "User"},
                "assignees": [],
                "labels": [],
            },
            "repos/PrefectHQ/fastmcp/pulls/7301": {
                **github()["repos/PrefectHQ/fastmcp/pulls/7275"],
                "number": 7301,
                "body": "Fixes #7300",
            },
            "repos/PrefectHQ/fastmcp/pulls/7301/files?per_page=100&page=1": [],
            "repos/PrefectHQ/fastmcp/issues/7301/comments?per_page=100": [],
        }
    )
    both = review(recommendation())
    both["bins"]["existing_review"].append(
        {
            "issue_number": 7300,
            "adversarial_review": {
                "decision": "review_existing",
                "recommendations": [second],
            },
        }
    )
    ready, held = plan_assignments(
        both, reader(state), lambda login: "unknown", BurstConfig(), NOW
    )
    assert [r["issue_number"] for r in ready] == [7274]
    assert "open assignments" in held[0]["reason"]


def test_decision_outcomes_follow_github() -> None:
    from flows.agentic_audit import outcome

    record = {
        "issue_number": 7274,
        "pr_number": 7275,
        "assignee": "yosefther",
        "at": "2026-12-12T23:45:00Z",
        "assigned": True,
    }
    now = datetime(2026, 12, 20, tzinfo=UTC)

    def state(pull: dict, assignees: list[str], commits: list[str] = ()) -> object:
        rows = {
            "repos/PrefectHQ/fastmcp/issues/7274": {
                "assignees": [{"login": a} for a in assignees]
            },
            "repos/PrefectHQ/fastmcp/pulls/7275": pull,
        }

        def read(path: str) -> object:
            if path.startswith("search/commits"):
                return {"items": [{"commit": {"message": m}} for m in commits]}
            return rows[path]

        return read

    merged = {"merged_at": "2026-12-14", "state": "closed"}
    assert outcome(state(merged, ["yosefther"]), record, now)["outcome"] == "merged"
    assert (
        outcome(state(merged, [], ['Revert "fix (#7275)"']), record, now)["outcome"]
        == "reverted"
    )
    opened = {"merged_at": None, "state": "open"}
    assert outcome(state(opened, ["yosefther"]), record, now) == {
        "outcome": "open",
        "days": 7,
    }
    assert outcome(state(opened, []), record, now)["outcome"] == "unassigned"
    closed = {"merged_at": None, "state": "closed"}
    assert outcome(state(closed, ["yosefther"]), record, now)["outcome"] == "abandoned"
    refused = {**record, "assigned": False}
    assert outcome(state(closed, []), refused, now) == {"outcome": "not_assigned"}

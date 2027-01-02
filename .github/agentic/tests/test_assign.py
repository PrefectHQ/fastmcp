from __future__ import annotations

from datetime import UTC, datetime
from types import SimpleNamespace

from flows.backlog import REOPENING_OFF, apply, assign_checker, decision
from flows.github import BurstConfig, addressed, gated_pulls, handoff_revision
from flows.plans import CodeRead, Disposition, Stakes
from flows.triage import failed_gate_runs, live_refusal

NOW = datetime(2026, 12, 12, 20, tzinfo=UTC)
HEAD = "a" * 40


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


def refused(state: dict | None = None, standing: str = "unknown", **changes):
    """Why assigning can't happen, or None when it can."""
    proposal = {
        "number": 7274,
        "pr_number": 7275,
        "login": "yosefther",
        "head_sha": HEAD,
        **changes,
    }
    known = lambda login: standing  # noqa: E731
    return live_refusal(
        reader(state or github()), known, BurstConfig(), NOW, **proposal
    )


def test_the_author_of_a_gate_closed_pr_can_be_assigned() -> None:
    assert refused() is None


def test_holds_fresh_unvouched_accounts() -> None:
    fresh = github(**{"users/yosefther": {"created_at": "2026-12-01T00:00:00Z"}})
    assert "days old" in (refused(fresh) or "")
    assert refused(fresh, "vouched") is None


def test_holds_when_pr_moved_or_isnt_the_authors() -> None:
    assert "changed" in (refused(head_sha="b" * 40) or "")
    assert "didn't write" in (refused(login="someone-else") or "")


def test_holds_when_issue_already_assigned() -> None:
    state = github()
    state["repos/PrefectHQ/fastmcp/issues/7274"]["assignees"] = [{"login": "x"}]
    assert "already assigned" in (refused(state) or "")


def test_holds_when_pr_touches_workflows() -> None:
    state = github(
        **{
            "repos/PrefectHQ/fastmcp/pulls/7275/files?per_page=100&page=1": [
                {"filename": ".github/workflows/run-tests.yml"}
            ]
        }
    )
    assert ".github" in (refused(state) or "")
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
    assert ".github" in (refused(renamed) or "")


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
    assert "maintainer" in (refused(state) or "")


def test_holds_denounced_and_busy_authors_but_not_vouched_ones() -> None:
    assert "denounces" in (refused(standing="denounced") or "")
    assert "skeptical" in (refused(standing="skeptical") or "")
    busy = github(
        **{
            "repos/PrefectHQ/fastmcp/issues?assignee=yosefther&state=open&per_page=100": [
                {"number": n} for n in (1, 2, 3)
            ]
        }
    )
    assert "open assignments" in (refused(busy) or "")
    assert refused(busy, "vouched") is None
    # What this run already gave them counts too.
    two = github(
        **{
            "repos/PrefectHQ/fastmcp/issues?assignee=yosefther&state=open&per_page=100": [
                {"number": n} for n in (1, 2)
            ]
        }
    )
    assert refused(two) is None
    assert "open assignments" in (refused(two, pending=1) or "")


def assign(request, state: dict, rerun=None) -> tuple[bool, dict]:
    """Carry out the backlog pass's ASSIGN: (whether it held, its audit record)."""
    verdict = Disposition(
        number=7274,
        verdict="ASSIGN",
        confidence="high",
        why="a sound fix",
        needed_by="#7274: hit it while deploying a server.",
        stakes=Stakes(affected="Anyone.", loses="A deploy.", matters="a lot"),
        pr=7275,
        assignee="yosefther",
        public_note="Assigned @yosefther.",
        code=[CodeRead(path="a.py", line="def deploy():", shows="Where it starts.")],
    )
    entry = {"act": "assign", "held": None, "disposition": verdict}
    done = apply(entry, request, reader(state), "issue", rerun)
    return done, decision(entry, NOW, done)


def test_apply_reads_back_assignment() -> None:
    posted = []
    state = github()
    state["repos/PrefectHQ/fastmcp/issues/7274"]["assignees"] = [{"login": "Yosefther"}]
    done, kept = assign(lambda path, body=None, **kw: posted.append(path), state)
    issue = "repos/PrefectHQ/fastmcp/issues/7274"
    assert posted == [f"{issue}/assignees", f"{issue}/comments"]
    assert done and kept["assigned"] and not kept["bypassed"]


def test_refused_assignment_reopens_the_pr_with_the_gate_bypass() -> None:
    """GitHub drops an assignee who never commented on the issue (PHLIH, #7244):
    the App reopens the PR with the gate's bypass label, as a maintainer would."""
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

    done, kept = assign(request, state, reran.append)
    labels = "repos/PrefectHQ/fastmcp/issues/7275/labels"
    assert calls[1:-1] == [
        ("POST", labels, {"labels": ["bypass-issue-check"]}),
        ("PATCH", "repos/PrefectHQ/fastmcp/pulls/7275", {"state": "open"}),
        ("DELETE", f"{labels}/missing-issue-link", None),
    ]
    assert reran == [HEAD]
    assert calls[-1][1] == "repos/PrefectHQ/fastmcp/issues/7274/comments"
    assert done and kept["bypassed"] and not kept["assigned"]


def test_failed_reopen_leaves_the_gate_marker() -> None:
    """A reopen that fails takes the bypass label back off and keeps the gate's
    label, so the PR still reads as gate-closed and the next intake retries."""
    state = github()
    pull = state["repos/PrefectHQ/fastmcp/pulls/7275"]
    calls = []

    def request(path, body=None, *, method=None):
        calls.append((method or "POST", path))
        if method == "PATCH":
            raise RuntimeError("422 head branch deleted")

    done, kept = assign(request, state)
    assert calls[-1] == (
        "DELETE",
        "repos/PrefectHQ/fastmcp/issues/7275/labels/bypass-issue-check",
    )
    assert not done and not kept["bypassed"]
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
    def request(path, body=None, *, method=None):
        if not path.endswith("/assignees"):
            raise RuntimeError("403")

    done, kept = assign(request, github())
    assert not done and not kept["bypassed"]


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


def test_decision_outcomes_follow_github() -> None:
    from flows.audit import outcome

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


def test_nothing_is_assigned_while_reopening_is_off() -> None:
    check = assign_checker(
        reader(github()), lambda login: "unknown", BurstConfig(), NOW, reopening=False
    )
    verdict = SimpleNamespace(number=7274, pr=7275, assignee="yosefther")
    evidence = {"kind": "issue", "fix_pulls": {"7275": {"head_sha": HEAD}}}
    assert check(verdict, evidence, 0) == REOPENING_OFF

"""The health check finds what stopped or fell out of view, and says it once."""

from __future__ import annotations

from datetime import UTC, datetime, timedelta

from flows.agentic_health import (
    GATE_WORKFLOW,
    REPAIR_PREFIX,
    SCHEDULED,
    WATCHED_WORKFLOWS,
    bad_runs,
    changes,
    report,
    scheduled_jobs,
    stuck_handoffs,
    unapproved_ci,
    untracked_issues,
    workflow_starts,
)

NOW = datetime(2026, 12, 4, 12, tzinfo=UTC)


def stamp(delta: timedelta) -> str:
    return (NOW - delta).isoformat()


def issue(number: int, *, age=timedelta(days=2), labels=(), association="NONE"):
    return {
        "number": number,
        "created_at": stamp(age),
        "user": {"type": "User", "login": "someone"},
        "author_association": association,
        "labels": [{"name": name} for name in labels],
    }


def test_scheduled_jobs_flags_late_and_missing():
    finished = {name: NOW - timedelta(minutes=10) for name in SCHEDULED}
    assert scheduled_jobs(finished, NOW) == []
    finished["cloud-triage-follow-through"] = NOW - timedelta(hours=3)
    finished["cloud-triage-digest"] = None
    keys = {p["key"] for p in scheduled_jobs(finished, NOW)}
    assert keys == {
        "job-late:cloud-triage-follow-through",
        "job-late:cloud-triage-digest",
    }


def test_bad_runs_groups_by_deployment():
    runs = [
        {"deployment": "cloud-stack-batch", "state": "Degraded", "message": "bins"},
        {"deployment": "cloud-stack-batch", "state": "Degraded", "message": ""},
        {"deployment": "cloud-triage-intake", "state": "Completed", "message": ""},
        {"deployment": "cloud-triage-digest", "state": "Failed", "message": "409"},
    ]
    problems = bad_runs(runs)
    assert [p["key"] for p in problems] == [
        "runs-bad:cloud-stack-batch:Degraded",
        "runs-bad:cloud-triage-digest:Failed",
    ]
    assert "2 cloud-stack-batch" in problems[0]["what"]


def healthy_workflows() -> dict:
    runs = {name: [] for name in WATCHED_WORKFLOWS}
    runs[GATE_WORKFLOW] = [
        {
            "event": "schedule",
            "conclusion": "success",
            "created_at": stamp(timedelta(minutes=40)),
        }
    ]
    return runs


def test_workflow_starts_healthy():
    assert workflow_starts(healthy_workflows(), NOW) == []


def test_workflow_starts_flags_blocked_trigger_and_stopped_sweep():
    # GitHub's 12-03 pull_request_target block: every run fails to start.
    runs = healthy_workflows()
    blocked = {
        "event": "pull_request_target",
        "conclusion": "startup_failure",
        "html_url": "u",
    }
    runs["label-pr-type.yml"] = [blocked]
    runs[GATE_WORKFLOW] = [
        {**blocked, "event": "schedule", "created_at": stamp(timedelta(minutes=5))}
    ]
    keys = {p["key"] for p in workflow_starts(runs, NOW)}
    assert keys == {
        "actions-blocked:label-pr-type.yml",
        f"actions-blocked:{GATE_WORKFLOW}",
        "gate-sweep-late",
    }


def test_workflow_starts_unreadable_is_a_problem():
    runs = healthy_workflows()
    runs["triage-floor-feed.yml"] = None
    assert [p["key"] for p in workflow_starts(runs, NOW)] == [
        "actions-unreadable:triage-floor-feed.yml"
    ]


def test_untracked_issues_finds_burst_skipped_issues():
    issues = [
        issue(1),  # outside, no label, no record: lost (the 12-02 burst)
        issue(2, labels=("needs:triage",)),
        issue(3),  # has a triage record
        issue(4, association="MEMBER"),
        issue(5, age=timedelta(minutes=20)),  # intake still has time
        issue(6, age=timedelta(days=60)),  # older than the window
        {**issue(7), "pull_request": {}},
    ]
    found = untracked_issues(issues, lambda n: n == 3, NOW)
    assert [p["key"] for p in found] == ["issue-untracked:1"]


def test_stuck_handoffs_missing_or_broken_record():
    waiting = [issue(n, labels=("needs:triage",)) for n in (1, 2, 3, 4)]
    steps = {
        1: None,
        2: {"line": f"{REPAIR_PREFIX}: repair it", "at": stamp(timedelta(days=3))},
        3: {"line": "review PR #9", "at": stamp(timedelta(days=3))},
        4: {"line": f"{REPAIR_PREFIX}: fresh", "at": stamp(timedelta(hours=2))},
    }
    found = stuck_handoffs(waiting, steps.get, NOW)
    assert [p["key"] for p in found] == ["handoff-missing:1", "handoff-broken:2"]


def test_unapproved_ci_only_outside_ready_and_waiting():
    def pull(number, sha, **extra):
        return {
            "number": number,
            "created_at": stamp(timedelta(days=1)),
            "head": {"sha": sha},
            "user": {"type": "User"},
            "author_association": "FIRST_TIME_CONTRIBUTOR",
            **extra,
        }

    pulls = [
        pull(1, "a"),
        pull(2, "b"),  # CI already ran
        pull(3, "a", draft=True),
        pull(4, "a", author_association="MEMBER"),
        pull(5, "a", created_at=stamp(timedelta(hours=1))),
    ]
    assert [p["key"] for p in unapproved_ci(pulls, {"a"}, NOW)] == ["ci-unapproved:1"]


def test_changes_reports_once():
    a = {"key": "a", "what": "A"}
    b = {"key": "b", "what": "B"}
    assert changes([], [a]) == ([a], 0)
    assert changes([a], [a]) == ([], 0)  # unchanged: Slack stays quiet
    assert changes([a], [b]) == ([b], 1)
    text = report([b], 1, 1)
    assert "1 new problem" in text and "1 earlier problem(s) cleared" in text

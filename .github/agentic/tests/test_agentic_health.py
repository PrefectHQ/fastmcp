"""The health check finds what stopped or fell out of view, and says it once."""

from __future__ import annotations

from datetime import UTC, datetime, timedelta

from flows.agentic_health import (
    REPAIR_PREFIX,
    SCHEDULED,
    SCHEDULED_WORKFLOWS,
    WATCHED_WORKFLOWS,
    bad_runs,
    changes,
    report,
    scheduled_jobs,
    stuck_handoffs,
    unapproved_ci,
    untracked_issues,
    waiting_shas,
    workflow_starts,
)

GATE = "require-issue-link.yml"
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
    for name in SCHEDULED_WORKFLOWS:
        runs[name] = [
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
    runs[GATE] = [
        {**blocked, "event": "schedule", "created_at": stamp(timedelta(minutes=5))}
    ]
    keys = {p["key"] for p in workflow_starts(runs, NOW)}
    assert keys == {
        "actions-blocked:label-pr-type.yml",
        f"actions-blocked:{GATE}",
        f"schedule-late:{GATE}",
    }


def test_workflow_starts_flags_a_stopped_floor_feed():
    runs = healthy_workflows()
    runs["triage-floor-feed.yml"] = []  # no runs at all, nothing failed
    assert [p["key"] for p in workflow_starts(runs, NOW)] == [
        "schedule-late:triage-floor-feed.yml"
    ]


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


def test_unapproved_ci_measures_the_wait_not_the_pr_age():
    def pull(number, sha, **extra):
        return {
            "number": number,
            "created_at": stamp(timedelta(days=5)),
            "head": {"sha": sha},
            "user": {"type": "User"},
            "author_association": "FIRST_TIME_CONTRIBUTOR",
            **extra,
        }

    waiting = {
        "old": NOW - timedelta(hours=8),
        "new": NOW - timedelta(hours=1),  # a fresh push on an old PR
    }
    pulls = [
        pull(1, "old"),
        pull(2, "new"),
        pull(3, "ran"),  # CI already ran
        pull(4, "old", draft=True),
        pull(5, "old", author_association="MEMBER"),
    ]
    assert [p["key"] for p in unapproved_ci(pulls, waiting, NOW)] == ["ci-unapproved:1"]


def test_unapproved_ci_unreadable_is_a_problem():
    assert [p["key"] for p in unapproved_ci([], None, NOW)] == [
        "actions-unreadable:approval-queue"
    ]


def test_waiting_shas_keeps_earliest_and_survives_forbidden_reads():
    def forbidden(path):
        raise PermissionError(path)

    assert waiting_shas(forbidden) is None
    page = {
        "workflow_runs": [
            {"head_sha": "a", "created_at": stamp(timedelta(hours=2))},
            {"head_sha": "a", "created_at": stamp(timedelta(hours=9))},
        ]
    }
    assert waiting_shas(lambda path: page) == {"a": NOW - timedelta(hours=9)}


def test_changes_reports_once():
    a = {"key": "a", "what": "A"}
    b = {"key": "b", "what": "B"}
    assert changes([], [a]) == ([a], 0)
    assert changes([a], [a]) == ([], 0)  # unchanged: Slack stays quiet
    assert changes([a], [b]) == ([b], 1)
    text = report([b], 1, 1)
    assert "1 new problem" in text and "1 earlier problem(s) cleared" in text


def test_waiting_shas_reads_every_page():
    def run(sha):
        return {"head_sha": sha, "created_at": stamp(timedelta(hours=9))}

    pages = {
        1: {"workflow_runs": [run("a")] * 100},
        2: {"workflow_runs": [run("b")]},
    }

    def read(path):
        return pages[int(path.rsplit("page=", 1)[1])]

    assert set(waiting_shas(read) or {}) == {"a", "b"}


def test_waiting_shas_ignores_runs_from_this_repository():
    # A review-event workflow on a fork PR reports this repository as its head
    # and stays held; the contributor's own CI already ran.
    page = {
        "workflow_runs": [
            {
                "head_sha": "a",
                "created_at": stamp(timedelta(hours=9)),
                "head_repository": {"full_name": "PrefectHQ/fastmcp"},
            },
            {
                "head_sha": "b",
                "created_at": stamp(timedelta(hours=8)),
                "head_repository": {"full_name": "someone/fastmcp"},
            },
        ]
    }
    assert waiting_shas(lambda path: page) == {"b": NOW - timedelta(hours=8)}

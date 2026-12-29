"""The health check finds what stopped or fell out of view, and says it once."""

from __future__ import annotations

from contextlib import nullcontext
from datetime import UTC, datetime, timedelta
from types import SimpleNamespace

from flows import followup
from flows.followup import (
    POST_LIMIT,
    REPAIR_PREFIX,
    REPEAT,
    SCHEDULED,
    WATCHED_WORKFLOWS,
    announce,
    bad_runs,
    office_hours,
    ready_at,
    recent_runs,
    report,
    scheduled_jobs,
    setting_problems,
    stuck_handoffs,
    unapproved_ci,
    unreviewed_prs,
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
    finished["follow-through"] = NOW - timedelta(hours=3)
    finished["digest"] = None
    keys = {p["key"] for p in scheduled_jobs(finished, NOW)}
    assert keys == {
        "job-late:follow-through",
        "job-late:digest",
    }


def test_the_digest_is_late_when_it_misses_a_weekend_morning():
    # The last weekday check ran Friday at 2:30pm Chicago; Saturday's digest runs at 8am.
    friday = datetime(2026, 12, 4, 20, 30, tzinfo=UTC)
    saturday = datetime(2026, 12, 5, 14, 5, tzinfo=UTC)
    finished = {name: saturday for name in SCHEDULED} | {"digest": friday}
    assert scheduled_jobs(finished, saturday) == []
    sunday = datetime(2026, 12, 6, 14, 5, tzinfo=UTC)
    finished = {name: sunday for name in SCHEDULED} | {"digest": friday}
    keys = {p["key"] for p in scheduled_jobs(finished, sunday)}
    assert keys == {"job-late:digest"}


def test_a_job_that_ran_and_failed_is_not_called_late():
    finished = {name: NOW for name in SCHEDULED}
    finished["fix-batch"] = NOW - timedelta(days=9)
    bad = {"fix-batch": {"state": "Failed", "message": "an answer was refused"}}
    (problem,) = scheduled_jobs(finished, NOW, bad)
    assert problem["key"] == "runs-bad:fix-batch:Failed"
    assert "an answer was refused" in problem["what"]


def test_one_bad_run_among_many_is_a_flake():
    runs = [{"job": "pr-review", "state": "Completed", "message": ""}] * 9
    failed = {"job": "pr-review", "state": "Failed", "message": "refused"}
    assert bad_runs([*runs, failed]) == []
    assert len(bad_runs([*runs, *[failed] * 9])) == 1


def test_bad_runs_groups_by_job():
    runs = [
        {"job": "item", "state": "Degraded", "message": "bins"},
        {"job": "item", "state": "Degraded", "message": ""},
        {"job": "intake", "state": "Completed", "message": ""},
        {"job": "digest", "state": "Failed", "message": "409"},
    ]
    problems = bad_runs(runs)
    assert [p["key"] for p in problems] == [
        "runs-bad:digest:Failed",
        "runs-bad:item:Degraded",
    ]
    assert "2 of 2 item" in problems[1]["what"]


def test_only_failures_of_triages_own_jobs_count(monkeypatch):
    names = {1: "fastmcp-triage-item", 2: "fastmcp-stats", 3: "fastmcp-stack-agent"}
    failed = SimpleNamespace(name="Failed", message="boom")
    client = SimpleNamespace(
        read_flow_runs=lambda **_: [
            SimpleNamespace(flow_id=number, state=failed) for number in names
        ],
        read_flows=lambda **_: [
            SimpleNamespace(id=number, name=name) for number, name in names.items()
        ],
    )
    monkeypatch.setattr(followup, "get_client", lambda **_: nullcontext(client))
    assert recent_runs(NOW) == [{"job": "item", "state": "Failed", "message": "boom"}]


def healthy_workflows() -> dict:
    runs = {name: [] for name in WATCHED_WORKFLOWS}
    for name, job in WATCHED_WORKFLOWS.items():
        if job.late_after is None:
            continue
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


def test_workflow_starts_flags_one_that_mostly_fails():
    runs = healthy_workflows()
    bad = {"event": "schedule", "conclusion": "failure", "html_url": "u"}
    good = {"event": "schedule", "conclusion": "success"}
    runs["backlog-status.yml"] = [bad, bad, good]
    runs["label-pr-type.yml"] = [bad, good, good]  # one flake among good runs
    problems = workflow_starts(runs, NOW)
    assert [p["key"] for p in problems] == ["actions-failed:backlog-status.yml"]
    assert "2 of its 3" in problems[0]["what"]


def test_the_gate_turning_a_pull_request_red_is_its_answer():
    runs = healthy_workflows()
    runs[GATE].append({"event": "pull_request_target", "conclusion": "failure"})
    assert workflow_starts(runs, NOW) == []
    runs[GATE][0]["conclusion"] = "failure"
    assert [p["key"] for p in workflow_starts(runs, NOW)] == [f"actions-failed:{GATE}"]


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


def test_unapproved_ci_waits_from_when_a_draft_was_marked_ready():
    pull = {
        "number": 1,
        "head": {"sha": "old"},
        "user": {"type": "User"},
        "author_association": "FIRST_TIME_CONTRIBUTOR",
    }
    waiting = {"old": NOW - timedelta(hours=8)}
    just_ready = {1: NOW - timedelta(minutes=1)}.get
    assert unapproved_ci([pull], waiting, NOW, just_ready) == []
    long_ready = {1: NOW - timedelta(hours=7)}.get
    assert [p["key"] for p in unapproved_ci([pull], waiting, NOW, long_ready)] == [
        "ci-unapproved:1"
    ]


def test_ready_at_reads_the_last_ready_event():
    def timeline(path):
        if path.endswith("page=1"):
            return [{"event": "commented"}] * 99 + [
                {"event": "ready_for_review", "created_at": stamp(timedelta(days=2))}
            ]
        return [{"event": "ready_for_review", "created_at": stamp(timedelta(hours=1))}]

    assert ready_at(timeline, 1) == NOW - timedelta(hours=1)
    assert ready_at(lambda path: [], 1) is None

    def forbidden(path):
        raise PermissionError(path)

    assert ready_at(forbidden, 1) is None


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


# NOW is Friday 2026-12-04 6am in Chicago; MORNING is the same day at 9am.
MORNING = NOW + timedelta(hours=3)


def test_office_hours_are_weekdays_8_to_5_chicago():
    assert not office_hours(NOW)  # 6am
    assert office_hours(MORNING)
    assert not office_hours(NOW + timedelta(hours=11))  # 5pm
    assert not office_hours(NOW + timedelta(days=1, hours=3))  # Saturday 9am


def test_announce_repeats_a_problem_each_day_it_is_still_there():
    a = {"key": "a", "what": "A"}
    told, held, posts = {}, {}, []
    for hour in range(70):  # Monday 9:20am to Thursday 7:20am
        now = datetime(2026, 12, 7, 15, 20, tzinfo=UTC) + timedelta(hours=hour)
        new, told, held = announce([a], told, held, now)
        posts += [(now.date().day, p["what"]) for p in new]
    assert [what for _, what in posts] == ["A", "A" + REPEAT, "A" + REPEAT]
    assert [day for day, _ in posts] == [7, 8, 9]


def test_announce_says_each_problem_once_a_day():
    a = {"key": "a", "what": "A"}
    b = {"key": "b", "what": "B"}
    new, told, held = announce([a], {}, {}, MORNING)
    assert new == [a]
    new, told, held = announce([a], told, held, MORNING + timedelta(hours=1))
    assert new == []  # still open: Slack stays quiet
    new, told, held = announce([b], told, held, MORNING + timedelta(hours=2))
    assert new == [b]  # a cleared: nothing said about it
    assert "a" in told


def test_announce_ignores_a_problem_that_flickers():
    a = {"key": "a", "what": "A"}
    _, told, _ = announce([a], {}, {}, MORNING)
    _, told, _ = announce([], told, {}, MORNING + timedelta(hours=1))
    new, told, _ = announce([a], told, {}, MORNING + timedelta(hours=2))
    assert new == []  # back within a day: already said
    _, told, _ = announce([], told, {}, MORNING + timedelta(days=2))
    new, _, _ = announce([a], told, {}, MORNING + timedelta(days=3))
    assert new == [a]  # gone for days, then back: say it again


def test_announce_holds_night_problems_for_the_morning():
    a = {"key": "a", "what": "A"}
    b = {"key": "b", "what": "B"}
    new, told, held = announce([a, b], {}, {}, NOW - timedelta(hours=8))  # 10pm
    assert new == [] and told == {} and set(held) == {"a", "b"}
    new, told, held = announce([a], told, held, NOW)  # b aged out overnight
    assert new == [] and set(held) == {"a", "b"}
    new, told, held = announce([a], told, held, MORNING)
    assert [p["key"] for p in new] == ["a", "b"]
    assert "cleared since" in new[1]["what"] and held == {}
    assert set(told) == {"a", "b"}


def test_announce_posts_overflow_in_the_next_hour():
    weekend = [{"key": str(n), "what": str(n)} for n in range(POST_LIMIT + 1)]
    _, told, held = announce(weekend, {}, {}, NOW)
    new, told, held = announce([], told, held, MORNING)  # all cleared by Monday
    assert len(new) == POST_LIMIT and len(held) == 1
    new, told, held = announce([], told, held, MORNING + timedelta(hours=1))
    assert [p["key"] for p in new] == [str(POST_LIMIT)] and held == {}
    assert len(told) == POST_LIMIT + 1


def test_report_names_the_problem_and_says_who_acts():
    text = report([{"key": "a", "what": "#5 (Some bug): broke", "link": "https://x"}])
    assert "a new problem" in text and "#5 (Some bug): broke https://x" in text
    assert "Nothing for you to do" in text and "cleared" not in text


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


def test_unreviewed_prs_names_holds_and_missed_reviews():
    def pull(number, **extra):
        return {
            "number": number,
            "title": f"PR {number}",
            "body": "",
            "labels": [],
            "draft": False,
            "base": {"ref": "main"},
            "head": {"sha": f"sha{number}"},
            "user": {"type": "User"},
            "author_association": "MEMBER",
            **extra,
        }

    pulls = [
        pull(1),  # reviewed at head
        pull(2),  # pushed 3h ago, never reviewed
        pull(3),  # pushed 30 minutes ago: the reviewer still has time
        pull(4, title="[DNM] Try a thing"),
        pull(5, title="Don't count draft time"),  # prose, not a hold
        pull(6, draft=True),
        pull(7, author_association="CONTRIBUTOR"),  # contributors too
        pull(8),  # pushed before the reviewer ran: backlog
        pull(9, labels=[{"name": "DNM"}]),  # a hold label is visible already
        pull(10, title="[DNM] x", author_association="CONTRIBUTOR"),
        pull(11, title="[DNM] x", base={"ref": "release/3.x"}),  # backports too
    ]
    reviewed = {1: "sha1"}.get
    pushed = {
        "sha2": NOW - timedelta(hours=3),
        "sha3": NOW - timedelta(minutes=30),
        "sha5": NOW - timedelta(hours=3),
        "sha4": NOW - timedelta(hours=3),
        "sha7": NOW - timedelta(hours=3),
        "sha8": NOW - timedelta(days=30),
        "sha9": NOW - timedelta(hours=3),
        "sha10": NOW - timedelta(hours=3),
        "sha11": NOW - timedelta(hours=3),
    }.get
    found = unreviewed_prs(pulls, reviewed, lambda n, sha: pushed(sha), NOW)
    assert [p["key"] for p in found] == [
        "pr-unreviewed:2",
        "pr-held:4",
        "pr-unreviewed:5",
        "pr-unreviewed:7",
        "pr-held:10",
        "pr-held:11",
    ]
    assert "its title says “DNM”" in found[1]["what"]


def test_a_mistyped_setting_is_reported_by_name():
    assert setting_problems({"memory": {"mode": "on"}}) == []
    found = setting_problems({"burst": {"max_item": 3}, "sweep": {}})
    assert [p["key"] for p in found] == ["setting:burst.max_item", "setting:sweep"]
    assert found[1]["what"] == "The triage setting sweep isn't a setting."

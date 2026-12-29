"""Triage keeps owning an item after it hands it off, until a person clears it."""

from __future__ import annotations

from datetime import UTC, datetime, timedelta

from flows.followup import (
    MAX_REVIEW_TRIES,
    busy,
    owed,
    plan,
    plan_reviews,
    reviewed_with_issue,
    spent_repairs,
    stale,
    unreviewed,
    unseen,
)
from flows.github import (
    TRIAGE_LABEL,
    addressed,
    cleared_by_person,
    handoff_revision,
    handoffs,
    open_pulls,
    triage_labels,
)

SHA = "a" * 40
OLD_SHA = "b" * 40


def issue(number: int, labels: tuple[str, ...] = (), **extra) -> dict:
    return {
        "number": number,
        "state": "open",
        "title": f"Issue {number}",
        "body": "Something breaks",
        "comments": 0,
        "user": {"type": "User", "login": "reporter"},
        "labels": [{"name": name} for name in labels],
        "assignees": [],
        **extra,
    }


def pull(
    number: int,
    fixes: int,
    *,
    head: str = "1" * 40,
    association: str = "CONTRIBUTOR",
    kind: str = "User",
    draft: bool = False,
) -> dict:
    return {
        "number": number,
        "state": "open",
        "draft": draft,
        "body": f"Fixes #{fixes}",
        "head": {"sha": head},
        "user": {"type": kind, "login": "contributor"},
        "author_association": association,
    }


def test_the_6585_sequence_changes_the_hand_off() -> None:
    """Gate closes the PR, a maintainer assigns, the gate bot reopens it.

    No event automation sees the last two steps (bot sender, `assigned`), so the
    hand-off revision has to.
    """
    gated = handoff_revision(issue(6584), [])
    assigned = handoff_revision(issue(6584, assignees=[{"login": "AP24110011695"}]), [])
    reopened = handoff_revision(
        issue(6584, assignees=[{"login": "AP24110011695"}]), [pull(6585, 6584)]
    )
    assert len({gated, assigned, reopened}) == 3


def test_hand_off_moves_with_people_and_contributions() -> None:
    base = handoff_revision(issue(1), [pull(10, 1)])
    for changed in (
        handoff_revision(issue(1, comments=1), [pull(10, 1)]),
        handoff_revision(issue(1, body="Now with a reproducer"), [pull(10, 1)]),
        handoff_revision(issue(1, labels=("needs MRE",)), [pull(10, 1)]),
        handoff_revision(issue(1, state="closed"), [pull(10, 1)]),
        handoff_revision(issue(1), [pull(10, 1, head="2" * 40)]),
        handoff_revision(issue(1), [pull(10, 1, draft=True)]),
        # The contributor answered on the PR without pushing.
        handoff_revision(issue(1), [{**pull(10, 1), "comments": 1}]),
        handoff_revision(issue(1), []),
    ):
        assert changed != base


def test_triage_never_makes_its_own_issue_look_changed() -> None:
    before = handoff_revision(issue(1), [])
    after = handoff_revision(issue(1, labels=(TRIAGE_LABEL, "openapi")), [])
    assert after == before


def test_only_outside_ready_contributions_count() -> None:
    pulls = [
        pull(10, 1),
        pull(11, 2, association="MEMBER"),
        pull(12, 3, kind="Bot"),
        pull(13, 4, draft=True),
        {**pull(14, 5), "body": "Related to #5"},
    ]
    assert set(addressed(pulls)) == {1}


def test_owed_is_the_labeled_queue_plus_issues_with_waiting_contributions() -> None:
    issues = {
        1: issue(1, labels=(TRIAGE_LABEL,)),
        2: issue(2),
        3: issue(3, state="closed"),
    }
    paths = []

    def read(path: str) -> dict | None:
        paths.append(path)
        return issues.get(int(path.rsplit("/", 1)[1]))

    def pages(path: str) -> list[dict]:
        assert "labels=needs%3Atriage" in path
        return [issues[1], {**issue(9), "pull_request": {}}]

    found = owed(read, pages, [pull(20, 2), pull(21, 3), pull(22, 1)])
    assert sorted(found) == [1, 2]
    # The labeled issue is already in hand; no second read.
    assert paths == [
        "repos/PrefectHQ/fastmcp/issues/2",
        "repos/PrefectHQ/fastmcp/issues/3",
    ]


def test_stale_reasons() -> None:
    record = {"handoff_revision": "r1", "status": "triaged", "source_sha": OLD_SHA}
    assert stale(None, "r1", SHA) == "never followed"
    assert stale({"status": "triaged"}, "r1", SHA) == "never followed"
    assert stale(record, "r2", SHA) == "changed since triage"
    assert stale(record, "r1", SHA) is None
    failed = {**record, "status": "operational"}
    assert stale(failed, "r1", SHA) == "failed on older code"
    assert stale({**failed, "source_sha": SHA}, "r1", SHA) is None


def test_plan_starts_the_oldest_changes_first_and_bounds_the_pass() -> None:
    issues = {number: issue(number) for number in (5, 1, 3, 4)}
    settled = handoff_revision(issues[4], [])
    records = {4: {"handoff_revision": settled, "status": "triaged"}}
    found = plan(issues, [], records.get, SHA, 2)
    assert found["owed"] == 4
    assert [item["issue_number"] for item in found["due"]] == [1, 3, 5]
    assert [item["issue_number"] for item in found["dispatch"]] == [1, 3]
    assert {item["why"] for item in found["due"]} == {"never followed"}


def test_changes_after_a_hand_off_go_before_the_backfill() -> None:
    issues = {number: issue(number) for number in (1, 2, 3, 9)}
    records = {
        9: {"handoff_revision": "before the assign", "status": "triaged"},
        3: {
            "handoff_revision": handoff_revision(issues[3], []),
            "status": "operational",
            "source_sha": OLD_SHA,
        },
    }
    found = plan(issues, [], records.get, SHA, 2)
    assert [(item["issue_number"], item["why"]) for item in found["due"]] == [
        (9, "changed since triage"),
        (3, "failed on older code"),
        (1, "never followed"),
        (2, "never followed"),
    ]
    assert [item["issue_number"] for item in found["dispatch"]] == [9, 3]


def test_handoffs_snapshot_each_admitted_issue() -> None:
    def read(path: str):
        if "/pulls?" in path:
            return [pull(10, 1)]
        if "/issues?" in path:
            return [{"number": 10, "pull_request": {}, "comments": 2}, issue(1)]
        return issue(int(path.rsplit("/", 1)[1]))

    assert handoffs(read, [1, 2]) == {
        "1": handoff_revision(issue(1), [{**pull(10, 1), "comments": 2}]),
        "2": handoff_revision(issue(2), []),
    }
    assert handoffs(read, []) == {}


def test_open_pulls_pages_until_short() -> None:
    seen = []

    def read(path: str):
        seen.append(path)
        if "/issues?" in path:
            return [{"number": 5, "pull_request": {}, "comments": 4}]
        return [pull(n, 1) for n in range(100)] if path.endswith("page=1") else []

    pulls = open_pulls(read)
    assert len(pulls) == 100
    assert pulls[5]["comments"] == 4 and pulls[6]["comments"] is None
    assert len(seen) == 3


def test_a_person_clearing_needs_triage_sticks() -> None:
    removed = {
        "event": "unlabeled",
        "label": {"name": TRIAGE_LABEL},
        "actor": {"type": "User", "login": "zzstoatzz"},
    }
    assert cleared_by_person([removed])
    assert not cleared_by_person([{**removed, "actor": {"type": "Bot"}}])
    assert not cleared_by_person([{**removed, "label": {"name": "bug"}}])
    assert not cleared_by_person([{**removed, "event": "labeled"}])

    review = {"bins": {"existing_review": [{"issue_number": 1, "area": "client"}]}}
    writes = triage_labels(review, lambda n: issue(n), lambda n: True)
    # Triage still files the area; it just doesn't reopen the hand-off.
    assert [(w["issue_number"], w["label"]) for w in writes] == [(1, "client")]


def test_re_entry_runs_what_the_issue_automation_runs(monkeypatch) -> None:
    from prefect import flow
    from prefect.client.orchestration import get_client
    from prefect.client.schemas.actions import WorkPoolCreate
    from prefect.events.actions import RunDeployment
    from prefect.events.schemas.automations import AutomationCore, EventTrigger
    from prefect.testing.utilities import prefect_test_harness

    from flows.followup import (
        REPAIR,
        attempts,
        busy,
        dispatch,
        intake_target,
        unfinished,
    )
    from flows.github import Intake

    @flow(name="intake-stub")
    def intake_stub(config: dict, runtime: dict) -> None:
        return None

    with prefect_test_harness(), get_client(sync_client=True) as client:
        client.create_work_pool(WorkPoolCreate(name="managed", type="process"))
        flow_id = client.create_flow(intake_stub)
        deployment = client.create_deployment(
            flow_id, "cloud-triage-intake", work_pool_name="managed"
        )
        runtime = {"source_sha": SHA}
        client.create_automation(
            AutomationCore(
                name="fastmcp-triage-on-github-issue",
                trigger=EventTrigger(expect={"fastmcp.github.issues.opened"}),
                actions=[
                    RunDeployment(
                        source="selected",
                        deployment_id=deployment,
                        parameters={
                            "runtime": runtime,
                            "config": {"queue": "events", "sender": "someone"},
                        },
                    )
                ],
            )
        )
        target, pinned = intake_target()
        assert target == deployment
        assert pinned == {"runtime": runtime}
        item = {"issue_number": 6584, "revision": "c" * 64}
        first = dispatch(target, pinned, item)
        assert dispatch(target, pinned, item) == first
        run = client.read_flow_run(first)
        assert run.parameters["runtime"] == runtime
        config = Intake.model_validate(run.parameters["config"])
        # The same queue scope as the issue's own events, without the cooldown.
        assert config.scope() == Intake(issues=[6584], queue="events").scope()
        assert config.refresh_minutes == 1 and config.sender is None
        # A moved hand-off gets a fresh look even after a failed receipt.
        assert config.retry_failed
        changed = dispatch(target, pinned, {**item, "revision": "d" * 64})
        assert changed != first
        assert attempts(target, runtime)(6584, "c" * 64) == 1
        retry = dispatch(target, pinned, {**item, "attempt": 1})
        assert retry != first
        assert attempts(target, runtime)(6584, "c" * 64) == 2
        # A deploy resets the tries for the same issue revision.
        redeployed = {**runtime, "source_sha": OLD_SHA}
        assert attempts(target, redeployed)(6584, "c" * 64) == 0
        # A repair on the same revision and plans is its own run, started once.
        repair = {**item, "why": REPAIR}
        repaired = dispatch(target, pinned, repair)
        assert repaired not in {first, retry}
        assert dispatch(target, pinned, repair) == repaired
        assert attempts(target, runtime)(6584, "c" * 64, True) == 1
        assert attempts(target, runtime)(6584, "c" * 64) == 2
        # A deploy of flow code alone doesn't buy another repair; a new plan does.
        assert attempts(target, redeployed)(6584, "c" * 64, True) == 1
        monkeypatch.setattr("flows.followup.verdict_code", lambda: "f" * 64)
        assert attempts(target, runtime)(6584, "c" * 64, True) == 0
        # Scheduled runs count as in flight, so the next pass waits for them.
        assert busy(unfinished(target), []) == {6584}


def test_issues_with_an_unfinished_intake_wait() -> None:
    pulls = [pull(30, 7)]
    running = [
        {"config": {"issues": [1]}},
        {"config": {"pull_requests": [30, 99]}},
        {},
    ]
    assert busy(running, pulls) == {1, 7}


def test_plan_holds_in_flight_and_repeatedly_failing_revisions() -> None:
    issues = {number: issue(number) for number in (1, 2, 3)}
    tries = {2: 3, 3: 1}
    found = plan(
        issues,
        [],
        lambda number: None,
        SHA,
        3,
        running={1},
        tries=lambda number, revision, repair: tries.get(number, 0),
    )
    assert [(item["issue_number"], item["attempt"]) for item in found["dispatch"]] == [
        (3, 1)
    ]
    assert [(item["issue_number"], item["held"]) for item in found["held"]] == [
        (1, "intake in flight"),
        (2, "3 runs on this revision failed"),
    ]


def test_unseen_backfills_outside_issues_triage_never_recorded() -> None:
    from datetime import UTC, datetime, timedelta

    now = datetime(2026, 12, 4, 12, tzinfo=UTC)

    def made(number: int, age: timedelta, **extra) -> dict:
        return {
            "number": number,
            "created_at": (now - age).isoformat(),
            "user": {"type": "User"},
            "author_association": "NONE",
            "labels": [],
            **extra,
        }

    items = [
        made(1, timedelta(days=12)),  # dropped by an outage: picked up
        made(2, timedelta(days=12)),  # has a record
        made(3, timedelta(days=12), labels=[{"name": TRIAGE_LABEL}]),  # owed already
        made(4, timedelta(days=12), author_association="MEMBER"),
        made(5, timedelta(minutes=10)),  # the issue event still has time
        made(6, timedelta(days=400)),  # older than triage: picked up too
        {**made(7, timedelta(days=12)), "pull_request": {}},
        made(8, timedelta(days=12), user={"type": "Bot"}),
    ]
    paths = []

    def pages(path: str) -> list[dict]:
        paths.append(path)
        return items

    found = unseen(pages, lambda n: {} if n == 2 else None, now)
    assert list(found) == [1, 6]
    assert "since=" not in paths[0]


def test_a_reviewer_repair_verdict_reruns_intake_once_per_code() -> None:
    # #6983: the reviewer found triage's record wrong and the hand-off asked a
    # person to repair it; nothing ever re-ran intake, so the issue sat.
    issues = {
        6983: issue(6983, labels=(TRIAGE_LABEL,)),
        7: issue(7, labels=(TRIAGE_LABEL,)),
    }
    revisions = {n: handoff_revision(item, []) for n, item in issues.items()}

    def records(number: int) -> dict:
        return {"handoff_revision": revisions[number], "status": "triaged"}

    found = plan(issues, [], records, "sha", 5, repairs=lambda n: n == 6983)
    assert [(item["issue_number"], item["why"]) for item in found["dispatch"]] == [
        (6983, "reviewer asked for repair")
    ]

    tried = plan(
        issues,
        [],
        records,
        "sha",
        5,
        tries=lambda number, revision, repair: 1 if repair else 0,
        repairs=lambda n: n == 6983,
    )
    assert tried["dispatch"] == []
    assert [item["issue_number"] for item in tried["held"]] == [6983]
    # #7479: the spent re-run hands the issue to a maintainer instead of leaving a
    # "broken record" step that nothing will redo.
    assert spent_repairs(tried["held"]) == [6983]

    # The backfill run that produced the first verdict shares the issue and code
    # revision but isn't a repair attempt, so it doesn't use up the repair.
    backfilled = plan(
        issues,
        [],
        records,
        "sha",
        5,
        tries=lambda number, revision, repair: 0 if repair else 1,
        repairs=lambda n: n == 6983,
    )
    assert [item["issue_number"] for item in backfilled["dispatch"]] == [6983]


def test_repair_runs_are_named_apart_from_follow_through_runs() -> None:
    from flows.followup import run_name

    plain = run_name(6983, "a" * 64, "b" * 40)
    assert run_name(6983, "a" * 64, "b" * 40, repair=True) == plain + "-repair"


def test_repair_tries_follow_the_item_plan_not_flow_deploys(
    tmp_path, monkeypatch
) -> None:
    # 12-07..12-14: 15 deploys with two plan versions re-ran the same repair
    # verdict on 7 unchanged issues 6 to 9 times each.
    from flows import followup

    runtime, redeployed = {"source_sha": "a" * 40}, {"source_sha": "b" * 40}
    before = followup.attempt_code(runtime, True)
    assert followup.attempt_code(redeployed, True) == before
    assert followup.attempt_code(runtime, False) != followup.attempt_code(
        redeployed, False
    )
    (tmp_path / "code-plans").mkdir()
    (tmp_path / "code-plans/item.json").write_text('{"plan": "a changed prompt"}')
    monkeypatch.setattr(followup, "AGENTIC_DIR", tmp_path)
    assert followup.attempt_code(runtime, True) != before


def test_runs_stuck_past_any_normal_wait_are_reaped() -> None:
    from datetime import UTC, datetime, timedelta

    from prefect import flow
    from prefect.client.orchestration import get_client
    from prefect.states import Pending, Running
    from prefect.testing.utilities import prefect_test_harness

    from flows.followup import reap

    @flow(name="stuck-stub")
    def stuck_stub() -> None:
        return None

    with prefect_test_harness(), get_client(sync_client=True) as client:

        def run_in(state) -> object:
            run = client.create_flow_run(stuck_stub)
            client.set_flow_run_state(run.id, state, force=True)
            return run.id

        pending = run_in(Pending())
        running = run_in(Running())

        def states() -> list[str]:
            return [
                client.read_flow_run(run_id).state_type.value
                for run_id in (pending, running)
            ]

        now = datetime.now(UTC)
        assert reap(now + timedelta(minutes=30)) == []
        # Pending an hour means the pool never started it; Running stays its own.
        assert len(reap(now + timedelta(minutes=90))) == 1
        assert states() == ["CRASHED", "RUNNING"]
        # Three hours running is past the longest flow's own timeout.
        assert len(reap(now + timedelta(hours=4))) == 1
        assert states() == ["CRASHED", "CRASHED"]


def test_unreviewed_heads_wait_an_hour_and_skip_holds_and_backlog() -> None:
    now = datetime(2026, 12, 9, 12, tzinfo=UTC)
    ages = {}

    def ready(number: int, age: timedelta, **extra) -> dict:
        head = f"{number}" * 40
        ages[head] = now - age
        return {
            **pull(number, 1, head=head, **extra),
            "title": f"PR {number}",
            "labels": [],
            "base": {"ref": "main"},
            # a comment a minute ago doesn't make an old head new
            "updated_at": (now - timedelta(minutes=1)).isoformat(),
        }

    pulls = [
        ready(1, timedelta(hours=3)),  # contributor, never reviewed
        ready(2, timedelta(hours=5), association="MEMBER"),  # failed review
        ready(3, timedelta(minutes=20)),  # the event's review may still land
        ready(4, timedelta(hours=3)),  # reviewed at its head
        ready(5, timedelta(hours=3), draft=True),
        ready(6, timedelta(days=40)),  # backlog
        ready(7, timedelta(hours=3), kind="Bot"),
    ]
    reviewed = {4: "4" * 40}.get
    found = unreviewed(pulls, reviewed, ages.get, now)
    assert [item["number"] for item in found] == [2, 1]

    # Intake is about to review the contributor's PR with the issue it fixes.
    due = [{"issue_number": 1, "why": "changed since triage"}]
    with_issue = reviewed_with_issue(due, set(), pulls)
    found = unreviewed(pulls, reviewed, ages.get, now, with_issue)
    assert [item["number"] for item in found] == [2]


def test_a_pr_waits_only_for_an_intake_that_will_review_it() -> None:
    pulls = [pull(11, 1), pull(12, 2), pull(13, 3), pull(14, 4)]
    due = [
        {"issue_number": 1, "why": "changed since triage"},
        {"issue_number": 2, "why": "never followed"},
    ]
    assert reviewed_with_issue(due, {3}, pulls) == {11, 13}


def test_review_catch_up_holds_in_flight_and_tried_heads() -> None:
    heads = [{"number": n, "head": f"{n}" * 40} for n in (1, 2, 3, 4)]
    tries = {3: MAX_REVIEW_TRIES}.get
    found = plan_reviews(heads, {2}, lambda n, head: tries(n, 0), limit=1)
    assert [item["pr_number"] for item in found["due"]] == [1, 4]
    assert [item["pr_number"] for item in found["dispatch"]] == [1]
    assert [(item["pr_number"], item["held"]) for item in found["held"]] == [
        (2, "review in flight"),
        (3, f"{MAX_REVIEW_TRIES} catch-up reviews on this head"),
    ]

from __future__ import annotations

from copy import deepcopy
from uuid import uuid4

from flows.agentic_intake import route_intake
from flows.agentic_settled import (
    evidence_revision,
    find_settled,
    retain_settled,
    reused,
    settled,
    settled_revision,
)
from flows.agentic_stack_policy import Item
from flows.agentic_stack_runtime import AgentPlan, Runtime
from flows.agentic_triage_review import REPAIR_PREFIX

BOT = "fastmcp-triage-reviewer[bot]"
HEAD = "a" * 40


def runtime(**changes) -> Runtime:
    plans = {
        role: AgentPlan(flow_id=uuid4(), version_id=uuid4())
        for role in ("assess", "reproduce", "triage_review")
    }
    return Runtime(plans=plans, source_sha="b" * 40, **changes)


def evidence() -> dict:
    return {
        "schema_version": 2,
        "complete": True,
        "collected_at": "2026-12-13T00:00:00Z",
        "base_sha": "c" * 40,
        "repository_labels": [],
        "searches": [],
        "unlisted_search_matches": [],
        "issue": {
            "number": 6731,
            "title": "Streaming credential providers",
            "body": "Allow them.",
            "state": "open",
            "updated_at": "2026-12-13T00:00:00Z",
            "labels": ["enhancement", "needs:triage"],
            "assignees": [],
            "user": {"login": "reporter", "type": "User"},
        },
        "comments": [],
        "timeline": [],
        "reactions": [],
        "stacks": [],
        "prs": [
            {
                "number": 7097,
                "state": "open",
                "draft": False,
                "merged": False,
                "head_sha": HEAD,
                "base_sha": "d" * 40,
                "updated_at": "2026-12-13T00:00:00Z",
                "labels": [],
                "comments": [],
                "reviews": [],
                "review_comments": [],
                "timeline": [],
                "checks": [],
                "statuses": [],
            }
        ],
    }


def own_review(value: dict, review_id: int) -> None:
    pr = value["prs"][0]
    pr["reviews"].append(
        {
            "id": review_id,
            "state": "COMMENTED",
            "commit_id": HEAD,
            "body": "<!-- fastmcp-triage-review:v1 ... -->",
            "user": {"login": BOT, "type": "Bot"},
        }
    )
    pr["timeline"].append({"id": review_id, "event": "reviewed", "actor": {}})


def test_main_moving_and_triage_output_leave_the_revision_alone():
    # #6731 / PR #7097, 12-13: the only changes between reviews were `main` and
    # the bot's own review of the unchanged head.
    before = evidence()
    after = deepcopy(before)
    after["base_sha"] = "e" * 40
    after["collected_at"] = "2026-12-14T00:00:00Z"
    own_review(after, 1)
    after["issue"]["labels"].append("tasks")
    after["timeline"].append(
        {
            "event": "labeled",
            "label": {"name": "tasks"},
            "actor": {"login": "fastmcp-triage[bot]", "type": "Bot"},
        }
    )
    after["prs"][0]["checks"] = [{"name": "tests", "conclusion": "success"}]
    assert evidence_revision(before, BOT) == evidence_revision(after, BOT)


def test_people_and_code_change_the_revision():
    base = evidence()
    for change in (
        lambda v: v["prs"][0].update(head_sha="f" * 40),
        lambda v: v["prs"][0]["comments"].append(
            {"id": 9, "body": "Follow-up", "user": {"login": "vinod-codes"}}
        ),
        lambda v: v["comments"].append(
            {"id": 8, "body": "Here is a repro", "user": {"login": "reporter"}}
        ),
        lambda v: v["issue"].update(assignees=[{"login": "contributor"}]),
        lambda v: v["issue"]["labels"].append("bug"),
        lambda v: v["prs"][0].update(state="closed"),
        lambda v: (
            own_review(v, 2)
            or v["prs"][0]["reviews"][-1].update(
                user={"login": "chrisguidry", "type": "User"}
            )
        ),
    ):
        changed = deepcopy(base)
        change(changed)
        assert evidence_revision(changed, BOT) != evidence_revision(base, BOT)


def test_prompts_and_plans_change_the_settled_revision():
    item = {
        "evidence": evidence(),
        "route": {"route": "review_existing", "revision": "x"},
    }
    current = runtime()
    bundles = {"assess_instructions": {"base_sha": "c" * 40, "skill": "v1"}}
    requested = Item(issue_number=6731)
    revision = settled_revision(item, bundles, current, requested)
    assert revision is not None
    # The route's own revision hashes the baseline; it doesn't count.
    moved = {**item, "route": {**item["route"], "revision": "y"}}
    assert settled_revision(moved, bundles, current, requested) == revision
    rebased = {"assess_instructions": {"base_sha": "e" * 40, "skill": "v1"}}
    assert settled_revision(item, rebased, current, requested) == revision
    edited = {"assess_instructions": {"base_sha": "c" * 40, "skill": "v2"}}
    assert settled_revision(item, edited, current, requested) != revision
    assert settled_revision(item, bundles, runtime(), requested) != revision
    # A batch asking for different work (a mode, a probe) gets it done.
    for asked in (
        Item(issue_number=6731, mode="review"),
        Item(
            issue_number=6731,
            verification_probes={
                "tests/agentic_probes/test_probe.py": "def test_probe():\n    assert True\n"
            },
        ),
    ):
        assert settled_revision(item, bundles, current, asked) != revision


def test_triage_area_label_does_not_change_the_settled_revision():
    before = evidence()
    after = deepcopy(before)
    after["issue"]["labels"].append("openapi")
    after["timeline"].append(
        {
            "id": 1,
            "event": "labeled",
            "label": {"name": "openapi"},
            "actor": {"login": BOT, "type": "Bot"},
        }
    )
    current = runtime()
    requested = Item(issue_number=6731)
    revisions = {
        settled_revision(
            {"evidence": value, "route": route_intake(value)}, {}, current, requested
        )
        for value in (before, after)
    }
    assert len(revisions) == 1


def test_unreadable_evidence_never_reuses():
    item = {"evidence": {**evidence(), "complete": False}, "route": {"route": "triage"}}
    assert settled_revision(item, {}, runtime(), Item(issue_number=6731)) is None


def outcome(**changes) -> dict:
    return {
        "issue_number": 6731,
        "next_step": "Review PR #7097",
        "adversarial_review": {"decision": "review_existing"},
        **changes,
    }


def test_only_actionable_outcomes_settle():
    current = runtime()
    assert settled("existing_review", outcome(), current)
    assert not settled("operational", outcome(), current)
    assert not settled("existing_review", outcome(status="stale"), current)
    assert not settled("existing_review", outcome(adversarial_review=None), current)
    flagged = outcome(adversarial_review={"decision": "repair_evidence"})
    assert not settled("evidence", flagged, current)
    asked = outcome(question=f"{REPAIR_PREFIX}: recheck the reproduction")
    assert not settled("decisions", asked, current)
    failed = outcome(review_delivery={"status": "failed"})
    assert not settled("existing_review", failed, current)


def test_settled_outcome_is_found_only_on_its_revision():
    from prefect import flow
    from prefect.client.orchestration import get_client
    from prefect.states import Running
    from prefect.testing.utilities import prefect_test_harness

    @flow(name="controller-stub")
    def controller_stub() -> None:
        return None

    current = runtime()
    with prefect_test_harness(), get_client(sync_client=True) as client:
        owner = client.create_flow_run(controller_stub, state=Running()).id
        result = outcome(
            review_delivery={"posted": [{"review_id": 1}]},
            published_reviews=[{"review_id": 1}],
        )
        retain_settled(
            owner, 6731, "rev-1", "existing_review", result, current, "b1", "c" * 40
        )
        assert find_settled(6731, "rev-2", current) is None
        found = find_settled(6731, "rev-1", current)
        assert found is not None and found["destination"] == "existing_review"
        again = reused(found)
        assert again["reused_from"] == {
            "batch_id": "b1",
            "controller_run_id": str(owner),
            "baseline_sha": "c" * 40,
        }
        # Delivery receipts stay with the run that posted them.
        assert "review_delivery" not in again and "published_reviews" not in again
        # An outcome that isn't settled is never recorded.
        other = client.create_flow_run(controller_stub, state=Running()).id
        retain_settled(
            other, 6732, "rev-1", "operational", outcome(), current, "b2", None
        )
        assert find_settled(6732, "rev-1", current) is None

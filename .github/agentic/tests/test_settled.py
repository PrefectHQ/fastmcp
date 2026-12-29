from __future__ import annotations

from copy import deepcopy

from flows.assessment import Item, evidence_revision
from flows.github import route_intake
from flows.item import (
    find_settled,
    is_settled,
    keep_settled,
    reviewed_heads,
    revision,
    same_changes_revision,
)
from flows.plans import REPAIR_PREFIX

BOT = "fastmcp-triage-reviewer[bot]"
HEAD = "a" * 40


SETTINGS = {
    "publish_reviews": True,
    "reviewer_app": {
        "app_id": 1,
        "slug": "fastmcp-triage-reviewer",
        "private_key_block": "key",
    },
}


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


def outcome(**changes) -> dict:
    return {
        "issue_number": 6731,
        "next_step": "Review PR #7097",
        "adversarial_review": {"decision": "review_existing"},
        **changes,
    }


def test_triage_code_does_not_change_the_settled_revision():
    value = evidence()
    route = {"route": "review_existing", "revision": "x", "policy_version": 1}
    requested = Item(issue_number=6731)
    key = revision(value, route, requested, SETTINGS)
    assert key is not None
    # The route's own revision hashes the baseline; it doesn't count.
    assert revision(value, {**route, "revision": "y"}, requested, SETTINGS) == key
    # Asking for different work (a mode, a probe) gets it done.
    for asked in (
        Item(issue_number=6731, mode="review"),
        Item(
            issue_number=6731,
            verification_probes={
                "tests/agentic_probes/test_probe.py": "def test_probe():\n    assert True\n"
            },
        ),
    ):
        assert revision(value, route, asked, SETTINGS) != key
    # Publishing or not is part of the ask.
    assert revision(value, route, requested, {"publish_reviews": False}) != key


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
    requested = Item(issue_number=6731)
    keys = {
        revision(value, route_intake(value), requested, SETTINGS)
        for value in (before, after)
    }
    assert len(keys) == 1


def test_unreadable_evidence_never_reuses():
    value = {**evidence(), "complete": False}
    key = revision(value, {"route": "triage"}, Item(issue_number=6731), SETTINGS)
    assert key is None
    assert find_settled(6731, key) is None


def test_only_actionable_outcomes_settle():
    assert is_settled("existing_review", outcome())
    assert is_settled("unchanged", outcome(adversarial_review=None))
    assert not is_settled("operational", outcome())
    assert not is_settled("existing_review", outcome(status="stale"))
    assert not is_settled("existing_review", outcome(adversarial_review=None))
    flagged = outcome(adversarial_review={"decision": "repair_evidence"})
    assert not is_settled("evidence", flagged)
    asked = outcome(question=f"{REPAIR_PREFIX}: recheck the reproduction")
    assert not is_settled("decisions", asked)
    failed = outcome(review_delivery={"status": "failed"})
    assert not is_settled("existing_review", failed)


def test_settled_outcome_is_found_only_on_its_revision():
    from prefect.testing.utilities import prefect_test_harness

    with prefect_test_harness():
        result = outcome(
            review_delivery={"posted": [{"review_id": 1}]},
            published_reviews=[{"review_id": 1}],
        )
        keep_settled(6731, "rev-1", "existing_review", result, "c" * 40, "run-1")
        assert find_settled(6731, "rev-2") is None
        found = find_settled(6731, "rev-1")
        assert found is not None and found["destination"] == "existing_review"
        assert found["controller_run_id"] == "run-1"
        assert found["baseline_sha"] == "c" * 40
        # Delivery receipts stay with the run that posted them.
        assert "review_delivery" not in found["result"]
        assert "published_reviews" not in found["result"]
        # An outcome that isn't settled is never recorded.
        keep_settled(6732, "rev-1", "operational", outcome(), "c" * 40, "run-2")
        assert find_settled(6732, "rev-1") is None


def test_catching_up_with_main_finds_the_settled_outcome(monkeypatch):
    before = evidence()
    pr = before["prs"][0]
    pr["timeline"].append({"event": "committed"})
    route, asked = {"route": "triage"}, Item(issue_number=6731)
    kept = same_changes_revision(before, route, asked, SETTINGS)
    after = deepcopy(before)
    own_review(after, 1)
    after["prs"][0].update(head_sha="f" * 40, base_sha="e" * 40)
    after["prs"][0]["timeline"].append({"event": "committed"})
    assert revision(after, route, asked, SETTINGS) != revision(
        before, route, asked, SETTINGS
    )

    same = {"answer": True}
    monkeypatch.setattr("flows.item.still_stands", lambda *args: same["answer"])
    heads = reviewed_heads(None, after, BOT)
    assert heads == {7097: HEAD}
    assert same_changes_revision(after, route, asked, SETTINGS, heads) == kept
    same["answer"] = False
    assert reviewed_heads(None, after, BOT) == {}
    # New commits and new comments still get a new look.
    assert same_changes_revision(after, route, asked, SETTINGS) != kept
    after["comments"].append({"id": 8, "body": "A repro", "user": {"login": "x"}})
    assert same_changes_revision(after, route, asked, SETTINGS, heads) != kept

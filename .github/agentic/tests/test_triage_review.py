import json
from pathlib import Path

import pytest
from pydantic import ValidationError

from flows.github import action
from flows.plans import (
    apply_disposition,
    build_plans,
    requires_review,
)
from flows.runtime import Runtime


@pytest.mark.parametrize(
    ("decision", "destination"),
    [
        ("maintainer", "decisions"),
        ("skip", "unchanged"),
        ("repair_evidence", "decisions"),
    ],
)
def test_disposition_routes_automatic_triage_to_its_action_queue(decision, destination):
    review = {
        "decision": decision,
        "reason": "Supported finding",
        "next_action": "Resolve this specific finding",
        "findings": [],
    }
    category, result = apply_disposition(
        "evidence",
        {"issue_number": 1, "decision": "reproduced"},
        review,
        "review-run",
        {"route": "triage"},
    )
    assert category == destination
    assert result["triage_review_run_id"] == "review-run"
    assert result["decision"] == "reproduced"


def test_repairing_triage_evidence_never_asks_the_reporter_for_a_reproducer():
    # #6692: the reviewer reproduced the bug itself and found the assessor had
    # mixed up the reporter and a commenter. repair_evidence meant "our record is
    # wrong", but it was posted as a public "couldn't reproduce" with needs MRE.
    from flows.github import triage_labels

    review = {
        "decision": "repair_evidence",
        "reason": "Both reported behaviors reproduced at the pinned base",
        "next_action": "Identify the reporter and the assignment requester separately",
        "findings": ["The record conflates the reporter and a commenter"],
        "recommendations": [],
    }
    outcome = {"issue_number": 6692, "decision": "maintainer", "question": "Assign?"}
    category, result = apply_disposition(
        "decisions", outcome, review, "review-run", {"route": "triage"}
    )
    assert category == "decisions"
    assert result["decision"] == "maintainer"
    assert result["question"].endswith(review["next_action"])
    open_issue = {
        "number": 6692,
        "state": "open",
        "user": {"type": "User"},
        "labels": [],
    }
    writes = triage_labels({"bins": {category: [result]}}, lambda _: open_issue)
    assert [write["label"] for write in writes] == ["needs:triage"]

    # An assessment that asked the reporter for evidence stays a proposal in evidence.
    category, result = apply_disposition(
        "evidence",
        {"issue_number": 7, "decision": "evidence_needed"},
        review,
        "review-run",
        {"route": "triage"},
    )
    assert (category, result["decision"]) == ("evidence", "evidence_needed")


def test_prepare_disposition_carries_scope_controls_to_preparation():
    review = {
        "decision": "prepare_fix",
        "reason": "Worthwhile scoped fix",
        "next_action": "Preserve masking and rate limits while repairing formatting",
        "findings": ["Include shared resource controls when implementing"],
    }
    category, _ = apply_disposition(
        "evidence",
        {"decision": "reproduced"},
        review,
        "review-run",
        {"route": "triage"},
    )
    assert category == "evidence"
    # An unconfirmed fix recommendation goes to a maintainer, not to a fix.
    category, result = apply_disposition(
        "evidence",
        {"decision": "not_reproduced"},
        review,
        "review-run",
        {"route": "triage"},
    )
    assert category == "decisions"
    assert result["question"].startswith(
        "Reviewer recommends a fix, but reproduction was not_reproduced: "
    )
    # A contribution intake didn't admit (a PR that only mentions the issue)
    # goes to a maintainer instead of failing the item.
    category, result = apply_disposition(
        "evidence",
        {},
        {**review, "decision": "review_existing"},
        "review-run",
        {"route": "triage"},
    )
    assert category == "decisions"
    assert result["question"].startswith(
        "Reviewer points to a contribution triage didn't admit: "
    )
    category, result = apply_disposition(
        "evidence",
        {},
        {**review, "decision": "propose_closure", "recommendations": []},
        "review-run",
        {"route": "triage"},
    )
    assert category == "decisions"
    assert result["question"].startswith("Reviewer proposes closure without")


@pytest.mark.parametrize("first", ["evidence_needed", "maintainer"])
def test_a_reviewer_who_reproduced_the_bug_confirms_the_fix(first: str):
    # #8005 and #8003: the reviewer reproduced both, and both still went to the
    # maintainer as unconfirmed because the first agent hadn't.
    review = {
        "decision": "prepare_fix",
        "reason": "Reproduced at the pinned base",
        "next_action": "Resolve Retry in the foreground",
        "findings": [],
        "reproduced": True,
    }
    category, result = apply_disposition(
        "decisions",
        {"issue_number": 8005, "decision": first},
        review,
        "review-run",
        {"route": "triage"},
    )
    assert (category, result["decision"]) == ("evidence", "reproduced")
    assert action(category, result) == "reproduced: Resolve Retry in the foreground"


def test_review_existing_accepts_contributions_found_at_intake():
    # #6400: intake routed a gate-closed fixing PR to review_existing, native
    # triage filed it under decisions, and the reviewer chose review_existing.
    review = {
        "decision": "review_existing",
        "reason": "Review the linked fix",
        "next_action": "Review PR #2",
        "findings": [],
    }
    route = {"route": "review_existing", "pull_requests": [{"number": 2}]}
    category, result = apply_disposition(
        "decisions", {"issue_number": 1, "decision": "maintainer"}, review, "run", route
    )
    assert category == "existing_review"
    assert result["adversarial_review"] == review


def test_closure_recommendation_stays_on_the_review_without_github_reads():
    recommendation = {"action": "close_duplicate", "target": {"number": 2}}
    review = {
        "decision": "propose_closure",
        "reason": "Duplicate of #2",
        "next_action": "Close as a duplicate of #2",
        "findings": [],
        "recommendations": [recommendation],
    }
    category, result = apply_disposition(
        "decisions", {"issue_number": 1}, review, "review-run", {"route": "triage"}
    )
    assert category == "pruning"
    assert result["adversarial_review"]["recommendations"] == [recommendation]
    assert "mutation_recommendations" not in result


@pytest.mark.parametrize(
    "destination", ["evidence", "existing_review", "pruning", "decisions", "unchanged"]
)
def test_every_public_facing_outcome_requires_adversarial_review(destination):
    assert requires_review(destination)


def test_operational_failures_are_not_triage_decisions():
    assert not requires_review("operational")


def test_publishing_reviews_needs_an_app():
    with pytest.raises(ValueError):
        Runtime(source_sha="b" * 40, publish_reviews=True)


def test_reviewers_run_on_sol():
    plans = build_plans(Path(__file__).resolve().parents[1] / "workflows")
    for role in ("triage_review", "pr_review", "backlog_challenge"):
        assert plans[role]["nodes"][role]["model"]["id"] == "gpt-6.1-sol"
    assert plans["assess"]["nodes"]["assess"]["model"]["id"] == "gpt-6-luna"


def test_adversarial_standards_live_in_an_editable_repository_skill():
    root = Path(__file__).resolve().parents[1]
    manifest = json.loads((root / "workflows/stack-skills.json").read_text())
    skill = ".agents/skills/adversarial-review/SKILL.md"
    assert skill in manifest["roles"]["triage_review"]
    assert (
        (root.parents[1] / skill)
        .read_text()
        .startswith("---\nname: adversarial-review\n")
    )
    objective = build_plans(root / "workflows")["triage_review"]["nodes"][
        "triage_review"
    ]["objective"]
    assert "adversarial-review skill in instructions.files" in objective


def test_repeated_norm_check_keeps_the_first_evidence():
    from flows.plans import MutationRecommendation

    evidence = {
        "check": "prior_discussion",
        "summary": "Maintainer asked for a fix",
        "evidence_urls": ["https://github.com/PrefectHQ/fastmcp/issues/1"],
    }
    recommendation = MutationRecommendation.model_validate(
        {
            "action": "review_pr",
            "target_number": 1,
            "reason": "Linked fix",
            "next_step": "Review it",
            "norm_evidence": [evidence, {**evidence, "summary": "Again"}],
        }
    )
    assert [item.summary for item in recommendation.norm_evidence] == [
        "Maintainer asked for a fix"
    ]


def public_review(requested_change: str) -> dict:
    return {
        "pr_number": 7480,
        "outcome": "findings",
        "finding_ids": [{"id": "credit", "severity": "non_blocking"}],
        "summary": "The fix passes; the reporter's credit is missing.",
        "requested_change": requested_change,
        "evidence": "All 140 resource tests pass at head.",
    }


def test_a_public_review_may_ask_for_a_co_author_trailer():
    # 12-19: asking for the reporter's trailer failed #7470's delivery six times.
    from flows.plans import PublicReview

    PublicReview.model_validate(
        public_review(
            "Add `Co-authored-by: Noam <80835868+noamn99@users.noreply.github.com>`"
            " to the description."
        )
    )


def test_a_public_review_still_refuses_other_angle_bracket_text():
    from flows.plans import PublicReview

    with pytest.raises(ValidationError, match="internal execution material"):
        PublicReview.model_validate(public_review("Fix <internal-run> first."))

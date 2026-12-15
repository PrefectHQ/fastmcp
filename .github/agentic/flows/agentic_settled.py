"""Reuse triage's last outcome for an issue whose evidence hasn't changed.

Every trigger that starts intake (an issue or PR event, the hourly follow-through
pass, a repair re-run, a retry) used to end in fresh model calls: assessment,
reproduction and the reviewer. Each trigger has its own idea of "changed": the
follow-through hand-off revision, the assessment fingerprint (which includes the
release baseline and memory results, so it moves on every merge to main), and
none at all for the reviewer. In the week to 2026-12-14, 328 reviewer runs covered
104 issues, and most repeats saw the same issue and the same contributions as the
run before, with only `main` or triage's own review on the PR moved.

This module is the one check at the point of spend. Before assessing an issue, the
controller computes the revision of what the models actually look at, leaving out
what never changes the verdict:

- the release baseline (`base_sha`); freshness already treats a baseline-only move
  as "retain completed work" (`agentic_freshness.change_kind`),
- triage's own output: its reviews on the PRs, its own labels (`needs:triage` and
  the area), and events bots logged (the resulting state, such as a PR reopened
  by the issue-link gate or a label, is still compared),
- CI check runs, timestamps and memory results.

It adds what does change the verdict: the instructions each role runs with and
the plan versions (prompts and models). When the revision matches the last
settled outcome, the controller reuses that outcome and makes no model call. A
person's comment, a push, a new PR, a label or assignment, an edit, or a new
prompt all change the revision and get a fresh look.

An outcome is settled only when it is something a person can act on: not
operational, not stale, not missing the reviewer this runtime requires, not
flagged by the reviewer as a record that needs repair, and with its review
delivered when delivery was due.
"""

from __future__ import annotations

from copy import deepcopy
from uuid import UUID

from prefect.client.orchestration import get_client
from prefect.client.schemas.filters import ArtifactFilter
from prefect.client.schemas.sorting import ArtifactSort

from flows.agentic_labels import AREA_LABELS, LANGUAGE_LABELS, TRIAGE_LABEL
from flows.agentic_stack import digest
from flows.agentic_stack_policy import Item, review_revision
from flows.agentic_stack_runtime import Runtime, record
from flows.agentic_triage_review import REPAIR_PREFIX

# Labels automation writes (triage, and the `lang:` labelers), which never move a verdict.
OWN_LABELS = {TRIAGE_LABEL, *AREA_LABELS, *LANGUAGE_LABELS}
UNSETTLED_STATUSES = {"baseline_changed", "stale", "environment_failure"}
FAILED_DELIVERIES = {"failed", "superseded"}


def settled_key(number: int) -> str:
    return f"fastmcp-triage-settled-{number}"


def _label(value: object) -> str | None:
    if isinstance(value, dict):
        name = value.get("name")
        return name if isinstance(name, str) else None
    return value if isinstance(value, str) else None


def _human_events(events: list[dict]) -> list[dict]:
    return [
        event
        for event in events
        if ((event.get("actor") or {}).get("type") or "User") != "Bot"
    ]


def _without_instruction_base(bundle: dict) -> dict:
    return {key: value for key, value in bundle.items() if key != "base_sha"}


def evidence_revision(evidence: dict, reviewer: str | None) -> str:
    """What the assessor and reviewer see, without what never moves a verdict."""
    value = deepcopy(evidence)
    value.pop("base_sha", None)
    issue = value.get("issue") or {}
    issue["labels"] = [
        label for label in issue.get("labels") or [] if _label(label) not in OWN_LABELS
    ]
    value["timeline"] = _human_events(value.get("timeline") or [])
    for pr in value.get("prs") or []:
        own = {
            review.get("id")
            for review in pr.get("reviews") or []
            if reviewer is not None
            and (review.get("user") or {}).get("login") == reviewer
            and (review.get("user") or {}).get("type") == "Bot"
        }
        pr["reviews"] = [
            review for review in pr.get("reviews") or [] if review.get("id") not in own
        ]
        pr["timeline"] = [
            event
            for event in _human_events(pr.get("timeline") or [])
            if not (event.get("event") == "reviewed" and event.get("id") in own)
        ]
    return review_revision(value)


def settled_revision(
    item: dict,
    bundles: dict,
    runtime: Runtime,
    requested: Item,
    evidence: dict | None = None,
) -> str | None:
    """The revision a settled outcome is reused under, or None when it can't be read.

    The requested item (its mode and any verification probes) is part of it: a
    batch that asks for a reproduction or supplies a probe wants that work done.
    """
    evidence = evidence if evidence is not None else item["evidence"]
    reviewer = f"{runtime.reviewer_app.slug}[bot]" if runtime.reviewer_app else None
    try:
        seen = evidence_revision(evidence, reviewer)
    except (ValueError, KeyError, TypeError, AttributeError):
        return None
    # The route is computed from the evidence (route_intake), so its label fields
    # would bring back triage's own area label that evidence_revision drops.
    policy = item["route"].get("policy_version")
    plans = {role: str(plan.version_id) for role, plan in runtime.plans.items()}
    if runtime.triage_plan is not None:
        plans["triage_plan"] = str(runtime.triage_plan.version_id)
    instructions = {
        name: _without_instruction_base(bundle)
        for name, bundle in bundles.items()
        if name.endswith("_instructions") and isinstance(bundle, dict)
    }
    return digest(
        {
            "evidence": seen,
            "policy_version": policy,
            "requested": requested.model_dump(mode="json"),
            "plans": plans,
            "instructions": digest(instructions),
            "publish_reviews": runtime.publish_reviews,
        }
    )


def settled(destination: str, result: dict, runtime: Runtime) -> bool:
    """Whether an outcome can stand for its evidence revision without a new look."""
    if destination == "operational":
        return False
    if result.get("status") in UNSETTLED_STATUSES:
        return False
    review = result.get("adversarial_review")
    if "triage_review" in runtime.plans and destination != "unchanged":
        if not isinstance(review, dict):
            return False
    if isinstance(review, dict) and review.get("decision") == "repair_evidence":
        return False
    if str(result.get("question") or "").startswith(REPAIR_PREFIX):
        return False
    delivery = result.get("review_delivery")
    if isinstance(delivery, dict) and delivery.get("status") in FAILED_DELIVERIES:
        return False
    return True


def retain_settled(
    owner: UUID,
    number: int,
    revision: str | None,
    destination: str,
    result: dict,
    runtime: Runtime,
    batch_id: str,
    baseline_sha: str | None,
) -> None:
    if revision is None or not settled(destination, result, runtime):
        return
    kept = {
        key: value
        for key, value in result.items()
        # Delivery receipts belong to the run that posted them.
        if key not in {"review_delivery", "published_reviews", "reused_from"}
    }
    record(
        owner,
        settled_key(number),
        {
            "issue_number": number,
            "revision": revision,
            "destination": destination,
            "result": kept,
            "batch_id": batch_id,
            "controller_run_id": str(owner),
            "baseline_sha": baseline_sha,
        },
    )


def find_settled(number: int, revision: str | None, runtime: Runtime) -> dict | None:
    """The last settled outcome for this issue when it was reached on this revision."""
    if revision is None:
        return None
    with get_client(sync_client=True) as client:
        found = client.read_artifacts(
            artifact_filter=ArtifactFilter(key={"any_": [settled_key(number)]}),
            sort=ArtifactSort.CREATED_DESC,
            limit=1,
        )
    data = found[0].data if found else None
    if (
        not isinstance(data, dict)
        or data.get("issue_number") != number
        or data.get("revision") != revision
        or not isinstance(data.get("result"), dict)
        or not isinstance(data.get("destination"), str)
        or not settled(data["destination"], data["result"], runtime)
    ):
        return None
    return data


def reused(previous: dict) -> dict:
    """The settled outcome, saying which run and which `main` it was reached on.

    A baseline-only move doesn't start a new look, the same as the follow-through
    hand-off, so whoever acts on a reused reproduction or verification can see the
    commit it ran against. A merge that fixes the issue closes or comments on it,
    which changes the evidence.
    """
    return {
        **previous["result"],
        "reused_from": {
            "batch_id": previous["batch_id"],
            "controller_run_id": previous["controller_run_id"],
            "baseline_sha": previous.get("baseline_sha"),
        },
    }

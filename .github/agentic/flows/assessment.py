"""Assessing a batch of issues: claims, reuse of earlier outcomes, existing PR review, and delivery.

The connected triage plan assesses and reproduces; the verify and finalize deployments here
run the parts a plan node can't wait on, and delivery posts what the reviewer accepted.
"""

from __future__ import annotations

import subprocess
from collections import Counter
from collections.abc import Callable, Generator
from contextlib import contextmanager
from copy import deepcopy
from datetime import UTC, datetime, timedelta
from typing import TYPE_CHECKING, Literal
from urllib.parse import urlsplit
from uuid import UUID

import httpx
from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import GlobalConcurrencyLimitCreate
from prefect.client.schemas.objects import ConcurrencyLeaseHolder
from prefect.concurrency.sync import concurrency
from prefect.context import FlowRunContext
from prefect.exceptions import ObjectAlreadyExists, ObjectNotFound
from pydantic import BaseModel, ConfigDict, Field, field_validator, model_validator

from flows.github import (
    AREA_LABELS,
    LANGUAGE_LABELS,
    TRIAGE_LABEL,
    before_delivery,
    revision_evidence,
)
from flows.plans import (
    digest,
)
from flows.verification import VerificationSpec


class Item(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)
    issue_number: int = Field(gt=0)
    mode: Literal["mre", "review"] = "mre"
    verification_probes: dict[str, str] = Field(default_factory=dict, max_length=5)

    @field_validator("verification_probes")
    @classmethod
    def bounded_probes(cls, value: dict[str, str]) -> dict[str, str]:
        return VerificationSpec.test_files(value)


class Group(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)
    name: str = Field(pattern=r"^[a-z0-9-]{1,40}$")
    rationale: str = Field(min_length=1, max_length=2000)
    branch: str = Field(pattern=r"^(main|release/[23]\.x)$")
    base_sha: str = Field(pattern=r"^[a-f0-9]{40}$")
    items: list[Item] = Field(min_length=1, max_length=3)


class Batch(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)
    id: str = Field(pattern=r"^[a-z0-9-]{1,40}$")
    started_at: datetime
    expires_at: datetime
    groups: list[Group] = Field(min_length=1, max_length=2)

    @model_validator(mode="after")
    def bounded(self) -> Batch:
        if self.started_at.tzinfo is None or self.expires_at.tzinfo is None:
            raise ValueError("Batch dates require a timezone")
        if (
            not self.started_at
            < self.expires_at
            <= self.started_at + timedelta(hours=2)
        ):
            raise ValueError("Batch window must be positive and at most two hours")
        if len({group.name for group in self.groups}) != len(self.groups):
            raise ValueError("Group names must be unique")
        issues = [item.issue_number for group in self.groups for item in group.items]
        if len(set(issues)) != len(issues):
            raise ValueError("An issue may occur only once per batch")
        return self


def publication_revision(evidence: dict) -> str:
    if evidence.get("complete") is not True or evidence.get("schema_version") != 2:
        raise ValueError("Publication needs complete evidence")
    value = revision_evidence(evidence)
    value["stacks"] = [stack for stack in value["stacks"] if stack["pull_requests"]]
    for key in (
        "collected_at",
        "searches",
        "unlisted_search_matches",
        "repository_labels",
    ):
        value.pop(key, None)
    value["issue"].pop("updated_at", None)
    return digest(value)


def review_revision(evidence: dict) -> str:
    value = revision_evidence(evidence)
    timelines = [value.get("timeline", [])]
    for pr in value.get("prs", []):
        for field in ("checks", "statuses", "updated_at"):
            pr.pop(field, None)
        timelines.append(pr.get("timeline", []))
    for timeline in timelines:
        timeline[:] = [event for event in timeline if not _foreign_reference(event)]
    return publication_revision(value)


def _foreign_reference(event: dict) -> bool:
    if event.get("event") != "cross-referenced":
        return False
    source = (event.get("source") or {}).get("issue") or {}
    repositories = []
    name = (source.get("repository") or {}).get("full_name")
    if name:
        repositories.append(name.lower())
    url = urlsplit(source.get("html_url") or "")
    parts = url.path.strip("/").split("/")
    if url.hostname == "github.com" and len(parts) >= 4:
        repositories.append("/".join(parts[:2]).lower())
    return bool(repositories) and all(
        name != "prefecthq/fastmcp" for name in repositories
    )


if TYPE_CHECKING:
    pass


def ensure_claim(name: str, slots: int = 1) -> None:
    if slots < 1:
        raise ValueError("Ownership capacity must be positive")
    with get_client(sync_client=True) as client:
        try:
            limit = client.read_global_concurrency_limit_by_name(name)
        except ObjectNotFound:
            try:
                client.create_global_concurrency_limit(
                    GlobalConcurrencyLimitCreate(name=name, limit=slots)
                )
            except ObjectAlreadyExists:
                pass
            limit = client.read_global_concurrency_limit_by_name(name)
        if not limit.active or limit.limit != slots or limit.slot_decay_per_second:
            raise ValueError(f"Exclusive claim is misconfigured: {name}")


@contextmanager
def claim_work(
    names: list[str], owner: UUID, deadline: datetime, *, slots: int = 1
) -> Generator[None]:
    names = sorted(set(names))
    if not names:
        raise ValueError("Work requires an explicit claim")
    for name in names:
        ensure_claim(name, slots)
    remaining = (deadline - datetime.now(UTC)).total_seconds()
    if remaining <= 0:
        raise TimeoutError("Work expired before ownership acquisition")
    with concurrency(
        names,
        timeout_seconds=remaining,
        lease_duration=120,
        strict=True,
        raise_on_lease_renewal_failure=True,
        holder=ConcurrencyLeaseHolder(type="flow_run", id=owner),
    ):
        if datetime.now(UTC) >= deadline:
            raise TimeoutError("Work expired while waiting for ownership")
        yield


def change_kind(original: dict, current: dict) -> str:
    if review_revision(original) == review_revision(current):
        return "unchanged"
    pinned = {**current, "base_sha": original["base_sha"]}
    if review_revision(original) == review_revision(pinned):
        return "baseline_changed"
    return "stale"


def revalidate(
    result: dict,
    originals: dict[int, dict],
    branches: dict[int, str],
    read: Callable[[int, str], dict],
) -> dict:
    refreshed = deepcopy(result)
    for number, branch in branches.items():
        outcomes = [
            (name, item)
            for name, items in refreshed["bins"].items()
            if name != "operational"
            for item in items
            if item.get("issue_number") == number
        ]
        if not outcomes:
            continue
        original = originals.get(number)
        status = "stale"
        reason = "Evidence changed or its original snapshot is unavailable; refresh before acting."
        try:
            current = read(number, branch) if original is not None else None
            if original is not None:
                if not isinstance(current, dict):
                    raise ValueError("Invalid fresh evidence")
                receipts = [
                    receipt
                    for _, item in outcomes
                    for receipt in item.get("published_reviews", [])
                ]
                for reviewer in {r["reviewer_login"] for r in receipts}:
                    own = [r for r in receipts if r["reviewer_login"] == reviewer]
                    original = before_delivery(original, own, reviewer)
                    current = before_delivery(current, own, reviewer)
                status = change_kind(original, current)
                # Main moving on its own doesn't change what was judged: the outcome
                # records the baseline it was verified against, so it stands.
                if status in {"unchanged", "baseline_changed"}:
                    continue
        except (
            ValueError,
            RuntimeError,
            TimeoutError,
            subprocess.SubprocessError,
            httpx.HTTPError,
            OSError,
        ) as error:
            status = "refresh_failed"
            reason = f"Freshness check failed; retained outcomes are historical: {str(error)[:300]}"
        for name, item in outcomes:
            refreshed["bins"][name].remove(item)
        refreshed["bins"].setdefault("operational", []).append(
            {
                "issue_number": number,
                "status": status,
                "reason": reason,
                "retained_outcomes": [
                    {"bin": name, "result": item} for name, item in outcomes
                ],
            }
        )
    return refreshed


def summary(result: dict) -> dict:
    stages = {}
    for name in ("base", "head", "adjacent", "probe_base", "probe_head"):
        stage = result.get(name, {})
        stages[name] = {
            "status": stage.get("status", "not_run"),
            "reason": stage.get("reason"),
            "input_sha256": stage.get("input_sha256"),
            "input_changes": stage.get("input_changes", []),
            "input_changes_truncated": stage.get("input_changes_truncated", False),
            "test_status": stage.get("test_status"),
            "command": stage.get("command"),
            "returncode": stage.get("returncode"),
            "output_tail": stage.get("output_tail", "")[-6000:],
            "output_truncated": stage.get("output_truncated", False)
            or len(stage.get("output_tail", "")) > 6000,
            "counts": dict(Counter(case["state"] for case in stage.get("cases", []))),
            "failures": [
                case
                for case in stage.get("cases", [])
                if case["state"] in {"failure", "error"}
            ],
        }
    return {
        "run_id": result["run_id"],
        "pr_number": result["spec"]["pr_number"],
        "head_sha": result["spec"]["head_sha"],
        "baseline_sha": result.get("baseline_sha"),
        "status": result["status"],
        "reason": result.get("reason"),
        "tests": stages,
        "comparison": result.get("comparison", {}),
        "independent_probes": sorted(result["spec"]["probes"]),
        "limitations": result.get("limitations", []),
        "usage": result["usage"],
    }


def unadmitted_selection(item: dict) -> list[int]:
    """Selected contributions that the deterministic route did not admit."""
    admitted = {pr["number"] for pr in item["route"].get("pull_requests", [])}
    return sorted(set(item["assessment"]["verification_prs"]) - admitted)


def verification_specs(
    group: Group, item: dict, probes: dict[str, str]
) -> list[VerificationSpec]:
    evidence = item["evidence"]
    # Only admitted contributions are executed; verify_existing records the rest.
    selected = set(item["assessment"]["verification_prs"]) - set(
        unadmitted_selection(item)
    )
    contributions = [pr for pr in evidence["prs"] if pr["number"] in selected]
    if {pr["number"] for pr in contributions} != selected:
        raise ValueError("Selected contribution evidence is missing")
    prs = [pr for pr in contributions if not pr["merged"]]
    if len(prs) > 3:
        raise ValueError("Existing verification supports at most three contributions")
    if probes and len(prs) != 1:
        raise ValueError("Independent probes require one selected contribution")
    specs = []
    for pr in prs:
        if pr["base_ref"] != group.branch:
            raise ValueError("Existing contribution targets a different release line")
        specs.append(
            VerificationSpec(
                issue_number=evidence["issue"]["number"],
                pr_number=pr["number"],
                head_sha=pr["head_sha"],
                trunk_sha=group.base_sha,
                trunk_ref=group.branch,
                evidence_revision=publication_revision(evidence),
                probes=probes,
            )
        )
    return specs


def current_run() -> str:
    context = FlowRunContext.get()
    assert context is not None and context.flow_run is not None
    return str(context.flow_run.id)


# Reuse triage's last outcome for an issue whose evidence hasn't changed.
#
# Every trigger that starts intake (an issue or PR event, the hourly follow-through
# pass, a repair re-run, a retry) used to end in fresh model calls: assessment,
# reproduction and the reviewer. Each trigger has its own idea of "changed": the
# follow-through hand-off revision, the assessment fingerprint (which includes the
# release baseline and memory results, so it moves on every merge to main), and
# none at all for the reviewer. In the week to 2026-12-14, 328 reviewer runs covered
# 104 issues, and most repeats saw the same issue and the same contributions as the
# run before, with only `main` or triage's own review on the PR moved.
#
# This module is the one check at the point of spend. Before assessing an issue, the
# controller computes the revision of what the models actually look at, leaving out
# what never changes the verdict:
#
# - the release baseline (`base_sha`); freshness already treats a baseline-only move
#   as "retain completed work" (`assessment.change_kind`),
# - triage's own output: its reviews on the PRs, its own labels (`needs:triage` and
#   the area), and events bots logged (the resulting state, such as a PR reopened
#   by the issue-link gate or a label, is still compared),
# - CI check runs, timestamps and memory results.
#
# It adds what does change the verdict: the instructions each role runs with and
# the plan versions (prompts and models). When the revision matches the last
# settled outcome, the controller reuses that outcome and makes no model call. A
# person's comment, a push, a new PR, a label or assignment, an edit, or a new
# prompt all change the revision and get a fresh look.
#
# An outcome is settled only when it is something a person can act on: not
# operational, not stale, not missing the reviewer this runtime requires, not
# flagged by the reviewer as a record that needs repair, and with its review
# delivered when delivery was due.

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


# Bump to redo every settled outcome once, for example after a change to what
# triage decides that should reach items already settled.
SETTLED_POLICY = "1"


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


# Delivery outcomes where nothing new was posted because a review of this exact
# head and baseline already stands.
KEPT = {"unchanged_feedback", "kept_existing_review"}

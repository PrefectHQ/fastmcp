"""Intake: the flow that GitHub events start, the batch controller, and author assignment."""

from __future__ import annotations

import logging
import os
import subprocess
import tempfile
import time
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from pathlib import Path
from uuid import UUID

import httpx
from prefect import flow, get_run_logger, task
from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import ArtifactCreate
from prefect.client.schemas.filters import (
    ArtifactFilter,
    DeploymentFilter,
    FlowRunFilter,
)
from prefect.client.schemas.objects import State
from prefect.client.schemas.sorting import ArtifactSort
from prefect.context import FlowRunContext
from prefect.events import emit_event
from prefect.states import Completed
from prefect.variables import Variable

from flows.assessment import (
    Admission,
    Batch,
    claim_issues,
    claim_work,
    deliver_reviews,
    find_settled,
    retain_settled,
    reused,
    revalidate,
    run_native_triage,
    settled_revision,
)
from flows.digest import maintainer_answered, record_next_step
from flows.github import (
    ASSIGN_PERMISSIONS,
    CONFIG_VARIABLE,
    GATE_LABEL,
    LABEL_PERMISSIONS,
    REPOSITORY,
    RERUN_PERMISSIONS,
    BurstConfig,
    EvidenceChanged,
    Intake,
    admission_labels,
    apply_writes,
    burst,
    burst_config,
    burst_line,
    can_write,
    cleared_by_person,
    directly_addresses,
    due,
    evidence_revision,
    handled_key,
    handoffs,
    hold_reason,
    inventory,
    labels_of,
    mode,
    next_steps,
    plain,
    policy_outcome,
    published_reviews,
    retain_markdown,
    review_client,
    route_intake,
    settle,
    subjects,
    summary,
    triage_labels,
    upgrade_policy_outcomes,
    writable,
)
from flows.memory import WorkClaims, work_claims
from flows.plans import (
    apply_disposition,
    digest,
    requires_review,
    same_json,
    usage_report,
)
from flows.runtime import (
    Runtime,
    assessment_context,
    collect,
    gh_api,
    intake_tools,
    judge,
    owner_alive,
    record,
    saved,
    secret_sync,
    skills,
)
from flows.verification import validate_reproduction_patch
from flows.vouch import (
    PASSWORD_BLOCK,
    VOUCH,
    SpaceStore,
    burst_record,
    load_standing,
    vouch_config,
)

# Assign an outside contributor whose gate-closed PR triage found worth reviewing.
#
# The issue-link gate closes an outside PR until its author is assigned to the issue
# it fixes. Triage reproduces the issue, reviews that PR, and when the reviewer finds
# it a sound, scoped fix from someone acting in good faith, it proposes assigning the
# author (`assign_issue`). This module carries that proposal out instead of leaving
# it in a maintainer's queue: the triage GitHub App assigns the author, and the
# gate's own `issues.assigned` path reopens the PR for normal review. Assignment is a
# commitment to review, never a merge.
#
# GitHub won't assign someone who never commented on the issue, and drops the
# assignee without an error. Then the App does what a maintainer does by hand: it
# labels the PR `bypass-issue-check` (the gate's own sticky override), clears the
# gate's label, and reopens the PR.
#
# Only the reviewer's own proposal counts, and only when every check it names passed
# and these hold on GitHub right now:
#
# - the issue is open, a person opened it, and nobody is assigned;
# - the PR is closed by the gate (not merged), its author is the proposed assignee,
#   its head is the commit the reviewer read, it says it fixes the issue, and the
#   author isn't holding it back;
# - the PR changes nothing under `.github/`;
# - no maintainer has answered on the PR since the gate closed it (usually a decline);
# - the contributor graph neither denounces the author nor is skeptical of them;
# - unless the graph vouches for the author: their account is at least
#   `MIN_ACCOUNT_DAYS` old, they aren't in a burst of new issues and PRs, and they
#   don't already hold `MAX_OPEN_ASSIGNMENTS` open assignments.
#
# Every assignment made is recorded as a `fastmcp-triage-decision` artifact with its
# evidence, and the daily audit judges each one and follows its outcome (merged,
# abandoned, reverted, or unassigned by a person) so a maintainer can review them.
#
# Anything else stays a next step for a maintainer, as before. Writes follow
# `fastmcp_triage_config.github_writes` under the `assign` feature, so assignment can
# be turned off or dry-run without a deploy.

BYPASS_LABEL = "bypass-issue-check"

# Checks a reviewer must have passed, by name, before its proposal is carried out.
REQUIRED_CHECKS = frozenset(
    {"scope_contract", "prior_discussion", "public_history", "bot_feedback"}
)
MAX_OPEN_ASSIGNMENTS = 3
# An account younger than this is held for a person unless the graph vouches for it:
# fresh accounts are the cheapest way to farm assignments.
MIN_ACCOUNT_DAYS = 30
DECISION_TYPE = "fastmcp-triage-decision"
# Bounds one run's writes, whatever the review returned.
MAX_PER_RUN = 3

Read = Callable[[str], object]
Standing = Callable[[str], str]


def proposals(review: dict) -> list[dict]:
    """The reviewer's assignment proposals for issues filed under existing_review."""
    found = []
    for item in (review.get("bins") or {}).get("existing_review") or []:
        if not isinstance(item, dict):
            continue
        number = item.get("issue_number")
        verdict = item.get("adversarial_review")
        if not isinstance(number, int) or not isinstance(verdict, dict):
            continue
        if verdict.get("decision") != "review_existing":
            continue
        for recommendation in verdict.get("recommendations") or []:
            if (
                isinstance(recommendation, dict)
                and recommendation.get("action") == "assign_issue"
                and recommendation.get("target_number") == number
                and isinstance(recommendation.get("related_pr"), int)
                and recommendation.get("assignee")
                and recommendation.get("head_sha")
            ):
                found.append(
                    {
                        **recommendation,
                        "review_run_id": item.get("triage_review_run_id"),
                    }
                )
                break
    return found


def checks_passed(recommendation: dict) -> bool:
    evidence = recommendation.get("norm_evidence") or []
    passed = {e.get("check") for e in evidence if e.get("satisfied") is True}
    failed = [e for e in evidence if e.get("satisfied") is not True]
    return not failed and REQUIRED_CHECKS <= passed


def touches_workflows(read: Read, number: int) -> bool:
    """Whether the PR changes anything under .github/; unreadable counts as yes."""
    for page in range(1, 11):
        files = read(
            f"repos/{REPOSITORY}/pulls/{number}/files?per_page=100&page={page}"
        )
        if not isinstance(files, list):
            return True
        # A rename out of .github/ changes it too, so check the old path as well.
        if any(
            str(f.get(key) or "").startswith(".github/")
            for f in files
            for key in ("filename", "previous_filename")
        ):
            return True
        if len(files) < 100:
            return False
    return True


def open_assignments(read: Read, login: str) -> int:
    rows = read(f"repos/{REPOSITORY}/issues?assignee={login}&state=open&per_page=100")
    if not isinstance(rows, list):
        raise ValueError("Unreadable assignments")
    return sum(1 for row in rows if "pull_request" not in row)


def account_days(read: Read, login: str, now: datetime) -> int:
    user = read(f"users/{login}")
    created = user.get("created_at") if isinstance(user, dict) else None
    if not created:
        raise ValueError("Unreadable account")
    return (now - datetime.fromisoformat(created.replace("Z", "+00:00"))).days


def refusal(
    recommendation: dict,
    read: Read,
    standing: Standing,
    burst_limits: BurstConfig,
    now: datetime,
    pending: int = 0,
) -> str | None:
    """Why this proposal can't be carried out now, or None when it can.

    `pending` counts assignments to the same author this run already accepted.
    """
    if not checks_passed(recommendation):
        return "the reviewer's checks didn't all pass"
    return live_refusal(
        read,
        standing,
        burst_limits,
        now,
        number=recommendation["target_number"],
        pr_number=recommendation["related_pr"],
        login=str(recommendation["assignee"]),
        head_sha=recommendation["head_sha"],
        pending=pending,
    )


def live_refusal(
    read: Read,
    standing: Standing,
    burst_limits: BurstConfig,
    now: datetime,
    *,
    number: int,
    pr_number: int,
    login: str,
    head_sha: str,
    pending: int = 0,
) -> str | None:
    """Why assigning `login` to `number` for gate-closed PR `pr_number` can't happen
    now, from GitHub as it is, or None when it can. `head_sha` is the head that was
    reviewed."""
    issue = read(f"repos/{REPOSITORY}/issues/{number}")
    if not isinstance(issue, dict) or not writable(issue):
        return "the issue is closed or unreadable"
    if issue.get("assignees"):
        return "the issue is already assigned"
    pull = read(f"repos/{REPOSITORY}/pulls/{pr_number}")
    if not isinstance(pull, dict):
        return "the PR is unreadable"
    author = pull.get("user") or {}
    if (
        pull.get("state") != "closed"
        or pull.get("merged_at")
        or GATE_LABEL not in labels_of(pull)
    ):
        return "the PR isn't waiting on the gate"
    if (
        author.get("type") != "User"
        or str(author.get("login", "")).lower() != login.lower()
    ):
        return "the proposed assignee didn't write the PR"
    if (pull.get("head") or {}).get("sha") != head_sha:
        return "the PR changed since the review"
    if not directly_addresses(pull.get("body") or "", number):
        return "the PR doesn't say it fixes the issue"
    if hold_reason(pull):
        return "the author is holding the PR back"
    if touches_workflows(read, pr_number):
        return "the PR changes .github/"
    if maintainer_answered(read, pull, {}):
        return "a maintainer answered on the PR"
    known = standing(login)
    if known == "denounced":
        return "the contributor graph denounces the author"
    if known == "skeptical":
        return "the contributor graph is skeptical of the author"
    if known != "vouched":
        if account_days(read, login, now) < MIN_ACCOUNT_DAYS:
            return f"the author's account is under {MIN_ACCOUNT_DAYS} days old"
        if burst(read, login, 10**9, burst_limits, now):
            return "the author is in a burst"
        if open_assignments(read, login) + pending >= MAX_OPEN_ASSIGNMENTS:
            return f"the author already holds {MAX_OPEN_ASSIGNMENTS} open assignments"
    return None


def plan_assignments(
    review: dict,
    read: Read,
    standing: Standing,
    burst_limits: BurstConfig,
    now: datetime,
) -> tuple[list[dict], list[dict]]:
    """(assignments to make, proposals held with the reason), in review order."""
    ready, held = [], []
    accepted: dict[str, int] = {}
    for recommendation in proposals(review):
        entry = {
            "issue_number": recommendation["target_number"],
            "pr_number": recommendation["related_pr"],
            "assignee": str(recommendation["assignee"]),
        }
        evidence = {
            "head_sha": recommendation["head_sha"],
            "review_run_id": recommendation.get("review_run_id"),
            "reason": str(recommendation.get("reason") or "")[:1000],
            "checks": sorted(
                e.get("check")
                for e in recommendation.get("norm_evidence") or []
                if e.get("satisfied") is True
            ),
        }
        if len(ready) >= MAX_PER_RUN:
            held.append({**entry, "reason": "over this run's assignment bound"})
            continue
        try:
            login = str(recommendation["assignee"]).lower()
            why = refusal(
                recommendation,
                read,
                standing,
                burst_limits,
                now,
                accepted.get(login, 0),
            )
        except (RuntimeError, ValueError, OSError, KeyError, TypeError) as error:
            why = f"a lookup failed ({type(error).__name__})"
        if why:
            held.append({**entry, "reason": why})
        else:
            ready.append({**entry, "evidence": evidence})
            accepted[login] = accepted.get(login, 0) + 1
    return ready, held


def apply_assignments(
    assignments: list[dict],
    request: Callable[..., object],
    read: Read,
    rerun: Callable[[str], None] | None = None,
) -> list[dict]:
    """Assign each author, then read the issue back: GitHub drops an assignee it
    won't accept without an error. A dropped one gets the gate's bypass instead."""
    results = []
    for entry in assignments:
        number = entry["issue_number"]
        request(
            f"repos/{REPOSITORY}/issues/{number}/assignees",
            {"assignees": [entry["assignee"]]},
        )
        current = read(f"repos/{REPOSITORY}/issues/{number}")
        logins = (
            {
                str(a.get("login", "")).lower()
                for a in (current or {}).get("assignees") or []
            }
            if isinstance(current, dict)
            else set()
        )
        assigned = entry["assignee"].lower() in logins
        result = {**entry, "assigned": assigned}
        if not assigned:
            result["bypassed"] = bypass(entry["pr_number"], request, read, rerun)
        results.append(result)
    return results


def bypass(
    pr: int,
    request: Callable[..., object],
    read: Read,
    rerun: Callable[[str], None] | None = None,
) -> bool:
    """Reopen a gate-closed PR the way a maintainer would, then read it back.

    The gate skips events from bots and PRs carrying its bypass label, so neither
    the reopen nor its hourly sweep closes the PR again. The gate's label comes off
    only once the PR is open, so a failed reopen leaves the PR as the gate left it
    and the next intake can try again. Then the gate's failed runs on the head are
    re-run, which turns its check green as the gate's own reopen would.
    """
    path = f"repos/{REPOSITORY}/issues/{pr}/labels"
    try:
        request(path, {"labels": [BYPASS_LABEL]})
        request(f"repos/{REPOSITORY}/pulls/{pr}", {"state": "open"}, method="PATCH")
    except Exception:  # noqa: BLE001 - undone below, read back decides
        pass
    pull = read(f"repos/{REPOSITORY}/pulls/{pr}")
    if not isinstance(pull, dict) or pull.get("state") != "open":
        try:
            request(f"{path}/{BYPASS_LABEL}", method="DELETE")
        except Exception:  # noqa: BLE001 - the PR stays closed either way
            pass
        return False
    try:
        request(f"{path}/{GATE_LABEL}", method="DELETE")
        if rerun is not None and (pull.get("head") or {}).get("sha"):
            rerun(pull["head"]["sha"])
    except Exception:  # noqa: BLE001 - the PR is open; leftovers are cosmetic
        pass
    return BYPASS_LABEL in labels_of(pull)


def failed_gate_runs(read: Read, head_sha: str) -> list[int]:
    """The issue-link gate's failed runs on a head, to re-run after a bypass."""
    found = read(
        f"repos/{REPOSITORY}/actions/workflows/require-issue-link.yml/runs"
        f"?head_sha={head_sha}&per_page=100"
    )
    runs = found.get("workflow_runs") if isinstance(found, dict) else None
    return [
        run["id"]
        for run in runs or []
        if run.get("status") == "completed"
        and run.get("conclusion") in {"failure", "timed_out", "cancelled"}
    ]


def next_step(result: dict) -> str:
    who, pr = result["assignee"], result["pr_number"]
    if result.get("assigned"):
        return f"assigned @{who}, PR #{pr} reopens: review it"
    if result.get("bypassed"):
        return f"reopened PR #{pr} by @{who} (GitHub refused the assignment): review it"
    return f"GitHub didn't take the assignment of @{who}: assign by hand or decline PR #{pr}"


def assignment_summary(made: list[dict], held: list[dict], current_mode: str) -> str:
    lines = [f"# Contributor assignments ({current_mode})", ""]
    for entry in made:
        if current_mode != "on":
            verb = "Would assign"
        else:
            verb = (
                "Assigned"
                if entry.get("assigned")
                else "Reopened the PR of"
                if entry.get("bypassed")
                else "GitHub dropped"
            )
        lines.append(
            f"- {verb} @{entry['assignee']} to #{entry['issue_number']} "
            f"(PR #{entry['pr_number']})"
        )
    for entry in held:
        lines.append(
            f"- Held @{entry['assignee']} on #{entry['issue_number']} "
            f"(PR #{entry['pr_number']}): {entry['reason']}"
        )
    if not made and not held:
        lines.append("Nothing proposed.")
    return "\n".join(lines) + "\n"


def decision_record(result: dict, standing: str, now: datetime) -> dict:
    """What the audit needs to judge one assignment later and follow its outcome."""
    return {
        "action": "assign_issue",
        "at": now.isoformat(),
        "issue_number": result["issue_number"],
        "pr_number": result["pr_number"],
        "assignee": result["assignee"],
        "assigned": bool(result.get("assigned")),
        "bypassed": bool(result.get("bypassed")),
        "standing": standing,
        **(result.get("evidence") or {}),
    }


def batch_owner(batch: Batch, runtime: Runtime) -> UUID:
    context = FlowRunContext.get()
    if context is None or context.flow_run is None:
        raise ValueError("A managed controller run is required")
    owner = context.flow_run.id
    if (
        context.flow_run.deployment_version != runtime.source_sha
        or context.flow_run.work_pool_name != "managed"
    ):
        raise ValueError("Controller must run from its pinned managed deployment")
    if context.flow_run.idempotency_key != f"fastmcp-stack-{batch.id}":
        raise ValueError("Start the batch with its stable idempotency key")
    if datetime.now(UTC) < batch.started_at:
        raise ValueError("Batch window has not started")
    owner_alive(owner, batch.expires_at)
    return owner


def run_batch(batch: Batch, runtime: Runtime, claims: WorkClaims | None = None) -> dict:
    owner = batch_owner(batch, runtime)
    claims = claims or WorkClaims(None, str(owner))
    record(
        owner,
        f"{batch.id}-configuration",
        {
            "batch": batch.model_dump(mode="json"),
            "runtime": runtime.model_dump(mode="json"),
        },
    )
    previous_result = saved(owner, f"{batch.id}-review-bins")
    if previous_result is not None:
        return previous_result
    bins: dict[str, list] = {
        name: []
        for name in (
            "existing_review",
            "evidence",
            "pruning",
            "decisions",
            "operational",
            "unchanged",
        )
    }
    calls = []

    def ask(role: str, bundle: dict, payload: dict, key: str) -> tuple[dict, str]:
        payload["controller_owner"] = str(owner)
        result, run_id = judge(
            role,
            runtime.plans[role],
            bundle,
            payload,
            owner,
            batch.expires_at,
            f"{batch.id}-{key}",
        )
        calls.append(
            {
                "role": role,
                "run_id": run_id,
                "plan_version": str(runtime.plans[role].version_id),
            }
        )
        return result, run_id

    for group in batch.groups:
        previous_group = saved(owner, f"{batch.id}-{group.name}-outcome")
        if previous_group is not None:
            bins = previous_group["bins"]
            calls = previous_group["agent_runs"]
            continue
        if datetime.now(UTC) >= batch.expires_at:
            bins["operational"].append(
                {
                    "group": group.name,
                    "reason": "Batch deadline expired before group admission",
                }
            )
            continue
        bundles = skills(group.base_sha)
        for requested in group.items:
            number = requested.issue_number
            try:
                owner_alive(owner, batch.expires_at)
                # The same claim every agent takes: an interactive session
                # already on this issue keeps it, and triage steps aside.
                held_by = claims.claim(number)
                if held_by is not None:
                    bins["decisions"].append(
                        policy_outcome(
                            number,
                            {
                                "route": "claimed",
                                "reason": "Another agent holds a live claim; "
                                "do not launch competing work",
                                "held_by": held_by,
                            },
                        )
                    )
                    continue
                intake_key = f"{batch.id}-issue-{number}-intake"
                item: dict | None = saved(owner, intake_key)
                if item is None:
                    evidence = collect(number, group.branch)
                    item = {
                        "evidence": evidence,
                        "route": route_intake(evidence),
                        "group_rationale": group.rationale,
                    }
                    record(owner, intake_key, item)
                evidence = item["evidence"]
                item_group = group
                item_bundles = bundles
                if evidence["base_sha"] != group.base_sha:
                    item_group = group.model_copy(
                        update={"base_sha": evidence["base_sha"]}
                    )
                    item_bundles = skills(evidence["base_sha"])
                route = item["route"]
                if route["route"] in {
                    "closed",
                    "claimed",
                    "restricted_review",
                    "evidence_needed",
                    "retry",
                }:
                    destination = {
                        "closed": "unchanged",
                        "evidence_needed": "evidence",
                        "retry": "operational",
                    }.get(route["route"], "decisions")
                    bins[destination].append(policy_outcome(number, route))
                    claims.release(number, destination)
                    continue
                # The same evidence, prompts and route as the last settled outcome
                # get that outcome back, whatever started this run (see
                # flows.assessment).
                previous = find_settled(
                    number,
                    settled_revision(item, item_bundles, runtime, requested),
                    runtime,
                )
                if previous is not None:
                    bins[previous["destination"]].append(reused(previous))
                    claims.release(number, previous["destination"])
                    continue
                bundle = (
                    item_bundles["existing_instructions"]
                    if route["route"] == "review_existing"
                    else item_bundles["assess_instructions"]
                )
                assessment_key = f"{batch.id}-issue-{number}-assessment-context"
                projected = saved(owner, assessment_key)
                if projected is None:
                    projected = assessment_context(item)
                    record(owner, assessment_key, projected)
                claims.progress(number, "assessing")
                destination, result, native_calls, final_evidence = run_native_triage(
                    owner,
                    Admission(
                        batch=batch,
                        group=item_group,
                        requested=requested,
                        runtime=runtime,
                        item=item,
                        request={
                            "instructions": bundle,
                            "context": {**projected, "mode": requested.mode},
                        },
                        reproduce_request={
                            "instructions": item_bundles["reproduce_instructions"],
                            "context": projected,
                        },
                    ),
                )
                calls.extend(native_calls)
                if result.get("decision") == "reproduced":
                    proof_digest = digest(
                        [result["base_sha"], result.get("regression_patch", "")]
                    )
                    proof_key = f"{batch.id}-issue-{number}-regression-{proof_digest}"
                    proof = saved(owner, proof_key)
                    if proof is None:
                        proof = validate_reproduction_patch(result)
                        record(owner, proof_key, proof)
                    result = {**result, "regression_validation": proof}
                if (
                    requires_review(destination)
                    and "triage_review" not in runtime.plans
                ):
                    # Private sweeps run without the Sol reviewer; anything later
                    # proposed for public action gets its own adversarial review.
                    result = {**result, "adversarial_review": None}
                elif requires_review(destination):
                    if final_evidence != evidence:
                        review_item = {**item, "evidence": final_evidence}
                        projected = assessment_context(review_item)
                        item_bundles = skills(final_evidence["base_sha"])
                    claims.progress(number, "reviewing")
                    review, review_run = ask(
                        "triage_review",
                        item_bundles["triage_review_instructions"],
                        {**projected, "outcome": result},
                        f"issue-{number}-triage-review",
                    )
                    destination, result = apply_disposition(
                        destination,
                        result,
                        review,
                        review_run,
                        route,
                    )
                    if runtime.publish_reviews and destination == "existing_review":
                        claims.progress(number, "posting")
                        try:
                            delivery = deliver_reviews(
                                owner,
                                batch,
                                item_group,
                                runtime,
                                result,
                                final_evidence,
                            )
                        except EvidenceChanged as error:
                            # Freshness revalidation requeues the item, and the
                            # GitHub event for the change starts its own triage.
                            delivery = {
                                "status": "superseded",
                                "reason": str(error)[:1000],
                                "posted": getattr(error, "posted", []),
                            }
                        except (
                            ValueError,
                            RuntimeError,
                            TimeoutError,
                            httpx.HTTPError,
                            OSError,
                        ) as error:
                            delivery = {
                                "status": "failed",
                                "reason": str(error)[:1000],
                                "posted": getattr(error, "posted", []),
                            }
                            bins["operational"].append(
                                {
                                    "issue_number": number,
                                    "reason": "Review delivery failed",
                                    "detail": str(error)[:1000],
                                }
                            )
                        result["review_delivery"] = delivery
                        result["published_reviews"] = delivery.get("posted", [])
                retain_settled(
                    owner,
                    number,
                    settled_revision(
                        item, item_bundles, runtime, requested, final_evidence
                    ),
                    destination,
                    result,
                    runtime,
                    batch.id,
                    final_evidence.get("base_sha"),
                )
                bins[destination].append(result)
                claims.release(number, destination)
            except (
                ValueError,
                RuntimeError,
                TimeoutError,
                subprocess.SubprocessError,
                httpx.HTTPError,
                OSError,
            ) as error:
                failure = {
                    "issue_number": number,
                    "error": type(error).__name__,
                    "detail": str(error)[:1000],
                }
                if isinstance(error, EvidenceChanged):
                    # The change that moved the evidence starts its own triage.
                    failure["status"] = "stale"
                bins["operational"].append(failure)
                claims.release(number, "operational")
        record(
            owner,
            f"{batch.id}-{group.name}-outcome",
            {"bins": bins, "agent_runs": calls},
        )
    try:
        usage = usage_report(owner)
    except (ValueError, RuntimeError, httpx.HTTPError, OSError) as error:
        usage = {"status": "unavailable", "detail": str(error)[:1000]}
    result = {
        "batch_id": batch.id,
        "bins": bins,
        "agent_runs": calls,
        "usage": usage,
    }
    branches = {
        item.issue_number: group.branch
        for group in batch.groups
        for item in group.items
    }
    originals = {}
    for number in branches:
        reviewed = saved(owner, f"{batch.id}-issue-{number}-review-evidence")
        intake = saved(owner, f"{batch.id}-issue-{number}-intake")
        if reviewed is not None:
            originals[number] = reviewed
        elif intake is not None:
            originals[number] = intake["evidence"]
    result = revalidate(result, originals, branches, collect)
    record(owner, f"{batch.id}-review-bins", result)
    return result


@flow(name="fastmcp-stack-batch", timeout_seconds=7200)
def stack_batch(batch: Batch, runtime: Runtime) -> dict | State:
    owner = batch_owner(batch, runtime)
    with (
        claim_issues(batch, owner),
        claim_work(["fastmcp-triage-workers"], owner, batch.expires_at, slots=3),
        tempfile.TemporaryDirectory(prefix="fastmcp-stack-tools-") as temporary,
    ):
        record(
            owner,
            f"{batch.id}-ownership",
            {
                "issues": sorted(
                    item.issue_number for group in batch.groups for item in group.items
                ),
                "owner": str(owner),
            },
        )
        intake_tools(Path(temporary))
        claims = work_claims(Variable.get(CONFIG_VARIABLE, default={}), owner)
        result = run_batch(batch, runtime, claims)
        if result["bins"]["operational"]:
            return Completed(
                name="Degraded",
                data=result,
                message="Review bins retained; some work needs operational attention",
            )
        return result


assignment_step = next_step


def latest(key: str, owner: UUID | None = None) -> dict | None:
    with get_client(sync_client=True) as client:
        records = client.read_artifacts(
            artifact_filter=ArtifactFilter(key={"any_": [key]}),
            flow_run_filter=FlowRunFilter(id={"any_": [owner]}) if owner else None,
            sort=ArtifactSort.CREATED_DESC,
            limit=1,
        )
    return records[0].data if records else None


def retain(owner: UUID, key: str, data: dict) -> None:
    previous = latest(key, owner)
    if previous is not None:
        if not same_json(previous, data):
            raise ValueError("Conflicting intake progress record")
        return
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key=key,
                flow_run_id=owner,
                type="fastmcp-triage-intake",
                data=data,
            )
        )


def checkpoint(scope: str) -> tuple[UUID, dict] | None:
    with get_client(sync_client=True) as client:
        records = client.read_artifacts(
            artifact_filter=ArtifactFilter(
                key={"any_": [scope + "-admitted", scope + "-committed"]}
            ),
            sort=ArtifactSort.CREATED_DESC,
            limit=1,
        )
    if not records:
        return None
    record = records[0]
    if record.flow_run_id is None or not isinstance(record.data, dict):
        raise ValueError("Invalid intake checkpoint")
    return record.flow_run_id, record.data


@task(retries=3, retry_delay_seconds=[2, 5, 10], persist_result=False)
def github(endpoint: str) -> object:
    environment = {
        k: v
        for k, v in os.environ.items()
        if k not in {"PREFECT_API_KEY", "PREFECT_API_AUTH_STRING", "GITHUB_TOKEN"}
    }
    environment["GH_TOKEN"] = secret_sync("fastmcp-triage-gh-token")
    return gh_api(endpoint, environment, 60)


def maintainer(sender: str, read: Callable[[str], object] = github) -> bool:
    """Whether the event sender can write to the repository.

    A failed lookup counts as not a maintainer, so an API error never drops an event.
    """
    try:
        return can_write(read, sender)
    except (RuntimeError, ValueError, OSError, subprocess.SubprocessError):
        return False


def vouched(sender: str, lookup=None) -> bool:
    """Whether the contributor graph vouches for `sender` (and nobody denounced
    them). Vouched people skip the burst guard. Off or unreachable: False."""
    lookup = lookup if lookup is not None else load_standing()
    return bool(lookup) and lookup(sender)["standing"] == "vouched"


def sender_burst(config: Intake, read: Callable[[str], object] = github) -> dict | None:
    """The sender's burst, if this event's item is past their limit.

    A failed lookup counts as no burst, so an API error never drops an event.
    """
    trigger = max([*config.issues, *config.pull_requests], default=0)
    if not config.sender or not trigger:
        return None
    if vouched(config.sender):
        return None
    try:
        limits = burst_config(Variable.get(CONFIG_VARIABLE, default={}))
        return burst(read, config.sender, trigger, limits, datetime.now(UTC))
    except (RuntimeError, ValueError, OSError, subprocess.SubprocessError, KeyError):
        return None


def note_burst(
    sender: str, found: dict, read: Callable[[str], object] = github
) -> None:
    """Make the contributor graph skeptical of a sender the burst guard stopped.

    Triage's edge runs out on its own, and any maintainer's edge outweighs it.
    The graph is advisory: a failure here never stops the hold.
    """
    try:
        config = vouch_config(Variable.get(CONFIG_VARIABLE, default={}))
        if config.mode == "off":
            return
        user = read(f"users/{sender}")
        if not isinstance(user, dict) or "id" not in user:
            return
        store = SpaceStore(config, lambda: secret_sync(PASSWORD_BLOCK))
        store.append(VOUCH, burst_record(user, found, datetime.now(UTC), config))
    except Exception as error:  # noqa: BLE001 - advisory, never fatal to intake
        get_run_logger().warning("Contributor graph not updated: %s", error)


IGNORED_LABEL = "ignored"


def ignored_items(
    numbers: list[int], live: Callable[[int], dict | None], standing
) -> list[dict]:
    """The open issues among `numbers` whose author the graph denounces.

    Their PRs are the issue-link gate's to close; issues are triage's. Each
    write names the issue and its author, so the run's record says who.
    """
    writes = []
    for number in numbers:
        current = live(number)
        if not current or current.get("state") != "open" or "pull_request" in current:
            continue
        login = str((current.get("user") or {}).get("login") or "")
        if login and standing(login) == "denounced":
            writes.append({"issue_number": number, "author": login})
    return writes


def ignore_denounced(config: Intake, runtime: Runtime, owner: UUID) -> list[int]:
    """Close, without a comment or a model run, issues from people the graph
    denounces, and say which event items need no triage at all.

    A maintainer reopening such an issue is their call; intake then triages it
    like anyone's only if they also take back the denounce. Writes follow
    `github_writes` under the `ignore` feature.
    """
    lookup = load_standing()
    if lookup is None:
        return []

    def standing(login: str) -> str:
        return lookup(login)["standing"]

    if (
        config.sender
        and config.pull_requests
        and standing(config.sender) == "denounced"
    ):
        return list(config.pull_requests)
    try:
        writes = ignored_items(list(config.issues), live_item, standing)
        current_mode = mode(Variable.get(CONFIG_VARIABLE, default={}), "ignore")
        if writes and current_mode == "on":
            app = runtime.reviewer_app
            if app is None:
                raise ValueError(
                    "Closing ignored issues requires the triage GitHub App"
                )
            with review_client(
                app, secret_sync(app.private_key_block), permissions=LABEL_PERMISSIONS
            ) as client:
                for write in writes:
                    number = write["issue_number"]
                    client.request(
                        f"repos/PrefectHQ/fastmcp/issues/{number}/labels",
                        {"labels": [IGNORED_LABEL]},
                    )
                    client.request(
                        f"repos/PrefectHQ/fastmcp/issues/{number}",
                        {"state": "closed", "state_reason": "not_planned"},
                        method="PATCH",
                    )
        if writes:
            verb = "Closed" if current_mode == "on" else "Would close"
            retain_markdown(
                owner,
                config.scope() + "-ignored",
                "# Ignored by the contributor graph\n\n"
                + "".join(
                    f"- {verb} #{w['issue_number']} by {w['author']} ({current_mode})\n"
                    for w in writes
                ),
            )
        return [w["issue_number"] for w in writes]
    except Exception as error:  # noqa: BLE001 - reported, never fatal to intake
        get_run_logger().warning("Ignoring denounced authors failed: %s", error)
        return []


def hold_burst(config: Intake, runtime: Runtime, owner: UUID) -> None:
    """Hold a burst's issues instead of dropping them.

    `needs:triage` makes each one a debt on GitHub, where the digest lists it and
    the hourly follow-through pass triages it a few at a time. Follow-through
    starts intake without a sender, so the burst guard doesn't stop it there.
    """
    write_labels(
        owner,
        config.scope() + "-admission",
        runtime,
        lambda: admission_labels(config.issues, live_item, first_time, cleared),
    )


def admit(
    config: Intake,
    runtime: Runtime,
    controller_id: UUID,
    owner: UUID,
    read: Callable[[str], object] = github,
) -> dict:
    scope = config.scope()
    previous = checkpoint(scope)
    state: dict = {"pending": [], "next_page": 1}
    if previous:
        previous_owner, state = previous
        with get_client(sync_client=True) as client:
            run = client.read_flow_run(previous_owner)
        if previous_owner != owner and (run.state is None or not run.state.is_final()):
            raise ValueError("Another intake run still owns this queue")
        if state["phase"] == "admitted" or previous_owner == owner:
            return state
    now = datetime.now(UTC)
    pending = state["pending"]
    coverage = {"scope": "retained queue", "metadata_rows": 0, "deferred": 0}
    page = state["next_page"]
    if not pending or config.scoped():
        scanned = inventory(read, config, page)
        page = scanned["next_page"]
        coverage = {**scanned["coverage"], "deferred": 0}
        queued = {item["issue_number"]: item for item in pending}
        admitted = []
        for item in scanned["pending"]:
            number = item["issue_number"]
            if number in queued:
                if config.scoped():
                    admitted.append(queued[number])
                continue
            receipt = latest(f"{scope}-issue-{number}")
            if due(receipt, item, config, now, runtime.source_sha):
                admitted.append(item)
            else:
                coverage["deferred"] += 1
        targets = {item["issue_number"] for item in admitted}
        pending = admitted + [
            item for item in pending if item["issue_number"] not in targets
        ]
    selected = pending[: config.max_items]
    batch = None
    handoff: dict[str, str] = {}
    if selected:
        try:
            handoff = handoffs(read, [row["issue_number"] for row in selected])
        except Exception as error:  # noqa: BLE001 - best effort, never blocks intake
            # Without it the follow-through pass just looks at these issues again.
            logging.getLogger(__name__).warning(
                "Hand-off revisions unavailable: %s", error
            )
        base = read(f"repos/PrefectHQ/fastmcp/commits/{config.branch}")
        if not isinstance(base, dict):
            raise ValueError("Missing release target")
        batch = Batch.model_validate(
            {
                "id": "intake-" + owner.hex,
                "started_at": now,
                "expires_at": now + timedelta(hours=2),
                "groups": [
                    {
                        "name": "triage",
                        "rationale": "Triage selected backlog items using repository policy, preserve existing contributions and human holds, and retain evidence for maintainer decisions.",
                        "branch": config.branch,
                        "base_sha": base["sha"],
                        "items": [
                            {
                                "issue_number": row["issue_number"],
                                "mode": "mre",
                            }
                            for row in selected
                        ],
                    }
                ],
            }
        ).model_dump(mode="json")
    plan = {
        "phase": "admitted",
        "pending": pending,
        "next_page": page,
        "coverage": coverage,
        "batch": batch,
        "handoff": handoff,
        "runtime": runtime.model_dump(mode="json"),
        "controller_id": str(controller_id),
    }
    retain(owner, scope + "-admitted", plan)
    return plan


@task(retries=3, retry_delay_seconds=[2, 5, 10], persist_result=False)
def dispatch(plan: dict) -> UUID:
    batch = Batch.model_validate(plan["batch"])
    runtime = Runtime.model_validate(plan["runtime"])
    parameters = {"batch": plan["batch"], "runtime": plan["runtime"]}
    name = "fastmcp-stack-" + batch.id
    with get_client(sync_client=True) as client:
        matches = client.read_flow_runs(
            flow_run_filter=FlowRunFilter(name={"any_": [name]}),
            deployment_filter=DeploymentFilter(
                id={"any_": [UUID(plan["controller_id"])]}
            ),
            limit=2,
        )
        if matches:
            if (
                len(matches) != 1
                or matches[0].idempotency_key != name
                or not same_json(matches[0].parameters, parameters)
                or matches[0].deployment_version != runtime.source_sha
            ):
                raise ValueError("Controller identity or inputs changed")
            return matches[0].id
        deployment = client.read_deployment(UUID(plan["controller_id"]))
        if (
            deployment.version != runtime.source_sha
            or deployment.work_pool_name != "managed"
            or deployment.name != "cloud-stack-batch"
        ):
            raise ValueError("Controller deployment changed before intake dispatch")
        if datetime.now(UTC) >= batch.expires_at:
            raise ValueError("Undispatched intake admission expired")
        run = client.create_flow_run_from_deployment(
            deployment.id, name=name, parameters=parameters, idempotency_key=name
        )
        return run.id


def finish(
    plan: dict,
    owner: UUID,
    scope: str,
    run_id: UUID | None,
    error: str | None = None,
    read_evidence: Callable[[int, str], dict] = collect,
) -> dict:
    finalized = latest(scope + "-finalized", owner)
    if finalized is not None:
        return commit(owner, scope, finalized)
    result = None
    completed = []
    pending = plan["pending"]
    receipts = []
    issues = []
    if plan["batch"]:
        timestamp = plan["batch"]["started_at"]
        if run_id:
            with get_client(sync_client=True) as client:
                run = client.read_flow_run(run_id)
            if run.state is None or not run.state.is_final():
                raise ValueError("Controller still owns admitted work")
            if (
                run.deployment_id != UUID(plan["controller_id"])
                or run.deployment_version != plan["runtime"]["source_sha"]
                or run.parameters
                != {"batch": plan["batch"], "runtime": plan["runtime"]}
                or run.idempotency_key != "fastmcp-stack-" + plan["batch"]["id"]
            ):
                raise ValueError("Completed controller no longer matches the admission")
            timestamp = (
                run.end_time.isoformat()
                if run.end_time
                else run.state.timestamp.isoformat()
            )
            result = latest(f"{plan['batch']['id']}-review-bins", run_id)
            if result is None:
                group = plan["batch"]["groups"][0]
                outcome = latest(
                    f"{plan['batch']['id']}-{group['name']}-outcome", run_id
                )
                if outcome is not None:
                    result = {
                        **outcome,
                        "batch_id": plan["batch"]["id"],
                        "usage": {"status": "unavailable"},
                    }
            if result is not None:
                if result.get("batch_id") != plan["batch"]["id"]:
                    raise ValueError("Review bins describe a different admission")
                result = upgrade_policy_outcomes(result)
        selected = [
            item["issue_number"] for item in plan["batch"]["groups"][0]["items"]
        ]
        if result is None:
            result = {
                "batch_id": plan["batch"]["id"],
                "bins": {
                    "operational": [
                        {
                            "reason": error
                            or "Controller did not complete with saved review bins",
                            "run_id": str(run_id),
                        }
                    ]
                },
            }
        originals = {}
        for number in selected:
            reviewed = (
                latest(f"{plan['batch']['id']}-issue-{number}-review-evidence", run_id)
                if run_id
                else None
            )
            intake = (
                latest(f"{plan['batch']['id']}-issue-{number}-intake", run_id)
                if run_id
                else None
            )
            if reviewed is not None:
                originals[number] = reviewed
            elif intake:
                originals[number] = intake["evidence"]
        result = revalidate(
            result,
            originals,
            {number: plan["batch"]["groups"][0]["branch"] for number in selected},
            read_evidence,
        )
        issues = subjects(
            originals,
            [item for item in plan["pending"] if item["issue_number"] in selected],
        )
        pending, completed = settle(pending, selected, result)
        exhausted = [row["issue_number"] for row in pending if row["attempts"] >= 3]
        for item in plan["pending"]:
            number = item["issue_number"]
            if number not in completed and number not in exhausted:
                continue
            receipt = {
                **item,
                "status": "triaged" if number in completed else "operational",
                "processed_at": timestamp,
                "source_sha": plan["runtime"]["source_sha"],
                "controller_run_id": str(run_id),
                "evidence_revision": evidence_revision(originals[number])
                if number in originals
                else None,
                "baseline_sha": originals.get(number, {}).get("base_sha"),
                "handoff_revision": plan.get("handoff", {}).get(str(number)),
            }
            receipts.append(receipt)
        pending = [row for row in pending if row["issue_number"] not in exhausted]
    state = {
        "phase": "committed",
        "pending": pending,
        "next_page": plan["next_page"],
        "coverage": plan["coverage"],
        "controller_run_id": str(run_id) if run_id else None,
        "completed": completed,
        "receipts": receipts,
        "review": result,
        "issues": issues,
    }
    metrics = {
        "published_reviews": len(published_reviews(result)) if result else 0,
        "selected": len(plan["batch"]["groups"][0]["items"]) if plan["batch"] else 0,
        "triaged": len(completed),
        "pending": len(pending),
        "exhausted": sum(receipt["status"] == "operational" for receipt in receipts),
        "review_items": sum(
            len(items)
            for name, items in result["bins"].items()
            if name != "operational"
        )
        if result
        else 0,
    }
    state["metrics"] = metrics
    retain(owner, scope + "-finalized", state)
    return commit(owner, scope, state)


def commit(owner: UUID, scope: str, state: dict) -> dict:
    for receipt in state["receipts"]:
        retain(owner, f"{scope}-issue-{receipt['issue_number']}", receipt)
        # One record per issue across every intake (event, follow-through, backlog),
        # so the follow-through pass knows what triage last saw.
        if receipt.get("handoff_revision"):
            retain(owner, handled_key(receipt["issue_number"]), receipt)
    lines = ["# FastMCP intake coverage", "", "| Measure | Observed |", "| --- | --- |"]
    lines.extend(
        f"| {plain(name)} | {plain(value)} |"
        for name, value in {**state["coverage"], **state["metrics"]}.items()
    )
    lines.extend(
        [
            "",
            f"Next backlog page: {state['next_page']}. A completed intake run does not mean the backlog is exhausted.",
            "",
            "Deferred metadata is a cooldown, not proof that linked PRs are unchanged. Full evidence is refreshed when an item is handled. Schedules are not enabled.",
        ]
    )
    if state["controller_run_id"]:
        lines.extend(
            [
                "",
                f"Controller run: `{state['controller_run_id']}`. Its `-review-bins` artifact holds the revision-bound results.",
            ]
        )
    retain_markdown(owner, scope + "-coverage", "\n".join(lines) + "\n")
    retain(owner, scope + "-committed", state)
    return state


@flow(name="fastmcp-triage-intake", timeout_seconds=7500)
def triage_intake(
    config: Intake, runtime: Runtime, controller_id: UUID
) -> dict | State:
    context = FlowRunContext.get()
    if context is None or context.flow_run is None:
        raise ValueError("Managed intake run required")
    current = context.flow_run
    if (
        current.deployment_id is None
        or current.deployment_version != runtime.source_sha
        or current.work_pool_name != "managed"
    ):
        raise ValueError("Intake must run from its pinned managed deployment")
    with get_client(sync_client=True) as client:
        deployment = client.read_deployment(current.deployment_id)
    if (
        deployment.name != "cloud-triage-intake"
        or deployment.global_concurrency_limit is None
        or deployment.global_concurrency_limit.limit < 1
    ):
        raise ValueError("Intake requires a bounded managed deployment")
    deadline = datetime.now(UTC) + timedelta(hours=2)
    with tempfile.TemporaryDirectory(prefix="fastmcp-intake-") as temporary:
        intake_tools(Path(temporary))
        # A maintainer's own PR needs no triage, but an issue they file (often
        # through an agent) still gets assessed and labeled like anyone's.
        if config.sender and config.pull_requests and maintainer(config.sender):
            return Completed(
                data={"skipped": "maintainer_sender", "sender": config.sender},
                message=f"Skipped: {config.sender} is a maintainer",
            )
        ignored = set(ignore_denounced(config, runtime, current.id))
        if ignored and ignored >= {*config.issues, *config.pull_requests}:
            return Completed(
                data={"skipped": "denounced", "items": sorted(ignored)},
                message="Skipped: the contributor graph denounces the author",
            )
        if config.sender and (found := sender_burst(config)):
            # Edits and pushes to the crossing item rerun intake; announce once.
            claim = f"fastmcp-burst-{config.sender.lower()}-{found['crossing']}"
            if found["announce"] and latest(claim) is None:
                note_burst(config.sender, found)
                with get_client(sync_client=True) as client:
                    client.create_artifact(
                        ArtifactCreate(
                            key=claim,
                            flow_run_id=current.id,
                            type="fastmcp-triage-intake",
                            data=found,
                        )
                    )
                emit_event(
                    event="fastmcp.triage.outcome",
                    resource={
                        "prefect.resource.id": f"fastmcp.triage.intake.{current.id}"
                    },
                    payload={"text": burst_line(found)},
                )
            hold_burst(config, runtime, current.id)
            return Completed(
                data={"skipped": "burst", **found},
                message=f"Skipped: {config.sender} opened {found['count']} items",
            )
        with claim_work([config.scope()], current.id, deadline):
            return triage(config, runtime, controller_id, current.id)


def triage(
    config: Intake, runtime: Runtime, controller_id: UUID, owner: UUID
) -> dict | State:
    plan = admit(config, runtime, controller_id, owner)
    if plan["phase"] == "committed":
        return plan
    if plan["batch"]:
        numbers = [item["issue_number"] for item in plan["batch"]["groups"][0]["items"]]
        write_labels(
            owner,
            config.scope() + "-admission",
            runtime,
            lambda: admission_labels(numbers, live_item, first_time, cleared),
        )
    try:
        run_id = dispatch(plan) if plan["batch"] else None
    except ValueError as error:
        result = finish(plan, owner, config.scope(), None, str(error))
        return Completed(name="Degraded", data=result, message=str(error))
    while run_id:
        with get_client(sync_client=True) as client:
            child = client.read_flow_run(run_id)
        if child.state is not None and child.state.is_final():
            break
        time.sleep(5)
    result = finish(plan, owner, config.scope(), run_id)
    assigned = (
        write_assignments(owner, config.scope(), runtime, result["review"])
        if result["review"]
        else {}
    )
    announce(owner, result, assigned)
    if result["review"]:
        write_labels(
            owner,
            config.scope(),
            runtime,
            lambda: triage_labels(result["review"], live_item, cleared),
        )
    # Retries are quiet; the run is Degraded (and alerts) only for issues that
    # used their last try.
    exhausted = {
        receipt["issue_number"]
        for receipt in result["receipts"]
        if receipt["status"] == "operational"
    }
    reasons = attention(result["review"], exhausted) if result["review"] else []
    if reasons:
        return Completed(
            name="Degraded", data=result, message="; ".join(reasons)[:2000]
        )
    return result


def announce(owner: UUID, state: dict, assigned: dict[int, str] | None = None) -> None:
    """Record the next step for each issue now waiting on a maintainer.

    `assigned` overrides the step for issues whose contributor triage just
    assigned, since GitHub may not show the reopened PR yet. Nothing is posted
    here: the digest agent reads these and decides what to say.
    """
    if not state["review"]:
        return
    steps = next_steps(state["review"], state.get("issues", []), live_item)
    steps.update(assigned or {})
    for number, line in steps.items():
        record_next_step(owner, number, line)


def write_assignments(
    owner: UUID, scope: str, runtime: Runtime, review: dict
) -> dict[int, str]:
    """Carry out the reviewer's checked proposals to assign a gate-closed PR's
    author, as the triage GitHub App (see `flows.triage`).

    Returns the next step for each issue it assigned. A failure here is reported
    on the run but never fails the intake.
    """
    try:
        config = Variable.get(CONFIG_VARIABLE, default={})
        current_mode = mode(config, "assign")
        if current_mode == "off":
            return {}
        lookup = load_standing()

        def standing(login: str) -> str:
            return lookup(login)["standing"] if lookup else "unknown"

        ready, held = plan_assignments(
            review, github, standing, burst_config(config), datetime.now(UTC)
        )
        made = ready
        if ready and current_mode == "on":
            app = runtime.reviewer_app
            if app is None:
                raise ValueError("Assignments require the triage GitHub App")
            key = secret_sync(app.private_key_block)

            def rerun(head_sha: str) -> None:
                runs = failed_gate_runs(github, head_sha)
                if not runs:
                    return
                with review_client(app, key, permissions=RERUN_PERMISSIONS) as actions:
                    for run in runs:
                        actions.request(
                            f"repos/{REPOSITORY}/actions/runs/{run}/rerun-failed-jobs",
                            {},
                        )

            with review_client(app, key, permissions=ASSIGN_PERMISSIONS) as client:
                made = apply_assignments(ready, client.request, github, rerun)
            now = datetime.now(UTC)
            with get_client(sync_client=True) as prefect:
                for entry in made:
                    prefect.create_artifact(
                        ArtifactCreate(
                            key=f"{DECISION_TYPE}-{entry['issue_number']}",
                            flow_run_id=owner,
                            type=DECISION_TYPE,
                            data=decision_record(
                                entry, standing(entry["assignee"]), now
                            ),
                        )
                    )
        if made or held:
            retain_markdown(
                owner,
                scope + "-assignments",
                assignment_summary(made, held, current_mode),
            )
        if current_mode != "on":
            return {}
        return {entry["issue_number"]: assignment_step(entry) for entry in made}
    except Exception as error:  # noqa: BLE001 - reported, never fatal to intake
        get_run_logger().warning("Assignments failed: %s", error)
        return {}


def write_labels(
    owner: UUID, scope: str, runtime: Runtime, plan: Callable[[], list[dict]]
) -> None:
    """Apply the label writes `plan` returns, as the triage GitHub App.

    A failure here is reported on the run but never fails the intake.
    """
    try:
        current_mode = mode(Variable.get(CONFIG_VARIABLE, default={}))
        if current_mode == "off":
            return
        writes = plan()
        if writes and current_mode == "on":
            app = runtime.reviewer_app
            if app is None:
                raise ValueError("Label writes require the triage GitHub App")
            with review_client(
                app, secret_sync(app.private_key_block), permissions=LABEL_PERMISSIONS
            ) as client:
                apply_writes(writes, client.request)
        if writes:
            retain_markdown(
                owner, scope + "-github-writes", summary(writes, current_mode)
            )
    except Exception as error:  # noqa: BLE001 - reported, never fatal to intake
        get_run_logger().warning("Label writes failed: %s", error)


def cleared(number: int) -> bool:
    """Whether a person removed `needs:triage`; unreadable history counts as yes."""
    try:
        events = []
        for page in range(1, 6):
            batch = github(
                f"repos/PrefectHQ/fastmcp/issues/{number}/events?per_page=100&page={page}"
            )
            if not isinstance(batch, list):
                return True
            events.extend(batch)
            if len(batch) < 100:
                return cleared_by_person(events)
    except (RuntimeError, ValueError, OSError, subprocess.SubprocessError):
        return True
    return True


def first_time(number: int) -> bool:
    """Whether triage has never recorded a result for this issue."""
    return latest(handled_key(number)) is None


def live_item(number: int) -> dict | None:
    """Current GitHub state of an issue or PR; None when it can't be read."""
    try:
        current = github(f"repos/PrefectHQ/fastmcp/issues/{number}")
    except (RuntimeError, ValueError, OSError, subprocess.SubprocessError):
        return None
    return current if isinstance(current, dict) else None


# Evidence that moved during the run is requeued by `settle`, and the hourly
# follow-through pass sees the change and starts a fresh triage, so it is not
# worth an alert.
REQUEUED = frozenset({"stale", "baseline_changed"})


def attention(review: dict, exhausted: set[int]) -> list[str]:
    reasons = []
    for item in review["bins"]["operational"]:
        number = item.get("issue_number")
        # A controller-wide failure has no issue number and fails every selected issue.
        if item.get("status") in REQUEUED or not (
            number in exhausted or (number is None and exhausted)
        ):
            continue
        detail = str(item.get("detail") or "")[:300]
        reason = item.get("reason") or detail or item.get("status")
        if item.get("reason") and detail:
            reason = f"{item['reason']}: {detail}"
        reasons.append(
            f"#{item.get('issue_number', '?')}: {reason or 'stopped without a recorded reason'}"
        )
    return reasons

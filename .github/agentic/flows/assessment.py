"""Assessing a batch of issues: claims, reuse of earlier outcomes, existing PR review, and delivery.

The connected triage plan assesses and reproduces; the verify and finalize deployments here
run the parts a plan node can't wait on, and delivery posts what the reviewer accepted.
"""

from __future__ import annotations

import json
import subprocess
import tempfile
import time
from collections import Counter
from collections.abc import Callable, Generator
from contextlib import contextmanager
from copy import deepcopy
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import TYPE_CHECKING, Literal
from urllib.parse import urlsplit
from uuid import UUID

import httpx
from prefect import flow, get_run_logger, task
from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import GlobalConcurrencyLimitCreate
from prefect.client.schemas.filters import (
    ArtifactFilter,
    DeploymentFilter,
    FlowRunFilter,
)
from prefect.client.schemas.objects import ConcurrencyLeaseHolder, FlowRun
from prefect.client.schemas.sorting import ArtifactSort, FlowRunSort
from prefect.concurrency.sync import concurrency
from prefect.context import FlowRunContext
from prefect.events import emit_event
from prefect.exceptions import ObjectAlreadyExists, ObjectNotFound
from pydantic import BaseModel, ConfigDict, Field, field_validator, model_validator

from flows.github import (
    AREA_LABELS,
    LANGUAGE_LABELS,
    TRIAGE_LABEL,
    EvidenceChanged,
    GitHub,
    assessment_fingerprint,
    before_delivery,
    held,
    post_review,
    review_body,
    review_client,
    revision_evidence,
    route_intake,
)
from flows.plans import (
    REPAIR_PREFIX,
    Assessment,
    Reproduction,
    assessment_branch,
    digest,
)
from flows.runtime import (
    AgentPlan,
    Runtime,
    api,
    collect,
    comparison,
    fields,
    intake_tools,
    owner_alive,
    record,
    saved,
    secret_sync,
    skills,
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
    from prefect.client.schemas.objects import FlowRun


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


def owned_child(run: FlowRun, owner: UUID, batch_id: str, runtime: dict) -> bool:
    parameters = run.parameters
    nested = parameters.get("parameters")
    ref = parameters.get("ref") or (
        nested.get("ref") if isinstance(nested, dict) else None
    )
    context = parameters.get("context")
    ref_matches = isinstance(ref, dict) and ref.get("owner") == str(owner)
    source_matches = run.deployment_version == runtime["source_sha"]
    native = runtime.get("triage_plan") or {}
    worker_ids = {
        runtime.get("triage_verify_id"),
        runtime.get("triage_finalize_id"),
    } - {None}
    role_flows = {plan["flow_id"] for plan in runtime["plans"].values()}
    # Native plan runs carry no ref in their parameters; they're named for their
    # batch item (assessment.run_native_stage), and a batch has one owner
    # at a time.
    native_matches = ref_matches or run.name.startswith(f"{batch_id}-issue-")
    return (
        str(run.flow_id) == native.get("flow_id")
        and native_matches
        or str(run.deployment_id) in worker_ids
        and source_matches
        and ref_matches
        or str(run.flow_id) in role_flows
        and isinstance(context, dict)
        and context.get("controller_owner") == str(owner)
    )


def drain_predecessor(owner: UUID, batch_id: str, deadline: datetime) -> None:
    import time

    from prefect.client.schemas.filters import FlowFilter, FlowRunFilter
    from prefect.states import Cancelling

    with get_client(sync_client=True) as client:
        prior = client.read_flow_run(owner)
        if prior.parameters.get("batch", {}).get("id") != batch_id:
            raise ValueError("Previous issue owner does not match its recorded batch")
        runtime = prior.parameters["runtime"]
        flow_ids = {UUID(plan["flow_id"]) for plan in runtime["plans"].values()}
        if runtime.get("triage_plan"):
            flow_ids.add(UUID(runtime["triage_plan"]["flow_id"]))
        for name in (
            "verification_id",
            "triage_verify_id",
            "triage_finalize_id",
        ):
            if runtime.get(name):
                flow_ids.add(client.read_deployment(UUID(runtime[name])).flow_id)
        numbers = {
            item["issue_number"]
            for group in prior.parameters["batch"]["groups"]
            for item in group["items"]
        }
        if prior.state is None or not prior.state.is_final():
            client.set_flow_run_state(owner, Cancelling(), force=True)
        while True:
            active = []
            seen = set()
            while True:
                page = client.read_flow_runs(
                    flow_filter=FlowFilter(id={"any_": list(flow_ids)}),
                    flow_run_filter=FlowRunFilter(
                        id={"not_any_": list(seen)},
                        state={
                            "type": {
                                "any_": [
                                    "SCHEDULED",
                                    "PENDING",
                                    "RUNNING",
                                    "CANCELLING",
                                    "PAUSED",
                                ]
                            }
                        },
                    ),
                    limit=200,
                )
                active.extend(
                    run
                    for run in page
                    if run.id == owner
                    or owned_child(run, owner, batch_id, runtime)
                    or (
                        str(run.deployment_id) == runtime.get("verification_id")
                        and run.deployment_version == runtime["source_sha"]
                        and isinstance(run.parameters.get("spec"), dict)
                        and run.parameters["spec"].get("issue_number") in numbers
                    )
                )
                if len(page) < 200:
                    break
                seen.update(run.id for run in page)
                if len(seen) >= 2000:
                    raise ValueError(
                        "Too many candidate children to establish safe recovery"
                    )
            prior = client.read_flow_run(owner)
            if prior.state is None or not prior.state.is_final():
                active.append(prior)
            if not active:
                return
            for run in active:
                owned = run.id == owner or owned_child(run, owner, batch_id, runtime)
                if owned and (run.state is None or not run.state.is_cancelling()):
                    client.set_flow_run_state(run.id, Cancelling(), force=True)
            if datetime.now(UTC) >= deadline:
                raise TimeoutError("Previous owner has not acknowledged cancellation")
            time.sleep(1)


@contextmanager
def claim_issues(batch: Batch, owner: UUID) -> Generator[None]:
    from prefect.client.schemas.actions import ArtifactCreate
    from prefect.client.schemas.filters import ArtifactFilter
    from prefect.client.schemas.sorting import ArtifactSort

    numbers = sorted(
        {item.issue_number for group in batch.groups for item in group.items}
    )
    names = [f"fastmcp-issue-{number}" for number in numbers]
    with (
        claim_work(names, owner, batch.expires_at),
        get_client(sync_client=True) as client,
    ):
        predecessors = set()
        for name in names:
            records = client.read_artifacts(
                artifact_filter=ArtifactFilter(
                    key={"any_": [name + "-assignment"]},
                    type={"any_": ["fastmcp-work-assignment"]},
                ),
                sort=ArtifactSort.CREATED_DESC,
                limit=1,
            )
            if records:
                prior = records[0].data
                if not isinstance(prior, dict):
                    raise ValueError("Previous assignment is invalid")
                if prior["owner"] != str(owner):
                    predecessors.add((UUID(prior["owner"]), prior["batch_id"]))
        for prior_owner, prior_batch in sorted(predecessors):
            drain_predecessor(prior_owner, prior_batch, batch.expires_at)
        for name in names:
            client.create_artifact(
                ArtifactCreate(
                    key=name + "-assignment",
                    type="fastmcp-work-assignment",
                    flow_run_id=owner,
                    data={"owner": str(owner), "batch_id": batch.id},
                )
            )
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
                if status == "unchanged":
                    continue
                if status == "baseline_changed":
                    reason = "Release baseline advanced; retain completed work for baseline review and verification."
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


class AdmissionRef(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)
    owner: UUID
    key: str = Field(pattern=r"^[a-z0-9-]{1,120}$")
    binding: str = Field(pattern=r"^[a-f0-9]{64}$")


class Admission(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)
    batch: Batch
    group: Group
    requested: Item
    runtime: Runtime
    item: dict
    request: dict
    reproduce_request: dict


def selected_output(
    run_id: UUID, observation: dict, node: str
) -> tuple[str, dict] | None:
    matches = [value for value in observation["nodes"] if value["node"] == node]
    if len(matches) != 1:
        raise ValueError("Expected one declared native node")
    observed = matches[0]
    outputs = [
        value["output"]
        for value in observed["outputs"]
        if value["status"] == "selected"
    ]
    if not outputs:
        return None
    if (
        len(outputs) != 1
        or observed["status"] != "completed"
        or not observed["activation_id"]
    ):
        raise ValueError("Expected one completed native node output")
    name = outputs[0]
    value = api(
        "GET",
        f"/flow_runs/{run_id}/execution-plan/activations/{observed['activation_id']}/outputs/{name}",
    )
    return name, value


def read_assessment(
    run_id: UUID, plan: AgentPlan, request: dict
) -> tuple[str, dict] | None:
    with get_client(sync_client=True) as client:
        run = client.read_flow_run(run_id)
    if (
        assessment_fingerprint(request) is None
        or run.flow_id != plan.flow_id
        or assessment_fingerprint(run.parameters.get("assess_request", {}))
        != assessment_fingerprint(request)
    ):
        raise ValueError("Cached assessment has different evidence or instructions")
    observation = api("GET", f"/flow_runs/{run_id}/execution-plan")
    if observation["snapshot"]["execution_plan_version_id"] != str(plan.version_id):
        raise ValueError("Cached assessment has a different native plan version")
    output = selected_output(run_id, observation, "assess")
    if output is None:
        return None
    branch, value = output
    assessment = Assessment.model_validate(value).model_dump(mode="json")
    if assessment_branch(assessment) != branch:
        raise ValueError("Assessment decision does not match its selected branch")
    return branch, assessment


def worker_admission(
    ref: AdmissionRef, node: str
) -> tuple[Admission, UUID, dict, dict]:
    raw = saved(ref.owner, ref.key)
    if raw is None or digest(raw) != ref.binding:
        raise ValueError("Native admission is missing or changed")
    admission = Admission.model_validate(raw)
    runtime = admission.runtime
    plan = runtime.triage_plan
    if plan is None:
        raise ValueError("Native triage is not configured")
    owner_alive(ref.owner, admission.batch.expires_at)
    context = FlowRunContext.get()
    if context is None or context.flow_run is None:
        raise ValueError("Native worker requires a managed child run")
    with get_client(sync_client=True) as client:
        child = client.read_flow_run(context.flow_run.id)
        expected_deployment = {
            "verify": runtime.triage_verify_id,
            "finalize": runtime.triage_finalize_id,
        }[node]
        if (
            child.deployment_id != expected_deployment
            or child.deployment_version != runtime.source_sha
            or child.work_pool_name != "managed"
            or child.parameters != {"ref": ref.model_dump(mode="json")}
            or child.parent_task_run_id is None
        ):
            raise ValueError(
                "Native child does not match its pinned deployment and admission"
            )
        parent_task = client.read_task_run(child.parent_task_run_id)
        if (
            parent_task.flow_run_id is None
            or parent_task.labels.get("prefect.execution_plan.node_id") != node
        ):
            raise ValueError("Unexpected native parent node")
        parent = client.read_flow_run(parent_task.flow_run_id)
    intent = saved(ref.owner, ref.key + "-intent")
    if (
        intent is None
        or parent.flow_id != plan.flow_id
        or digest(parent.parameters) != intent["parameters_sha256"]
        or parent.idempotency_key != intent["idempotency_key"]
    ):
        raise ValueError("Native parent does not match the admitted execution")
    observation = api("GET", f"/flow_runs/{parent.id}/execution-plan")
    if observation["snapshot"]["execution_plan_version_id"] != str(plan.version_id):
        raise ValueError("Native parent selected an unpinned plan")
    return admission, parent.id, parent.parameters, observation


def resolve_assessment(admission: Admission, run_id: UUID) -> tuple[str, dict] | None:
    plan = admission.runtime.triage_plan
    if plan is None:
        raise ValueError("Native triage is not configured")
    return read_assessment(run_id, plan, admission.request)


def redirect_unadmitted(
    admission: Admission, output: tuple[str, dict]
) -> tuple[str, dict]:
    branch, assessment = output
    if branch != "verify" or admission.item["route"]["route"] == "review_existing":
        return output
    return "record", {
        **assessment,
        "decision": "maintainer",
        "reason": "Assessment selected contribution verification, but intake admitted "
        "no contribution to verify. " + assessment["reason"],
    }


def assessed_item(admission: Admission, output: tuple[str, dict]) -> dict:
    branch, assessment = output
    route = admission.item["route"]["route"]
    if branch == "verify" and route != "review_existing":
        raise ValueError("Verification was not admitted by deterministic intake")
    if branch == "reproduce" and (
        route == "review_existing" or admission.requested.mode == "review"
    ):
        raise ValueError(
            "Reproduction would bypass an existing contribution or review-only mode"
        )
    return {**deepcopy(admission.item), "assessment": assessment}


def native_cache_key(admission: Admission) -> str:
    fingerprint = assessment_fingerprint(admission.request)
    if fingerprint is None:
        raise ValueError("Native reuse requires a complete revision fingerprint")
    return "fastmcp-native-result-" + digest(
        [
            fingerprint,
            admission.runtime.model_dump(mode="json"),
            admission.requested.model_dump(mode="json"),
            admission.group.branch,
            admission.group.base_sha,
            admission.reproduce_request.get("instructions"),
        ]
    )


def verified_outcome(
    ref: AdmissionRef, admission: Admission, run_id: UUID
) -> dict | None:
    outcome = saved(ref.owner, ref.key + "-outcome")
    if outcome is None:
        return None
    if outcome["native_run_id"] != str(run_id):
        raise ValueError("Retained native result belongs to another plan run")
    if outcome["finalizer_run_id"] == str(ref.owner):
        # Settled in intake itself (see assessment.settle_native).
        return outcome
    runtime = admission.runtime
    with get_client(sync_client=True) as client:
        finalizer = client.read_flow_run(UUID(outcome["finalizer_run_id"]))
        task = (
            client.read_task_run(finalizer.parent_task_run_id)
            if finalizer.parent_task_run_id
            else None
        )
    if (
        outcome["native_run_id"] != str(run_id)
        or finalizer.state is None
        or not finalizer.state.is_completed()
        or finalizer.deployment_id != runtime.triage_finalize_id
        or finalizer.deployment_version != runtime.source_sha
        or finalizer.parameters != {"ref": ref.model_dump(mode="json")}
        or task is None
        or task.flow_run_id != run_id
        or task.labels.get("prefect.execution_plan.node_id") != "finalize"
    ):
        raise ValueError(
            "Retained native result does not match its completed finalizer"
        )
    return outcome


def reusable(outcome: dict) -> bool:
    return outcome["destination"] != "operational" and outcome["result"].get(
        "status"
    ) not in {"baseline_changed", "stale", "environment_failure"}


def retain_native_result(
    ref: AdmissionRef, admission: Admission, outcome: dict
) -> None:
    if reusable(outcome):
        record(
            ref.owner,
            native_cache_key(admission),
            {"ref": ref.model_dump(mode="json"), "run_id": outcome["native_run_id"]},
        )


def find_native_result(admission: Admission) -> dict | None:
    key = native_cache_key(admission)
    with get_client(sync_client=True) as client:
        records = client.read_artifacts(
            artifact_filter=ArtifactFilter(
                key={"any_": [key]}, type={"any_": ["fastmcp-stack-controller"]}
            ),
            limit=2,
        )
    for artifact in records:
        try:
            if not isinstance(artifact.data, dict):
                continue
            ref = AdmissionRef.model_validate(artifact.data["ref"])
            raw = saved(ref.owner, ref.key)
            if raw is None or digest(raw) != ref.binding:
                continue
            original = Admission.model_validate(raw)
            if native_cache_key(original) != key:
                continue
            run_id = UUID(artifact.data["run_id"])
            with get_client(sync_client=True) as client:
                run = client.read_flow_run(run_id)
            plan = admission.runtime.triage_plan
            intent = saved(ref.owner, ref.key + "-intent")
            if (
                plan is None
                or run.state is None
                or not run.state.is_completed()
                or run.flow_id != plan.flow_id
                or intent is None
                or digest(run.parameters) != intent["parameters_sha256"]
            ):
                continue
            observation = api("GET", f"/flow_runs/{run_id}/execution-plan")
            if observation["status"] != "completed" or observation["snapshot"][
                "execution_plan_version_id"
            ] != str(plan.version_id):
                continue
            outcome = verified_outcome(ref, original, run_id)
            if outcome is not None and reusable(outcome):
                return outcome
        except (ValueError, TypeError, KeyError, ObjectNotFound):
            continue
        except httpx.HTTPStatusError as error:
            if error.response.status_code != 404:
                raise
    return None


def verification_result(run_id: UUID, runtime: Runtime, spec: VerificationSpec) -> dict:
    with get_client(sync_client=True) as client:
        run = client.read_flow_run(run_id)
        if (
            run.state is None
            or not run.state.is_completed()
            or run.deployment_id != runtime.verification_id
            or run.deployment_version != runtime.source_sha
            or run.parameters != {"spec": spec.model_dump(mode="json")}
        ):
            raise ValueError(
                "Verification needs a completed run with the exact source and parameters"
            )
        records = client.read_artifacts(
            artifact_filter=ArtifactFilter(
                type={"any_": ["fastmcp-contribution-verification"]}
            ),
            flow_run_filter=FlowRunFilter(id={"any_": [run_id]}),
            limit=2,
        )
    if len(records) != 1 or not isinstance(records[0].data, dict):
        raise ValueError("Expected one contribution verification artifact")
    result = records[0].data
    if result.get("spec_sha256") != digest(spec.model_dump(mode="json")) or result.get(
        "spec"
    ) != spec.model_dump(mode="json"):
        raise ValueError("Verification artifact describes different inputs")
    return result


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


def start_verification(
    runtime: Runtime, spec: VerificationSpec, retry_key: str | None
) -> FlowRun:
    if runtime.verification_id is None:
        raise ValueError(
            "Existing contributions require a configured managed verification deployment"
        )
    with get_client(sync_client=True) as client:
        deployment = client.read_deployment(runtime.verification_id)
        if (
            deployment.version != runtime.source_sha
            or deployment.work_pool_name != "managed"
        ):
            raise ValueError("Verification deployment changed or is not managed")
        key = f"fastmcp-verify-{runtime.source_sha}-{digest(spec.model_dump(mode='json'))}"
        run = client.create_flow_run_from_deployment(
            runtime.verification_id,
            parameters={"spec": spec.model_dump(mode="json")},
            idempotency_key=key,
        )
        if (
            retry_key
            and run.state is not None
            and run.state.is_final()
            and not run.state.is_completed()
        ):
            completed = client.read_flow_runs(
                deployment_filter=DeploymentFilter(
                    id={"any_": [runtime.verification_id]}
                ),
                flow_run_filter=FlowRunFilter(state={"type": {"any_": ["COMPLETED"]}}),
                sort=FlowRunSort.END_TIME_DESC,
                limit=12,
            )
            for candidate in completed:
                if (
                    candidate.deployment_version == runtime.source_sha
                    and candidate.parameters == {"spec": spec.model_dump(mode="json")}
                ):
                    return candidate
            run = client.create_flow_run_from_deployment(
                runtime.verification_id,
                parameters={"spec": spec.model_dump(mode="json")},
                idempotency_key=key + "-retry-" + retry_key,
            )
    return run


@task(retries=2, retry_delay_seconds=[2, 5], persist_result=False)
def verify_existing(
    owner: UUID,
    batch: Batch,
    group: Group,
    runtime: Runtime,
    item: dict,
    probes: dict[str, str],
    stage: str = "initial",
    retry_key: str | None = None,
) -> dict:
    outcome_key = (
        f"{batch.id}-issue-{item['evidence']['issue']['number']}-verify-{stage}-outcome"
    )
    binding = digest(
        [group.model_dump(mode="json"), runtime.model_dump(mode="json"), item, probes]
    )
    previous = saved(owner, outcome_key)
    if previous is not None:
        if previous["binding"] != binding:
            raise ValueError("Verification stage inputs changed")
        return previous["outcome"]
    evidence = item["evidence"]
    specs = verification_specs(group, item, probes)
    results = []
    for spec in specs:
        owner_alive(owner, batch.expires_at)
        run = start_verification(runtime, spec, retry_key)
        record(
            owner,
            f"{batch.id}-{stage}-pr-{spec.pr_number}-verification-{run.id}",
            {"run_id": str(run.id), "spec": spec.model_dump(mode="json")},
        )
        while True:
            owner_alive(owner, batch.expires_at)
            with get_client(sync_client=True) as client:
                run = client.read_flow_run(run.id)
            if run.state is not None and run.state.is_final():
                break
            time.sleep(5)
        results.append(
            summary(
                {"run_id": str(run.id), **verification_result(run.id, runtime, spec)}
            )
        )
    current = collect(evidence["issue"]["number"], group.branch)
    change = change_kind(evidence, current)
    status = "verification_recorded" if results else "history_review_recorded"
    next_step = (
        "Review executed tests and failures against the established contract; full-suite and composition checks remain separate"
        if results
        else "Review the assessment of merged contributions and subsequent history; no unmerged contribution was sent to verification"
    )
    if any(result["status"] == "evidence_needed" for result in results):
        status = "evidence_needed"
        next_step = (
            "Repair the retained verification inputs. For baseline collection failures, "
            "supply a standalone baseline-compatible behavior probe in verification_probes. "
            "For input_mutation, fix the tests that modified the listed inputs. "
            "Keep author tests on head; collection errors never establish a fix. "
            "Do not retry unchanged inputs as an environment failure."
        )
    if not results and any(not pr["merged"] for pr in evidence["prs"]):
        status = "verification_selection_required"
        next_step = "Review why assessment selected no contribution for execution; no tests were run"
    if outside := unadmitted_selection(item):
        listed = ", ".join(f"#{number}" for number in outside)
        status = "verification_selection_outside_route"
        next_step = (
            f"Assessment selected {listed}, which the route did not admit because "
            "it does not close this issue; no tests were run for it. Link it to this "
            "issue or review it through the issue it closes"
        )
    if change != "unchanged":
        status, next_step = change, "Refresh changed evidence"
    review = {
        "issue_number": evidence["issue"]["number"],
        "assessment": item["assessment"],
        "route": item["route"],
        "verification": results,
        "status": status,
        "merge_ready": False,
        "next_step": next_step,
    }
    outcome = {"review": review, "observed": current}
    record(owner, outcome_key, {"binding": binding, "outcome": outcome})
    return outcome


def refresh_context(item: dict, current: dict, read: Callable[[str], dict]) -> dict:
    original = item["evidence"]
    if change_kind(original, current) != "baseline_changed":
        raise ValueError("Baseline review requires unchanged contribution evidence")
    route = route_intake(current)
    if {k: v for k, v in route.items() if k != "revision"} != {
        k: v for k, v in item["route"].items() if k != "revision"
    }:
        raise ValueError("Contribution routing changed")
    delta = comparison(read, original["base_sha"], current["base_sha"], 48000)
    if (
        delta["status"] != "ahead"
        or delta.get("behind_by") != 0
        or not delta["complete"]
        or len(json.dumps(delta).encode()) > 64000
    ):
        raise ValueError(
            "Baseline review requires a complete bounded fast-forward diff"
        )
    evidence = fields(
        current, "schema_version complete base_sha issue reactions stacks"
    )
    evidence["prs"] = [
        fields(
            pr,
            "number title body state draft merged html_url labels base_ref base_sha head_sha head_repository user",
        )
        for pr in current["prs"]
    ]
    return {
        "evidence": evidence,
        "route": route,
        "group_rationale": item["group_rationale"],
        "previous_assessment": item["assessment"],
        "baseline_change": delta,
        "previous_evidence_sha256": digest(original),
        "retained_intake_sha256": digest(current),
        "context_policy": (
            "This is a baseline refresh of a completed contribution assessment. "
            "The complete issue discussion, PR heads, reviews, holds and human interventions "
            "are unchanged and retained in the previous intake. This context omits their repeated text. "
            "The previous assessment is historical judgment, not approval of the new baseline. "
            "Assess the supplied intervening commits against its contract and findings; inspect "
            "source/history when needed. State whether the existing contribution remains justified. "
            "Deterministic tests on the new baseline follow separately; do not infer their outcome."
        ),
    }


def review_existing(
    owner: UUID,
    batch: Batch,
    group: Group,
    runtime: Runtime,
    original: dict,
    probes: dict[str, str],
    instructions: dict,
    ask: Callable[[str, dict, dict, str], tuple[dict, str]],
    load_skills: Callable[[str], dict] = skills,
    read_compare: Callable[[str], dict] | None = None,
) -> tuple[str, dict]:
    item = deepcopy(original)
    number = item["evidence"]["issue"]["number"]
    for attempt in range(3):
        stage = "initial" if attempt == 0 else f"refresh-{attempt}"
        target = group.model_copy(update={"base_sha": item["evidence"]["base_sha"]})
        outcome = verify_existing(owner, batch, target, runtime, item, probes, stage)
        review, current = outcome["review"], outcome["observed"]
        if any(c["status"] == "environment_failure" for c in review["verification"]):
            review["status"] = "environment_failure"
            review["reason"] = (
                "Contribution verification could not execute successfully"
            )
            return "operational", review
        if review["status"] != "baseline_changed" or attempt == 2:
            record(
                owner, f"{batch.id}-issue-{number}-review-evidence", item["evidence"]
            )
            return "existing_review", review
        key = f"{batch.id}-issue-{number}-baseline-{attempt + 1}"
        refresh = saved(owner, key)
        if refresh is None:
            new_instructions = load_skills(current["base_sha"])["existing_instructions"]
            if {k: v for k, v in new_instructions.items() if k != "base_sha"} != {
                k: v for k, v in instructions.items() if k != "base_sha"
            }:
                review["status"] = "stale"
                review["next_step"] = (
                    "Contribution policy changed; reassess with current skills"
                )
                return "existing_review", review
            if read_compare is None:
                github = GitHub(secret_sync("fastmcp-triage-gh-token"))

                def read(endpoint: str) -> dict:
                    value = github.request(endpoint)
                    if not isinstance(value, dict):
                        raise ValueError("Expected a GitHub comparison object")
                    return value
            else:
                read = read_compare

            try:
                context = refresh_context(item, current, read)
            except ValueError:
                review["next_step"] = (
                    "Baseline diff needs a full assessment on the next intake"
                )
                return "existing_review", review
            refresh = {
                "context": context,
                "evidence": current,
                "instructions": new_instructions,
            }
            record(owner, key, refresh)
        assessment, run_id = ask(
            "assess",
            refresh["instructions"],
            refresh["context"],
            f"issue-{number}-baseline-{attempt + 1}-assess",
        )
        item = {
            "evidence": refresh["evidence"],
            "route": refresh["context"]["route"],
            "assessment": assessment,
            "group_rationale": original["group_rationale"],
        }
        instructions = refresh["instructions"]
        if assessment["decision"] != "existing_review":
            record(
                owner, f"{batch.id}-issue-{number}-review-evidence", item["evidence"]
            )
            destination = {
                "environment_failure": "operational",
                "prune": "pruning",
                "skip": "unchanged",
                "evidence_needed": "evidence",
            }.get(assessment["decision"], "decisions")
            return destination, {
                "issue_number": number,
                **assessment,
                "assessment_run_id": run_id,
            }
    raise AssertionError("Bounded baseline review did not return")


def verify_branch(ref: AdmissionRef, admission: Admission, parent_id: UUID) -> dict:
    """Verify the contribution an assessment pointed to, and retain the result."""
    output = resolve_assessment(admission, parent_id)
    if output is None or output[0] != "verify":
        raise ValueError("Verification requires the selected verification branch")
    if redirect_unadmitted(admission, output)[0] != "verify":
        return {"status": "not_admitted"}
    item = assessed_item(admission, output)
    with tempfile.TemporaryDirectory(prefix="fastmcp-native-verify-") as temporary:
        intake_tools(Path(temporary))
        result = verify_existing(
            ref.owner,
            admission.batch,
            admission.group,
            admission.runtime,
            item,
            admission.requested.verification_probes,
            stage=ref.key.rsplit("-native-", 1)[1],
            retry_key=str(parent_id),
        )
    record(
        ref.owner,
        ref.key + "-verification",
        {"run_id": current_run(), "result": result},
    )
    return result


def current_run() -> str:
    context = FlowRunContext.get()
    assert context is not None and context.flow_run is not None
    return str(context.flow_run.id)


@flow(name="fastmcp-triage-verify", timeout_seconds=6900)
def triage_verify(ref: AdmissionRef) -> dict:
    admission, parent_id, _, _ = worker_admission(ref, "verify")
    return verify_branch(ref, admission, parent_id)


def reproduction_destination(decision: str) -> str:
    """Review bin for a reproduction outcome.

    A reproduction that hands the call to a maintainer is a decision, not missing
    evidence; the Slack outcome labels each evidence item by its decision.
    """
    return {"environment_failure": "operational", "maintainer": "decisions"}.get(
        decision, "evidence"
    )


def finalize(
    ref: AdmissionRef,
    admission: Admission,
    parent_id: UUID,
    observation: dict,
    verification: dict | None = None,
) -> dict:
    """Bin the plan's outcome for one issue and retain it.

    `verification` is the verify branch's result when it ran in this process;
    without it, the result a separate verify deployment retained is checked
    against that completed child run.
    """
    number = admission.requested.issue_number
    output = resolve_assessment(admission, parent_id)
    destination = "operational"
    stage, outcome, decision = "assess", None, None
    result: dict = {
        "issue_number": number,
        "reason": "Assessment did not produce a usable decision",
        "native_run_id": str(parent_id),
    }
    if output is not None:
        output = redirect_unadmitted(admission, output)
        assessed_item(admission, output)
        branch, assessment = output
        decision = assessment.get("decision")
        if branch in {"record", "blocked"}:
            destination = {
                "prune": "pruning",
                "evidence_needed": "evidence",
                "skip": "unchanged",
                "environment_failure": "operational",
            }.get(assessment["decision"], "decisions")
            result = {"issue_number": number, **assessment}
        elif branch == "reproduce":
            stage = "reproduce"
            reproduced = selected_output(parent_id, observation, "reproduce")
            if reproduced is None:
                result["reason"] = "Reproduction node did not produce evidence"
                result["assessment"] = assessment
            else:
                reproduction = Reproduction.model_validate(reproduced[1]).model_dump(
                    mode="json"
                )
                if reproduction["base_sha"] != admission.group.base_sha:
                    raise ValueError("Reproduction used a different baseline")
                destination = reproduction_destination(reproduction["decision"])
                outcome = reproduction["decision"]
                result = {
                    "issue_number": number,
                    "assessment": assessment,
                    **reproduction,
                }
        elif branch == "verify" and verification is not None:
            stage = "verify"
            result = verification["review"]
            destination = verified_destination(result)
            outcome = result.get("status")
        elif branch == "verify":
            stage = "verify"
            verified = selected_output(parent_id, observation, "verify")
            if verified is None or verified[0] != "completed":
                result["reason"] = "Contribution verification did not complete"
                result["assessment"] = assessment
            else:
                retained = saved(ref.owner, ref.key + "-verification")
                if (
                    retained is None
                    or retained["run_id"] != verified[1]["child_flow_run_id"]
                ):
                    raise ValueError("Missing exact verification child outcome")
                with get_client(sync_client=True) as client:
                    child = client.read_flow_run(UUID(retained["run_id"]))
                if (
                    child.state is None
                    or not child.state.is_completed()
                    or child.deployment_id != admission.runtime.triage_verify_id
                    or child.deployment_version != admission.runtime.source_sha
                    or child.parameters != {"ref": ref.model_dump(mode="json")}
                ):
                    raise ValueError(
                        "Verification outcome does not match its completed deployment"
                    )
                result = retained["result"]["review"]
                destination = verified_destination(result)
                outcome = result.get("status")
    final = {
        "destination": destination,
        "result": result,
        "native_run_id": str(parent_id),
        "finalizer_run_id": current_run(),
    }
    record(ref.owner, ref.key + "-outcome", final)
    record(parent_id, ref.key + "-outcome", final)
    announce_stage(
        number,
        {
            "stage": stage,
            "decision": decision,
            "outcome": outcome if isinstance(outcome, str) else None,
            "destination": destination,
        },
    )
    return final


def announce_stage(number: int, summary: dict) -> None:
    """Tell the floor which stage an item last went through and how it came out.

    Reproduce runs as a node inside the plan and verify runs inside intake, so
    neither shows up as its own flow run; finalize sets the stage in the same
    branch that handles it. Only enum values leave: no free text from the issue.
    """
    try:
        emit_event(
            event="fastmcp.triage.stage",
            resource={"prefect.resource.id": f"fastmcp.triage.stage.{number}"},
            payload={"number": number, **summary},
        )
    except Exception as error:  # noqa: BLE001 - visibility only, never fatal
        get_run_logger().warning("Stage event failed: %s", error)


def verified_destination(review: dict) -> str:
    if any(
        value["status"] == "environment_failure" for value in review["verification"]
    ):
        review["status"] = "environment_failure"
        return "operational"
    return "existing_review"


@flow(name="fastmcp-triage-finalize", timeout_seconds=300)
def triage_finalize(ref: AdmissionRef) -> dict:
    admission, parent_id, _, observation = worker_admission(ref, "finalize")
    return finalize(ref, admission, parent_id, observation)


def settle_native(
    ref: AdmissionRef, admission: Admission, run_id: UUID, observation: dict
) -> dict | None:
    """Verify and bin a finished plan run here, in intake.

    These used to be DeploymentNodes in the plan, but a DeploymentNode can't
    wait on the assessment: Cloud passes only `parameters` to its child run.
    """
    output = resolve_assessment(admission, run_id)
    if output is None:
        return None
    verification = None
    if redirect_unadmitted(admission, output)[0] == "verify":
        retained = saved(ref.owner, ref.key + "-verification")
        verification = (
            retained["result"]
            if retained is not None
            else verify_branch(ref, admission, run_id)
        )
    return finalize(ref, admission, run_id, observation, verification)


def run_native_stage(
    owner: UUID, admission: Admission, stage: str
) -> tuple[str, dict, dict]:
    runtime = admission.runtime
    plan = runtime.triage_plan
    if plan is None:
        raise ValueError("Native triage plan is not configured")
    batch = admission.batch
    number = admission.requested.issue_number
    key = f"{batch.id}-issue-{number}-native-{stage}"
    owner_alive(owner, batch.expires_at)
    active = api("GET", f"/flows/{plan.flow_id}/execution-plan")
    if active["active_version"]["id"] != str(plan.version_id):
        raise ValueError("Native triage plan changed since batch configuration")
    prior_intent = saved(owner, key + "-intent")
    reused = find_native_result(admission) if prior_intent is None else None
    if reused is not None:
        call = {
            "role": "triage",
            "run_id": reused["native_run_id"],
            "plan_version": str(plan.version_id),
            "reused": True,
        }
        record(owner, key + "-agent-run", call)
        return reused["destination"], reused["result"], call
    raw = admission.model_dump(mode="json")
    record(owner, key, raw)
    ref = AdmissionRef(owner=owner, key=key, binding=digest(raw))
    intent: dict | None = prior_intent
    if intent is None:
        parameters = {
            "reproduce_request": {
                **admission.reproduce_request,
                "allowed": admission.requested.mode != "review"
                and admission.item["route"]["route"] != "review_existing",
            },
        }
        parameters["assess_request"] = admission.request
        intent = {
            "parameters": parameters,
            "parameters_sha256": digest(parameters),
            "idempotency_key": key + "-" + digest(parameters),
        }
        record(owner, key + "-intent", intent)
    created = api(
        "POST",
        f"/flows/{plan.flow_id}/execution-plan/runs",
        {
            "name": key,
            "parameters": intent["parameters"],
            "idempotency_key": intent["idempotency_key"],
        },
    )
    run_id = UUID(created["id"])
    call = {
        "role": "triage",
        "run_id": str(run_id),
        "plan_version": str(plan.version_id),
    }
    record(owner, key + "-agent-run", call)
    while True:
        owner_alive(owner, batch.expires_at)
        with get_client(sync_client=True) as client:
            run = client.read_flow_run(run_id)
        if run.state is not None and run.state.is_final():
            break
        time.sleep(5)
    observation = api("GET", f"/flow_runs/{run_id}/execution-plan")
    if (
        observation["snapshot"]["execution_plan_version_id"] != str(plan.version_id)
        or run.flow_id != plan.flow_id
        # Parameters come back from the API through JSON, so compare digests:
        # an in-memory value that isn't JSON-native (an int dict key) would
        # otherwise never equal its own round-trip and discard a finished run.
        or digest(run.parameters) != intent["parameters_sha256"]
    ):
        raise ValueError("Native run changed the pinned admission")
    outcome = saved(owner, key + "-outcome")
    if outcome is None:
        outcome = settle_native(ref, admission, run_id, observation)
    else:
        outcome = verified_outcome(ref, admission, run_id)
    if outcome is None:
        record(
            owner, key + "-failure", {"run_id": str(run_id), "observation": observation}
        )
        return (
            "operational",
            {
                "issue_number": number,
                "reason": "Native triage ended without a retained final decision",
                "native_run_id": str(run_id),
            },
            call,
        )
    if run.state is not None and run.state.is_completed():
        retain_native_result(ref, admission, outcome)
    return outcome["destination"], outcome["result"], call


def run_native_triage(
    owner: UUID, admission: Admission
) -> tuple[str, dict, list[dict], dict]:
    calls = []
    number = admission.requested.issue_number
    for attempt in range(3):
        stage = "initial" if attempt == 0 else f"refresh-{attempt}"
        destination, result, call = run_native_stage(owner, admission, stage)
        calls.append(call)
        if (
            destination != "existing_review"
            or result.get("status") != "baseline_changed"
            or attempt == 2
        ):
            break
        key = f"{admission.batch.id}-issue-{number}-native-{stage}-verification"
        verified = saved(owner, key)
        if verified is None:
            raise ValueError("Missing native baseline verification evidence")
        current = verified["result"]["observed"]
        instructions = skills(current["base_sha"])["existing_instructions"]
        if {k: v for k, v in instructions.items() if k != "base_sha"} != {
            k: v
            for k, v in admission.request["instructions"].items()
            if k != "base_sha"
        }:
            result["status"] = "stale"
            result["next_step"] = (
                "Contribution policy changed; reassess with current skills"
            )
            break
        github = GitHub(secret_sync("fastmcp-triage-gh-token"))

        def read(endpoint: str) -> dict:
            value = github.request(endpoint)
            if not isinstance(value, dict):
                raise ValueError("Expected a GitHub comparison object")
            return value

        try:
            projected = refresh_context(
                {**admission.item, "assessment": result["assessment"]}, current, read
            )
        except ValueError:
            result["next_step"] = (
                "Baseline diff needs a full assessment on the next intake"
            )
            break
        admission = admission.model_copy(
            update={
                "group": admission.group.model_copy(
                    update={"base_sha": current["base_sha"]}
                ),
                "item": {
                    "evidence": current,
                    "route": projected["route"],
                    "group_rationale": admission.item["group_rationale"],
                },
                "request": {
                    "instructions": instructions,
                    "context": {**projected, "mode": admission.requested.mode},
                },
            }
        )
    evidence = admission.item["evidence"]
    record(
        owner,
        f"{admission.batch.id}-issue-{number}-review-evidence",
        evidence,
    )
    return destination, result, calls, evidence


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


# Delivery outcomes where nothing new was posted because a review of this exact
# head and baseline already stands.
KEPT = {"unchanged_feedback", "kept_existing_review"}


class PartialReviewDelivery(RuntimeError):
    """Delivery failed after some reviews were already public."""

    def __init__(self, reason: str, posted: list[dict]):
        super().__init__(reason)
        self.posted = posted


@task(retries=2, retry_delay_seconds=[2, 5], persist_result=False)
def deliver_reviews(
    owner: UUID,
    batch: Batch,
    group: Group,
    runtime: Runtime,
    outcome: dict,
    evidence: dict,
) -> dict:
    app = runtime.reviewer_app
    if not runtime.publish_reviews or app is None:
        raise ValueError("Review publication is not configured")
    number = outcome["issue_number"]
    independent = saved(owner, f"{batch.id}-issue-{number}-triage-review")
    if independent is None:
        raise ValueError("Independent review record is not readable yet")
    if independent["run_id"] != outcome["triage_review_run_id"]:
        raise ValueError(
            f"Review came from run {outcome['triage_review_run_id']}, "
            f"but the retained independent review is run {independent['run_id']}"
        )
    if independent["result"] != outcome["adversarial_review"]:
        raise ValueError("Review differs from retained independent evidence")
    verified = outcome.get("verification", [])
    if len({v["pr_number"] for v in verified}) != len(verified):
        raise ValueError("Review publication needs distinct verified contributions")
    if not verified:
        return {
            "posted": [],
            "skipped": [{"reason": "No verified contribution selected"}],
        }
    originals = {pr["number"]: pr for pr in evidence["prs"]}
    receipts = []
    skipped = []
    with review_client(app, secret_sync(app.private_key_block)) as github:
        try:
            for check in verified:
                owner_alive(owner, batch.expires_at)
                pr = originals[check["pr_number"]]
                if pr["state"] != "open" or pr.get("merged") or held(pr):
                    skipped.append(
                        {
                            "pr_number": pr["number"],
                            "reason": "Closed, merged, draft or held contribution",
                        }
                    )
                    continue
                if check["status"] != "verification_recorded":
                    skipped.append(
                        {
                            "pr_number": pr["number"],
                            "reason": "Current contribution verification is incomplete",
                        }
                    )
                    continue
                if (
                    check["status"] != "verification_recorded"
                    or check["head_sha"] != pr["head_sha"]
                    or check["baseline_sha"] != evidence["base_sha"]
                ):
                    raise EvidenceChanged(
                        "Contribution verification is unavailable or stale"
                    )
                body = review_body(
                    pr["number"], check["head_sha"], check["baseline_sha"], outcome
                )
                revision = digest(
                    [check["head_sha"], check["baseline_sha"], app.slug, body]
                )[:24]
                key = f"{batch.id}-pr-{pr['number']}-review-{revision}"
                receipt = saved(owner, key)
                suppressed = receipt is not None and receipt.get("status") in KEPT
                if receipt is not None:
                    expected = (
                        {
                            "pr_number": pr["number"],
                            "verified_head_sha": check["head_sha"],
                            "verified_baseline_sha": check["baseline_sha"],
                        }
                        if suppressed
                        else {
                            "pr_number": pr["number"],
                            "head_sha": check["head_sha"],
                            "baseline_sha": check["baseline_sha"],
                            "reviewer_login": app.slug + "[bot]",
                        }
                    )
                    if any(
                        receipt.get(name) != value for name, value in expected.items()
                    ):
                        raise ValueError(
                            "Retained publication receipt has a different revision"
                        )
                if receipt is None or suppressed:

                    def guard() -> None:
                        owner_alive(owner, batch.expires_at)
                        fresh = collect(number, group.branch)
                        if review_revision(
                            before_delivery(fresh, receipts, app.slug + "[bot]")
                        ) != review_revision(
                            before_delivery(evidence, receipts, app.slug + "[bot]")
                        ):
                            raise EvidenceChanged(
                                "Issue or contribution changed after review"
                            )

                    with claim_work(
                        [f"fastmcp-pr-{pr['number']}-review"], owner, batch.expires_at
                    ):
                        receipt = post_review(
                            github,
                            pr["number"],
                            check["head_sha"],
                            check["baseline_sha"],
                            app.slug + "[bot]",
                            body,
                            guard,
                        )
                    record(owner, key, receipt)
                if receipt["status"] in KEPT:
                    skipped.append(receipt)
                else:
                    receipts.append(receipt)
        except (
            ValueError,
            RuntimeError,
            TimeoutError,
            httpx.HTTPError,
            OSError,
        ) as error:
            if isinstance(error, EvidenceChanged):
                raise EvidenceChanged(str(error), receipts) from error
            if not receipts:
                raise
            # Keep reviews that are already public visible to the queue.
            raise PartialReviewDelivery(str(error), receipts) from error
    return {"posted": receipts, "skipped": skipped}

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

from flows.agentic_artifacts import plain, published_reviews, retain_markdown
from flows.agentic_assign import (
    DECISION_TYPE,
    apply_assignments,
    decision_record,
    failed_gate_runs,
    plan_assignments,
)
from flows.agentic_assign import (
    next_step as assignment_step,
)
from flows.agentic_assign import summary as assignment_summary
from flows.agentic_backlog import (
    Intake,
    due,
    handled_key,
    handoffs,
    inventory,
    settle,
)
from flows.agentic_burst import burst, burst_config, burst_line
from flows.agentic_claims import claim_work
from flows.agentic_digest import record_next_step
from flows.agentic_freshness import revalidate
from flows.agentic_github import REPOSITORY, can_write
from flows.agentic_intake import evidence_revision, upgrade_policy_outcomes
from flows.agentic_labels import (
    CONFIG_VARIABLE,
    admission_labels,
    apply_writes,
    cleared_by_person,
    mode,
    summary,
    triage_labels,
)
from flows.agentic_outcome import next_steps, subjects
from flows.agentic_review_app import (
    ASSIGN_PERMISSIONS,
    LABEL_PERMISSIONS,
    RERUN_PERMISSIONS,
    review_client,
)
from flows.agentic_stack import same_json
from flows.agentic_stack_policy import Batch
from flows.agentic_stack_runtime import (
    Runtime,
    collect,
    gh_api,
    intake_tools,
    secret_sync,
)
from flows.agentic_vouch import (
    PASSWORD_BLOCK,
    VOUCH,
    SpaceStore,
    burst_record,
    load_standing,
    vouch_config,
)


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
    author, as the triage GitHub App (see `flows.agentic_assign`).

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

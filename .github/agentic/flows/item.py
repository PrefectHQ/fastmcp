"""The steps of triage's item plan: one issue per run.

    prepare -> assess -> reproduce | verify -> settle -> review -> deliver

The code steps run at the commit the plan was published from, so a run never
mixes versions of triage's own code, and a deploy never strands a run halfway.
Each run judges one snapshot of the issue, taken by prepare. If the issue or a
PR moves during the run, its outcome says so (stale) and the GitHub event for
that change starts the next run.

verify is the step that runs contributor code, so it gets no credentials: it
holds nothing worth taking. prepare, settle and deliver read GitHub and Prefect
with the code-node service account. deliver is the only step that writes.
"""

from __future__ import annotations

import hashlib
import io
import os
import shutil
import subprocess
import tarfile
import tempfile
import time
import urllib.request
from copy import deepcopy
from datetime import UTC, datetime, timedelta
from pathlib import Path
from uuid import UUID, uuid4

from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import ArtifactCreate
from prefect.client.schemas.filters import ArtifactFilter
from prefect.client.schemas.sorting import ArtifactSort
from prefect.events import emit_event

from flows import evidence as gather
from flows import instructions
from flows.assessment import (
    FAILED_DELIVERIES,
    KEPT,
    SETTLED_POLICY,
    UNSETTLED_STATUSES,
    Group,
    Item,
    change_kind,
    claim_work,
    evidence_revision,
    settled_key,
    summary,
    unadmitted_selection,
    verification_specs,
)
from flows.github import (
    EvidenceChanged,
    GitHub,
    before_delivery,
    held,
    policy_outcome,
    post_review,
    review_body,
    review_client,
    route_intake,
)
from flows.memory import WorkClaims, work_claims
from flows.plans import (
    REPAIR_PREFIX,
    Assessment,
    Reproduction,
    TriageReview,
    apply_disposition,
    digest,
    requires_review,
)
from flows.pr_review import still_stands
from flows.runtime import assessment_context, secret_sync
from flows.settings import ReviewApp
from flows.settings import load as load_settings

POLICY_ROUTES = {
    "closed": "unchanged",
    "claimed": "decisions",
    "restricted_review": "decisions",
    "evidence_needed": "evidence",
    "retry": "operational",
}
RECORDED = {
    "prune": "pruning",
    "evidence_needed": "evidence",
    "skip": "unchanged",
    "environment_failure": "operational",
}
# Pinned: "latest" redirects to a release before the conda-forge CDN serves it.
MICROMAMBA = (
    "https://conda.anaconda.org/conda-forge/linux-64/micromamba-2.10.0-1.tar.bz2"
)
MICROMAMBA_SHA256 = "ac4e93e4e20c41525042e7c789efc6a3a615a954dfed52afebe83ddafe4199ad"


def _github() -> GitHub:
    return GitHub(secret_sync("fastmcp-triage-gh-token"))


def finished(
    number: int, destination: str, result: dict, evidence: dict | None
) -> dict:
    return {
        "done": {
            "issue_number": number,
            "destination": destination,
            "result": result,
            "evidence": evidence,
        }
    }


def reviewer(settings: dict) -> str | None:
    app = settings.get("reviewer_app")
    return f"{app['slug']}[bot]" if app else None


def revision(
    evidence: dict, route: dict, requested: Item, settings: dict
) -> str | None:
    """What a settled outcome is reused under: the evidence and the ask, never our code.

    None when the evidence can't be read that way; such an item is never reused.
    Bump SETTLED_POLICY to redo settled items on purpose.
    """
    try:
        seen = evidence_revision(evidence, reviewer(settings))
    except (ValueError, KeyError, TypeError, AttributeError):
        return None
    return keyed(seen, route, requested, settings)


def keyed(seen: str, route: dict, requested: Item, settings: dict) -> str:
    return digest(
        {
            "evidence": seen,
            # The route comes from the evidence; its label fields would bring back
            # triage's own area label, which evidence_revision drops.
            "policy_version": route.get("policy_version"),
            "settled_policy": SETTLED_POLICY,
            "requested": requested.model_dump(mode="json"),
            "publish_reviews": bool(settings.get("publish_reviews")),
        }
    )


def same_changes_revision(
    evidence: dict,
    route: dict,
    requested: Item,
    settings: dict,
    reviewed: dict[int, str] | None = None,
) -> str | None:
    """`revision` with each PR named by the change it makes, not by its newest commit.

    `reviewed` gives the head a PR was reviewed at when its newest one makes the same
    change, so catching up with main finds the outcome that was already settled.
    """
    value = deepcopy(evidence)
    for pr in value.get("prs") or []:
        pr.pop("base_sha", None)
        pr["head_sha"] = (reviewed or {}).get(pr["number"], pr.get("head_sha"))
        pr["timeline"] = [
            event
            for event in pr.get("timeline") or []
            if event.get("event") not in ("committed", "head_ref_force_pushed")
        ]
    return revision(value, route, requested, settings)


def reviewed_heads(github: GitHub, evidence: dict, login: str | None) -> dict[int, str]:
    """PRs whose newest head only repeats what our last review of them judged."""
    found = {}
    for pr in evidence.get("prs") or []:
        own = [
            review
            for review in pr.get("reviews") or []
            if login and (review.get("user") or {}).get("login") == login
        ]
        latest = max(own, key=lambda review: review["id"], default=None)
        if (
            latest
            and latest.get("commit_id") != pr["head_sha"]
            and still_stands(
                github, latest, pr["number"], pr["base_sha"], pr["head_sha"]
            )
        ):
            found[pr["number"]] = latest["commit_id"]
    return found


def is_settled(destination: str, result: dict) -> bool:
    """Whether an outcome can stand for its revision without a new look."""
    if destination == "operational" or result.get("status") in UNSETTLED_STATUSES:
        return False
    review = result.get("adversarial_review")
    if destination != "unchanged" and not isinstance(review, dict):
        return False
    if isinstance(review, dict) and review.get("decision") == "repair_evidence":
        return False
    if str(result.get("question") or "").startswith(REPAIR_PREFIX):
        return False
    delivery = result.get("review_delivery")
    return not (
        isinstance(delivery, dict) and delivery.get("status") in FAILED_DELIVERIES
    )


def find_settled(number: int, key: str | None, field: str = "revision") -> dict | None:
    if key is None:
        return None
    with get_client(sync_client=True) as client:
        found = client.read_artifacts(
            artifact_filter=ArtifactFilter(key={"any_": [settled_key(number)]}),
            sort=ArtifactSort.CREATED_DESC,
            limit=1,
        )
    data = found[0].data if found else None
    if (
        isinstance(data, dict)
        and data.get("issue_number") == number
        and data.get(field) == key
        and isinstance(data.get("result"), dict)
        and isinstance(data.get("destination"), str)
        and is_settled(data["destination"], data["result"])
    ):
        return data
    return None


def keep_settled(
    number: int,
    key: str | None,
    destination: str,
    result: dict,
    base: str,
    run: str,
    same_changes: str | None = None,
) -> None:
    if key is None or not is_settled(destination, result):
        return
    kept = {
        k: v
        for k, v in result.items()
        # Delivery receipts belong to the run that posted them.
        if k not in {"review_delivery", "published_reviews", "reused_from"}
    }
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key=settled_key(number),
                type="fastmcp-stack-controller",
                data={
                    "issue_number": number,
                    "revision": key,
                    "same_changes_revision": same_changes,
                    "destination": destination,
                    "result": kept,
                    "batch_id": run,
                    "controller_run_id": run,
                    "baseline_sha": base,
                },
            )
        )


def announce(number: int, stage: str, outcome: object, destination: str) -> None:
    """Tell the floor which stage an item went through. Only enum values leave."""
    try:
        emit_event(
            event="fastmcp.triage.stage",
            resource={"prefect.resource.id": f"fastmcp.triage.stage.{number}"},
            payload={
                "number": number,
                "stage": stage,
                "outcome": outcome if isinstance(outcome, str) else None,
                "destination": destination,
            },
        )
    except Exception:  # noqa: BLE001 - visibility only, never fatal
        pass


def current_run() -> str:
    return os.environ.get("PREFECT__FLOW_RUN_ID") or "item-plan"


def holder() -> UUID:
    """Who holds a concurrency lease: this run when the sandbox says, else a new id."""
    try:
        return UUID(current_run())
    except ValueError:
        return uuid4()


def prepare(item: dict, settings: dict) -> dict:
    """Snapshot the issue, route it, and either finish it or ask the agents.

    Returns `done`, or `assess_request`, `reproduce_request` and `state`.
    """
    number = int(item["issue_number"])
    requested = Item(
        issue_number=number,
        mode=item.get("mode", "mre"),
        verification_probes=item.get("probes") or {},
    )
    branch = item.get("branch") or "main"
    claims = work_claims(load_settings(), f"item-{number}-{item['key']}")
    if (held_by := claims.claim(number)) is not None:
        route = {
            "route": "claimed",
            "reason": "Another agent holds a live claim; do not launch competing work",
            "held_by": held_by,
        }
        return finished(number, "decisions", policy_outcome(number, route), None)
    try:
        return routed(number, requested, branch, item, settings, claims)
    except Exception:
        # A claim left behind turns the intake retries into "another agent holds
        # a live claim" records until it expires.
        claims.release(number, "operational")
        raise


def routed(
    number: int,
    requested: Item,
    branch: str,
    item: dict,
    settings: dict,
    claims: WorkClaims,
) -> dict:
    """Prepare's work once this run holds the issue's claim."""
    github = _github()
    evidence = gather.collect(github.request, number, branch)
    route = route_intake(evidence)
    if route["route"] in POLICY_ROUTES:
        destination = POLICY_ROUTES[route["route"]]
        claims.release(number, destination)
        return finished(number, destination, policy_outcome(number, route), evidence)
    key = revision(evidence, route, requested, settings)
    previous = find_settled(number, key)
    if previous is None and (
        heads := reviewed_heads(github, evidence, reviewer(settings))
    ):
        previous = find_settled(
            number,
            same_changes_revision(evidence, route, requested, settings, heads),
            "same_changes_revision",
        )
    if previous is not None:
        claims.release(number, previous["destination"])
        result = {
            **previous["result"],
            "reused_from": {
                "batch_id": previous.get("batch_id"),
                "controller_run_id": previous.get("controller_run_id"),
                "baseline_sha": previous.get("baseline_sha"),
            },
        }
        return finished(number, previous["destination"], result, evidence)
    bundles = instructions.load(github.request, evidence["base_sha"])
    rationale = item.get("rationale") or "Triage this item using repository policy."
    record = {"evidence": evidence, "route": route, "group_rationale": rationale}
    projected = assessment_context(record)
    claims.progress(number, "assessing")
    existing = route["route"] == "review_existing"
    return {
        "assess_request": {
            "instructions": bundles[
                "existing_instructions" if existing else "assess_instructions"
            ],
            "context": {**projected, "mode": requested.mode},
        },
        "reproduce_request": {
            "instructions": bundles["reproduce_instructions"],
            "context": projected,
            "allowed": requested.mode != "review" and not existing,
        },
        "state": {
            "issue_number": number,
            "requested": requested.model_dump(mode="json"),
            "branch": branch,
            "item": record,
            "revision": key,
            "same_changes_revision": same_changes_revision(
                evidence, route, requested, settings
            ),
            "settings": settings,
            "fence": claims.fences.get(number),
            "worker": claims.worker,
        },
    }


def micromamba() -> bytes:
    """The pinned micromamba archive, checked against its conda-forge hash."""
    for attempt in range(3):
        try:
            with urllib.request.urlopen(MICROMAMBA, timeout=120) as response:
                data = response.read()
            break
        except OSError:
            if attempt == 2:
                raise
            time.sleep(5 * (attempt + 1))
    if hashlib.sha256(data).hexdigest() != MICROMAMBA_SHA256:
        raise RuntimeError("micromamba archive does not match its pinned hash")
    return data


def install_git(directory: Path) -> str:
    """git from conda-forge, for a code node that has none and no root."""
    if found := shutil.which("git"):
        return found
    directory.mkdir(parents=True, exist_ok=True)
    archive = tarfile.open(fileobj=io.BytesIO(micromamba()), mode="r:bz2")
    with archive:
        archive.extractall(directory, filter="data")
    prefix = directory / "git"
    for attempt in range(3):
        try:
            subprocess.run(
                [str(directory / "bin" / "micromamba"), "create", "-y", "-q"]
                + ["-p", str(prefix), "-c", "conda-forge", "git"],
                env={**os.environ, "MAMBA_ROOT_PREFIX": str(directory / "root")},
                check=True,
                capture_output=True,
                timeout=600,
            )
            break
        except subprocess.CalledProcessError:
            if attempt == 2:
                raise
    os.environ["PATH"] = f"{prefix / 'bin'}{os.pathsep}{os.environ['PATH']}"
    return str(prefix / "bin" / "git")


def verify(assessment: dict, state: dict) -> dict:
    """Run the selected contributions' tests on base and head.

    Contributor code runs here, so this step gets no credentials.
    """
    from flows.verification import install_tools
    from flows.verification import verify as run_tests

    checked = Assessment.model_validate(assessment).model_dump(mode="json")
    item = {**state["item"], "assessment": checked}
    evidence = item["evidence"]
    group = Group(
        name="item",
        rationale=str(state["item"]["group_rationale"])[:2000],
        branch=state["branch"],
        base_sha=evidence["base_sha"],
        items=[Item.model_validate(state["requested"])],
    )
    probes = state["requested"].get("verification_probes") or {}
    results = []
    with tempfile.TemporaryDirectory(prefix="fastmcp-item-verify-") as temporary:
        root = Path(temporary)
        try:
            specs = verification_specs(group, item, probes)
        except ValueError as error:
            return {"checked": {"assessment": checked, "error": str(error)[:2000]}}
        if specs:
            install_git(root / "git")
            install_tools.fn(root / "tools")
        for spec in specs:
            work = root / f"pr-{spec.pr_number}"
            work.mkdir()
            try:
                outcome = run_tests(spec, work)
            except (
                RuntimeError,
                ValueError,
                OSError,
                subprocess.SubprocessError,
            ) as error:
                outcome = {
                    "spec": spec.model_dump(mode="json"),
                    "status": "environment_failure",
                    "reason": str(error)[:2000],
                    "usage": {},
                }
            results.append(summary({"run_id": current_run(), **outcome}))
    return {"checked": {"assessment": checked, "verification": results}}


def verified_review(
    item: dict, results: list[dict], current: dict, login: str | None = None
) -> tuple[str, dict]:
    evidence = item["evidence"]
    status = "verification_recorded" if results else "history_review_recorded"
    next_step = (
        "Review executed tests and failures against the established contract; "
        "full-suite and composition checks remain separate"
        if results
        else "Review the assessment of merged contributions and subsequent history; "
        "no unmerged contribution was sent to verification"
    )
    if any(r["status"] == "evidence_needed" for r in results):
        status = "evidence_needed"
        next_step = (
            "Repair the verification inputs. For baseline collection failures, supply "
            "a standalone baseline-compatible behavior probe in verification_probes. "
            "For input_mutation, fix the tests that modified the listed inputs. "
            "Collection errors never establish a fix."
        )
    if not results and any(not pr["merged"] for pr in evidence["prs"]):
        status = "verification_selection_required"
        next_step = "Review why assessment selected no contribution for execution; no tests were run"
    if outside := unadmitted_selection(item):
        listed = ", ".join(f"#{n}" for n in outside)
        status = "verification_selection_outside_route"
        next_step = (
            f"Assessment selected {listed}, which the route did not admit because it "
            "does not close this issue; no tests were run for it"
        )
    # A run judges one snapshot. A move of main alone keeps the result (the
    # snapshot's baseline is recorded with it); any other change is stale.
    stale = change_kind(evidence, current, login) == "stale"
    if stale:
        status, next_step = "stale", "The issue or a contribution changed during triage"
    review = {
        "issue_number": evidence["issue"]["number"],
        "assessment": item["assessment"],
        "route": item["route"],
        "verification": results,
        "status": status,
        "merge_ready": False,
        "next_step": next_step,
    }
    if any(r["status"] == "environment_failure" for r in results):
        review["status"] = "environment_failure"
        review["reason"] = "Contribution verification could not execute successfully"
        return "operational", review
    # Intake runs a stale item again, so asking the reviewer about it buys nothing.
    return "operational" if stale else "existing_review", review


def check_regression(reproduction: dict) -> dict:
    """Whether the reproducer's test patch applies to its baseline as tests only."""
    from flows.verification import validate_reproduction_patch

    if not reproduction.get("regression_patch"):
        return validate_reproduction_patch(reproduction)
    with tempfile.TemporaryDirectory(prefix="fastmcp-item-git-") as temporary:
        install_git(Path(temporary))
        try:
            return validate_reproduction_patch(reproduction)
        except (RuntimeError, ValueError, OSError) as error:
            return {"status": "rejected", "reason": str(error)[:2000]}


def settle(
    state: dict,
    assessment: dict | None = None,
    reproduction: dict | None = None,
    checked: dict | None = None,
) -> dict:
    """Bin the agents' outcome; ask the reviewer when it needs one.

    Returns `done`, or `review_request` and `pending`.
    """
    number = state["issue_number"]
    item = state["item"]
    base = item["evidence"]["base_sha"]
    stage, outcome = "assess", None
    destination = "operational"
    result: dict = {
        "issue_number": number,
        "reason": "A step before this one failed, so there was no outcome to settle",
    }
    try:
        if checked is not None:
            stage = "verify"
            if "error" in checked:
                result = {
                    "issue_number": number,
                    "assessment": checked["assessment"],
                    "reason": checked["error"],
                }
            else:
                current = gather.collect(_github().request, number, state["branch"])
                destination, result = verified_review(
                    {**item, "assessment": checked["assessment"]},
                    checked["verification"],
                    current,
                    reviewer(state.get("settings") or {}),
                )
                outcome = result["status"]
        elif assessment is not None:
            assessed = Assessment.model_validate(assessment).model_dump(mode="json")
            if assessed["decision"] == "reproduce":
                stage = "reproduce"
                if reproduction is None:
                    result = {
                        "issue_number": number,
                        "assessment": assessed,
                        "reason": "Reproduction node did not produce evidence",
                    }
                else:
                    found = Reproduction.model_validate(reproduction).model_dump(
                        mode="json"
                    )
                    outcome = found["decision"]
                    if found["base_sha"] != base:
                        result = {
                            "issue_number": number,
                            "assessment": assessed,
                            "reason": "Reproduction used a different baseline",
                        }
                    else:
                        destination = {
                            "environment_failure": "operational",
                            "maintainer": "decisions",
                        }.get(found["decision"], "evidence")
                        result = {
                            "issue_number": number,
                            "assessment": assessed,
                            **found,
                        }
                        if found["decision"] == "reproduced":
                            result["regression_validation"] = check_regression(found)
            elif assessed["decision"] == "existing_review":
                # The verify branch reports through `checked`; this is a selection
                # intake did not admit.
                destination = "decisions"
                result = {
                    "issue_number": number,
                    **assessed,
                    "decision": "maintainer",
                    "reason": "Assessment selected contribution verification, but intake "
                    "admitted no contribution to verify. " + assessed["reason"],
                }
            else:
                destination = RECORDED.get(assessed["decision"], "decisions")
                result = {"issue_number": number, **assessed}
    except (ValueError, RuntimeError, OSError) as error:
        destination = "operational"
        result = {
            "issue_number": number,
            "error": type(error).__name__,
            "detail": str(error)[:1000],
        }
        if isinstance(error, EvidenceChanged):
            result["status"] = "stale"
    context = None
    if requires_review(destination):
        try:
            context = assessment_context(item)
        except EvidenceChanged as error:
            destination = "operational"
            result = {
                "issue_number": number,
                "error": type(error).__name__,
                "detail": str(error)[:1000],
                "status": "stale",
            }
    announce(number, stage, outcome, destination)
    pending = {**state, "destination": destination, "result": result}
    if context is None:
        return deliver(pending)
    bundles = instructions.load(_github().request, base)
    return {
        "review_request": {
            "instructions": bundles["triage_review_instructions"],
            "context": {**context, "outcome": result},
        },
        "pending": pending,
    }


def publish(settings: dict, result: dict, evidence: dict, branch: str) -> dict:
    """Post the verified review on each open contribution, unless the issue moved."""
    app = ReviewApp.model_validate(settings["reviewer_app"])
    login = app.slug + "[bot]"
    verified = result.get("verification", [])
    if len({v["pr_number"] for v in verified}) != len(verified):
        raise ValueError("Review publication needs distinct verified contributions")
    originals = {pr["number"]: pr for pr in evidence["prs"]}
    number = result["issue_number"]
    posted: list[dict] = []
    skipped: list[dict] = []

    def guard() -> None:
        # The review names the baseline it was verified against, so main moving on
        # its own doesn't stop it; any change to the issue or a contribution does.
        fresh = gather.collect(_github().request, number, branch)
        kind = change_kind(
            before_delivery(evidence, posted, login),
            before_delivery(fresh, posted, login),
        )
        if kind not in {"unchanged", "baseline_changed"}:
            raise EvidenceChanged("Issue or contribution changed after review")

    with review_client(app, secret_sync(app.private_key_block)) as github:
        for check in verified:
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
                        "reason": "Contribution verification is incomplete",
                    }
                )
                continue
            if (
                check["head_sha"] != pr["head_sha"]
                or check["baseline_sha"] != evidence["base_sha"]
            ):
                raise EvidenceChanged("Contribution verification is stale", posted)
            body = review_body(
                pr["number"], check["head_sha"], check["baseline_sha"], result
            )
            # post_review reads the PR's reviews, then posts and folds older ones;
            # a run for another issue this PR closes must not interleave.
            deadline = datetime.now(UTC) + timedelta(minutes=10)
            try:
                lease = [f"fastmcp-pr-{pr['number']}-review"]
                with claim_work(lease, holder(), deadline):
                    receipt = post_review(
                        github,
                        pr["number"],
                        check["head_sha"],
                        check["baseline_sha"],
                        login,
                        body,
                        guard,
                    )
            except EvidenceChanged as error:
                raise EvidenceChanged(str(error), posted) from error
            (skipped if receipt["status"] in KEPT else posted).append(receipt)
    return {"posted": posted, "skipped": skipped}


def deliver(pending: dict, review: dict | None = None) -> dict:
    """Apply the reviewer's disposition, post the review, keep the settled outcome.

    The only step that writes. Without a review, an outcome that needed one is
    operational, so it is tried again rather than acted on.
    """
    settings = pending.get("settings") or {}
    number = pending["issue_number"]
    destination, result = pending["destination"], pending["result"]
    item = pending["item"]
    evidence = item["evidence"]
    run = current_run()
    if requires_review(destination) and review is None:
        destination = "operational"
        result = {
            **result,
            "reason": "The reviewer did not finish",
            "status": "environment_failure",
        }
    elif review is not None:
        checked = TriageReview.model_validate(review).model_dump(mode="json")
        destination, result = apply_disposition(
            destination, result, checked, run, item["route"]
        )
        if (
            settings.get("publish_reviews")
            and settings.get("reviewer_app")
            and destination == "existing_review"
        ):
            try:
                delivery = publish(settings, result, evidence, pending["branch"])
            except EvidenceChanged as error:
                delivery = {
                    "status": "superseded",
                    "reason": str(error)[:1000],
                    "posted": getattr(error, "posted", []),
                }
            except (ValueError, RuntimeError, TimeoutError, OSError) as error:
                delivery = {
                    "status": "failed",
                    "reason": str(error)[:1000],
                    "posted": [],
                }
                # Nothing reached the contributor: retry it, don't call it triaged.
                destination = "operational"
            result = {
                **result,
                "review_delivery": delivery,
                "published_reviews": delivery.get("posted", []),
            }
    keep_settled(
        number,
        pending["revision"],
        destination,
        result,
        evidence["base_sha"],
        run,
        pending.get("same_changes_revision"),
    )
    claims = work_claims(load_settings(), pending["worker"])
    if pending.get("fence"):
        claims.fences[number] = pending["fence"]
    claims.release(number, destination)
    return finished(number, destination, result, evidence)

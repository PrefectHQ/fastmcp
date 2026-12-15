"""Follow-through: triage keeps an item until a person clears it. No model runs.

Event automations start triage when a person opens or edits an issue or a ready PR.
Most of what happens after triage hands an item off doesn't look like that: a
maintainer assigns the issue, the issue-link gate (a bot) reopens the PR, the
reporter answers in a comment, a contributor pushes a fix. None of those start an
intake, so the hand-off line went stale and the item dropped out of view (#6585).

This pass runs every hour over every item triage owes a person something on:

- open issues labeled `needs:triage` (a person removing the label clears it),
- open issues an outside contribution says it fixes, and
- outside issues of any age that triage has no record of at all: an outage or a
  burst hold dropped their intake, or they predate triage, and nothing else would
  retry them. The triage floor lists these as lost.

It also starts the triage reviewer (`cloud-pr-review`, with `catch_up`) on any ready
PR head, a contributor's included, that has gone an hour without a review: the
review's event was dropped, its run failed, or a bot (the issue-link gate) reopened
a contributor PR, which the review automation doesn't hear. Two tries per head.

An issue whose recorded next step says triage's reviewer found the record wrong
also goes back through intake, once per issue revision and per version of the
prompts and models that produce the verdict (`verdict_code`): the reviewer's
verdict is about triage's own work, so asking a person to repair it leaves the
issue stuck (#6983). A deploy that changes only flow code doesn't buy another
try; the same plans on the same issue give the same verdict, and in the week to
12-14 that loop re-ran 7 issues 6 to 9 times each.

Before that, it marks crashed any run that has sat in Pending for an hour or in
Running for three: the managed pool sometimes never starts a run, and a stuck run
holds its issue as in flight and blocks every deploy. Crashed runs retry like any
failure, and the health check reports them.

For each, it compares the hand-off revision (`agentic_backlog.handoff_revision`:
the issue and the contributions that fix it, without triage's own labels) to the
one the last intake recorded under `fastmcp-triage-handled-<n>`. When they differ,
or the issue has no record yet, or the last run failed on an older revision of the
code, it starts the same intake an issue event would, through the issue
automation's pinned deployment and runtime. It starts at most `max_dispatch` per
pass, so a backlog drains over a few hours instead of all at once.

Nothing here writes to GitHub.
"""

from __future__ import annotations

from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from urllib.parse import quote
from uuid import UUID

from prefect import flow, get_run_logger
from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import ArtifactCreate
from prefect.client.schemas.filters import (
    ArtifactFilter,
    DeploymentFilter,
    FlowRunFilter,
    FlowRunFilterName,
    FlowRunFilterState,
    FlowRunFilterStateType,
)
from prefect.client.schemas.objects import StateType
from prefect.client.schemas.sorting import ArtifactSort
from prefect.context import FlowRunContext
from prefect.events.actions import RunDeployment
from prefect.states import Crashed

from flows.agentic_backlog import (
    MAINTAINER_ASSOCIATIONS,
    addressed,
    gated_pulls,
    handled_key,
    handoff_revision,
    open_pulls,
)
from flows.agentic_github import GitHub
from flows.agentic_health import commit_time, reviewed_head, reviewer_login
from flows.agentic_labels import TRIAGE_LABEL
from flows.agentic_pr_review import skip_reason
from flows.agentic_stack import digest
from flows.agentic_stack_runtime import secret_sync
from flows.agentic_triage_review import REPAIR_PREFIX

REPOSITORY = "PrefectHQ/fastmcp"
ISSUE_AUTOMATION = "fastmcp-triage-on-github-issue"
INTAKE_DEPLOYMENT = "cloud-triage-intake"
REVIEW_DEPLOYMENT = "fastmcp-pr-review/cloud-pr-review"
# The review automation starts a review a minute after a push and it takes about
# five; an hour is long enough that a missing review was dropped, not slow.
REVIEW_AFTER = timedelta(hours=1)
# Older PRs are backlog from before the reviewer ran, not a review it dropped.
REVIEW_WINDOW = timedelta(days=14)
MAX_REVIEW_TRIES = 2


def owed(
    read: Callable[[str], object],
    pages: Callable[[str], list[dict]],
    pulls: list[dict],
) -> dict[int, dict]:
    """Every open issue waiting on a person, as it is on GitHub now."""
    labeled = pages(
        f"repos/{REPOSITORY}/issues?state=open&labels={quote(TRIAGE_LABEL)}"
        "&sort=created&direction=asc"
    )
    issues = {
        item["number"]: item
        for item in labeled
        if isinstance(item, dict) and "pull_request" not in item
    }
    for number in sorted(addressed(pulls)):
        if number in issues:
            continue
        item = read(f"repos/{REPOSITORY}/issues/{number}")
        if (
            isinstance(item, dict)
            and item.get("state") == "open"
            and "pull_request" not in item
        ):
            issues[number] = item
    return issues


# An issue event starts intake within minutes; give it an hour before retrying.
UNSEEN_GRACE = timedelta(hours=1)


def unseen(
    pages: Callable[[str], list[dict]],
    records: Callable[[int], dict | None],
    now: datetime,
) -> dict[int, dict]:
    """Outside issues triage never recorded, so never put in any queue.

    Any age: an issue older than triage, or dropped long ago, is still open and
    still owed a next step. They wait behind every other reason to run, and the
    pass bound drains them a few at a time.
    """
    found = {}
    for item in pages(
        f"repos/{REPOSITORY}/issues?state=open&sort=created&direction=asc"
    ):
        if not isinstance(item, dict) or "pull_request" in item:
            continue
        created = item.get("created_at")
        if not created:
            continue
        age = now - datetime.fromisoformat(created.replace("Z", "+00:00"))
        if (
            age < UNSEEN_GRACE
            or (item.get("user") or {}).get("type") != "User"
            or item.get("author_association") in MAINTAINER_ASSOCIATIONS
            or TRIAGE_LABEL in {label.get("name") for label in item.get("labels") or []}
            or records(item["number"]) is not None
        ):
            continue
        found[item["number"]] = item
    return found


REPAIR = "reviewer asked for repair"


def stale(
    record: dict | None, revision: str, source_sha: str, repair: bool = False
) -> str | None:
    """Why the issue needs triage again, or None when the last run still holds."""
    if record is None or not record.get("handoff_revision"):
        return "never followed"
    if record["handoff_revision"] != revision:
        return "changed since triage"
    if record.get("status") == "operational" and record.get("source_sha") != source_sha:
        return "failed on older code"
    if repair:
        return REPAIR
    return None


PRIORITY = {
    "changed since triage": 0,
    "failed on older code": 1,
    REPAIR: 2,
    "never followed": 3,
}
# A repair re-run that comes back flagged again needs a person, not a loop: try
# once per issue revision and verdict code.
MAX_REPAIR_TRIES = 1

# Follow-through runs for one revision of one issue. Intake retries a failed issue
# up to three times itself; past that the failure alert has fired, and the next
# change to the issue starts over.
MAX_TRIES = 3


def verdict_code(runtime: dict) -> str:
    """The code that produces triage's verdicts: plan versions, not flow code."""
    plans = {
        role: (plan or {}).get("version_id")
        for role, plan in (runtime.get("plans") or {}).items()
    }
    plans["triage_plan"] = (runtime.get("triage_plan") or {}).get("version_id")
    return digest(plans)


def attempt_code(runtime: dict, repair: bool) -> str:
    """What resets the tries: any deploy for failures, a new plan for repairs.

    A failed run can be fixed by any flow change. A repair verdict comes from the
    plans, so only a new plan version is worth another repair attempt.
    """
    return verdict_code(runtime) if repair else runtime["source_sha"]


def run_name(number: int, revision: str, code: str, repair: bool = False) -> str:
    """One name per issue revision and code (`attempt_code`), so the tries reset.

    Repair re-runs get their own name, so the run that first produced the repair
    verdict (a backfill, say) doesn't count as the repair attempt.
    """
    name = f"follow-through-{number}-{revision[:12]}-{code[:8]}"
    return f"{name}-repair" if repair else name


def busy(running: list[dict], pulls: list[dict]) -> set[int]:
    """Issues an unfinished intake already covers, from that intake's parameters.

    A second intake on the same queue would refuse to start, so wait for it.
    """
    numbers: set[int] = set()
    by_pull = {
        pull["number"]: number
        for number, found in addressed(pulls).items()
        for pull in found
    }
    for parameters in running:
        config = parameters.get("config") or {}
        numbers.update(n for n in config.get("issues") or [] if isinstance(n, int))
        numbers.update(
            by_pull[n] for n in config.get("pull_requests") or [] if n in by_pull
        )
    return numbers


def plan(
    issues: dict[int, dict],
    pulls: list[dict],
    records: Callable[[int], dict | None],
    source_sha: str,
    limit: int,
    running: frozenset[int] | set[int] = frozenset(),
    tries: Callable[[int, str, bool], int] = lambda number, revision, repair: 0,
    repairs: Callable[[int], bool] = lambda number: False,
) -> dict:
    """Which issues to send back through intake this pass, oldest first."""
    due, held = [], []
    for number in sorted(issues):
        revision = handoff_revision(issues[number], pulls)
        record = records(number)
        why = stale(record, revision, source_sha)
        # Only a settled record can carry a repair verdict worth re-running; read
        # the next step for those alone, so the pass doesn't read one per issue.
        if not why and stale(record, revision, source_sha, repairs(number)):
            why = REPAIR
        if not why:
            continue
        item = {"issue_number": number, "revision": revision, "why": why}
        if number in running:
            held.append({**item, "held": "intake in flight"})
            continue
        attempt = tries(number, revision, why == REPAIR)
        if why == REPAIR and attempt >= MAX_REPAIR_TRIES:
            held.append({**item, "held": "repair re-run already tried on this code"})
            continue
        if attempt >= MAX_TRIES:
            held.append({**item, "held": f"{attempt} runs on this revision failed"})
            continue
        due.append({**item, "attempt": attempt})
    # Something moved on an issue a person was already handed comes first: that is
    # what this pass is for. Backfilling issues triage never saw can wait.
    due.sort(key=lambda item: (PRIORITY[item["why"]], item["issue_number"]))
    return {"owed": len(issues), "due": due, "held": held, "dispatch": due[:limit]}


def unreviewed(
    pulls: list[dict],
    reviewed_head: Callable[[int], str | None],
    committed_at: Callable[[str], datetime | None],
    now: datetime,
) -> list[dict]:
    """Ready PR heads the reviewer should have reviewed by now, oldest head first.

    Age comes from the head commit, not the PR's `updated_at`: comments and label
    changes move that without a new head, which would keep postponing an overdue
    review or pull an old backlog head back into the window.
    """
    found = []
    for pull in pulls:
        head = (pull.get("head") or {}).get("sha")
        if (
            not head
            or skip_reason({"merged": False, **pull}, catch_up=True)
            or reviewed_head(pull["number"]) == head
        ):
            continue
        changed = committed_at(head)
        if changed is None or not REVIEW_AFTER <= now - changed <= REVIEW_WINDOW:
            continue
        found.append({"number": pull["number"], "head": head, "changed": changed})
    found.sort(key=lambda item: item["changed"])
    return found


def review_run_name(number: int, head: str) -> str:
    return f"pr-review-catch-up-{number}-{head[:12]}"


def plan_reviews(
    heads: list[dict],
    running: set[int],
    tries: Callable[[int, str], int],
    limit: int,
) -> dict:
    """Which unreviewed heads to start a review on this pass."""
    due, held = [], []
    for item in heads:
        number, head = item["number"], item["head"]
        entry = {"pr_number": number, "head": head}
        if number in running:
            held.append({**entry, "held": "review in flight"})
            continue
        attempt = tries(number, head)
        if attempt >= MAX_REVIEW_TRIES:
            held.append({**entry, "held": f"{attempt} catch-up reviews on this head"})
            continue
        due.append({**entry, "attempt": attempt})
    return {"due": due, "held": held, "dispatch": due[:limit]}


def review_runs(deployment_id: UUID) -> tuple[set[int], Callable[[int, str], int]]:
    """PRs with an unfinished review, and how many catch-ups each head has had."""
    with get_client(sync_client=True) as client:
        runs = client.read_flow_runs(
            deployment_filter=DeploymentFilter(id={"any_": [deployment_id]}),
            flow_run_filter=FlowRunFilter(
                state=FlowRunFilterState(
                    type=FlowRunFilterStateType(
                        any_=[
                            StateType.SCHEDULED,
                            StateType.PENDING,
                            StateType.RUNNING,
                            StateType.PAUSED,
                            StateType.CANCELLING,
                        ]
                    )
                )
            ),
            limit=200,
        )
    running = {
        number
        for run in runs
        if isinstance(number := (run.parameters or {}).get("number"), int)
    }

    def count(number: int, head: str) -> int:
        with get_client(sync_client=True) as client:
            return len(
                client.read_flow_runs(
                    deployment_filter=DeploymentFilter(id={"any_": [deployment_id]}),
                    flow_run_filter=FlowRunFilter(
                        name=FlowRunFilterName(any_=[review_run_name(number, head)])
                    ),
                    limit=MAX_REVIEW_TRIES,
                )
            )

    return running, count


def dispatch_review(deployment_id: UUID, item: dict) -> UUID:
    number, head = item["pr_number"], item["head"]
    with get_client(sync_client=True) as client:
        run = client.create_flow_run_from_deployment(
            deployment_id,
            name=review_run_name(number, head),
            parameters={"number": number, "catch_up": True},
            idempotency_key=(
                f"fastmcp-pr-review-catch-up-{number}-{head[:24]}"
                f"-{item.get('attempt', 0)}"
            ),
        )
    return run.id


def handled(number: int) -> dict | None:
    with get_client(sync_client=True) as client:
        found = client.read_artifacts(
            artifact_filter=ArtifactFilter(key={"any_": [handled_key(number)]}),
            sort=ArtifactSort.CREATED_DESC,
            limit=1,
        )
    data = found[0].data if found else None
    return data if isinstance(data, dict) else None


def needs_repair(number: int) -> bool:
    """Whether the issue's recorded next step is the reviewer's repair verdict."""
    with get_client(sync_client=True) as client:
        found = client.read_artifacts(
            artifact_filter=ArtifactFilter(
                key={"any_": [f"fastmcp-triage-next-{number}"]}
            ),
            sort=ArtifactSort.CREATED_DESC,
            limit=1,
        )
    data = found[0].data if found else None
    line = data.get("line") if isinstance(data, dict) else None
    return isinstance(line, str) and line.startswith(REPAIR_PREFIX)


def intake_target() -> tuple[UUID, dict]:
    """The deployment and pinned parameters the issue automation runs intake with.

    Re-entry runs exactly what an issue event would, so a deploy repins it with
    the automations and nothing here can drift from them.
    """
    with get_client(sync_client=True) as client:
        automations = client.read_automations_by_name(ISSUE_AUTOMATION)
    if len(automations) != 1 or not automations[0].enabled:
        raise ValueError(f"Expected one enabled {ISSUE_AUTOMATION} automation")
    actions = automations[0].actions
    action = actions[0] if len(actions) == 1 else None
    if not isinstance(action, RunDeployment) or action.deployment_id is None:
        raise ValueError(f"{ISSUE_AUTOMATION} no longer runs one deployment")
    parameters = action.parameters or {}
    if not {"controller_id", "runtime"} <= set(parameters):
        raise ValueError(f"{ISSUE_AUTOMATION} lost its pinned intake parameters")
    return action.deployment_id, {
        "controller_id": parameters["controller_id"],
        "runtime": parameters["runtime"],
    }


def unfinished(deployment_id: UUID) -> list[dict]:
    """Parameters of every intake run that hasn't finished."""
    with get_client(sync_client=True) as client:
        runs = client.read_flow_runs(
            deployment_filter=DeploymentFilter(id={"any_": [deployment_id]}),
            flow_run_filter=FlowRunFilter(
                state=FlowRunFilterState(
                    type=FlowRunFilterStateType(
                        any_=[
                            StateType.SCHEDULED,
                            StateType.PENDING,
                            StateType.RUNNING,
                            StateType.PAUSED,
                            StateType.CANCELLING,
                        ]
                    )
                )
            ),
            limit=200,
        )
    return [run.parameters or {} for run in runs]


def attempts(deployment_id: UUID, runtime: dict) -> Callable[[int, str, bool], int]:
    def count(number: int, revision: str, repair: bool = False) -> int:
        code = attempt_code(runtime, repair)
        with get_client(sync_client=True) as client:
            return len(
                client.read_flow_runs(
                    deployment_filter=DeploymentFilter(id={"any_": [deployment_id]}),
                    flow_run_filter=FlowRunFilter(
                        name=FlowRunFilterName(
                            any_=[run_name(number, revision, code, repair)]
                        )
                    ),
                    limit=MAX_TRIES,
                )
            )

    return count


def dispatch(deployment_id: UUID, pinned: dict, item: dict) -> UUID:
    number = item["issue_number"]
    repair = item.get("why") == REPAIR
    code = attempt_code(pinned["runtime"], repair)
    with get_client(sync_client=True) as client:
        deployment = client.read_deployment(deployment_id)
        if deployment.name != INTAKE_DEPLOYMENT:
            raise ValueError(f"{ISSUE_AUTOMATION} points at {deployment.name}")
        run = client.create_flow_run_from_deployment(
            deployment_id,
            name=run_name(number, item["revision"], code, repair),
            parameters={
                **pinned,
                # The same queue as the issue's own events, so they share receipts.
                # A changed hand-off is the reason to run, so skip the hourly
                # cooldown intake keeps for unchanged issue metadata.
                "config": {
                    "queue": "events",
                    "max_items": 3,
                    "issues": [number],
                    "refresh_minutes": 1,
                    # And past a failed receipt on the same code: the hand-off moved,
                    # so the last failure says nothing about this revision.
                    "retry_failed": True,
                },
            },
            # One run per attempt, however many passes race to start it.
            idempotency_key=(
                f"fastmcp-follow-through-{number}-{item['revision'][:24]}"
                f"-{code[:8]}-{item.get('attempt', 0)}" + ("-repair" if repair else "")
            ),
        )
    return run.id


# A run the managed pool never started stays Pending forever, and one whose process
# died stays Running. Either holds its issue as "in flight" and blocks every deploy
# until someone notices. An hour is far past any normal start, and the longest flow
# times itself out after a little over two hours.
STUCK_AFTER = {
    StateType.PENDING: timedelta(hours=1),
    StateType.RUNNING: timedelta(hours=3),
}


def stuck(runs: list, now: datetime) -> list:
    """Runs that have sat in Pending or Running past any normal wait."""
    return [
        run
        for run in runs
        if run.state is not None
        and run.state.type in STUCK_AFTER
        and run.state.timestamp is not None
        and now - run.state.timestamp > STUCK_AFTER[run.state.type]
    ]


def reap(now: datetime) -> list[str]:
    """Mark stuck runs crashed, so their issues retry and the health check sees them."""
    with get_client(sync_client=True) as client:
        runs = client.read_flow_runs(
            flow_run_filter=FlowRunFilter(
                state=FlowRunFilterState(
                    type=FlowRunFilterStateType(any_=list(STUCK_AFTER))
                )
            ),
            limit=200,
        )
        reaped = []
        for run in stuck(runs, now):
            assert run.state is not None
            client.set_flow_run_state(
                run.id,
                Crashed(
                    message=(
                        f"{run.state.name} since {run.state.timestamp:%Y-%m-%d %H:%M}Z; "
                        "follow-through marked it crashed so it can be retried"
                    )
                ),
                force=True,
            )
            reaped.append(run.name)
    return reaped


@flow(name="fastmcp-triage-follow-through", timeout_seconds=900)
def follow_through(max_dispatch: int = 3, max_reviews: int = 2) -> dict:
    logger = get_run_logger()
    context = FlowRunContext.get()
    assert context is not None and context.flow_run is not None
    reaped = reap(datetime.now(UTC))
    for name in reaped:
        logger.warning("marked stuck run %s crashed", name)
    github = GitHub(secret_sync("fastmcp-triage-gh-token"))
    read = github.request
    pulls = open_pulls(read)
    # Hand-offs also depend on PRs the issue-link gate closed; reviews don't.
    contributed = pulls + gated_pulls(read, datetime.now(UTC))
    deployment_id, pinned = intake_target()
    source_sha = pinned["runtime"]["source_sha"]
    issues = owed(read, github.pages, contributed)
    for number, item in unseen(github.pages, handled, datetime.now(UTC)).items():
        issues.setdefault(number, item)
    found = plan(
        issues,
        contributed,
        handled,
        source_sha,
        max_dispatch,
        busy(unfinished(deployment_id), contributed),
        attempts(deployment_id, pinned["runtime"]),
        needs_repair,
    )
    started = []
    for item in found["dispatch"]:
        run_id = dispatch(deployment_id, pinned, item)
        started.append({**item, "flow_run_id": str(run_id)})
        logger.info("#%s %s: intake %s", item["issue_number"], item["why"], run_id)
    with get_client(sync_client=True) as client:
        review_id = client.read_deployment_by_name(REVIEW_DEPLOYMENT).id
    running, tries = review_runs(review_id)
    reviewer = reviewer_login()
    reviews = plan_reviews(
        unreviewed(
            pulls,
            lambda n: reviewed_head(github, reviewer, n),
            lambda sha: commit_time(read, sha),
            datetime.now(UTC),
        ),
        running,
        tries,
        max_reviews,
    )
    reviewing = []
    for item in reviews["dispatch"]:
        run_id = dispatch_review(review_id, item)
        reviewing.append({**item, "flow_run_id": str(run_id)})
        logger.info("PR #%s %s: review %s", item["pr_number"], item["head"], run_id)
    summary = {
        "owed": found["owed"],
        "due": len(found["due"]),
        "started": started,
        "waiting": [item["issue_number"] for item in found["due"][max_dispatch:]],
        "held": found["held"],
        "reaped": reaped,
        "reviews": {
            "started": reviewing,
            "waiting": [i["pr_number"] for i in reviews["due"][max_reviews:]],
            "held": reviews["held"],
        },
    }
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key="fastmcp-triage-follow-through",
                flow_run_id=context.flow_run.id,
                type="fastmcp-triage-follow-through",
                data=summary,
            )
        )
    return summary

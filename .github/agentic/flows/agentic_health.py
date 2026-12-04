"""Health check: is every open item somewhere, and did every job run? No model runs.

Triage is a dozen moving parts: event automations, an hourly follow-through, a
daily sweep, a morning digest, GitHub Actions that gate and label PRs. When one of
them stops, nothing fails loudly. Issues skipped by the burst guard sat unlabeled
for a day, the issue-link gate stopped starting when GitHub blocked its trigger, and
a quarter of triage batches ended "Degraded" without anyone hearing about it.

This pass runs every hour and checks the repository and the runs against what
should be true:

- every scheduled triage job ran recently;
- no triage run ended failed, crashed, timed out or degraded in the last two hours;
- the GitHub Actions that gate, label and feed the floor started, and the gate's
  scheduled runs of the gate and the floor feed keep coming;
- every open issue from outside the maintainers opened in the last 30 days either
  carries `needs:triage` or has a triage record;
- every issue waiting on a person has a readable next step, and none says triage's
  own record needs repair for more than a day;
- no outside PR's CI has waited more than six hours for a maintainer to approve it.

Each failed check is a problem with a stable key. The full list is saved as the
`fastmcp-triage-health` artifact every hour. Slack hears about it only when the set
of problems changes: what's new, and how many cleared.

Nothing here writes to GitHub.
"""

from __future__ import annotations

from collections.abc import Callable, Iterable
from datetime import UTC, datetime, timedelta
from urllib.parse import quote

from prefect import flow, get_run_logger
from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import ArtifactCreate
from prefect.client.schemas.filters import (
    ArtifactFilter,
    DeploymentFilter,
    FlowRunFilter,
)
from prefect.client.schemas.sorting import ArtifactSort, FlowRunSort
from prefect.context import FlowRunContext
from prefect.events import emit_event

from flows.agentic_backlog import MAINTAINER_ASSOCIATIONS, handled_key
from flows.agentic_github import GitHub
from flows.agentic_labels import TRIAGE_LABEL
from flows.agentic_stack_runtime import secret_sync

REPOSITORY = "PrefectHQ/fastmcp"
HEALTH_KEY = "fastmcp-triage-health"
NEXT_KEY = "fastmcp-triage-next-{number}"
REPAIR_PREFIX = "Reviewer found the triage record needs repair"

# Scheduled deployments and the longest gap between finished runs that is normal.
SCHEDULED = {
    "cloud-triage-follow-through": timedelta(hours=2),
    "cloud-triage-memory-sync": timedelta(hours=1),
    "cloud-triage-digest": timedelta(hours=4),
    "cloud-triage-sweep": timedelta(hours=26),
    "cloud-triage-audit": timedelta(hours=26),
}
BAD_STATES = frozenset({"Failed", "Crashed", "TimedOut", "Degraded"})
RUN_WINDOW = timedelta(hours=2)

# GitHub Actions that must start on every event they listen to.
WATCHED_WORKFLOWS = (
    "require-issue-link.yml",
    "label-pr-type.yml",
    "label-issue-type.yml",
    "triage-floor-feed.yml",
)
# Scheduled Actions, the longest normal gap between started runs (at most
# RUN_WINDOW, the span of runs read), and what stops when they do.
SCHEDULED_WORKFLOWS = {
    "require-issue-link.yml": (
        timedelta(hours=2),
        "PRs the gate missed stay ungated",
    ),
    "triage-floor-feed.yml": (
        timedelta(hours=1),
        "the triage floor stops updating",
    ),
}

ISSUE_WINDOW = timedelta(days=30)
ISSUE_GRACE = timedelta(hours=1)
NEXT_STEP_GRACE = timedelta(hours=24)
CI_APPROVAL_GRACE = timedelta(hours=6)

Problem = dict[str, str]


def when(value: object) -> datetime | None:
    if isinstance(value, datetime):
        return value if value.tzinfo else value.replace(tzinfo=UTC)
    if isinstance(value, str) and value:
        return datetime.fromisoformat(value.replace("Z", "+00:00"))
    return None


def issue_link(number: int) -> str:
    return f"https://github.com/{REPOSITORY}/issues/{number}"


def scheduled_jobs(last_finished: dict[str, datetime | None], now: datetime) -> list:
    """Each scheduled job that hasn't finished a run within its normal gap."""
    problems = []
    for name, gap in SCHEDULED.items():
        last = last_finished.get(name)
        if last is None or now - last > gap:
            seen = f"last finished {last:%Y-%m-%d %H:%M} UTC" if last else "no run"
            problems.append(
                {
                    "key": f"job-late:{name}",
                    "what": f"{name} should run at least every {gap}, but has {seen}.",
                }
            )
    return problems


def bad_runs(runs: Iterable[dict]) -> list[Problem]:
    """One problem per deployment whose recent runs failed or degraded."""
    by_deployment: dict[str, list[dict]] = {}
    for run in runs:
        if run.get("state") in BAD_STATES:
            by_deployment.setdefault(run.get("deployment") or "unknown", []).append(run)
    problems = []
    for name, found in sorted(by_deployment.items()):
        states = sorted({run["state"] for run in found})
        message = next((run["message"] for run in found if run.get("message")), "")
        problems.append(
            {
                "key": f"runs-bad:{name}:{'+'.join(states)}",
                "what": (
                    f"{len(found)} {name} run(s) ended {' or '.join(states)} in the "
                    f"last {RUN_WINDOW}. First message: {message[:200] or 'none'}"
                ),
            }
        )
    return problems


def workflow_starts(
    runs_by_workflow: dict[str, list[dict] | None], now: datetime
) -> list[Problem]:
    """Watched Actions that failed to start, and a gate whose hourly sweep stopped."""
    problems = []
    for workflow in WATCHED_WORKFLOWS:
        runs = runs_by_workflow.get(workflow)
        if runs is None:
            problems.append(
                {
                    "key": f"actions-unreadable:{workflow}",
                    "what": f"Could not read the runs of {workflow}.",
                }
            )
            continue
        blocked = [run for run in runs if run.get("conclusion") == "startup_failure"]
        if blocked:
            problems.append(
                {
                    "key": f"actions-blocked:{workflow}",
                    "what": (
                        f"{workflow} failed to start {len(blocked)} time(s) in the "
                        f"last {RUN_WINDOW}, so it isn't running at all."
                    ),
                    "link": blocked[0].get("html_url", ""),
                }
            )
    for workflow, (gap, why) in SCHEDULED_WORKFLOWS.items():
        runs = runs_by_workflow.get(workflow)
        if runs is None:
            continue  # already reported as unreadable
        started = [
            when(run.get("created_at"))
            for run in runs
            if run.get("event") == "schedule"
            and run.get("conclusion") != "startup_failure"
        ]
        latest = max((time for time in started if time), default=None)
        if latest is None or now - latest > gap:
            problems.append(
                {
                    "key": f"schedule-late:{workflow}",
                    "what": (
                        f"{workflow}'s scheduled run hasn't started in the last "
                        f"{gap}, so {why}."
                    ),
                }
            )
    return problems


def from_outside(item: dict) -> bool:
    return (item.get("user") or {}).get("type") == "User" and item.get(
        "author_association"
    ) not in MAINTAINER_ASSOCIATIONS


def labels(item: dict) -> set[str]:
    return {label.get("name") for label in item.get("labels") or []}


def untracked_issues(
    issues: Iterable[dict], has_record: Callable[[int], bool], now: datetime
) -> list[Problem]:
    """Recent outside issues that are in no queue: no label, and no triage record."""
    problems = []
    for item in issues:
        created = when(item.get("created_at"))
        if (
            "pull_request" in item
            or not from_outside(item)
            or created is None
            or now - created > ISSUE_WINDOW
            or now - created < ISSUE_GRACE
            or TRIAGE_LABEL in labels(item)
            or has_record(item["number"])
        ):
            continue
        number = item["number"]
        problems.append(
            {
                "key": f"issue-untracked:{number}",
                "what": f"#{number} has no `{TRIAGE_LABEL}` label and no triage record.",
                "link": issue_link(number),
            }
        )
    return problems


def stuck_handoffs(
    waiting: Iterable[dict], next_step: Callable[[int], dict | None], now: datetime
) -> list[Problem]:
    """Issues waiting on a person with no next step, or one triage says is broken."""
    problems = []
    for item in waiting:
        number = item["number"]
        step = next_step(number)
        line = (step or {}).get("line") or ""
        since = when((step or {}).get("at")) or when(item.get("created_at"))
        if since is None or now - since < NEXT_STEP_GRACE:
            continue
        if not line:
            what = f"#{number} is waiting on a person but has no next step recorded."
            key = f"handoff-missing:{number}"
        elif line.startswith(REPAIR_PREFIX):
            what = f"#{number}: triage's reviewer flagged the record as wrong and nothing re-ran it."
            key = f"handoff-broken:{number}"
        else:
            continue
        problems.append({"key": key, "what": what, "link": issue_link(number)})
    return problems


def unapproved_ci(
    pulls: Iterable[dict], waiting: dict[str, datetime] | None, now: datetime
) -> list[Problem]:
    """Outside PRs whose CI has waited too long for a maintainer to approve it.

    `waiting` maps a head commit to when its first approval-required run was
    created; the wait is measured from there, not from when the PR was opened.
    """
    if waiting is None:
        return [
            {
                "key": "actions-unreadable:approval-queue",
                "what": "Could not read which workflow runs are waiting for approval.",
            }
        ]
    problems = []
    for pull in pulls:
        sha = (pull.get("head") or {}).get("sha")
        since = waiting.get(sha) if sha else None
        if (
            pull.get("draft")
            or not from_outside(pull)
            or since is None
            or now - since < CI_APPROVAL_GRACE
        ):
            continue
        number = pull["number"]
        problems.append(
            {
                "key": f"ci-unapproved:{number}",
                "what": (
                    f"PR #{number}'s CI has waited more than {CI_APPROVAL_GRACE} "
                    "for a maintainer to approve it."
                ),
                "link": f"https://github.com/{REPOSITORY}/pull/{number}",
            }
        )
    return problems


def changes(previous: list[Problem], current: list[Problem]) -> tuple[list, int]:
    """New problems since the last report, and how many cleared."""
    before = {problem["key"] for problem in previous}
    after = {problem["key"] for problem in current}
    return [p for p in current if p["key"] not in before], len(before - after)


def report(new: list[Problem], cleared: int, total: int) -> str:
    lines = [f"Triage health check: {len(new)} new problem(s), {total} open."]
    lines += [
        f"• {p['what']}" + (f" {p['link']}" if p.get("link") else "") for p in new[:15]
    ]
    if len(new) > 15:
        lines.append(f"…and {len(new) - 15} more in the {HEALTH_KEY} artifact.")
    if cleared:
        lines.append(f"{cleared} earlier problem(s) cleared.")
    return "\n".join(lines)


# ── Reading the world ─────────────────────────────────────────────────────────


def latest(key: str) -> dict | None:
    with get_client(sync_client=True) as client:
        found = client.read_artifacts(
            artifact_filter=ArtifactFilter(key={"any_": [key]}),
            sort=ArtifactSort.CREATED_DESC,
            limit=1,
        )
    data = found[0].data if found else None
    return data if isinstance(data, dict) else None


def last_finished() -> dict[str, datetime | None]:
    found: dict[str, datetime | None] = {}
    with get_client(sync_client=True) as client:
        for name in SCHEDULED:
            runs = client.read_flow_runs(
                deployment_filter=DeploymentFilter(name={"any_": [name]}),
                flow_run_filter=FlowRunFilter(state={"type": {"any_": ["COMPLETED"]}}),
                sort=FlowRunSort.END_TIME_DESC,
                limit=1,
            )
            found[name] = when(runs[0].end_time) if runs else None
    return found


def recent_runs(since: datetime) -> list[dict]:
    """Runs that ended since `since`, however long ago they started."""
    with get_client(sync_client=True) as client:
        runs = client.read_flow_runs(
            flow_run_filter=FlowRunFilter(end_time={"after_": since}), limit=200
        )
        names = {
            deployment.id: deployment.name
            for deployment in client.read_deployments(limit=100)
        }
    return [
        {
            # Runs with no deployment are the agent plans triage starts by API.
            "deployment": names.get(run.deployment_id, "agent plan")
            if run.deployment_id
            else "agent plan",
            "state": run.state.name if run.state else None,
            "message": (run.state.message or "") if run.state else "",
        }
        for run in runs
    ]


def workflow_runs(read: Callable[[str], object], since: datetime) -> dict:
    found: dict[str, list[dict] | None] = {}
    for workflow in WATCHED_WORKFLOWS:
        try:
            page = read(
                f"repos/{REPOSITORY}/actions/workflows/{workflow}/runs"
                f"?created=%3E%3D{quote(since.strftime('%Y-%m-%dT%H:%M:%SZ'))}"
                "&per_page=100"
            )
        except Exception:  # a permission or network failure is itself the finding
            page = None
        found[workflow] = page.get("workflow_runs") if isinstance(page, dict) else None
    return found


def waiting_shas(
    read: Callable[[str], object], pages: int = 10
) -> dict[str, datetime] | None:
    """Head commits with approval-required runs, and when the first one was made.

    Held runs pile up (each push adds one per workflow), so read every page up to
    `pages`; a head on a later page would otherwise look approved. Only fork runs
    count: a run whose head is this repository (a review-event workflow such as
    "Minimize Resolved Reviews") is not the contributor's CI and nobody can
    approve it from the fork's side.
    """
    found: dict[str, datetime] = {}
    for number in range(1, pages + 1):
        try:
            page = read(
                f"repos/{REPOSITORY}/actions/runs?status=action_required"
                f"&per_page=100&page={number}"
            )
        except Exception:  # a permission or network failure is itself the finding
            return None
        runs = page.get("workflow_runs") if isinstance(page, dict) else None
        if runs is None:
            return None
        for run in runs:
            head = (run.get("head_repository") or {}).get("full_name")
            if head == REPOSITORY:
                continue
            sha, created = run.get("head_sha"), when(run.get("created_at"))
            if sha and created and (sha not in found or created < found[sha]):
                found[sha] = created
        if len(runs) < 100:
            break
    return found


@flow(name="fastmcp-triage-health", timeout_seconds=600)
def health_check() -> dict:
    logger = get_run_logger()
    context = FlowRunContext.get()
    assert context is not None and context.flow_run is not None
    now = datetime.now(UTC)
    github = GitHub(secret_sync("fastmcp-triage-gh-token"))
    read = github.request
    issues = github.pages(f"repos/{REPOSITORY}/issues?state=open")
    waiting = github.pages(
        f"repos/{REPOSITORY}/issues?state=open&labels={quote(TRIAGE_LABEL)}"
    )
    pulls = github.pages(f"repos/{REPOSITORY}/pulls?state=open")
    problems = [
        *scheduled_jobs(last_finished(), now),
        *bad_runs(recent_runs(now - RUN_WINDOW)),
        *workflow_starts(workflow_runs(read, now - RUN_WINDOW), now),
        *untracked_issues(issues, lambda n: latest(handled_key(n)) is not None, now),
        *stuck_handoffs(
            [item for item in waiting if "pull_request" not in item],
            lambda n: latest(NEXT_KEY.format(number=n)),
            now,
        ),
        *unapproved_ci(pulls, waiting_shas(read), now),
    ]
    previous = (latest(HEALTH_KEY) or {}).get("problems") or []
    new, cleared = changes(previous, problems)
    for problem in problems:
        logger.info("%s: %s", problem["key"], problem["what"])
    if new or cleared:
        emit_event(
            event="fastmcp.triage.outcome",
            # The Slack automation (fastmcp-triage-outcome) matches fastmcp.triage.intake.*
            resource={
                "prefect.resource.id": f"fastmcp.triage.intake.health-{context.flow_run.id}"
            },
            payload={"text": report(new, cleared, len(problems))},
        )
    summary = {
        "checked_at": now.isoformat(),
        "problems": problems,
        "new": [problem["key"] for problem in new],
        "cleared": cleared,
    }
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key=HEALTH_KEY,
                flow_run_id=context.flow_run.id,
                type=HEALTH_KEY,
                data=summary,
            )
        )
    return summary

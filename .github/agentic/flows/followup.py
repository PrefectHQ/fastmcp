"""The hourly jobs that keep anything from dropping out of view, and the weekly sweep.

Follow-through restarts intake and reviews that were missed, the health check reports anything
that stopped, and the sweep closes items a maintainer labeled `sweep:close`.
"""

from __future__ import annotations

from collections.abc import Callable, Iterable
from datetime import UTC, datetime, timedelta
from typing import Literal
from urllib.parse import quote
from uuid import UUID
from zoneinfo import ZoneInfo

from prefect import flow, get_run_logger
from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import ArtifactCreate
from prefect.client.schemas.filters import (
    ArtifactFilter,
    DeploymentFilter,
    FlowFilter,
    FlowRunFilter,
    FlowRunFilterName,
    FlowRunFilterState,
    FlowRunFilterStateType,
)
from prefect.client.schemas.objects import StateType
from prefect.client.schemas.sorting import ArtifactSort, FlowRunSort
from prefect.context import FlowRunContext
from prefect.events import emit_event
from prefect.events.actions import RunDeployment
from prefect.states import Crashed
from prefect.variables import Variable
from pydantic import BaseModel, ConfigDict, Field

from flows.digest import record_next_step
from flows.github import (
    CONFIG_VARIABLE,
    MAINTAINER_ASSOCIATIONS,
    TRIAGE_LABEL,
    GitHub,
    ReviewApp,
    addressed,
    can_write,
    gated_pulls,
    handled_key,
    handoff_revision,
    hold_reason,
    mode,
    open_pulls,
    review_client,
)
from flows.plans import REPAIR_PREFIX, digest
from flows.pr_review import review_config, skip_reason
from flows.runtime import secret_sync

# Health check: is every open item somewhere, and did every job run? No model runs.
#
# Triage is a dozen moving parts: event automations, an hourly follow-through, a
# daily sweep, a morning digest, GitHub Actions that gate and label PRs. When one of
# them stops, nothing fails loudly. Issues skipped by the burst guard sat unlabeled
# for a day, the issue-link gate stopped starting when GitHub blocked its trigger, and
# a quarter of triage batches ended "Degraded" without anyone hearing about it.
#
# This pass runs every hour and checks the repository and the runs against what
# should be true:
#
# - every scheduled triage job ran recently;
# - no triage run ended failed, crashed, timed out or degraded in the last two hours;
# - the GitHub Actions that gate, label and feed the floor started, and the gate's
#   scheduled runs of the gate and the floor feed keep coming;
# - every open issue from outside the maintainers opened in the last 30 days either
#   carries `needs:triage` or has a triage record;
# - every issue waiting on a person has a readable next step, and none says triage's
#   own record needs repair for more than a day;
# - no outside PR's CI has waited more than six hours for a maintainer to approve it;
# - every ready maintainer PR into main pushed in the last week got the triage
#   reviewer's review of its head within two hours, and one held back by a DNM or
#   [DRAFT] marker in its title or description is named.
#
# Each failed check is a problem with a stable key. The full list is saved as the
# `fastmcp-triage-health` artifact every hour, and the weekday triage check works from
# it. Slack hears only about problems it hasn't been told of, and only on weekdays
# between 8 and 5 Chicago time: a problem found at night is held and posted the next
# morning, even if it has cleared by then.
# Each line says what broke, on which issue or job. Problems that clear are not posted;
# a problem that clears and comes back within a day is not posted again.
#
# Nothing here writes to GitHub.

REPOSITORY = "PrefectHQ/fastmcp"
HEALTH_KEY = "fastmcp-triage-health"
NEXT_KEY = "fastmcp-triage-next-{number}"

# Scheduled deployments and the longest gap between finished runs that is normal.
SCHEDULED_DEPLOYMENTS = {
    "cloud-triage-follow-through": timedelta(hours=2),
    "cloud-triage-memory-sync": timedelta(hours=1),
    "cloud-triage-sweep": timedelta(hours=26),
}
# Scheduled code-node plans (plans.py), by the flow they run under.
# The scheduled plans run on weekdays only, so their gaps leave weekends out
# (`weekday_time`): the digest's longest is 2:30pm to 8am.
SCHEDULED_PLANS = {
    "fastmcp-stack-digest": timedelta(hours=18),
}
SCHEDULED = SCHEDULED_DEPLOYMENTS | SCHEDULED_PLANS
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
REVIEW_GRACE = timedelta(hours=2)
# Older heads are backlog from before the reviewer ran, not a review it dropped.
HEALTH_REVIEW_WINDOW = timedelta(days=7)

# When Slack may hear about problems, and how long a cleared problem is remembered
# so that one that flickers (a bad run aging out of RUN_WINDOW, a record re-run that
# resets its clock) isn't announced again.
OFFICE = ZoneInfo("America/Chicago")
OFFICE_HOURS = range(8, 17)
REMEMBER = timedelta(hours=24)
POST_LIMIT = 15

Problem = dict[str, str]


def when(value: object) -> datetime | None:
    if isinstance(value, datetime):
        return value if value.tzinfo else value.replace(tzinfo=UTC)
    if isinstance(value, str) and value:
        return datetime.fromisoformat(value.replace("Z", "+00:00"))
    return None


def issue_link(number: int) -> str:
    return f"https://github.com/{REPOSITORY}/issues/{number}"


def named(item: dict) -> str:
    """#123 (its title, shortened) for an issue or PR."""
    title = (item.get("title") or "").strip()
    if len(title) > 70:
        title = title[:69].rstrip() + "…"
    return f"#{item['number']} ({title})" if title else f"#{item['number']}"


def weekday_time(start: datetime, end: datetime) -> timedelta:
    """Time between `start` and `end` that falls on a Chicago weekday."""
    total = end - start
    day = start.astimezone(OFFICE).replace(hour=0, minute=0, second=0, microsecond=0)
    while day < end:
        following = day + timedelta(days=1)
        if day.weekday() >= 5:
            total -= max(min(end, following) - max(start, day), timedelta(0))
        day = following
    return total


def scheduled_jobs(last_finished: dict[str, datetime | None], now: datetime) -> list:
    """Each scheduled job that hasn't finished a run within its normal gap."""
    problems = []
    for name, gap in SCHEDULED.items():
        last = last_finished.get(name)
        elapsed = None
        if last is not None:
            elapsed = weekday_time(last, now) if name in SCHEDULED_PLANS else now - last
        if elapsed is None or elapsed > gap:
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
                "what": (
                    f"{named(item)} was never picked up by triage: it has no "
                    f"`{TRIAGE_LABEL}` label and no triage record."
                ),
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
            what = (
                f"{named(item)} is waiting on a maintainer, but triage never wrote "
                "down what the next step is."
            )
            key = f"handoff-missing:{number}"
        elif line.startswith(REPAIR_PREFIX):
            what = (
                f"{named(item)}: triage's reviewer said triage's write-up of this "
                "issue is wrong, and it hasn't been redone for a day."
            )
            key = f"handoff-broken:{number}"
        else:
            continue
        problems.append({"key": key, "what": what, "link": issue_link(number)})
    return problems


def unapproved_ci(
    pulls: Iterable[dict],
    waiting: dict[str, datetime] | None,
    now: datetime,
    ready_since: Callable[[int], datetime | None] = lambda number: None,
) -> list[Problem]:
    """Outside PRs whose CI has waited too long for a maintainer to approve it.

    `waiting` maps a head commit to when its first approval-required run was
    created; the wait is measured from there, not from when the PR was opened.
    Draft PRs' runs are never approved, so for a PR marked ready for review
    later, the wait starts when it was marked ready (`ready_since`).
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
        ready = ready_since(number)
        if ready is not None and now - ready < CI_APPROVAL_GRACE:
            continue
        problems.append(
            {
                "key": f"ci-unapproved:{number}",
                "what": (
                    f"PR {named(pull)}: its CI has waited more than "
                    f"{CI_APPROVAL_GRACE} for approval, so the automatic approval "
                    "isn't working."
                ),
                "link": f"https://github.com/{REPOSITORY}/pull/{number}",
            }
        )
    return problems


def unreviewed_prs(
    pulls: Iterable[dict],
    reviewed_head: Callable[[int], str | None],
    pushed_at: Callable[[int, str], datetime | None],
    now: datetime,
) -> list[Problem]:
    """Ready PRs the triage reviewer is skipping or never got to.

    Follow-through starts a review on an unreviewed head after an hour, so one
    still unreviewed here failed that too.

    The reviewer skips a PR its author holds back (a hold label, or DNM or [DRAFT]
    in the title or description) without a word on GitHub. Say which PRs those
    are and why, so a marker nobody meant as a hold doesn't stall a PR for hours.
    """
    problems = []
    for pull in pulls:
        number, head = pull["number"], (pull.get("head") or {}).get("sha")
        why = skip_reason({"state": "open", "labels": [], **pull}, catch_up=True)
        if why not in (None, "held") or not head or reviewed_head(number) == head:
            continue
        pushed = pushed_at(number, head)
        if pushed is None or not REVIEW_GRACE <= now - pushed <= HEALTH_REVIEW_WINDOW:
            continue
        link = f"https://github.com/{REPOSITORY}/pull/{number}"
        if why == "held":
            reason = hold_reason(pull) or "it is held"
            if "label" in reason:
                continue  # a hold label is on the PR for anyone to see
            problems.append(
                {
                    "key": f"pr-held:{number}",
                    "what": (
                        f"PR {named(pull)} gets no review from the triage reviewer "
                        f"because {reason}. If it isn't meant as a hold, reword it."
                    ),
                    "link": link,
                }
            )
            continue
        problems.append(
            {
                "key": f"pr-unreviewed:{number}",
                "what": (
                    f"PR {named(pull)}: the triage reviewer hasn't reviewed its "
                    f"latest commit, first seen more than {REVIEW_GRACE} ago."
                ),
                "link": link,
            }
        )
    return problems


def office_hours(now: datetime) -> bool:
    local = now.astimezone(OFFICE)
    return local.weekday() < 5 and local.hour in OFFICE_HOURS


def announce(
    current: list[Problem],
    told: dict[str, str],
    held: dict[str, Problem],
    now: datetime,
) -> tuple[list[Problem], dict[str, str], dict[str, Problem]]:
    """Problems to post now, and the updated `told` and `held` records.

    `told` maps a problem key to the last time it was open after Slack heard of it.
    Keys stay while the problem is open and for REMEMBER after it clears. Outside
    office hours new problems go into `held` instead, and are posted the next
    morning even if they have cleared by then (a bad run ages out of RUN_WINDOW
    long before 8am).
    """
    remembered = {
        key: seen for key, seen in told.items() if (when(seen) or now) > now - REMEMBER
    }
    for problem in current:
        if problem["key"] in remembered:
            remembered[problem["key"]] = now.isoformat()
    fresh = [problem for problem in current if problem["key"] not in remembered]
    if not office_hours(now):
        return [], remembered, {**held, **{p["key"]: p for p in fresh}}
    open_keys = {problem["key"] for problem in current}
    overnight = [
        {**problem, "what": problem["what"] + " (Found overnight; cleared since.)"}
        for key, problem in held.items()
        if key not in open_keys and key not in remembered
    ]
    new, later = (fresh + overnight)[:POST_LIMIT], (fresh + overnight)[POST_LIMIT:]
    for problem in new:
        remembered[problem["key"]] = now.isoformat()
    return (
        new,
        remembered,
        {problem["key"]: held.get(problem["key"], problem) for problem in later},
    )


def report(new: list[Problem]) -> str:
    lines = [
        "Triage health check found "
        + ("a new problem:" if len(new) == 1 else f"{len(new)} new problems:")
    ]
    lines += [
        f"• {p['what']}" + (f" {p['link']}" if p.get("link") else "") for p in new
    ]
    lines.append(
        "Nothing for you to do: the weekday triage check fixes these and asks you "
        "only if it needs a decision."
    )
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
            plan = name in SCHEDULED_PLANS
            runs = client.read_flow_runs(
                flow_filter=FlowFilter(name={"any_": [name]}) if plan else None,
                deployment_filter=None
                if plan
                else DeploymentFilter(name={"any_": [name]}),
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


def ready_at(
    read: Callable[[str], object], number: int, pages: int = 5
) -> datetime | None:
    """When a PR was last marked ready for review, if it ever was."""
    latest_ready = None
    for page in range(1, pages + 1):
        try:
            events = read(
                f"repos/{REPOSITORY}/issues/{number}/timeline?per_page=100&page={page}"
            )
        except Exception:  # unreadable: measure from the held run instead
            return latest_ready
        if not isinstance(events, list):
            return latest_ready
        for event in events:
            if isinstance(event, dict) and event.get("event") == "ready_for_review":
                at = when(event.get("created_at"))
                if at and (latest_ready is None or at > latest_ready):
                    latest_ready = at
        if len(events) < 100:
            break
    return latest_ready


def reviewer_login() -> str:
    config = review_config(Variable.get(CONFIG_VARIABLE, default={}))
    return (config.app.slug if config else "fastmcp-triage-reviewer") + "[bot]"


def reviewed_head(github: GitHub, reviewer: str, number: int) -> str | None:
    """The head the reviewer's latest review of this PR judged."""
    try:
        reviews = github.pages(f"repos/{REPOSITORY}/pulls/{number}/reviews")
    except Exception:  # unreadable: report it as unreviewed rather than drop it
        return None
    mine = [r for r in reviews if (r.get("user") or {}).get("login") == reviewer]
    latest = max(mine, key=lambda review: review["id"], default=None)
    return latest.get("commit_id") if latest else None


def commit_time(read: Callable[[str], object], sha: str) -> datetime | None:
    try:
        commit = read(f"repos/{REPOSITORY}/commits/{sha}")
    except Exception:  # unreadable: no age, so no finding
        return None
    if not isinstance(commit, dict):
        return None
    return when(((commit.get("commit") or {}).get("committer") or {}).get("date"))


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
    reviewer = reviewer_login()
    previous = latest(HEALTH_KEY) or {}
    # When each unreviewed head was first seen, since a commit's own date says
    # nothing about when it was pushed. The first run after this was added seeds
    # it from commit dates so old backlog heads stay outside HEALTH_REVIEW_WINDOW.
    before = previous.get("heads")
    seeding = not isinstance(before, dict)
    heads: dict[str, list[str]] = {}

    def first_seen(number: int, sha: str) -> datetime | None:
        old = (before or {}).get(str(number)) if not seeding else None
        if isinstance(old, list) and len(old) == 2 and old[0] == sha:
            seen = when(old[1])
        else:
            seen = commit_time(read, sha) if seeding else now
        if seen is not None:
            heads[str(number)] = [sha, seen.isoformat()]
        return seen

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
        *unapproved_ci(pulls, waiting_shas(read), now, lambda n: ready_at(read, n)),
        *unreviewed_prs(
            pulls,
            lambda n: reviewed_head(github, reviewer, n),
            first_seen,
            now,
        ),
    ]
    told = previous.get("told")
    if not isinstance(told, dict):  # reports from before `told`: all were posted
        told = {p["key"]: now.isoformat() for p in previous.get("problems") or []}
    held = previous.get("held")
    new, told, held = announce(
        problems, told, held if isinstance(held, dict) else {}, now
    )
    for problem in problems:
        logger.info("%s: %s", problem["key"], problem["what"])
    if new:
        emit_event(
            event="fastmcp.triage.outcome",
            # The Slack automation (fastmcp-triage-outcome) matches fastmcp.triage.intake.*
            resource={
                "prefect.resource.id": f"fastmcp.triage.intake.health-{context.flow_run.id}"
            },
            payload={"text": report(new)},
        )
    summary = {
        "checked_at": now.isoformat(),
        "problems": problems,
        "new": [problem["key"] for problem in new],
        "told": told,
        "heads": heads,
        "held": held,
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


# Weekly backlog sweep. No model runs.
#
# `propose` lists inactive external issues and PRs in Slack and writes nothing: a
# maintainer adds `sweep:close` to the ones that should go. `close` (daily) closes
# items whose label has been on for 48 hours with no comment from a person since.
# Triage never applies the label itself, because idleness alone can't tell an
# abandoned report from a confirmed bug nobody has gotten to yet.
#
# Thresholds live in the Prefect Variable `fastmcp_triage_config` under `sweep`, and
# `github_writes` ("off", "dry_run", "on"; default "dry_run") gates every write, so
# neither needs a deploy to change. Writes go out as the triage GitHub App.

SWEEP_LABEL = "sweep:close"
MAINTAINERS = frozenset({"OWNER", "MEMBER", "COLLABORATOR"})
SWEEP_PERMISSIONS = {"issues": "write", "pull_requests": "write"}
ISSUE_URL = f"https://github.com/{REPOSITORY}/issues/"

CLOSE_COMMENT = (
    "Closing this since it has been inactive for a while. If it still matters, "
    "comment here with what's changed and a maintainer can reopen it."
)


class SweepConfig(BaseModel):
    model_config = ConfigDict(extra="ignore")
    issue_idle_days: int = Field(default=30, ge=7)
    pr_idle_days: int = Field(default=21, ge=7)
    max_items: int = Field(default=25, ge=1, le=100)
    veto_hours: int = Field(default=48, ge=24)
    protected_labels: list[str] = Field(
        default_factory=lambda: [
            "security",
            "high-priority",
            "proposal",
            "breaking change",
            "DON'T MERGE",
            "bypass-issue-check",
            "prs welcome",
        ]
    )


def parse_time(value: str) -> datetime:
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def candidates(
    items: list[dict],
    config: SweepConfig,
    now: datetime,
    maintainer: Callable[[str], bool] = lambda login: False,
) -> list[dict]:
    """Open items from outside contributors that nobody has touched in a while.

    `author_association` misses maintainers whose org membership is private, so
    `maintainer` checks effective repository permission for the survivors.
    """
    protected = set(config.protected_labels) | {SWEEP_LABEL}
    picked = []
    for item in items:
        labels = {label.get("name") for label in item.get("labels") or []}
        is_pr = "pull_request" in item
        idle = config.pr_idle_days if is_pr else config.issue_idle_days
        if (
            item.get("state") != "open"
            or (item.get("user") or {}).get("type") != "User"
            or item.get("author_association") in MAINTAINERS
            or item.get("assignees")
            or labels & protected
            or parse_time(item["updated_at"]) > now - timedelta(days=idle)
        ):
            continue
        picked.append(item)
    picked.sort(key=lambda item: item["updated_at"])
    kept = []
    for item in picked:
        if len(kept) == config.max_items:
            break
        if not maintainer((item.get("user") or {}).get("login") or ""):
            kept.append(item)
    return kept


def labeled_at(timeline: list[dict]) -> datetime | None:
    times = [
        parse_time(event["created_at"])
        for event in timeline
        if event.get("event") == "labeled"
        and (event.get("label") or {}).get("name") == SWEEP_LABEL
    ]
    return max(times) if times else None


def vetoed_by_activity(timeline: list[dict], since: datetime) -> bool:
    """A comment from a person after labeling keeps the item open."""
    return any(
        event.get("event") == "commented"
        and (event.get("user") or {}).get("type") == "User"
        and parse_time(event["created_at"]) > since
        for event in timeline
    )


def due(item: dict, timeline: list[dict], config: SweepConfig, now: datetime) -> bool:
    since = labeled_at(timeline)
    return (
        since is not None
        and since <= now - timedelta(hours=config.veto_hours)
        and not vetoed_by_activity(timeline, since)
    )


def line(item: dict) -> str:
    kind = "PR" if "pull_request" in item else "issue"
    title = " ".join(str(item.get("title") or "").split())[:60]
    title = title.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")
    who = (item.get("user") or {}).get("login") or "?"
    idle = item["updated_at"][:10]
    return f"<{ISSUE_URL}{item['number']}|#{item['number']}> {kind} · {title} · @{who} · idle since {idle}"


def slack(text: str) -> None:
    context = FlowRunContext.get()
    owner = context.flow_run.id if context and context.flow_run else "local"
    emit_event(
        event="fastmcp.triage.outcome",
        # The Slack automation (fastmcp-triage-outcome) matches fastmcp.triage.intake.*
        resource={"prefect.resource.id": f"fastmcp.triage.intake.sweep-{owner}"},
        payload={"text": text},
    )


def is_maintainer(read: GitHub, login: str) -> bool:
    """Unknown or unreadable permission counts as a maintainer, so it is never swept."""
    try:
        return can_write(read.request, login)
    except (ValueError, OSError):
        return True


def propose(read: GitHub, config: SweepConfig, now: datetime) -> list[dict]:
    """Candidates for a maintainer to label; nothing is written."""
    items = read.pages(
        f"repos/{REPOSITORY}/issues?state=open&sort=updated&direction=asc"
    )
    return candidates(items, config, now, lambda login: is_maintainer(read, login))


def close(
    read: GitHub,
    write: Callable[..., object] | None,
    config: SweepConfig,
    now: datetime,
) -> list[dict]:
    items = read.pages(
        f"repos/{REPOSITORY}/issues?state=open&labels={SWEEP_LABEL.replace(':', '%3A')}"
    )
    closed = []
    for item in items:
        timeline = read.pages(f"repos/{REPOSITORY}/issues/{item['number']}/timeline")
        if not due(item, timeline, config, now):
            continue
        if write is not None:
            write(
                f"repos/{REPOSITORY}/issues/{item['number']}/comments",
                {"body": CLOSE_COMMENT},
            )
            write(
                f"repos/{REPOSITORY}/issues/{item['number']}",
                {"state": "closed", "state_reason": "not_planned"}
                if "pull_request" not in item
                else {"state": "closed"},
                method="PATCH",
            )
        closed.append(item)
    return closed


@flow(name="fastmcp-triage-sweep", timeout_seconds=1200)
def sweep(phase: Literal["propose", "close"], reviewer_app: ReviewApp) -> dict:
    logger = get_run_logger()
    raw = Variable.get(CONFIG_VARIABLE, default={})
    config = (
        SweepConfig.model_validate((raw or {}).get("sweep") or {})
        if isinstance(raw, dict)
        else SweepConfig()
    )
    current_mode = mode(raw, "sweep")
    if current_mode == "off":
        return {"phase": phase, "mode": current_mode, "items": []}
    now = datetime.now(UTC)
    read = GitHub(secret_sync("fastmcp-triage-gh-token"))
    prefix = "" if current_mode == "on" else "(dry run) "

    def run(write: Callable[..., object] | None) -> list[dict]:
        if phase == "propose":
            return propose(read, config, now)
        return close(read, write, config, now)

    if current_mode == "on":
        with review_client(
            reviewer_app,
            secret_sync(reviewer_app.private_key_block),
            permissions=SWEEP_PERMISSIONS,
        ) as client:
            items = run(client.request)
    else:
        items = run(None)
    numbers = [item["number"] for item in items]
    logger.info("%s%s: %s", prefix, phase, numbers)
    if phase == "propose" and items:
        header = (
            f"*Weekly sweep:* {len(items)} inactive items. Nothing is labeled: add "
            f"`{SWEEP_LABEL}` to any that should go, and they close {config.veto_hours}h later."
        )
        slack("\n".join([header, *map(line, items)]))
    if phase == "close" and items:
        slack(
            f"{prefix}*Sweep closed* "
            + ", ".join(f"<{ISSUE_URL}{n}|#{n}>" for n in numbers)
        )
    return {"phase": phase, "mode": current_mode, "items": numbers}


# Follow-through: triage keeps an item until a person clears it. No model runs.
#
# Event automations start triage when a person opens or edits an issue or a ready PR.
# Most of what happens after triage hands an item off doesn't look like that: a
# maintainer assigns the issue, the issue-link gate (a bot) reopens the PR, the
# reporter answers in a comment, a contributor pushes a fix. None of those start an
# intake, so the hand-off line went stale and the item dropped out of view (#6585).
#
# This pass runs every hour over every item triage owes a person something on:
#
# - open issues labeled `needs:triage` (a person removing the label clears it),
# - open issues an outside contribution says it fixes, and
# - outside issues of any age that triage has no record of at all: an outage or a
#   burst hold dropped their intake, or they predate triage, and nothing else would
#   retry them. The triage floor lists these as lost.
#
# It also starts the triage reviewer (`cloud-pr-review`, with `catch_up`) on any ready
# PR head, a contributor's included, that has gone an hour without a review: the
# review's event was dropped, its run failed, or a bot (the issue-link gate) reopened
# a contributor PR, which the review automation doesn't hear. Two tries per head.
#
# An issue whose recorded next step says triage's reviewer found the record wrong
# also goes back through intake, once per issue revision and per version of the
# prompts and models that produce the verdict (`verdict_code`): the reviewer's
# verdict is about triage's own work, so asking a person to repair it leaves the
# issue stuck (#6983). A deploy that changes only flow code doesn't buy another
# try; the same plans on the same issue give the same verdict, and in the week to
# 12-14 that loop re-ran 7 issues 6 to 9 times each.
#
# Before that, it marks crashed any run that has sat in Pending for an hour or in
# Running for three: the managed pool sometimes never starts a run, and a stuck run
# holds its issue as in flight and blocks every deploy. Crashed runs retry like any
# failure, and the health check reports them.
#
# For each, it compares the hand-off revision (`github.handoff_revision`:
# the issue and the contributions that fix it, without triage's own labels) to the
# one the last intake recorded under `fastmcp-triage-handled-<n>`. When they differ,
# or the issue has no record yet, or the last run failed on an older revision of the
# code, it starts the same intake an issue event would, through the issue
# automation's pinned deployment and runtime. It starts at most `max_dispatch` per
# pass, so a backlog drains over a few hours instead of all at once.
#
# Nothing here writes to GitHub.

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
REPAIR_TRIED = "repair re-run already tried on this code"
# The next step once that re-run is spent: no longer a broken record waiting on
# triage, but a disagreement a maintainer settles.
HANDED_OVER = (
    "needs a maintainer: the reviewer still disputes triage's record after a re-run"
)

# Follow-through runs for one revision of one issue. Intake retries a failed issue
# up to three times itself; past that the failure alert has fired, and the next
# change to the issue starts over.
MAX_TRIES = 3


def spent_repairs(held: list[dict]) -> list[int]:
    """Issues whose one repair re-run on this code came back flagged again."""
    return [item["issue_number"] for item in held if item["held"] == REPAIR_TRIED]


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
            held.append({**item, "held": REPAIR_TRIED})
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
    for number in spent_repairs(found["held"]):
        record_next_step(context.flow_run.id, number, HANDED_OVER)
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

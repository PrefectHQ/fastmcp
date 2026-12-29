"""The hourly jobs that keep anything from dropping out of view.

Follow-through restarts intake and reviews that were missed, and the health check reports
anything that stopped.
"""

from __future__ import annotations

import json
from collections.abc import Callable, Iterable
from datetime import UTC, datetime, timedelta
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

from flows import settings
from flows.digest import record_next_step
from flows.github import (
    MAINTAINER_ASSOCIATIONS,
    TRIAGE_LABEL,
    GitHub,
    addressed,
    gated_pulls,
    handled_key,
    handoff_revision,
    hold_reason,
    open_pulls,
)
from flows.jobs import jobs
from flows.plans import AGENTIC_DIR, REPAIR_PREFIX, covered_head, digest
from flows.pr_review import skip_reason
from flows.runtime import secret_sync

# Health check: is every open item somewhere, and did every job run? No model runs.
#
# Triage is a dozen moving parts: event automations, an hourly follow-through, a
# backlog pass, a fix batch, a morning digest, GitHub Actions that gate and label PRs. When one of
# them stops, nothing fails loudly. Issues skipped by the burst guard sat unlabeled
# for a day, the issue-link gate stopped starting when GitHub blocked its trigger, and
# a quarter of triage batches ended "Degraded" without anyone hearing about it.
#
# This pass runs every hour and checks the repository and the runs against what
# should be true:
#
# - every scheduled job in jobs.toml ran recently;
# - no triage run ended failed, crashed, timed out or degraded in the last two hours;
# - the GitHub Actions in jobs.toml start and mostly succeed, and the ones with a limit
#   there keep running;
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
# it. Slack hears about a problem when it is found and again each day it is still there,
# only on weekdays between 8 and 5 Chicago time: a problem found at night is held and
# posted the next morning, even if it has cleared by then.
# Each line says what broke, on which issue or job. Problems that clear are not posted.
#
# Nothing here writes to GitHub.

REPOSITORY = "PrefectHQ/fastmcp"
HEALTH_KEY = "fastmcp-triage-health"
NEXT_KEY = "fastmcp-triage-next-{number}"

# What should run, and the longest gap between finished runs that is normal (jobs.toml).
SCHEDULED = {name: job for name, job in jobs().items() if job.flow and job.late_after}
BAD_STATES = frozenset({"Failed", "Crashed", "TimedOut", "Degraded"})
RUN_WINDOW = timedelta(hours=2)
AGENT_PLAN = "fastmcp-stack-"

# GitHub Actions, by file name. A scheduled one can only be late by up to RUN_WINDOW,
# the span of runs read.
WATCHED_WORKFLOWS = {job.workflow: job for job in jobs().values() if job.workflow}

ISSUE_WINDOW = timedelta(days=30)
ISSUE_GRACE = timedelta(hours=1)
NEXT_STEP_GRACE = timedelta(hours=24)
CI_APPROVAL_GRACE = timedelta(hours=6)
REVIEW_GRACE = timedelta(hours=2)
# Older heads are backlog from before the reviewer ran, not a review it dropped.
HEALTH_REVIEW_WINDOW = timedelta(days=7)

# When Slack may hear about problems, and how long it isn't told of the same one again.
# A little under a day, so one still open tomorrow is posted tomorrow, and one that
# flickers (a bad run aging out of RUN_WINDOW, a record re-run that resets its clock)
# isn't posted every time it comes back.
OFFICE = ZoneInfo("America/Chicago")
OFFICE_HOURS = range(8, 17)
REMEMBER = timedelta(hours=20)
POST_LIMIT = 15
REPEAT = " (Not the first day of this.)"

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


def scheduled_jobs(
    last_finished: dict[str, datetime | None],
    now: datetime,
    last_bad: dict[str, dict] | None = None,
) -> list[Problem]:
    """Each scheduled job that hasn't finished a run within its normal gap.

    `last_bad` is a job's latest run when that one ended badly: it did run, so the
    problem is the failure and not that nothing started it."""
    problems = []
    for name, job in SCHEDULED.items():
        last = last_finished.get(name)
        elapsed = now - last if last else None
        assert job.late_after is not None
        if elapsed is None or elapsed > job.late_after:
            seen = f"last finished {last:%Y-%m-%d %H:%M} UTC" if last else "no run"
            if bad := (last_bad or {}).get(name):
                problems.append(
                    {
                        "key": f"runs-bad:{name}:{bad['state']}",
                        "what": f"{name} ran and ended {bad['state']}. It should finish "
                        f"at least every {job.late_after}, but has {seen}. "
                        f"Message: {bad['message'][:200] or 'none'}",
                    }
                )
                continue
            problems.append(
                {
                    "key": f"job-late:{name}",
                    "what": f"{name} should finish a run at least every "
                    f"{job.late_after}, but has {seen}.",
                }
            )
    return problems


def bad_runs(runs: Iterable[dict]) -> list[Problem]:
    """One problem per job where at least half of the recent runs failed or degraded.

    One bad run among many is a flake: the checks below notice the issue or pull
    request it left behind if nothing picked it up again."""
    by_job: dict[str, list[dict]] = {}
    for run in runs:
        by_job.setdefault(run["job"], []).append(run)
    problems = []
    for name, ended in sorted(by_job.items()):
        found = [run for run in ended if run.get("state") in BAD_STATES]
        if not found or 2 * len(found) < len(ended):
            continue
        states = sorted({run["state"] for run in found})
        message = next((run["message"] for run in found if run.get("message")), "")
        problems.append(
            {
                "key": f"runs-bad:{name}:{'+'.join(states)}",
                "what": (
                    f"{len(found)} of {len(ended)} {name} run(s) ended "
                    f"{' or '.join(states)} in the "
                    f"last {RUN_WINDOW}. First message: {message[:200] or 'none'}"
                ),
            }
        )
    return problems


def workflow_starts(
    runs_by_workflow: dict[str, list[dict] | None], now: datetime
) -> list[Problem]:
    """GitHub Actions that don't start, mostly fail, or stopped running on schedule."""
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
        finished = [
            run
            for run in runs
            if run.get("conclusion") in {"success", "failure", "timed_out"}
            and run.get("event") not in WATCHED_WORKFLOWS[workflow].red_is_an_answer
        ]
        failed = [run for run in finished if run["conclusion"] != "success"]
        # One failure among many runs is a flake that the next run made up for.
        if failed and 2 * len(failed) >= len(finished):
            problems.append(
                {
                    "key": f"actions-failed:{workflow}",
                    "what": (
                        f"{workflow} failed in {len(failed)} of its {len(finished)} "
                        f"run(s) in the last {RUN_WINDOW}."
                    ),
                    "link": failed[0].get("html_url", ""),
                }
            )
    for workflow, job in WATCHED_WORKFLOWS.items():
        runs = runs_by_workflow.get(workflow)
        if runs is None or job.late_after is None:
            continue  # an unreadable one is already reported
        started = [
            when(run.get("created_at"))
            for run in runs
            if run.get("event") == "schedule"
            and run.get("conclusion") != "startup_failure"
        ]
        latest = max((time for time in started if time), default=None)
        if latest is None or now - latest > job.late_after:
            problems.append(
                {
                    "key": f"schedule-late:{workflow}",
                    "what": (
                        f"{workflow}'s scheduled run hasn't started in the last "
                        f"{job.late_after}. It {job.does[0].lower()}{job.does[1:]}"
                    ),
                }
            )
    return problems


def setting_problems(raw: object) -> list[Problem]:
    """Mistakes in the settings, which would otherwise quietly run on the defaults."""
    return [
        {"key": f"setting:{path}", "what": f"The triage setting {path} {why}."}
        for path, why in sorted(settings.problems(raw).items())
    ]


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

    `told` maps a problem key to when Slack last heard of it. After REMEMBER the key
    goes, so a problem that is still open is posted again, marked as a repeat. Outside
    office hours problems to post go into `held` instead, and are posted the next
    morning even if they have cleared by then (a bad run ages out of RUN_WINDOW
    long before 8am).
    """
    repeats = {key for key, p in held.items() if p["what"].endswith(REPEAT)}
    remembered = {
        key: seen for key, seen in told.items() if (when(seen) or now) > now - REMEMBER
    }
    fresh = [
        {**problem, "what": problem["what"] + REPEAT}
        if problem["key"] in told or problem["key"] in repeats
        else problem
        for problem in current
        if problem["key"] not in remembered
    ]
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
        for name, job in SCHEDULED.items():
            runs = client.read_flow_runs(
                flow_filter=FlowFilter(name={"any_": [job.flow]}),
                flow_run_filter=FlowRunFilter(state={"type": {"any_": ["COMPLETED"]}}),
                sort=FlowRunSort.END_TIME_DESC,
                limit=1,
            )
            found[name] = when(runs[0].end_time) if runs else None
    return found


def last_bad() -> dict[str, dict]:
    """Each scheduled job's latest ended run, when it ended badly."""
    found = {}
    with get_client(sync_client=True) as client:
        for name, job in SCHEDULED.items():
            runs = client.read_flow_runs(
                flow_filter=FlowFilter(name={"any_": [job.flow]}),
                flow_run_filter=FlowRunFilter(
                    state={"type": {"any_": ["COMPLETED", "FAILED", "CRASHED"]}}
                ),
                sort=FlowRunSort.END_TIME_DESC,
                limit=1,
            )
            state = runs[0].state if runs else None
            if state and state.name in BAD_STATES:
                found[name] = {"state": state.name, "message": state.message or ""}
    return found


def recent_runs(since: datetime) -> list[dict]:
    """Runs that ended since `since`, however long ago they started."""
    with get_client(sync_client=True) as client:
        runs = client.read_flow_runs(
            flow_run_filter=FlowRunFilter(end_time={"after_": since}), limit=200
        )
        flows = {flow.id: flow.name for flow in client.read_flows(limit=200)}
    names = {job.flow: name for name, job in jobs().items() if job.flow}
    found = []
    for run in runs:
        flow = flows.get(run.flow_id, "unknown")
        # An agent plan that a job called fails its job too, so it is counted there.
        if flow.startswith(AGENT_PLAN) and flow not in names:
            continue
        found.append(
            {
                # A flow that isn't a job (someone's experiment) goes by its own name.
                "job": names.get(flow, flow),
                "state": run.state.name if run.state else None,
                "message": (run.state.message or "") if run.state else "",
            }
        )
    return found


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


def reviewed_head(github: GitHub, reviewer: str, number: int) -> str | None:
    """The newest head the reviewer's latest review of this PR covers."""
    try:
        reviews = github.pages(f"repos/{REPOSITORY}/pulls/{number}/reviews")
    except Exception:  # unreadable: report it as unreviewed rather than drop it
        return None
    mine = [r for r in reviews if (r.get("user") or {}).get("login") == reviewer]
    latest = max(mine, key=lambda review: review["id"], default=None)
    return covered_head(latest) if latest else None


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
    reviewer = settings.load().reviewer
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
        *setting_problems(Variable.get(settings.VARIABLE, default={})),
        *(late := scheduled_jobs(last_finished(), now, last_bad())),
        *(
            problem
            for problem in bad_runs(recent_runs(now - RUN_WINDOW))
            if problem["key"] not in {p["key"] for p in late}
        ),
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
# a contributor PR, which the review automation doesn't hear. Two tries per head. A PR
# whose issue is about to go through intake waits for that, because intake reviews both.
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


def verdict_code() -> str:
    """The prompts, models and steps that produce triage's verdicts.

    The committed item plan holds a placeholder for the commit, so it changes only
    when one of those does, not on every deploy.
    """
    return digest(json.loads((AGENTIC_DIR / "code-plans/item.json").read_text()))


def attempt_code(runtime: dict, repair: bool) -> str:
    """What resets the tries: any deploy for failures, a changed plan for repairs.

    A failed run can be fixed by any flow change. A repair verdict comes from the
    item plan, so only a change to that plan is worth another repair attempt.
    """
    return verdict_code() if repair else runtime["source_sha"]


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


def reviewed_with_issue(
    due: list[dict], running: set[int], pulls: list[dict]
) -> set[int]:
    """PRs whose issue has an intake running or due because something changed on it.

    That intake reviews the PR too. If it doesn't, the issue is no longer due and the
    next pass starts the review.
    """
    issues = running | {
        item["issue_number"] for item in due if item["why"] == "changed since triage"
    }
    return {
        pull["number"]
        for number, found in addressed(pulls).items()
        if number in issues
        for pull in found
    }


def unreviewed(
    pulls: list[dict],
    reviewed_head: Callable[[int], str | None],
    committed_at: Callable[[str], datetime | None],
    now: datetime,
    with_issue: set[int] | frozenset[int] = frozenset(),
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
            or pull["number"] in with_issue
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
    if "runtime" not in parameters:
        raise ValueError(f"{ISSUE_AUTOMATION} lost its pinned intake parameters")
    return action.deployment_id, {"runtime": parameters["runtime"]}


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
    in_flight = busy(unfinished(deployment_id), contributed)
    found = plan(
        issues,
        contributed,
        handled,
        source_sha,
        max_dispatch,
        in_flight,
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
    reviewer = settings.load().reviewer
    reviews = plan_reviews(
        unreviewed(
            pulls,
            lambda n: reviewed_head(github, reviewer, n),
            lambda sha: commit_time(read, sha),
            datetime.now(UTC),
            reviewed_with_issue(found["due"], in_flight, contributed),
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

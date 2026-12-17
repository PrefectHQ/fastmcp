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
- no outside PR's CI has waited more than six hours for a maintainer to approve it;
- every ready maintainer PR into main pushed in the last week got the triage
  reviewer's review of its head within two hours, and one held back by a DNM or
  [DRAFT] marker in its title or description is named.

Each failed check is a problem with a stable key. The full list is saved as the
`fastmcp-triage-health` artifact every hour, and the weekday triage check works from
it. Slack hears only about problems it hasn't been told of, and only on weekdays
between 8 and 5 Chicago time: a problem found at night is held and posted the next
morning, even if it has cleared by then.
Each line says what broke, on which issue or job. Problems that clear are not posted;
a problem that clears and comes back within a day is not posted again.

Nothing here writes to GitHub.
"""

from __future__ import annotations

from collections.abc import Callable, Iterable
from datetime import UTC, datetime, timedelta
from urllib.parse import quote
from zoneinfo import ZoneInfo

from prefect import flow, get_run_logger
from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import ArtifactCreate
from prefect.client.schemas.filters import (
    ArtifactFilter,
    DeploymentFilter,
    FlowFilter,
    FlowRunFilter,
)
from prefect.client.schemas.sorting import ArtifactSort, FlowRunSort
from prefect.context import FlowRunContext
from prefect.events import emit_event
from prefect.variables import Variable

from flows.agentic_backlog import MAINTAINER_ASSOCIATIONS, handled_key
from flows.agentic_github import GitHub
from flows.agentic_intake import hold_reason
from flows.agentic_labels import CONFIG_VARIABLE, TRIAGE_LABEL
from flows.agentic_pr_review import review_config, skip_reason
from flows.agentic_stack_runtime import secret_sync
from flows.agentic_triage_review import REPAIR_PREFIX

REPOSITORY = "PrefectHQ/fastmcp"
HEALTH_KEY = "fastmcp-triage-health"
NEXT_KEY = "fastmcp-triage-next-{number}"

# Scheduled deployments and the longest gap between finished runs that is normal.
SCHEDULED_DEPLOYMENTS = {
    "cloud-triage-follow-through": timedelta(hours=2),
    "cloud-triage-memory-sync": timedelta(hours=1),
    "cloud-triage-sweep": timedelta(hours=26),
}
# Scheduled code-node plans (agentic_code_nodes.py), by the flow they run under.
SCHEDULED_PLANS = {
    "fastmcp-stack-digest": timedelta(hours=4),
    "fastmcp-stack-audit": timedelta(hours=26),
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

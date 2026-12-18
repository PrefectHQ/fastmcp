"""The morning audit of triage's own decisions, a scheduled plan that posts to Slack.

The plan is built in `plans.py`; `gather_context` and `deliver` are its code nodes.
"""

from __future__ import annotations

from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from urllib.parse import quote
from uuid import uuid4

from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import ArtifactCreate
from prefect.client.schemas.filters import ArtifactFilter
from prefect.client.schemas.sorting import ArtifactSort
from prefect.events import emit_event

from flows.followup import SWEEP_LABEL
from flows.github import DUPLICATE_LABEL, MRE_LABEL, GitHub
from flows.plans import Audit
from flows.runtime import secret_sync
from flows.triage import DECISION_TYPE

# A daily look for mistakes the triage automation made on GitHub. Reports only.
#
# Triage holds whatever it isn't sure of, but a wrong write still costs a reporter
# their issue, and until now a wrong call was found only when someone happened to
# look. The audit plan's `gather` code node collects what automation did on GitHub
# lately (labels that start a closing clock, and items it closed), the automated
# writes a person later undid, and every open item whose clock is still running. It hands them to the `audit` agent
# role, which judges each against the issue itself and writes a short report, and the
# `deliver` code node keeps the report and posts it to Slack. Nothing here writes to
# GitHub. The plan is built in `plans.py`.

REPOSITORY = "PrefectHQ/fastmcp"
# Labels that close an item on a timer unless someone steps in.
CLOCK_LABELS = (MRE_LABEL, DUPLICATE_LABEL, SWEEP_LABEL)
REPORT_KEY = "fastmcp-triage-audit"
MAX_ITEMS = 30
MAX_EVENT_PAGES = 10
# How long the audit follows an autonomous decision to its outcome.
DECISION_WINDOW = timedelta(days=30)
MAX_DECISIONS = 50

Request = Callable[[str], object]


def automated(actor: dict | None) -> bool:
    return bool(actor) and (
        actor.get("type") == "Bot" or str(actor.get("login", "")).endswith("[bot]")
    )


def recent_events(request: Request, since: datetime) -> list[dict]:
    """Repository issue events newer than `since`, newest first."""
    events: list[dict] = []
    for page in range(1, MAX_EVENT_PAGES + 1):
        batch = request(f"repos/{REPOSITORY}/issues/events?per_page=100&page={page}")
        if not isinstance(batch, list):
            raise ValueError("Expected a list of issue events")
        for event in batch:
            if parse_time(event["created_at"]) < since:
                return events
            events.append(event)
        if len(batch) < 100:
            break
    return events


def parse_time(value: str) -> datetime:
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def is_issue(event: dict) -> bool:
    return "pull_request" not in (event.get("issue") or {})


def label_name(event: dict) -> str:
    return (event.get("label") or {}).get("name") or ""


def automated_writes(events: list[dict]) -> list[dict]:
    """Clock labels and closures automation applied to issues."""
    writes = []
    for event in events:
        if not is_issue(event) or not automated(event.get("actor")):
            continue
        if event.get("event") == "labeled" and label_name(event) in CLOCK_LABELS:
            write = f"added {label_name(event)}"
        elif event.get("event") == "closed":
            write = "closed"
        else:
            continue
        writes.append(
            {
                "number": event["issue"]["number"],
                "write": write,
                "by": event["actor"]["login"],
                "at": event["created_at"],
            }
        )
    return writes


def reversals(events: list[dict], history: Callable[[int], list[dict]]) -> list[dict]:
    """Automated writes a person undid: a clock label removed, a closed issue reopened."""
    found = []
    for event in events:
        if not is_issue(event) or automated(event.get("actor")):
            continue
        kind = event.get("event")
        if kind == "unlabeled" and label_name(event) in CLOCK_LABELS:
            undone = ("labeled", label_name(event))
        elif kind == "reopened":
            undone = ("closed", "")
        else:
            continue
        number = event["issue"]["number"]
        earlier = [
            prior
            for prior in history(number)
            if prior.get("event") == undone[0]
            and label_name(prior) == undone[1]
            and parse_time(prior["created_at"]) < parse_time(event["created_at"])
        ]
        if earlier and automated(earlier[-1].get("actor")):
            found.append(
                {
                    "number": number,
                    "write": "added " + undone[1] if undone[1] else "closed",
                    "by": earlier[-1]["actor"]["login"],
                    "undone_by": event["actor"]["login"],
                    "at": event["created_at"],
                }
            )
    return found


def clocks(pages: Callable[[str], list[dict]]) -> list[dict]:
    """Open issues whose closing clock is running."""
    found: dict[int, dict] = {}
    for label in CLOCK_LABELS:
        for item in pages(
            f"repos/{REPOSITORY}/issues?state=open&labels={quote(label)}"
        ):
            if "pull_request" not in item:
                found.setdefault(
                    item["number"], {"number": item["number"], "labels": []}
                )
                found[item["number"]]["labels"].append(label)
    return sorted(found.values(), key=lambda item: item["number"])


def subject(request: Request, pages: Callable[[str], list[dict]], number: int) -> dict:
    """What the auditor needs to judge an item: the issue and its latest human talk."""
    issue = request(f"repos/{REPOSITORY}/issues/{number}")
    if not isinstance(issue, dict):
        return {"number": number, "unavailable": True}
    comments = pages(f"repos/{REPOSITORY}/issues/{number}/comments")
    human = [
        {
            "author": (comment.get("user") or {}).get("login"),
            "association": comment.get("author_association"),
            "body": (comment.get("body") or "")[:600],
        }
        for comment in comments
        if not automated(comment.get("user"))
    ]
    return {
        "number": number,
        "title": issue.get("title"),
        "state": issue.get("state"),
        "author": (issue.get("user") or {}).get("login"),
        "author_association": issue.get("author_association"),
        "labels": sorted(label.get("name") for label in issue.get("labels") or []),
        "created_at": issue.get("created_at"),
        "body": (issue.get("body") or "")[:2000],
        "comments": human[-5:],
    }


def decision_records(now: datetime) -> list[dict]:
    """Triage's autonomous decisions within `DECISION_WINDOW`, latest per issue."""
    with get_client(sync_client=True) as client:
        found = client.read_artifacts(
            artifact_filter=ArtifactFilter(type={"any_": [DECISION_TYPE]}),
            sort=ArtifactSort.CREATED_DESC,
            limit=MAX_DECISIONS * 2,
        )
    records: dict[int, dict] = {}
    for artifact in found:
        data = artifact.data
        if not isinstance(data, dict) or not data.get("at"):
            continue
        if parse_time(data["at"]) < now - DECISION_WINDOW:
            continue
        records.setdefault(data["issue_number"], data)
    return list(records.values())[:MAX_DECISIONS]


def outcome(request: Request, record: dict, now: datetime) -> dict:
    """Where one autonomous decision ended up, from GitHub as it is now.

    reverted: a commit on main reverts the PR. merged: the PR landed. unassigned:
    a person took the assignee off the issue, which overrules the decision.
    abandoned: the PR closed without merging. open: still under way, with its age.
    not_assigned: GitHub didn't take the assignment and the PR wasn't reopened
    either, so there is nothing to follow. A PR reopened in place of a refused
    assignment is followed like an assignment, without the unassigned case.
    """
    if record.get("action") == "close":
        return close_outcome(request, record, now)
    if not record.get("assigned") and not record.get("bypassed"):
        # GitHub refused the write; nobody overruled anything.
        return {"outcome": "not_assigned"}
    issue = request(f"repos/{REPOSITORY}/issues/{record['issue_number']}")
    pull = request(f"repos/{REPOSITORY}/pulls/{record['pr_number']}")
    if not isinstance(issue, dict) or not isinstance(pull, dict):
        return {"outcome": "unreadable"}
    assignees = {str(a.get("login", "")).lower() for a in issue.get("assignees") or []}
    days = (now - parse_time(record["at"])).days
    if pull.get("merged_at"):
        query = quote(f'repo:{REPOSITORY} "#{record["pr_number"]}" revert')
        found = request(f"search/commits?q={query}&per_page=5")
        items = found.get("items") if isinstance(found, dict) else None
        reverted = any(
            "revert" in str((item.get("commit") or {}).get("message", "")).lower()
            for item in items or []
        )
        return {"outcome": "reverted" if reverted else "merged", "days": days}
    if record.get("assigned") and str(record["assignee"]).lower() not in assignees:
        return {"outcome": "unassigned", "days": days}
    if pull.get("state") == "closed":
        return {"outcome": "abandoned", "days": days}
    return {"outcome": "open", "days": days}


def close_outcome(request: Request, record: dict, now: datetime) -> dict:
    """reopened: a person undid the close, which overrules it. closed: it stands.
    not_closed: the write didn't take, so there is nothing to follow. A duplicate
    handed to the duplicate lifecycle is flagged while it waits, vetoed once a
    person stopped it."""
    if not record.get("closed"):
        return {"outcome": "not_closed"}
    item = request(f"repos/{REPOSITORY}/issues/{record['issue_number']}")
    if not isinstance(item, dict):
        return {"outcome": "unreadable"}
    days = (now - parse_time(record["at"])).days
    if record.get("via") and item.get("state") != "closed":
        # A flagged duplicate waits out its cooldown; a person removing the label
        # (or commenting, which makes the lifecycle remove it) vetoes it.
        flagged = record["via"] in {
            label.get("name") for label in item.get("labels") or []
        }
        return {"outcome": "flagged" if flagged else "vetoed", "days": days}
    return {
        "outcome": "closed" if item.get("state") == "closed" else "reopened",
        "days": days,
    }


def decisions(
    request: Request,
    pages: Callable[[str], list[dict]],
    records: list[dict],
    now: datetime,
) -> list[dict]:
    """Each autonomous decision with its evidence, outcome and the issue itself."""
    found = []
    for record in records:
        if record.get("action") == "close":
            found.append(
                {
                    **record,
                    **outcome(request, record, now),
                    "issue": subject(request, pages, record["issue_number"]),
                }
            )
            continue
        pull = request(f"repos/{REPOSITORY}/pulls/{record['pr_number']}")
        found.append(
            {
                **record,
                **outcome(request, record, now),
                "issue": subject(request, pages, record["issue_number"]),
                "pr_title": pull.get("title") if isinstance(pull, dict) else None,
                "pr_body": (pull.get("body") or "")[:1500]
                if isinstance(pull, dict)
                else None,
            }
        )
    return found


def gather(
    read: GitHub, now: datetime, hours: int, records: list[dict] | None = None
) -> dict:
    events = recent_events(read.request, now - timedelta(hours=hours))

    def history(number: int) -> list[dict]:
        return read.pages(f"repos/{REPOSITORY}/issues/{number}/events")

    writes = automated_writes(events)
    undone = reversals(events, history)
    running = clocks(read.pages)
    numbers = list(
        dict.fromkeys(
            [item["number"] for item in undone]
            + [item["number"] for item in running]
            + [item["number"] for item in writes]
        )
    )
    made = decisions(read.request, read.pages, records or [], now)
    return {
        "since": (now - timedelta(hours=hours)).isoformat(),
        "decisions": made,
        "decision_outcomes": dict(
            sorted(
                {
                    name: sum(1 for d in made if d.get("outcome") == name)
                    for name in {d.get("outcome") for d in made}
                }.items()
            )
        ),
        "writes": writes,
        "reversals": undone,
        "clocks": running,
        "items": [
            subject(read.request, read.pages, number) for number in numbers[:MAX_ITEMS]
        ],
        "items_left_out": max(0, len(numbers) - MAX_ITEMS),
    }


def post(text: str) -> None:
    emit_event(
        event="fastmcp.triage.outcome",
        # The Slack automation (fastmcp-triage-outcome) matches fastmcp.triage.intake.*
        resource={"prefect.resource.id": f"fastmcp.triage.intake.audit-{uuid4()}"},
        payload={"text": text},
    )


def retain(report: dict) -> None:
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(key=REPORT_KEY, type="fastmcp-triage-audit", data=report)
        )


def gather_context(hours: int) -> dict:
    """The gather code node: the writes, reversals and clocks the auditor judges."""
    now = datetime.now(UTC)
    read = GitHub(secret_sync("fastmcp-triage-gh-token"))
    return {
        "context": {
            "now": now.isoformat(),
            **gather(read, now, hours, decision_records(now)),
        }
    }


def last_report() -> dict | None:
    with get_client(sync_client=True) as client:
        found = client.read_artifacts(
            artifact_filter=ArtifactFilter(key={"any_": [REPORT_KEY]}),
            sort=ArtifactSort.CREATED_DESC,
            limit=1,
        )
    data = found[0].data if found else None
    return data if isinstance(data, dict) else None


def already_reported(mistakes: list[dict], previous: dict | None) -> bool:
    """Whether every mistake was in the previous report, so posting would repeat it.

    A mistake is the same one only when the issue and the write match: a new write
    on an issue reported before (a close after a label) needs a different undo.
    """

    def key(mistake: dict) -> tuple:
        return mistake.get("number"), mistake.get("write")

    before = {key(m) for m in (previous or {}).get("mistakes") or []}
    return bool(mistakes) and {key(m) for m in mistakes} <= before


def deliver(decision: dict, context: dict | None = None) -> dict:
    """The deliver code node: keep the report, and post it when the auditor says so.

    The report keeps the gathered decision outcomes next to the auditor's verdicts,
    so a reader sees what happened to each assignment, not only the judgment.
    """
    result = Audit.model_validate(decision)
    gathered = (context or {}).get("context", context or {})
    previous = last_report()
    retain(
        {
            "at": datetime.now(UTC).isoformat(),
            "mistakes": [mistake.model_dump() for mistake in result.mistakes],
            "decisions": [verdict.model_dump() for verdict in result.decisions],
            "decision_outcomes": gathered.get("decision_outcomes", {}),
            "decision_records": [
                {
                    key: record.get(key)
                    for key in (
                        "issue_number",
                        "pr_number",
                        "action",
                        "assignee",
                        "outcome",
                        "days",
                    )
                }
                for record in gathered.get("decisions", [])
            ],
            "why": result.why,
        }
    )
    numbers = [mistake.number for mistake in result.mistakes]
    posted = result.post and bool(result.text.strip())
    why = result.why
    mistakes = [mistake.model_dump() for mistake in result.mistakes]
    if (
        posted
        and not gathered.get("reversals")
        and already_reported(mistakes, previous)
    ):
        posted, why = False, f"Dropped as a repeat of the last report. {why}"[:1000]
    if posted:
        post(result.text)
    return {
        "delivery": {
            "posted": posted,
            "mistakes": numbers,
            "why": why,
        }
    }

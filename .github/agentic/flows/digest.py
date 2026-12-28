"""The morning digest (with the audit) and the midday checks, a scheduled plan that posts to Slack.

The plan is built in `plans.py`; `gather_context` and `deliver` are its code nodes.
"""

from __future__ import annotations

import re
import time
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from typing import Literal
from urllib.parse import quote
from uuid import UUID, uuid4

from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import ArtifactCreate
from prefect.client.schemas.filters import (
    ArtifactFilter,
    DeploymentFilter,
    FlowRunFilter,
)
from prefect.client.schemas.sorting import ArtifactSort
from prefect.events import emit_event

from flows import settings
from flows.github import (
    MAINTAINER_ASSOCIATIONS,
    TRIAGE_LABEL,
    GitHub,
    can_write,
    clip,
    directly_addresses,
    first_sentence,
    followed,
    labels_of,
    mrkdwn,
)
from flows.plans import Digest
from flows.runtime import secret_sync
from flows.vouch import load_standing

# Triage's Slack voice: an agent reads the day's state and decides what to say.
#
# Intake no longer posts a line per issue. When it leaves an issue for a maintainer it
# labels it `needs:triage` and records the next step under `fastmcp-triage-next-<n>`.
# The digest plan's `gather` code node collects that queue, the last day of intake
# runs and what was already posted (`gather_context`), the `digest` agent decides
# whether anything is worth a message and writes it, and the `deliver` code node posts
# only what the agent returned (`deliver`). The plan is built in
# `plans.py`.
#
# It also gathers the contributions the issue-link gate closed. The gate closes an
# outside PR unless its author is assigned the issue it fixes, and reopens it once they
# are, so each one waits on a maintainer to assign the contributor or decline, and
# nothing else would ever ask him (#6820, #6821).
#
# `morning` runs every morning for the digest. `check` runs twice in the working
# day and posts only something new that shouldn't wait for the next morning. The
# morning run also carries the audit of triage's own writes and decisions
# (`audit.py`), the day's fix batch (`fix_batch.py`) and any new finding of the goals
# check (`goals.py`), which code puts at the top word for word, and every open question
# of the backlog pass (`backlog.asks`), which code lists at the end. So the maintainer
# gets every yes or no triage wants from him once a day, until he answers it. A check never
# sees the closed contributions (those wait for the digest), and `deliver` drops a
# check post that only names items an earlier post already named.

REPOSITORY = "PrefectHQ/fastmcp"
QUEUE_URL = f"https://github.com/{REPOSITORY}/issues?q=" + quote(
    f'is:open label:"{TRIAGE_LABEL}"'
)
NEXT_KEY = "fastmcp-triage-next-{number}"
POSTED_KEY = "fastmcp-triage-digest-posted"
GATE_LABEL = "missing-issue-link"
# How far back closed contributions still count as waiting, and how much to show.
GATE_WINDOW = timedelta(days=30)
GATE_PAGES = 5
GATE_SENDERS = 10
GATE_PER_SENDER = 5
# Trusted contributors first, watched ones last; ignored ones are left out.
STANDING_ORDER = {"vouched": 0, "skeptical": 2}
# Every number written as an issue reference, in any form `directly_addresses` reads.
ISSUE_NUMBER = re.compile(r"(?:#|/issues/)(\d+)")
# In the order the list shows them: the quickest to answer first.
ASK_WORDS = {"MERGE": "Merge?", "CLOSE": "Close?", "DECIDE": "Decide:"}
# "Should X? Recommend yes", without the reasons that follow.
RECOMMENDED = re.compile(r".*?\?\s+Recommend\w*:?\s+(?:yes|no)\b", re.I | re.S)
ASK_LENGTH = 300
# Slack asks for messages under 4,000 characters.
MESSAGE_LENGTH = 3500
# Slack gets messages sent together in any order.
BETWEEN_MESSAGES = 5


def next_key(number: int) -> str:
    return NEXT_KEY.format(number=number)


def record_next_step(owner: UUID, number: int, line: str) -> None:
    """Keep the latest next step for an issue so the digest can say it."""
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key=next_key(number),
                flow_run_id=owner,
                type="fastmcp-triage-next",
                data={"line": line, "at": datetime.now(UTC).isoformat()},
            )
        )


def artifacts(key: str, limit: int) -> list[dict]:
    with get_client(sync_client=True) as client:
        records = client.read_artifacts(
            artifact_filter=ArtifactFilter(key={"any_": [key]}),
            sort=ArtifactSort.CREATED_DESC,
            limit=limit,
        )
    return [record.data for record in records if isinstance(record.data, dict)]


def waiting(open_items: list[dict]) -> list[dict]:
    """The open issues labeled `needs:triage` that no open PR fixes, oldest first. An
    issue with a fix PR follows it, and the PR is judged on its own."""
    following = followed(open_items)
    return [
        item
        for item in open_items
        if "pull_request" not in item
        and TRIAGE_LABEL in labels_of(item)
        and item["number"] not in following
    ]


def queue_entry(item: dict, now: datetime) -> dict:
    number = item["number"]
    created = datetime.fromisoformat(item["created_at"].replace("Z", "+00:00"))
    steps = artifacts(next_key(number), 1)
    return {
        "number": number,
        "title": item.get("title"),
        "author": (item.get("user") or {}).get("login"),
        "labels": sorted(label.get("name") for label in item.get("labels") or []),
        "age_days": (now - created).days,
        "comments": item.get("comments", 0),
        "next_step": steps[0].get("line") if steps else None,
    }


def _when(value: str) -> datetime:
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def gate_closed_pulls(read: Callable[[str], object], since: datetime) -> list[dict]:
    """Outside PRs the issue-link gate closed since `since`, newest first."""
    found = []
    for page in range(1, GATE_PAGES + 1):
        batch = read(
            f"repos/{REPOSITORY}/pulls?state=closed&sort=updated&direction=desc"
            f"&per_page=100&page={page}"
        )
        if not isinstance(batch, list):
            break
        for pull in batch:
            labels = {label.get("name") for label in pull.get("labels") or []}
            if (
                pull.get("merged_at") is None
                and GATE_LABEL in labels
                and (pull.get("user") or {}).get("type") == "User"
                and pull.get("author_association") not in MAINTAINER_ASSOCIATIONS
                and pull.get("closed_at")
                and _when(pull["closed_at"]) >= since
            ):
                found.append(pull)
        if len(batch) < 100 or _when(batch[-1]["updated_at"]) < since:
            break
    return found


def maintainer_answered(
    read: Callable[[str], object], pull: dict, writers: dict[str, bool]
) -> bool:
    """Whether a maintainer commented on the PR after the gate closed it.

    That is a decision (usually a decline), so the PR stops waiting on one. A
    maintainer whose org membership is private shows up as a plain contributor,
    so anyone else's comment is checked against write access (`writers` caches it).
    """
    comments = read(f"repos/{REPOSITORY}/issues/{pull['number']}/comments?per_page=100")
    if not isinstance(comments, list):
        return False
    closed = _when(pull["closed_at"])
    for comment in comments:
        user = comment.get("user") or {}
        if user.get("type") != "User" or _when(comment["created_at"]) <= closed:
            continue
        if comment.get("author_association") in MAINTAINER_ASSOCIATIONS:
            return True
        login = user.get("login")
        if not login or login == (pull.get("user") or {}).get("login"):
            continue
        if login not in writers:
            try:
                writers[login] = can_write(read, login)
            except ValueError:
                writers[login] = False
        if writers[login]:
            return True
    return False


def gate_closed(
    read: Callable[[str], object],
    standing: Callable[[str], dict] | None,
    now: datetime,
) -> list[dict]:
    """Closed contributions waiting on a maintainer to assign their author or decline.

    A PR counts while the issue it says it fixes is open and assigned to nobody, and
    no maintainer has answered on the PR since it was closed. Assigning the author
    reopens the PR and assigning anyone else decides it, so either drops it from
    here. Grouped by contributor: reproduced issues first, then contributors the
    contributor graph vouches for, with the ones it is skeptical of last and the
    ones it denounces left out.
    """
    groups: dict[str, list[dict]] = {}
    issues: dict[int, dict | None] = {}
    writers: dict[str, bool] = {}
    for pull in gate_closed_pulls(read, now - GATE_WINDOW):
        body = pull.get("body") or ""
        mentioned = sorted({int(n) for n in ISSUE_NUMBER.findall(body)})
        numbers = [n for n in mentioned if directly_addresses(body, n)]
        waiting_on = []
        for number in numbers:
            if number not in issues:
                item = read(f"repos/{REPOSITORY}/issues/{number}")
                issues[number] = item if isinstance(item, dict) else None
            issue = issues[number]
            if (
                issue is not None
                and "pull_request" not in issue
                and issue.get("state") == "open"
                and not issue.get("assignees")
            ):
                waiting_on.append(issue)
        if not waiting_on or maintainer_answered(read, pull, writers):
            continue
        sender = pull["user"]["login"]
        for issue in waiting_on:
            steps = artifacts(next_key(issue["number"]), 1)
            step = steps[0].get("line") if steps else None
            groups.setdefault(sender, []).append(
                {
                    "pr": pull["number"],
                    "title": pull.get("title"),
                    "closed_at": pull["closed_at"],
                    "issue": issue["number"],
                    "issue_title": issue.get("title"),
                    "issue_author": (issue.get("user") or {}).get("login"),
                    "next_step": step,
                    "reproduced": bool(step and step.lower().startswith("reproduced")),
                }
            )
    entries: list[dict] = []
    for sender, prs in groups.items():
        # Reproduced first, then the most recent: a contributor who just opened a
        # PR is still around to take an assignment.
        prs.sort(key=lambda pr: pr["closed_at"], reverse=True)
        prs.sort(key=lambda pr: not pr["reproduced"])
        known = standing(sender)["standing"] if standing else "unknown"
        if known == "denounced":
            continue
        entries.append(
            {
                "sender": sender,
                "standing": known,
                "count": len(prs),
                "prs": prs[:GATE_PER_SENDER],
            }
        )
    entries.sort(
        key=lambda entry: max(pr["closed_at"] for pr in entry["prs"]), reverse=True
    )
    entries.sort(
        key=lambda entry: (
            not any(pr["reproduced"] for pr in entry["prs"]),
            STANDING_ORDER.get(entry["standing"], 1),
        )
    )
    return entries[:GATE_SENDERS]


def intake_runs(since: datetime) -> dict:
    with get_client(sync_client=True) as client:
        runs = client.read_flow_runs(
            deployment_filter=DeploymentFilter(name={"any_": ["cloud-triage-intake"]}),
            flow_run_filter=FlowRunFilter(start_time={"after_": since}),
            limit=200,
        )
    states: dict[str, int] = {}
    problems = []
    for run in runs:
        if run.state is None:
            continue
        name = run.state.name or "Unknown"
        states[name] = states.get(name, 0) + 1
        if name != "Completed" and run.state.message:
            problems.append(
                {
                    "state": name,
                    "at": str(run.start_time),
                    "message": run.state.message[:600],
                }
            )
    return {"since": since.isoformat(), "states": states, "problems": problems[:20]}


def ask_words(ask: dict) -> str:
    """The question without its reasons, short enough to read a long list on a phone."""
    if question := ask["question"]:
        short = RECOMMENDED.match(question)
        return short.group() if short else question
    if ask["verdict"] == "CLOSE":
        return f"{ask['title']}: {first_sentence(ask['why'])}"
    return ask["title"]


def ask_messages(asks: list[dict]) -> list[str]:
    """Every open question, one linked line each, in as many messages as Slack needs."""
    lines = []
    for ask in sorted(asks, key=lambda ask: [*ASK_WORDS].index(ask["verdict"])):
        path = "pull" if ask["kind"] == "pr" else "issues"
        link = f"https://github.com/{REPOSITORY}/{path}/{ask['number']}"
        lines.append(
            f"• <{link}|#{ask['number']}> *{ASK_WORDS[ask['verdict']]}* "
            f"{mrkdwn(clip(ask_words(ask), ASK_LENGTH))}"
        )
    chunks: list[list[str]] = []
    for line in lines:
        if not chunks or sum(len(kept) + 1 for kept in chunks[-1]) + len(line) > (
            MESSAGE_LENGTH
        ):
            chunks.append([])
        chunks[-1].append(line)
    messages = []
    for index, chunk in enumerate(chunks, 1):
        part = f" ({index} of {len(chunks)})" if len(chunks) > 1 else ""
        title = f"*Waiting on your yes or no: {len(asks)}*{part}"
        messages.append("\n".join([title, *chunk]))
    return messages


def post(text: str, asks: list[dict]) -> None:
    """Send `text`, then the open questions, and keep what was said."""
    messages = [message for message in (text, *ask_messages(asks)) if message]
    for index, message in enumerate(messages):
        if index:
            time.sleep(BETWEEN_MESSAGES)
        emit_event(
            event="fastmcp.triage.outcome",
            # The Slack automation (fastmcp-triage-outcome) matches fastmcp.triage.intake.*
            resource={"prefect.resource.id": f"fastmcp.triage.intake.digest-{uuid4()}"},
            payload={"text": message},
        )
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key=POSTED_KEY,
                type="fastmcp-triage-digest",
                data={
                    "text": text,
                    "asks": [ask["number"] for ask in asks],
                    "at": datetime.now(UTC).isoformat(),
                },
            )
        )


def gather_context(mode: Literal["morning", "check"], hours: int = 26) -> dict:
    """The gather code node: everything the digest agent reads.

    The morning run audits the last `hours` of triage's writes too.
    """
    from flows import audit, backlog, fix_batch, goals

    now = datetime.now(UTC)
    read = GitHub(secret_sync("fastmcp-triage-gh-token"))
    morning = mode == "morning"
    open_items = read.pages(
        f"repos/{REPOSITORY}/issues?state=open&sort=created&direction=asc"
    )
    recent = artifacts(POSTED_KEY, 8)
    latest = artifacts(fix_batch.LATEST_KEY, 1)
    batch = fix_batch.unposted(latest[0] if latest else None, recent)
    finding = artifacts(goals.LATEST_KEY, 1)
    asks = []
    if morning:
        parked = settings.load().fix_batch.parked
        judged = {
            number: record["at"]
            for number, record in fix_batch.latest_items().items()
            if not record.get("broke")
        }
        asks = backlog.asks(backlog.latest_records(), open_items, judged, set(parked))
    return {
        "context": {
            "mode": mode,
            "now": now.isoformat(),
            "queue_url": QUEUE_URL,
            "batch": batch,
            "goals": goals.unposted(
                finding[0] if finding else None, recent, open_items, now
            ),
            "asks": asks,
            "queue": [queue_entry(item, now) for item in waiting(open_items)],
            "closed_contributions": gate_closed(read.request, load_standing(), now)
            if morning
            else [],
            "runs": intake_runs(now - timedelta(hours=24)),
            "recent": recent,
            "audit": audit.gather_context(hours) if morning else None,
        }
    }


def numbers_in(text: str) -> set[int]:
    return {int(n) for n in re.findall(r"(?:#|/(?:issues|pull)/)(\d+)", text)}


def repeats(text: str, recent: list[dict]) -> bool:
    """Whether every item `text` names was already named in a recent post."""
    named = numbers_in(text)
    said = set().union(
        *(numbers_in(post.get("text") or "") for post in recent),
        *(post.get("asks") or [] for post in recent),
    )
    return bool(named) and named <= said


def deliver(decision: dict, context: dict | None = None) -> dict:
    """The deliver code node: post what the agent wrote, if it wrote anything.

    A check post that only repeats items already posted is dropped: the same ask
    every few hours is what taught the maintainer to ignore the channel.
    """
    from flows import audit

    result = Digest.model_validate(decision)
    gathered = (context or {}).get("context", context or {})
    if gathered.get("audit") is not None:
        audit.keep(
            [mistake.model_dump() for mistake in result.mistakes],
            [verdict.model_dump() for verdict in result.decisions],
            result.why,
            gathered["audit"],
        )
    posted = result.post and bool(result.text.strip())
    why = result.why
    if (
        posted
        and gathered.get("mode") == "check"
        and repeats(result.text, gathered.get("recent") or [])
    ):
        posted, why = False, f"Dropped as a repeat of a recent post. {why}"[:1000]
    # The agent knows the batch is there but doesn't write it: a rephrased "ready"
    # could promise something the proof didn't show.
    batch = (gathered.get("batch") or {}).get("text") or ""
    goals = (gathered.get("goals") or {}).get("text") or ""
    own = result.text if posted else ""
    said = [part for part in (batch, goals, own) if part.strip()]
    asks = gathered.get("asks") or []
    posted = bool(said or asks)
    if posted:
        post("\n\n".join(said), asks)
    return {
        "delivery": {
            "posted": posted,
            "mistakes": [mistake.number for mistake in result.mistakes],
            "why": why,
        }
    }

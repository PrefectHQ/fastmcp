"""The goals check: when too much is open for too long, find out why and act on it.

The plan is built in `plans.py`; `check` and `deliver` are its code nodes.
"""

from __future__ import annotations

import json
import urllib.request
from collections import Counter
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from statistics import median

from flows.backlog import (
    BacklogConfig,
    due,
    is_bot,
    is_pr,
    parse_time,
    security_related,
    trim,
)
from flows.github import MAINTAINER_ASSOCIATIONS
from flows.plans import Cause, GoalFinding

# `.github/goals.json` declares how many open issues and PRs are okay, per SDK in the
# repository. scripts/backlog_status.py turns that into two numbers and publishes them
# with the half-hourly counts in backlog.json, which is also what the status page
# draws. This plan reads that file every hour, so the page and this check can't
# disagree about whether a goal is met.
#
# - `check` (code) compares the counts with the goals. Most hours it stops there. When a
#   goal has been missed for most of the last half day (`missed`) and the miss hasn't
#   been explained yet (`why_now`), it gathers what is open: each item with the group
#   the triage floor puts it in, who opened it and the backlog pass's last verdict,
#   plus who opened how much lately.
# - the `goals` agent sorts those items into a few causes and picks one action for each.
# - `deliver` (code) counts the items under each cause itself, moves the ones nobody has
#   decided to the front of the backlog pass, and writes the finding for the digest.
#
# It never closes, labels or comments on anything. The backlog pass it hands items to
# isn't told that a goal was missed: it judges each item as it always does, so a real
# report can't be closed to reach a number.
#
# One finding covers a miss for three days (`AGAIN`). It looks again sooner, but never
# within a day, when the count has grown by a quarter of the goal or the goal was met
# in between, and right away when a different goal is missed.

REPOSITORY = "PrefectHQ/fastmcp"
LATEST_KEY = "fastmcp-goals-latest"
BACKLOG_FLOW = "fastmcp-stack-backlog"
HISTORY_URL = f"https://raw.githubusercontent.com/{REPOSITORY}/status/backlog.json"
# The floor's published groups (scripts/triage_floor_queue.py): public, every half hour.
QUEUE_URL = (
    "https://pds.prefect.io/xrpc/com.atproto.repo.getRecord"
    "?repo=did:plc:p4mkz4tnb5fd5oulmwug2e4n"
    "&collection=io.prefect.triage.floor.queue&rkey=prefecthq.fastmcp"
)
# Older inputs mean their publisher stopped, so the check fails instead of guessing.
STALE = timedelta(hours=3)
# A miss counts when the middle count of this window is over, so one merge or one
# burst that clears within hours starts nothing.
WINDOW = timedelta(hours=12)
AGAIN = timedelta(days=3)
SOONEST = timedelta(days=1)
GROWTH = 0.25
ARRIVALS = timedelta(days=14)
KINDS = {"issues": "issue", "prs": "pr"}
NAMES = {"issues": "Open issues", "prs": "Open PRs"}
# Items the backlog pass can be asked to judge now: nothing else decides them.
# Finished fixes belong to the fix batch, and an issue with a fix PR follows it.
UNDECIDED = frozenset(
    {
        "drafts",
        "fix-pr-closed",
        "gated",
        "guide",
        "lost",
        "other",
        "own-issues",
        "own-prs",
        "pr-answered",
        "pr-clean",
        "pr-findings",
        "pr-inconclusive",
        "reproduced",
        "waiting",
    }
)
# The backlog pass takes eight items a run.
PER_RUN = 8
MAX_RUNS = 2
SHOWN = 6


# --- is a goal missed, and is it time to look ---------------------------------------


def limit(goals: dict, category: str) -> int:
    return goals[category]["goal"] + goals[category]["slack"]


def missed(history: dict, now: datetime) -> dict[str, dict]:
    """Each goal that is over now and was for most of `WINDOW`."""
    goals = history["goals"]
    recent = [
        row
        for row in history["samples"]
        if row["source"] == "live" and parse_time(row["at"]) >= now - WINDOW
    ]
    found = {}
    for category in KINDS:
        counts = [row[category]["open"] for row in recent]
        most = limit(goals, category)
        if counts and counts[-1] > most and median(counts) > most:
            found[category] = {
                "open": counts[-1],
                "goal": goals[category]["goal"],
                "since": over_since(history, category),
            }
    return found


def over_since(history: dict, category: str) -> str | None:
    """When the count last went over, or None when it was never under."""
    most = limit(history["goals"], category)
    since = None
    for row in reversed(history["samples"]):
        if row[category]["open"] <= most:
            return since
        since = row["at"]
    return None


def why_now(
    over: dict[str, dict], last: dict | None, history: dict, now: datetime
) -> str | None:
    """Why this miss needs a new look, or None when the last finding still covers it."""
    if not over:
        return None
    if last is None:
        return "first look"
    if set(over) - set(last["missed"]):
        return "a different goal is missed"
    at = parse_time(last["at"])
    if now - at >= AGAIN:
        return "still missed days after the last look"
    if now - at < SOONEST:
        return None
    for category, state in over.items():
        if state["open"] >= last["missed"][category]["open"] + GROWTH * state["goal"]:
            return "it has grown since the last look"
        met = any(
            row[category]["open"] <= limit(history["goals"], category)
            for row in history["samples"]
            if parse_time(row["at"]) > at
        )
        if met:
            return "it was met and is missed again"
    return None


# --- what is open --------------------------------------------------------------------


def opened_by(item: dict) -> str:
    if is_bot(item.get("user")):
        return "bot"
    if item.get("author_association") in MAINTAINER_ASSOCIATIONS:
        return "maintainer"
    return "outside"


def grouped(queue: dict) -> dict[int, tuple[str, str]]:
    """{number: (group, in it since)} from the floor's queue record."""
    return {
        item["n"]: (group["id"], item["since"])
        for group in queue["groups"]
        for item in group["items"]
    }


def verdict_of(record: dict | None) -> dict | None:
    if record is None:
        return None
    return {
        "verdict": record.get("verdict"),
        "at": record.get("at"),
        "upheld": record.get("upheld"),
        "not_carried_out": record.get("held"),
    }


def describe(
    item: dict, groups: dict[int, tuple[str, str]], records: dict[int, dict]
) -> dict:
    number = item["number"]
    group, since = groups.get(number, ("new", item["created_at"]))
    return {
        "number": number,
        "kind": "pr" if is_pr(item) else "issue",
        "title": trim(item.get("title"), 100),
        "author": (item.get("user") or {}).get("login"),
        "opened_by": opened_by(item),
        "opened": item["created_at"],
        "updated": item["updated_at"],
        "draft": bool(item.get("draft")),
        "group": group,
        "in_group_since": since,
        "last_verdict": verdict_of(records.get(number)),
    }


def arrivals(items: list[dict], now: datetime) -> list[dict]:
    """Who opened the most lately and how much of it is still open."""
    rows: dict[str, Counter] = {}
    for item in items:
        if security_related(item):
            continue
        author = (item.get("user") or {}).get("login") or "unknown"
        row = rows.setdefault(author, Counter())
        kind = "prs" if is_pr(item) else "issues"
        row[f"{kind}_opened"] += 1
        row[f"{kind}_still_open"] += item.get("state") == "open"
        row["last_two_days"] += parse_time(item["created_at"]) >= now - timedelta(
            days=2
        )
        row[opened_by(item)] += 1
    top = sorted(
        rows.items(),
        key=lambda pair: pair[1]["prs_opened"] + pair[1]["issues_opened"],
        reverse=True,
    )
    return [
        {
            "author": author,
            "opened_by": max(("bot", "maintainer", "outside"), key=lambda w: row[w]),
            **{
                key: row[key]
                for key in (
                    "issues_opened",
                    "issues_still_open",
                    "prs_opened",
                    "prs_still_open",
                    "last_two_days",
                )
            },
        }
        for author, row in top[:20]
    ]


def opened_since(read: Callable[[str], object], since: datetime) -> list[dict]:
    """Every issue and PR opened since `since`, newest first."""
    found: list[dict] = []
    for page in range(1, 21):
        batch = read(
            f"repos/{REPOSITORY}/issues?state=all&sort=created&direction=desc"
            f"&per_page=100&page={page}"
        )
        if not isinstance(batch, list):
            raise ValueError("Expected a list of issues")
        found += [item for item in batch if parse_time(item["created_at"]) >= since]
        if len(batch) < 100 or parse_time(batch[-1]["created_at"]) < since:
            break
    return found


def gather(
    over: dict[str, dict],
    history: dict,
    queue: dict,
    open_items: list[dict],
    recent: list[dict],
    records: dict[int, dict],
    findings: list[dict],
    now: datetime,
) -> dict:
    """What the agent reads. Security items stay out of it, and are only counted."""
    groups = grouped(queue)
    shown = [
        item
        for item in open_items
        if not security_related(item) and ("prs" if is_pr(item) else "issues") in over
    ]
    left_out = sum(
        security_related(item) and ("prs" if is_pr(item) else "issues") in over
        for item in open_items
    )
    items = [describe(item, groups, records) for item in shown]
    # The published count is up to an hour old. Report the one these items add up to.
    opened = Counter("prs" if is_pr(item) else "issues" for item in open_items)
    config = BacklogConfig()
    return {
        "now": now.isoformat(),
        "missed": {
            category: {**state, "open": opened[category]}
            for category, state in over.items()
        },
        "goals": history["goals"],
        "groups": {
            group["id"]: {
                "who_acts_next": group["owner"],
                "holds": group["label"],
                "next_step": group["action"],
            }
            for group in queue["groups"]
        },
        "items": items,
        "security_items_left_out": left_out,
        "daily": history["daily"][-ARRIVALS.days :],
        "arrivals": arrivals(recent, now),
        "earlier_findings": findings,
        # deliver may send only these to the backlog pass: undecided, and changed or
        # never judged since its last verdict.
        "can_revisit": [
            item["number"]
            for item in shown
            if groups.get(item["number"], ("", ""))[0] in UNDECIDED
            and not is_bot(item.get("user"))
            and due(item, records.get(item["number"]), config, now)
        ],
    }


def fetch(url: str) -> dict:
    with urllib.request.urlopen(url, timeout=60) as response:
        return json.load(response)


def fresh(at: str, what: str, now: datetime) -> None:
    if now - parse_time(at) > STALE:
        raise ValueError(f"{what} was last published {at}, so its publisher stopped")


def check(force: bool) -> dict:
    """The check code node. `force` looks now, however recent the last finding is."""
    from flows.backlog import latest_records
    from flows.digest import artifacts
    from flows.github import GitHub
    from flows.runtime import secret_sync

    now = datetime.now(UTC)
    history = fetch(HISTORY_URL)
    fresh(history["as_of"], "backlog.json", now)
    findings = artifacts(LATEST_KEY, 3)
    over = missed(history, now)
    why = why_now(over, findings[0] if findings else None, history, now)
    if over and force:
        why = "asked for by hand"
    if why is None:
        return {"done": {"missed": over, "goals": history["goals"]}}
    queue = fetch(QUEUE_URL)["value"]
    fresh(queue["updatedAt"], "the triage floor's queue", now)
    read = GitHub(secret_sync("fastmcp-triage-gh-token"))
    context = gather(
        over,
        history,
        queue,
        read.pages(f"repos/{REPOSITORY}/issues?state=open"),
        opened_since(read.request, now - ARRIVALS),
        latest_records(),
        findings,
        now,
    )
    return {"context": {"why_now": why, **context}}


# --- deliver ---------------------------------------------------------------------------


def settle(causes: list[Cause], context: dict) -> list[dict]:
    """The agent's causes over items that are really open, each item counted once."""
    known = {item["number"] for item in context["items"]}
    settled = []
    for cause in causes:
        numbers = [n for n in dict.fromkeys(cause.numbers) if n in known]
        known -= set(numbers)
        if numbers:
            settled.append({**cause.model_dump(), "numbers": numbers})
    if not settled:
        raise ValueError("No cause names an item that is open")
    return sorted(settled, key=lambda cause: len(cause["numbers"]), reverse=True)


def revisits(causes: list[dict], context: dict) -> list[int]:
    """The items to judge now, oldest first, bounded to `MAX_RUNS` backlog runs."""
    allowed = set(context["can_revisit"])
    opened = {item["number"]: item["opened"] for item in context["items"]}
    chosen = {
        number
        for cause in causes
        if cause["action"] == "revisit"
        for number in cause["numbers"]
        if number in allowed
    }
    return sorted(chosen, key=opened.__getitem__)[: PER_RUN * MAX_RUNS]


def count(number: int, noun: str) -> str:
    return f"{number} {noun}{'' if number == 1 else 's'}"


def counted(numbers: list[int], kinds: dict[int, str]) -> str:
    """ "3 PRs", "2 issues", or both."""
    prs = sum(kinds[number] == "pr" for number in numbers)
    issues = len(numbers) - prs
    parts = [
        count(total, noun) for total, noun in ((prs, "PR"), (issues, "issue")) if total
    ]
    return " and ".join(parts)


def message(context: dict, causes: list[dict], revisiting: list[int]) -> str:
    """The finding as Slack text. Every number in it is counted here."""
    lines = []
    for category, state in context["missed"].items():
        since = (
            f" since {parse_time(state['since']):%b %-d}"
            if state["since"]
            else " for as long as we have counts"
        )
        lines.append(
            f"*{NAMES[category]}: {state['open']}, and the goal is {state['goal']}.* "
            f"It has been over{since}."
        )
    kinds = {item["number"]: item["kind"] for item in context["items"]}
    for cause in causes:
        numbers = cause["numbers"]
        # Nothing works this way yet, so don't let it read as if it did.
        proposed = "Suggested: " if cause["action"] == "change_triage" else ""
        links = ", ".join(
            f"<https://github.com/{REPOSITORY}/issues/{n}|#{n}>"
            for n in numbers[:SHOWN]
        )
        more = f" and {len(numbers) - SHOWN} more" if len(numbers) > SHOWN else ""
        lines.append(
            f"• {counted(numbers, kinds)} {cause['what']} {proposed}{cause['step']} "
            f"({links}{more})"
        )
    rest = len(kinds) - sum(len(cause["numbers"]) for cause in causes)
    if rest:
        lines.append(f"• {count(rest, 'other')} with no shared cause.")
    if revisiting:
        lines.append(f"Triage is judging {len(revisiting)} of these again now.")
    return "\n".join(lines)


def unposted(
    record: dict | None, posts: list[dict], open_items: list[dict], now: datetime
) -> dict | None:
    """The latest finding, unless a recent post already carried it or it no longer stands.

    It can wait hours for the next post. Once half of what was over the goal is gone, or
    it is days old, it describes a backlog that isn't there anymore.
    """
    from flows import fix_batch

    if record is None or now - parse_time(record["at"]) >= AGAIN:
        return None
    opened = Counter("prs" if is_pr(item) else "issues" for item in open_items)
    if not any(
        opened[category] - state["goal"] > (state["open"] - state["goal"]) / 2
        for category, state in record["missed"].items()
    ):
        return None
    return fix_batch.unposted(record, posts)


def start_backlog(numbers: list[int], now: datetime) -> list[str]:
    """Run the backlog pass on these items, a few at a time."""
    from flows.runtime import api

    flow = api("GET", f"/flows/name/{BACKLOG_FLOW}")["id"]
    started = []
    for index in range(0, len(numbers), PER_RUN):
        batch = numbers[index : index + PER_RUN]
        run = api(
            "POST",
            f"/flows/{flow}/execution-plan/runs",
            {
                "name": f"goals-{now:%Y%m%d%H}-{index // PER_RUN + 1}",
                "parameters": {"numbers": batch},
                "idempotency_key": (
                    f"fastmcp-goals-{now:%Y%m%d}-" + "-".join(map(str, batch))
                ),
            },
        )
        started.append(run["id"])
    return started


def deliver(finding: dict, context: dict) -> dict:
    """The deliver code node: hand over what nobody decided, and keep the finding."""
    from prefect.client.orchestration import get_client
    from prefect.client.schemas.actions import ArtifactCreate

    result = GoalFinding.model_validate(finding)
    causes = settle(result.causes, context)
    revisiting = revisits(causes, context)
    text = message(context, causes, revisiting)
    started = start_backlog(revisiting, datetime.now(UTC))
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key=LATEST_KEY,
                type="fastmcp-goals",
                data={
                    "at": context["now"],
                    "why_now": context["why_now"],
                    "missed": context["missed"],
                    "causes": causes,
                    "revisited": revisiting,
                    "why": result.why,
                    "text": text,
                },
            )
        )
    return {"done": {"text": text, "revisited": revisiting, "backlog_runs": started}}

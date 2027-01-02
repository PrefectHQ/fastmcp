"""How far over its goals the backlog is, what the current releases look like, and
which of triage's closes someone has pushed back on.

The backlog pass (`backlog.py`) reads all three. How readily it closes an item that
nothing shows is needed now (`not_now`), how many items it takes in a run and how soon
it looks at one again all follow how many times over its goal that kind of item is
(`.github/goals.json`), so nothing here has to change when an SDK is added or the pile
grows. At the goal the pressure is gone and `not_now` closes stop.

Closing more is only safe if a wrong close comes back. A person's comment on anything
triage closed puts it at the front of the next run (`pushed_back`), and it reopens
unless both agents agree that the comment asks for nothing. An item that came back is
never closed on judgment again.
"""

from __future__ import annotations

import json
import math
import re
import urllib.request
from collections.abc import Callable
from datetime import datetime, timedelta

from flows.settings import BacklogConfig

MAIN = "https://raw.githubusercontent.com/PrefectHQ/fastmcp/main/.github"
KINDS = {"issue": "issues", "pr": "prs"}
# The agents answer for at most eight items at once (`plans.Dispositions`).
MOST_PER_RUN = 8
# How far back each hourly run reads comments, so a run that failed misses nothing.
REPLIES_SINCE = timedelta(days=2)
RELEASE = re.compile(r"^(?P<line>.*?\d+)\.\d+\.\d+$")


def parse_time(value: str) -> datetime:
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def fetch_goals() -> dict:
    """The goals for the SDKs in the repository, worked out like scripts/backlog_status.py
    does: {"issues": {"goal": ...}, "prs": {"goal": ...}}."""

    def read(name: str) -> dict:
        with urllib.request.urlopen(f"{MAIN}/{name}", timeout=60) as response:
            return json.load(response)

    sdks = len(read("languages.json"))
    return {
        kind: {"goal": part["shared"] + part["each_sdk"] * sdks}
        for kind, part in read("goals.json").items()
    }


def kind_of(item: dict) -> str:
    return "pr" if "pull_request" in item else "issue"


def closed_by_triage(record: dict | None) -> str | None:
    """Why the pass closed this item, when its latest verdict is a close it did."""
    if record and record.get("act") in ("close", "stay_closed") and record.get("done"):
        return record.get("close_reason")
    return None


def measure(goals: dict, open_items: list[dict], records: dict[int, dict]) -> dict:
    """{"issue": {...}, "pr": {...}}: what is open against the goal, and how the
    `not_now` closes made so far turned out."""
    found = {}
    for kind, name in KINDS.items():
        opened = sum(kind_of(item) == kind for item in open_items)
        goal = goals[name]["goal"]
        found[kind] = {
            "open": opened,
            "goal": goal,
            "times_goal": round(opened / goal, 2),
        }
    found["closed_as_not_now"] = sum(
        closed_by_triage(record) == "not_now" for record in records.values()
    )
    found["came_back_after_not_now"] = sum(
        record.get("came_back") == "not_now" for record in records.values()
    )
    return found


def times_goal(pressure: dict | None, kind: str) -> float:
    """How many times over its goal this kind is, never less than 1."""
    return max(1.0, pressure[kind]["times_goal"]) if pressure else 1.0


def is_over(pressure: dict | None, kind: str) -> bool:
    return bool(pressure) and pressure[kind]["open"] > pressure[kind]["goal"]


def per_run(config: BacklogConfig, pressure: dict | None) -> int:
    worst = max(times_goal(pressure, kind) for kind in KINDS)
    return min(MOST_PER_RUN, math.ceil(config.per_run * worst))


def revisit_after(config: BacklogConfig, pressure: dict | None, kind: str) -> timedelta:
    return timedelta(days=config.revisit_days / times_goal(pressure, kind))


def releases(listed: list[dict], open_items: list[dict]) -> dict:
    """The newest stable release of each line, and the issues opened since the oldest
    of them, so the agents can tell whether what people run today is broken."""
    current: dict[str, dict] = {}
    for release in listed:
        tag = RELEASE.match(release.get("tag_name") or "")
        if tag and not release.get("prerelease") and not release.get("draft"):
            current.setdefault(
                tag["line"],
                {"tag": release["tag_name"], "at": release["published_at"]},
            )
    if not current:
        return {"current": [], "opened_since": []}
    since = min(parse_time(release["at"]) for release in current.values())
    return {
        "current": list(current.values()),
        "opened_since": [
            {
                "number": item["number"],
                "title": (item.get("title") or "")[:120],
                "opened": item["created_at"],
                "labels": sorted(label["name"] for label in item.get("labels") or []),
            }
            for item in open_items
            if kind_of(item) == "issue" and parse_time(item["created_at"]) >= since
        ],
    }


def pushed_back(comments: list[dict], records: dict[int, dict]) -> list[int]:
    """Items triage closed that a person has commented on since, oldest reply first."""
    found: dict[int, str] = {}
    for comment in comments:
        user = comment.get("user") or {}
        number = int(comment["issue_url"].rsplit("/", 1)[1])
        record = records.get(number)
        if (
            user.get("type") == "User"
            and record
            and closed_by_triage(record)
            and parse_time(comment["created_at"]) > parse_time(record["at"])
        ):
            found[number] = min(
                found.get(number, comment["created_at"]), comment["created_at"]
            )
    return sorted(found, key=found.__getitem__)


def recent_comments(
    pages: Callable[..., list[dict]], repository: str, now: datetime
) -> list[dict]:
    since = (now - REPLIES_SINCE).strftime("%Y-%m-%dT%H:%M:%SZ")
    return pages(
        f"repos/{repository}/issues/comments?sort=created&direction=desc&since={since}",
        limit=900,
    )

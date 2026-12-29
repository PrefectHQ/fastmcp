"""Check that triage followed its own rules, one open item at a time.

An item's receipt is the latest record the backlog pass wrote about it: when it was
looked at, the sentence of the guide that settles it, what was decided, whether the
second agent agreed, and whether it was carried out. What the item waits for, and since
when, is its group on the floor.

Nothing here judges a decision. It shows whether the steps were followed. Only the
numbers of the items that fail a check are published, never why.
"""

import re
import sys
from datetime import datetime, timedelta
from pathlib import Path

sys.path.insert(0, str(Path(__file__).parent))

from triage_floor_feed import REPO, gh, parse_time  # noqa: E402

DOCS = Path(__file__).resolve().parents[1] / "docs/development"
GUIDE = ("contributing.mdx", "releases.mdx")
TRIAGE = "fastmcp-triage-reviewer[bot]"
WRITES = {"closed", "reopened", "assigned", "unassigned"}
# What triage carries out itself once the second agent agrees.
CARRIED_OUT = {"CLOSE", "ASSIGN", "GUIDE", "ASK", "TAKEOVER"}
# The pass runs hourly, so a change this recent isn't held against it.
CATCH_UP = timedelta(hours=2)
# The longest a run takes from its receipt to its last change on GitHub.
RUN = timedelta(hours=1)

CHECKS = {
    "looked": "looked at since it last changed",
    "rule": "names a rule the guide has",
    "agreed": "a second agent agreed to what triage did on GitHub",
    "done": "what was decided was done",
    "on-time": "nobody is past their time to act",
}


def plain(text: str) -> str:
    """Text without its markdown, so a quote matches however it was copied."""
    text = re.sub(r"\[([^]]+)\]\([^)]*\)", r"\1", text)
    return " ".join(re.sub(r"[*`]", "", text).split()).lower()


def guide() -> str:
    return plain("\n".join((DOCS / name).read_text() for name in GUIDE))


def recent_writes(now: datetime) -> dict[int, datetime]:
    """When triage last closed, reopened, assigned or unassigned each item today."""
    found: dict[int, datetime] = {}
    for page in range(1, 11):
        events = gh(f"repos/{REPO}/issues/events?per_page=100&page={page}")
        for event in events:
            at = parse_time(event["created_at"])
            if at < now - timedelta(days=1):
                return found
            # An assignment's actor is whoever got the issue.
            by = (event.get("assigner") or event.get("actor") or {}).get("login")
            item = event.get("issue") or {}
            if by != TRIAGE or event["event"] not in WRITES:
                continue
            if "security" not in {label["name"] for label in item.get("labels", [])}:
                found.setdefault(item["number"], at)
        if len(events) < 100:
            break
    return found


def failed(
    row: dict,
    receipt: dict | None,
    rules: str,
    agreed: bool,
    triage_acts: bool,
    late: bool,
    now: datetime,
) -> list[str]:
    """The checks one open item fails. Without a receipt it only fails the first."""
    out = []
    if receipt:
        changed = parse_time(row["updated"])
        if parse_time(receipt["at"]) < changed < now - CATCH_UP:
            out.append("looked")
        if not names_rule(receipt, rules):
            out.append("rule")
        undone = receipt.get("verdict") in CARRIED_OUT and not receipt.get("done")
        if not receipt.get("upheld") or (undone and triage_acts):
            out.append("done")
    else:
        out.append("looked")
    if not agreed:
        out.append("agreed")
    if late:
        out.append("on-time")
    return out


def names_rule(receipt: dict, rules: str) -> bool:
    rule = plain(receipt.get("rule") or "")
    return bool(rule) and rule in rules


def behind(written: list[dict], wrote: datetime) -> dict | None:
    """The agreed receipt a write came from, out of the item's receipts that day. It is
    dated when its run delivers, a little before the write itself."""
    for receipt in sorted(written, key=lambda found: found["at"], reverse=True):
        since = wrote - parse_time(receipt["at"])
        # GitHub's clock can be a little behind.
        if receipt.get("upheld") and timedelta(minutes=-1) < since < RUN:
            return receipt
    return None


def tally(failures: dict[int, list[str]]) -> dict:
    """The published count, and which items fail each check."""
    return {
        "items": len(failures),
        "passing": sum(not checks for checks in failures.values()),
        "checks": [
            {
                "id": check,
                "label": label,
                "failing": sorted(n for n, out in failures.items() if check in out),
            }
            for check, label in CHECKS.items()
        ],
    }

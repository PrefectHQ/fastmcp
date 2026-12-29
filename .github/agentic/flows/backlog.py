"""The hourly backlog pass, a scheduled plan that brings old items to an end state.

The plan is built in `plans.py`; `gather_context` and `deliver` are its code nodes.
"""

from __future__ import annotations

import argparse
import base64
import json
import os
import re
import subprocess
import urllib.error
import urllib.request
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from functools import cache
from pathlib import Path

from pydantic import ValidationError

from flows import pressure, settings
from flows.github import (
    DUPLICATE_LABEL,
    GATE_LABEL,
    MRE_LABEL,
    followed,
    hold_reason,
    labels_of,
    referenced_issues,
)
from flows.plans import Challenges, Disposition, Dispositions, covered_head
from flows.settings import BacklogConfig, BurstConfig, Settings, WorkConfig
from flows.triage import DECISION_TYPE, bypass, failed_gate_runs, live_refusal

# Work through the open backlog a few items at a time, to an end state for each.
#
# Intake triages what changes; most of the open backlog stopped changing long ago, so
# it sits with a next step nobody carries out. This scheduled plan picks a few open
# issues and pull requests that have no recorded end state yet (the ones waiting
# longest first), and for each one:
#
# (It leaves out what something else already decides: an issue with an open fix PR follows
# that PR, and a PR the maintainer put on hold has had its answer.)
#
# - `gather` (code) builds the evidence: the body, every comment and review, linked
#   issues and pull requests (closed ones too), CI on the head, the diff, triage's last
#   next step and leads from triage memory;
# - the `backlog` agent picks one verdict: MERGE, TAKEOVER, GUIDE, CLOSE, ASSIGN, FIX,
#   DECIDE, DEFER or WAIT;
# - the `backlog_challenge` agent applies the adversarial-review skill and tries to
#   refute each verdict;
# - `prove` (code, `proof.py`) runs the tests of each library fix they would merge on main
#   and on the pull request. A MERGE that isn't proven, or whose pull request isn't ready,
#   is held;
# - `deliver` (code) records every item's verdict as a `fastmcp-triage-disposition-<n>`
#   artifact, carries out only upheld closes that point at something checkable
#   (a duplicate, a replacement, a merged fix, or a draft or unlinked pull request idle
#   for more than 14 days), upheld high-confidence closes of issues that aren't worth
#   doing and that nobody has taken up, upheld closes of bugs nobody has hit, upheld high-confidence closes of items nothing
#   shows is needed now while more is open than the goals allow (`pressure.py`), and
#   upheld assignments that `triage.live_refusal` allows,
#   and hands duplicate issues to the existing duplicate lifecycle (a `possible
#   duplicate issue` comment plus `potential-duplicate`, which closes after three days
#   unless a person comments or reacts 👎) instead of closing them,
#   and keeps everything a maintainer has to say yes or no to in the
#   `fastmcp-triage-backlog` artifact. The morning digest asks him the upheld ones
#   (`asks`), and the floor's queue sorts items by them.
#
# A GUIDE on an issue is carried out too: the author of the gate-closed pull request is
# told on it what to change, once per commit, under the same checks as an assignment.
# So is an ASK: the reporter gets the question and the issue gets `needs MRE`, which
# closes it after seven days without an answer (scripts/close_unanswered_issues.py).
# And so is a TAKEOVER of an open pull request: its author is asked whether they still
# want to finish it, and after three days without an answer it waits on a maintainer.
#
# Some accounts only carry an agent's words, and several can end up on one issue, each
# promising work. The agents name the ones they are sure of from what GitHub shows
# (`accounts`), the way the waiting check tells people apart; anyone unsure, vouched for
# or merged here counts as a person. Machines share one clock per issue (`to_release`),
# and where two or more overlap, their pull requests close (`competing`) or the best one
# waits on a maintainer, and nobody asks its author.
#
# Merges, fixes and decisions are never carried out here. Writes follow
# `fastmcp_triage_config.github_writes` under `backlog` ("off", "dry_run" or "on";
# default "dry_run"), each re-checked against GitHub right before it happens. Nothing
# caps their number: the second agent has to uphold each one, and `not_now` closes stop
# at the goal. A person's reply to a close brings the item back (`pressure.pushed_back`).
# A run started with `preview` judges with the goals in view, writes nothing and
# records nothing; its output says what it would have done.
#
# Each write is also a `fastmcp-triage-decision` artifact, so the morning audit follows
# it and counts a reopen as an overruled decision. The plan is built in `plans.py`;
# `python -m flows.backlog` gathers evidence for chosen items locally without writing
# anything.

REPOSITORY = "PrefectHQ/fastmcp"
ROOT = f"repos/{REPOSITORY}"
DISPOSITION_TYPE = "fastmcp-triage-disposition"
SUMMARY_KEY = "fastmcp-triage-backlog"
MAINTAINERS = frozenset({"OWNER", "MEMBER", "COLLABORATOR"})
IDLE_DAYS = 14
# Never handled here at all: security work stays private.
SECURITY_LABELS = frozenset({"security"})
SECURITY_TEXT = re.compile(
    r"(?i)\bGHSA-|\bCVE-\d|\bvulnerab|security advisor|\bexploit|security issue"
)
# Never closed or assigned by automation, whatever the verdict.
PROTECTED_LABELS = frozenset({"breaking change", "high-priority", "proposal"})
# Closes that rest on judgment instead of another item. Only issues nobody has
# invested in yet are closed this way; see `judgment_refusal`.
JUDGMENT_CLOSES = frozenset({"not_planned", "low_value", "not_now", "nobody_hit"})
# Judgment closes the guide lets triage make on a pull request, finished or not.
WITHOUT_NEED = frozenset({"not_now", "nobody_hit"})
# A duplicate is labeled, not closed here (`flag_duplicate`).
STATE_REASON = {
    "already_fixed": "completed",
    "superseded": "not_planned",
    "abandoned": "not_planned",
    "not_planned": "not_planned",
    "low_value": "not_planned",
    "not_now": "not_planned",
    "nobody_hit": "not_planned",
}
# True because `pressure.pushed_back` looks for replies every hour.
WAY_BACK = "If you still need this, reply here and it will be looked at again."
# Words that never belong in a public note from the triage app.
NOTE_BLOCK = re.compile(r"(?i)horizon|prefect|<[^>]+>|```|[a-f0-9]{40}")
# The agent often cites this repo's items by URL; GitHub renders "#N" the same way,
# and the URL's "PrefectHQ" would otherwise trip NOTE_BLOCK on every note.
REPO_LINK = re.compile(r"https://github\.com/PrefectHQ/fastmcp/(?:pull|issues)/(\d+)\b")
CANNOT_REOPEN = (
    "This deserves another look, but GitHub can't reopen it because its branch changed "
    "after it closed. Please open a new pull request and link this one."
)
POLICY_FILES = {
    "contributing": "docs/development/contributing.mdx",
    "releases": "docs/development/releases.mdx",
    "triage": ".agents/skills/triage/SKILL.md",
    "review_issue": ".agents/skills/review-issue/SKILL.md",
    "review_pr": ".agents/skills/review-pr/SKILL.md",
    "adversarial_review": ".agents/skills/adversarial-review/SKILL.md",
}

Read = Callable[[str], object]
Pages = Callable[[str], list[dict]]


def parse_time(value: str) -> datetime:
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def is_pr(item: dict) -> bool:
    return "pull_request" in item


def is_bot(user: dict | None) -> bool:
    user = user or {}
    return user.get("type") == "Bot" or str(user.get("login", "")).endswith("[bot]")


def security_related(item: dict) -> bool:
    if labels_of(item) & SECURITY_LABELS:
        return True
    return bool(
        SECURITY_TEXT.search(f"{item.get('title') or ''}\n{item.get('body') or ''}")
    )


# How long a verdict nothing came of stands before the item is judged again.
UNSETTLED_AFTER = timedelta(days=2)
# How long an author has to say whether they'll finish a pull request before a
# maintainer can.
ANSWER_TIME = timedelta(days=3)


def unsettled(item: dict, record: dict) -> bool:
    """Whether a verdict decided nothing: the second agent refused it, the pull request
    couldn't merge yet, or triage was to assign, tell or ask someone on an issue and
    hasn't. Every other verdict is carried out or waits on a person."""
    if record.get("done"):
        return False
    if record.get("verdict") in ("MERGE", "WAIT") and record.get("held"):
        return True
    return record.get("upheld") is False or (
        not is_pr(item) and record.get("verdict") in ("ASSIGN", "GUIDE", "ASK")
    )


def by_todays_rules(record: dict) -> bool:
    """Whether a verdict has everything one needs now. A rule that asks more of a verdict
    asks it of `Disposition`, so an older one that lacks it is no answer any more."""
    try:
        Disposition.model_validate(
            {name: record[name] for name in Disposition.model_fields if name in record}
        )
    except ValidationError:
        return False
    return True


def due(
    item: dict,
    record: dict | None,
    config: BacklogConfig,
    now: datetime,
    goals: dict | None = None,
) -> bool:
    """Whether an open item needs a (new) verdict. `goals` is `pressure.measure`'s."""
    if record is None:
        return True
    if item.get("updated_at") != record.get("item_updated_at"):
        return True
    # What was already carried out stays: its author was told, and may be at work on it.
    if not record.get("done") and not by_todays_rules(record):
        return True
    kind = pressure.kind_of(item)
    stands = pressure.revisit_after(config, goals, kind)
    if unsettled(item, record):
        stands = min(stands, UNSETTLED_AFTER)
    if record.get("verdict") == "TAKEOVER" and record.get("done"):
        stands = min(stands, ANSWER_TIME)  # its author was asked
    return parse_time(record["at"]) < now - stands


def select(
    open_items: list[dict],
    records: dict[int, dict],
    held: set[int],
    config: BacklogConfig,
    now: datetime,
    goals: dict | None = None,
) -> list[dict]:
    """Open items with no current verdict that nothing else decides: the ones with a
    new reply to a question first, then longest-waiting. The further a kind is over its
    goal, the more a day of waiting counts. `held` is what someone claimed or the
    maintainer put on hold."""

    def answered(item: dict) -> bool:
        record = records.get(item["number"]) or {}
        return (
            record.get("verdict") == "DECIDE"
            and bool(record.get("upheld"))
            and item.get("updated_at") != record.get("item_updated_at")
        )

    def waited(item: dict) -> timedelta:
        since = parse_time(item["updated_at"])
        return (now - since) * pressure.times_goal(goals, pressure.kind_of(item))

    following = followed(open_items)
    candidates = [
        item
        for item in open_items
        if not is_bot(item.get("user"))
        and not security_related(item)
        and item["number"] not in held
        and item["number"] not in following
        # Flagged, and closing in three days unless someone objects, which takes the
        # label off (scripts/close_unanswered_issues.py).
        and DUPLICATE_LABEL not in labels_of(item)
        and due(item, records.get(item["number"]), config, now, goals)
    ]
    candidates.sort(key=lambda item: (answered(item), waited(item)), reverse=True)
    return candidates


def trim(text: str | None, limit: int) -> str:
    text = text or ""
    return text if len(text) <= limit else text[:limit] + " …[trimmed]"


def talk(rows: list[dict], keep: int, chars: int) -> list[dict]:
    """The last `keep` comments or reviews, each trimmed."""
    return [
        {
            "author": (row.get("user") or {}).get("login"),
            "association": row.get("author_association"),
            "at": row.get("created_at") or row.get("submitted_at"),
            **(
                {"state": row["state"], "head": covered_head(row)}
                if row.get("state")
                else {}
            ),
            **({"path": row["path"]} if row.get("path") else {}),
            "body": trim(row.get("body"), chars),
        }
        for row in rows[-keep:]
        if (row.get("body") or "").strip() or row.get("state")
    ]


def item_summary(item: dict) -> dict:
    pull = item.get("pull_request") or {}
    return {
        "number": item["number"],
        "kind": "pr" if is_pr(item) else "issue",
        "title": item.get("title"),
        "state": item.get("state"),
        "state_reason": item.get("state_reason"),
        "merged": bool(pull.get("merged_at")),
        "author": (item.get("user") or {}).get("login"),
        "labels": sorted(labels_of(item)),
        "assignees": [a.get("login") for a in item.get("assignees") or []],
        "updated_at": item.get("updated_at"),
        "reactions": (item.get("reactions") or {}).get("total_count", 0),
    }


def linked(read: Read, pages: Pages, item: dict) -> list[dict]:
    """Issues and pull requests tied to this item, with their states."""
    numbers: list[int] = []
    if is_pr(item):
        numbers += referenced_issues(item.get("body") or "")
    targets = [item["number"], *numbers]
    for number in targets[:4]:
        try:
            events = pages(f"{ROOT}/issues/{number}/timeline")
        except ValueError:
            continue
        for event in events:
            source = (event.get("source") or {}).get("issue") or {}
            repository = (source.get("repository") or {}).get("full_name")
            if (
                event.get("event") == "cross-referenced"
                and source.get("number")
                and (repository in (None, REPOSITORY))
            ):
                numbers.append(source["number"])
    found = []
    for number in dict.fromkeys(numbers):
        if number == item["number"] or len(found) >= 10:
            continue
        other = read(f"{ROOT}/issues/{number}")
        if isinstance(other, dict):
            found.append(item_summary(other))
    return found


GATE_CHECK = "check-issue-link"
GATE_BYPASS = "bypass-issue-check"
# The labeler's job (label.yml), and the three it replaced, which older commits still
# carry. It fails when GitHub or the model does, and says nothing about the code.
LABELERS = frozenset({"label", "language", "format"})


def says_nothing(check: str, labels: set[str]) -> bool:
    """Whether a check's result is no evidence about the pull request's code."""
    return check in LABELERS or (check == GATE_CHECK and GATE_BYPASS in labels)


def checks(read: Read, head: str, labels: set[str]) -> dict:
    runs = read(f"{ROOT}/commits/{head}/check-runs?per_page=100")
    rows = (runs or {}).get("check_runs") if isinstance(runs, dict) else None
    if not isinstance(rows, list):
        return {"unavailable": True}
    counts: dict[str, int] = {}
    failing = []
    for run in rows:
        if says_nothing(run.get("name") or "", labels):
            continue
        outcome = run.get("conclusion") or run.get("status") or "unknown"
        counts[outcome] = counts.get(outcome, 0) + 1
        if outcome in ("failure", "timed_out", "cancelled", "action_required"):
            failing.append(run.get("name"))
    return {"counts": counts, "failing": failing[:15]}


MAX_FIX_PULLS = 3


def pull_evidence(read: Read, pages: Pages, number: int) -> dict:
    pull = read(f"{ROOT}/pulls/{number}")
    if not isinstance(pull, dict):
        return {"unavailable": True}
    head = (pull.get("head") or {}).get("sha")
    # One page is enough: the bundle keeps 60 files and 12 KB of diff, and a huge
    # PR (a vendored tree, a new language) lists thousands of files.
    listed = read(f"{ROOT}/pulls/{number}/files?per_page=100")
    files = listed if isinstance(listed, list) else []
    diff, used = [], 0
    for changed in files:
        patch = changed.get("patch") or ""
        if used + len(patch) > 12000:
            patch = patch[: max(0, 12000 - used)] + "\n…[trimmed]"
        used += len(patch)
        diff.append(f"--- {changed.get('filename')}\n{patch}")
        if used >= 12000:
            break
    return {
        "author": (pull.get("user") or {}).get("login"),
        "head_sha": head,
        "base": (pull.get("base") or {}).get("ref"),
        "draft": bool(pull.get("draft")),
        "mergeable_state": pull.get("mergeable_state"),
        "hold": hold_reason(pull),
        "ci": checks(read, head, labels_of(pull)) if head else {"unavailable": True},
        "files": [
            {
                "path": f.get("filename"),
                "added": f.get("additions"),
                "removed": f.get("deletions"),
            }
            for f in files[:60]
        ],
        "files_left_out": max(0, (pull.get("changed_files") or len(files)) - 60),
        "diff": "\n".join(diff),
        "reviews": talk(pages(f"{ROOT}/pulls/{number}/reviews"), 15, 1500),
        "review_comments": talk(pages(f"{ROOT}/pulls/{number}/comments"), 20, 600),
    }


def bundle(
    read: Read,
    pages: Pages,
    item: dict,
    next_step: str | None,
    related: list[dict],
) -> dict:
    """Everything the agents read about one item, bounded."""
    number = item["number"]
    comments = pages(f"{ROOT}/issues/{number}/comments")
    evidence = {
        **item_summary(item),
        "author_association": item.get("author_association"),
        "created_at": item.get("created_at"),
        "body": trim(item.get("body"), 4000),
        "comments": talk(comments, 25, 1200),
        # From every comment, since the agents only get the newest ones.
        "people": sorted(
            {
                comment["user"]["login"]
                for comment in comments
                if comment.get("user") and not is_bot(comment["user"])
            }
            - {(item.get("user") or {}).get("login")}
        )[:20],
        "maintainer_commented": any(
            comment.get("author_association") in MAINTAINERS for comment in comments
        ),
        "linked": linked(read, pages, item),
        "triage_next_step": next_step,
        "related": related[:5],
    }
    if is_pr(item):
        evidence["pull"] = pull_evidence(read, pages, number)
    else:
        # An issue's fix PRs decide ASSIGN, TAKEOVER and superseded closes, and the
        # issue-link gate closes most of them, so read the newest few in full.
        fixes = [
            other
            for other in evidence["linked"]
            if other.get("kind") == "pr" and not other.get("merged")
        ]
        fixes.sort(key=lambda other: other.get("updated_at") or "", reverse=True)
        evidence["fix_pulls"] = {
            str(other["number"]): pull_evidence(read, pages, other["number"])
            for other in fixes[:MAX_FIX_PULLS]
        }
    return evidence


# Enough to tell who is on an item, and few enough to look up.
MOST_ACCOUNTS = 6


def accounts(evidence: dict, look_up: Callable[[str], dict]) -> list[dict]:
    """What is publicly known about each outside account on an item, and its part."""
    parts: dict[str, list[str]] = {}

    def add(login: str | None, part: str) -> None:
        if login and not login.endswith("[bot]"):
            parts.setdefault(login, []).append(part)

    add(evidence["author"], "wrote it")
    for login in evidence["assignees"]:
        add(login, "is assigned")
    for other in evidence["linked"]:
        if other["kind"] == "pr" and not other["merged"]:
            add(other["author"], f"opened #{other['number']}, {other['state']}")
        elif evidence["kind"] == "pr":
            for login in other["assignees"]:
                add(login, f"is assigned to #{other['number']}")
    for login in evidence["people"]:
        add(login, "commented")
    found = []
    for login, part in parts.items():
        if len(found) == MOST_ACCOUNTS:
            break
        known = look_up(login)
        if not known.get("maintainer"):
            found.append({**known, "part": part})
    return found


def machines(disposition: Disposition, evidence: dict) -> set[str]:
    """The accounts on an item the agents call machines and nothing here contradicts."""
    return {
        account["login"]
        for account in evidence.get("accounts") or []
        if account["login"] in disposition.machines
        and account.get("standing") != "vouched"
        and not account.get("merged_here")
        and "unavailable" not in account
    }


def source_sha() -> str:
    """The commit this code was downloaded at (a code node unpacks it into
    `fastmcp-<sha>/`), or main when run from a checkout."""
    found = re.search(r"-([0-9a-f]{40})$", Path(__file__).resolve().parents[3].name)
    return found.group(1) if found else "main"


def policy(read: Read, ref: str) -> dict:
    """The repository's rules, whole: the pass closes and assigns on them, so it stops
    rather than judge with part of them missing."""
    texts = {}
    for name, path in POLICY_FILES.items():
        found = read(f"{ROOT}/contents/{path}?ref={ref}")
        content = found.get("content") if isinstance(found, dict) else None
        if not content:
            raise RuntimeError(f"Couldn't read {path} at {ref}")
        texts[name] = base64.b64decode(content).decode()
    return texts


def gather(
    read: Read,
    pages: Pages,
    now: datetime,
    config: BacklogConfig,
    records: dict[int, dict],
    held: set[int],
    next_steps: Callable[[int], str | None],
    related: Callable[[dict], list[dict]],
    numbers: list[int] | None = None,
    not_ready: Callable[[dict], str | None] = lambda evidence: None,
    cannot_assign: Callable[[int, str, dict], str | None] = lambda *_: None,
    goals: dict | None = None,
    returned: list[int] | None = None,
    look_up: Callable[[str], dict] | None = None,
) -> dict:
    """What the agents read. `goals` turns on closing toward the goal, and `returned`
    is what triage closed and someone has replied to, judged before anything else."""
    if numbers:
        items = [read(f"{ROOT}/issues/{n}") for n in numbers]
        chosen = [
            item
            for item in items
            if isinstance(item, dict)
            and item.get("state") == "open"
            and not security_related(item)
        ][:8]
    else:
        open_items = pages(f"{ROOT}/issues?state=open&sort=updated&direction=asc")
        most = pressure.per_run(config, goals)
        chosen = []
        for number in returned or []:
            item = read(f"{ROOT}/issues/{number}")
            if (
                len(chosen) < most
                and isinstance(item, dict)
                and item.get("state") == "closed"
                and number not in held
                and not security_related(item)
            ):
                chosen.append(item)
        for item in select(open_items, records, held, config, now, goals):
            if len(chosen) >= most:
                break
            chosen.append(item)
    items = []
    for item in chosen:
        evidence = bundle(read, pages, item, next_steps(item["number"]), related(item))
        if is_pr(item):
            evidence["not_ready"] = not_ready(evidence)
        for number, pull in evidence.get("fix_pulls", {}).items():
            pull["cannot_assign"] = cannot_assign(item["number"], number, pull)
        record = records.get(item["number"]) or {}
        # Why triage closed it, when a person has brought it back since.
        evidence["came_back"] = record.get("came_back") or pressure.closed_by_triage(
            record
        )
        if record and unsettled(item, record):
            evidence["last_verdict"] = {
                key: record.get(key)
                for key in (
                    "at",
                    "verdict",
                    "pr",
                    "assignee",
                    "held",
                    "upheld",
                    "challenge",
                )
            }
        if look_up:
            evidence["accounts"] = accounts(evidence, look_up)
        items.append(evidence)
    return {
        "now": now.isoformat(),
        "items": items,
        "policy": policy(read, source_sha()),
        **({"pressure": goals} if goals else {}),
    }


# --- deliver ---------------------------------------------------------------------


def short_links(note: str) -> str:
    """Cite this repo's issues and PRs as #N, the way GitHub links them."""
    return REPO_LINK.sub(r"#\1", note)


def note_ok(note: str) -> bool:
    note = note.strip()
    return bool(note) and len(note) <= 400 and not NOTE_BLOCK.search(note)


def protected(item: dict) -> str | None:
    """Why automation must not close or assign this item, or None."""
    if security_related(item):
        return "it may be security work"
    if item.get("author_association") in MAINTAINERS:
        return "a maintainer opened it"
    if is_bot(item.get("user")):
        return "a bot opened it"
    found = labels_of(item) & PROTECTED_LABELS
    if found:
        return f"it has the `{sorted(found)[0]}` label"
    return None


def assign_protected(item: dict) -> str | None:
    """Why automation must not assign on this issue, or None. A maintainer's own
    issue can take an outside fix, as in intake."""
    if security_related(item):
        return "it may be security work"
    found = labels_of(item) & PROTECTED_LABELS
    if found:
        return f"it has the `{sorted(found)[0]}` label"
    return None


# How many times over its goal a kind is before being finished or likely is no longer
# reason enough to keep an item. The backlog prompt says the same.
FAR_OVER = 2


def judgment_refusal(
    disposition: Disposition, item: dict, gathered: dict, times_goal: float
) -> str | None:
    """Why a close on judgment can't be carried out, or None."""
    if gathered.get("came_back"):
        return "it came back after triage closed it"
    if is_pr(item) and disposition.close_reason not in WITHOUT_NEED:
        return f"a {disposition.close_reason} pull request is the maintainer's call"
    # Far over the goal, it is keeping an item that has to be the sure thing. Two agents
    # agreed that nothing shows a need for it, and a reply brings it back.
    far_over = disposition.close_reason in WITHOUT_NEED and times_goal >= FAR_OVER
    if disposition.confidence != "high" and not far_over:
        return "the verdict isn't high confidence"
    if gathered.get("maintainer_commented"):
        return "a maintainer has commented on it"
    # Work under way doesn't show that anyone hit the bug, and whoever is doing it is
    # better told now than after they finish.
    if disposition.close_reason == "nobody_hit":
        return None
    if item.get("assignees"):
        return "someone is assigned to it"
    if any(
        other.get("kind") == "pr" and other.get("state") == "open"
        for other in gathered.get("linked") or []
    ):
        return "an open pull request is linked to it"
    return None


def competing_refusal(
    disposition: Disposition, item: dict, gathered: dict
) -> str | None:
    """Why one of several machines' pull requests can't be closed, or None."""
    if not is_pr(item):
        return "only pull requests are closed as competing"
    found = machines(disposition, gathered)
    if len(found) < 2 or item["user"]["login"] not in found:
        return "it isn't one of several accounts with nobody behind them"
    if gathered.get("came_back"):
        return "it came back after triage closed it"
    if gathered.get("maintainer_commented"):
        return "a maintainer has commented on it"
    return None


# A machine's whole time on an issue, shared with any others that follow it. The same
# five days everyone gets in scripts/close_unanswered_issues.py, but words don't add to it.
MACHINE_DAYS = 5


def machine_since(read: Read, number: int, found: set[str]) -> datetime | None:
    """When the first of these accounts was assigned to an issue."""
    events = read(f"{ROOT}/issues/{number}/events?per_page=100")
    if not isinstance(events, list):
        return None
    return min(
        (
            parse_time(event["created_at"])
            for event in events
            if event.get("event") == "assigned"
            and (event.get("assignee") or {}).get("login") in found
        ),
        default=None,
    )


def to_release(
    read: Read, disposition: Disposition, gathered: dict, now: datetime
) -> list[str]:
    """The assignees whose time on an issue is over: every one is a machine and none has
    an open pull request for it."""
    found = machines(disposition, gathered)
    assigned = gathered.get("assignees") or []
    if gathered.get("kind") != "issue" or not assigned or not set(assigned) <= found:
        return []
    if any(
        other["kind"] == "pr" and other["state"] == "open"
        for other in gathered.get("linked") or []
    ):
        return []
    number = gathered["number"]
    try:
        since = machine_since(read, number, found)
        if since is None or now - since < timedelta(days=MACHINE_DAYS):
            return []
        return [] if moved_on(read, number, gathered) else assigned
    except (RuntimeError, ValueError, OSError, KeyError, TypeError) as error:
        print(f"#{number}: assignment kept, a lookup failed: {type(error).__name__}")
        return []


def moved_on(read: Read, number: int, gathered: dict) -> bool:
    """Whether the issue changed since the agents read it, or an assignee has a pull
    request open for it by now. Opening one doesn't change the issue itself."""
    item = read(f"{ROOT}/issues/{number}")
    if not isinstance(item, dict):
        raise ValueError("the issue is unreadable")
    if item["state"] != "open" or item["updated_at"] != gathered["updated_at"]:
        return True
    pulls = read(f"{ROOT}/pulls?state=open&sort=updated&direction=desc&per_page=100")
    if not isinstance(pulls, list):
        raise ValueError("open pull requests are unreadable")
    return any(
        pull["user"]["login"] in gathered["assignees"]
        and number in referenced_issues(pull.get("body") or "")
        for pull in pulls
    )


def close_refusal(
    read: Read,
    disposition: Disposition,
    item: dict,
    gathered: dict,
    now: datetime,
    times_goal: float,
) -> str | None:
    """Why this upheld CLOSE can't be carried out now, or None when it can."""
    reason = disposition.close_reason
    if why := protected(item):
        return why
    if is_pr(item):
        pull = read(f"{ROOT}/pulls/{item['number']}")
        if not isinstance(pull, dict):
            return "the pull request is unreadable"
        hold = hold_reason(pull)
        if hold and hold != "it is a draft":
            return f"the author is holding it back: {hold}"
    if reason == "competing":
        return competing_refusal(disposition, item, gathered)
    if reason in JUDGMENT_CLOSES:
        return judgment_refusal(disposition, item, gathered, times_goal)
    if reason == "abandoned":
        if not is_pr(item):
            return "only pull requests are closed as abandoned"
        if not (gathered.get("pull", {}).get("draft") or GATE_LABEL in labels_of(item)):
            return "only drafts and pull requests missing an issue link"
        if parse_time(item["updated_at"]) > now - timedelta(days=IDLE_DAYS):
            return f"it was active in the last {IDLE_DAYS} days"
        return None
    if reason == "duplicate" and is_pr(item):
        return "a duplicate pull request is the maintainer's call (or superseded)"
    canonical = read(f"{ROOT}/issues/{disposition.canonical}")
    if not isinstance(canonical, dict):
        return "the canonical item is unreadable"
    merged = bool((canonical.get("pull_request") or {}).get("merged_at"))
    if reason == "already_fixed":
        if not merged:
            return "the fix it names hasn't merged"
        return None
    if reason == "superseded" and is_pr(canonical) and not merged:
        # A replacement can still be parked or closed; the original stays open
        # until the work it carries forward has landed.
        return "the pull request that supersedes it hasn't merged"
    if canonical.get("state") == "open" or merged:
        return None
    if canonical.get("state_reason") == "completed" and not is_pr(canonical):
        return None
    return "the canonical item was closed without landing"


WITHIN_GOAL = "no more is open than the goal allows"


def usable(answer: dict) -> Dispositions:
    """The judge's answer without the entries that lack something their verdict needs.
    Those items get no record, so the next pass takes them up again."""
    kept, failure = [], None
    for entry in answer["items"]:
        try:
            kept.append(Disposition.model_validate(entry))
        except ValidationError as error:
            failure = error
            print(f"No usable verdict for {entry.get('number')}: {error}")
    if failure and not kept:
        raise failure
    return Dispositions(items=kept, why=answer["why"])


def plan_writes(
    context: dict,
    dispositions: Dispositions,
    challenges: Challenges,
    read: Read,
    assign_refusal: Callable[[Disposition, dict, int], str | None],
    held: set[int],
    now: datetime,
    proofs: dict[str, dict] | None = None,
) -> list[dict]:
    """Each item's verdict with what the executor will do about it."""
    upheld = {c.number: c for c in challenges.items}
    evidence = {item["number"]: item for item in context.get("items") or []}
    plans = []
    goals = context.get("pressure")
    # How many more of each kind can close as not_now before its goal is met.
    room = {
        kind: goals[kind]["open"] - goals[kind]["goal"] if goals else 0
        for kind in pressure.KINDS
    }
    assigned: dict[str, int] = {}
    # Every other close makes the pile smaller too, so those are counted first.
    for disposition in sorted(
        dispositions.items, key=lambda d: d.close_reason == "not_now"
    ):
        disposition = disposition.model_copy(
            update={"public_note": short_links(disposition.public_note)}
        )
        number = disposition.number
        challenge = upheld.get(number)
        if challenge:
            # Whoever either agent takes for a person is one.
            disposition.machines = [
                login for login in disposition.machines if login not in challenge.people
            ]
        entry = {
            "disposition": disposition,
            "upheld": bool(challenge and challenge.upheld),
            "challenge": challenge.why if challenge else "not challenged",
            "act": None,
            "held": None,
            "item_updated_at": (evidence.get(number) or {}).get("updated_at"),
            "came_back": (evidence.get(number) or {}).get("came_back"),
            "head_sha": (evidence.get(number, {}).get("pull") or {}).get("head_sha"),
            "proof": None,
            "release": [],
        }
        plans.append(entry)
        if (evidence.get(number) or {}).get("state") == "closed":
            # Triage closed it and someone replied: anything but an agreed close
            # brings it back.
            agreed = disposition.verdict == "CLOSE" and entry["upheld"]
            entry["act"] = "stay_closed" if agreed else "reopen"
            if agreed:
                entry["came_back"] = None
            continue
        gathered = evidence.get(number) or {}
        if disposition.verdict == "MERGE" and entry["upheld"]:
            shown = (proofs or {}).get(str(number)) or {"ok": True, "why": None}
            entry["held"] = gathered.get("not_ready") or (
                None if shown["ok"] else shown["why"]
            )
            entry["proof"] = shown["why"] if shown["ok"] else None
        elif disposition.verdict == "WAIT":
            # CI finishing doesn't change the item, so nothing else would bring it back.
            entry["held"] = gathered.get("not_ready")
        found = machines(disposition, gathered) if entry["upheld"] else set()
        if found and number not in held:
            entry["release"] = to_release(read, disposition, gathered, now)
        # A pull request's author already has the triage reviewer's findings on it.
        # The one behind an issue was closed by the gate and has heard nothing.
        guides = disposition.verdict == "GUIDE" and gathered.get("kind") == "issue"
        takes_over = disposition.verdict == "TAKEOVER" and gathered.get("kind") == "pr"
        if takes_over and len(found) > 1 and gathered.get("author") in found:
            continue  # nobody is there to ask, so it waits on a maintainer
        if disposition.verdict not in ("CLOSE", "ASSIGN", "ASK") and not (
            guides or takes_over
        ):
            continue
        if number not in evidence:
            entry["held"] = "the item wasn't in the gathered batch"
            continue
        if not entry["upheld"]:
            entry["held"] = "the challenger didn't uphold it"
            continue
        if guides and disposition.pr is None:
            entry["held"] = "it names no pull request whose author to tell"
            continue
        if not note_ok(disposition.public_note):
            entry["held"] = "the public note is empty, too long or not plain"
            continue
        easing = disposition.close_reason == "not_now"
        if easing and room[evidence[number]["kind"]] <= 0:
            entry["held"] = WITHIN_GOAL
            continue
        try:
            item = read(f"{ROOT}/issues/{number}")
            if not isinstance(item, dict) or item.get("state") != "open":
                why = "the item is closed or unreadable"
            elif item.get("updated_at") != evidence[number].get("updated_at"):
                why = "the item changed since the evidence was gathered"
            elif number in held:
                why = "someone else claimed it"
            elif disposition.verdict == "CLOSE":
                why = close_refusal(
                    read,
                    disposition,
                    item,
                    evidence[number],
                    now,
                    pressure.times_goal(goals, evidence[number]["kind"]),
                )
            elif disposition.verdict == "ASK":
                why = ask_refusal(read, disposition, item)
            elif takes_over:
                why = takeover_refusal(read, item, evidence[number], now)
            elif guides:
                why = (
                    assign_protected(item)
                    or assign_refusal(disposition, evidence[number], 0)
                    or guide_refusal(read, disposition, evidence[number])
                )
            else:
                login = str(disposition.assignee).lower()
                why = assign_protected(item) or assign_refusal(
                    disposition, evidence[number], assigned.get(login, 0)
                )
        except (RuntimeError, ValueError, OSError, KeyError, TypeError) as error:
            why = f"a lookup failed ({type(error).__name__})"
        if why:
            entry["held"] = why
        else:
            if guides:
                entry["mark"] = guide_mark(disposition, evidence[number])
            if takes_over:
                entry["mark"] = author_mark(
                    "takeover", number, evidence[number]["pull"]
                )
            entry["act"] = (
                "flag_duplicate"
                if disposition.verdict == "CLOSE"
                and disposition.close_reason == "duplicate"
                else disposition.verdict.lower()
            )
            if entry["act"] == "close":
                room[evidence[number]["kind"]] -= 1
            if disposition.verdict == "ASSIGN":
                login = str(disposition.assignee).lower()
                assigned[login] = assigned.get(login, 0) + 1
    return plans


# The person already has this on GitHub, so the verdict counts as carried out.
ALREADY_TOLD = "its author was already told"
ALREADY_ASKED = "its reporter was already asked"


def author_mark(kind: str, number: int | None, pull: dict | None) -> str:
    """Hidden in the comment, so the author hears once about each commit."""
    head = (pull or {}).get("head_sha")
    return f"<!-- fastmcp-triage-{kind} pr:{number} head:{head} -->"


def guide_mark(disposition: Disposition, evidence: dict) -> str:
    pulls = evidence.get("fix_pulls") or {}
    return author_mark("guide", disposition.pr, pulls.get(str(disposition.pr)))


def asked_author(comments: list[dict], mark: str, author: int) -> datetime | None:
    """When triage asked a pull request's author about this commit, unless they have
    said something since."""
    asked = None
    for comment in sorted(comments, key=lambda row: row["created_at"]):
        user = comment.get("user") or {}
        if user.get("id") == author:
            asked = None
        elif is_bot(user) and mark in (comment.get("body") or ""):
            asked = parse_time(comment["created_at"])
    return asked


def takeover_refusal(
    read: Read, item: dict, evidence: dict, now: datetime
) -> str | None:
    """Why the author isn't asked whether they still want to finish it, or None."""
    if why := assign_protected(item):
        return why
    if item.get("author_association") in MAINTAINERS or is_bot(item.get("user")):
        return "its author maintains the project"
    number = item["number"]
    comments = read(f"{ROOT}/issues/{number}/comments?per_page=100")
    if not isinstance(comments, list) or len(comments) >= 100:
        return "the pull request's comments are unreadable"
    mark = author_mark("takeover", number, evidence["pull"])
    if asked := asked_author(comments, mark, item["user"]["id"]):
        # Left open once their time is up, so the floor shows it to a maintainer.
        time_is_up = now - asked >= ANSWER_TIME
        return "its author didn't answer" if time_is_up else ALREADY_TOLD
    return None


def takeover_question(disposition: Disposition, login: str, mark: str) -> str:
    return (
        f"@{login} This is worth landing and still needs a change.\n\n"
        f"{disposition.public_note.strip()}\n\n"
        f"Do you want to finish it? Push here or reply and it stays yours. Without an "
        f"answer in three days, a maintainer can finish it in a new pull request "
        f"with you as co-author.\n\n{mark}"
    )


def guide_refusal(read: Read, disposition: Disposition, evidence: dict) -> str | None:
    """Why the author can't be told now, or None. Runs after the assignment checks,
    which hold a pull request that moved since the evidence was gathered."""
    comments = read(f"{ROOT}/issues/{disposition.pr}/comments?per_page=100")
    if not isinstance(comments, list):
        return "the pull request's comments are unreadable"
    mark = guide_mark(disposition, evidence)
    if any(mark in (comment.get("body") or "") for comment in comments):
        return ALREADY_TOLD
    return None


def guidance(disposition: Disposition, mark: str) -> str:
    return (
        f"@{disposition.assignee} Triage read this again for #{disposition.number} "
        f"and would take the fix with a change.\n\n{disposition.public_note.strip()}\n\n"
        f"Push it here, then comment on #{disposition.number}. Triage looks again when "
        f"the issue has a new comment, and can assign you, which reopens this pull "
        f"request.\n\n{mark}"
    )


def ask_refusal(read: Read, disposition: Disposition, item: dict) -> str | None:
    """Why the reporter can't be asked now, or None. Asking starts a closing clock."""
    if why := protected(item):
        return why
    if is_pr(item):
        return "only an issue's reporter is asked for a reproduction"
    if disposition.confidence != "high":
        return "the verdict isn't high confidence"
    if item.get("assignees"):
        return "someone is assigned to it"
    if MRE_LABEL in labels_of(item):
        return ALREADY_ASKED
    # A label someone took off means the answer came or the question was wrong.
    events = read(f"{ROOT}/issues/{item['number']}/events?per_page=100")
    if not isinstance(events, list) or len(events) >= 100:
        return "its label history is unreadable"
    if any((event.get("label") or {}).get("name") == MRE_LABEL for event in events):
        return "its reporter was asked before"
    return None


QUESTION_MARK = "<!-- fastmcp-triage-question -->"


def question_to_reporter(disposition: Disposition, login: str) -> str:
    return (
        f"@{login} {disposition.public_note.strip()}\n\nThis closes in seven days "
        f"without a reply. A later reply from you reopens it.\n\n{QUESTION_MARK}"
    )


def assign_checker(
    read: Read,
    standing: Callable[[str], str],
    burst_limits: BurstConfig,
    now: datetime,
) -> Callable[[Disposition, dict, int], str | None]:
    """`triage.live_refusal`, against the PR head the agents read.

    `pending` counts assignments to the same author this run already accepted.
    """

    def check(disposition: Disposition, evidence: dict, pending: int) -> str | None:
        if evidence.get("kind") != "issue":
            return "only issues are assigned"
        reviewed = (evidence.get("fix_pulls") or {}).get(str(disposition.pr)) or {}
        head = reviewed.get("head_sha")
        if not head:
            return "the PR wasn't in the evidence"
        return live_refusal(
            read,
            standing,
            burst_limits,
            now,
            number=disposition.number,
            pr_number=int(disposition.pr or 0),
            login=str(disposition.assignee),
            head_sha=head,
            pending=pending,
        )

    return check


def apply(
    entry: dict,
    request: Callable[..., object],
    read: Read,
    kind: str,
    rerun: Callable[[str], None] | None = None,
) -> bool:
    """Carry out one checked write and read it back. `rerun` runs the issue-link
    gate's failed checks on a head again."""
    disposition: Disposition = entry["disposition"]
    number = disposition.number
    if entry["act"] == "stay_closed":
        # Someone who wrote after the agents read it hasn't been answered yet.
        current = read(f"{ROOT}/issues/{number}")
        return (
            isinstance(current, dict)
            and current.get("updated_at") == entry["item_updated_at"]
        )
    if entry["act"] == "reopen":
        try:
            request(f"{ROOT}/issues/{number}", {"state": "open"}, method="PATCH")
        except urllib.error.HTTPError as error:
            if kind != "pr" or error.code != 422:
                raise
            # A pull request whose branch was force-pushed or deleted stays closed.
            request(f"{ROOT}/issues/{number}/comments", {"body": CANNOT_REOPEN})
            return True
        current = read(f"{ROOT}/issues/{number}")
        return isinstance(current, dict) and current.get("state") == "open"
    if entry["act"] == "assign":
        request(
            f"{ROOT}/issues/{number}/assignees",
            {"assignees": [disposition.assignee]},
        )
        # GitHub drops an assignee it won't take without an error: read it back, open
        # the pull request without the assignment, and say nothing unless one held.
        current = read(f"{ROOT}/issues/{number}")
        assignees = current.get("assignees") if isinstance(current, dict) else None
        logins = {str(a.get("login", "")).lower() for a in assignees or []}
        if str(disposition.assignee).lower() not in logins:
            entry["bypassed"] = bypass(int(disposition.pr or 0), request, read, rerun)
            if not entry["bypassed"]:
                entry["held"] = "GitHub refused the assignment and the reopen"
                return False
        request(f"{ROOT}/issues/{number}/comments", {"body": disposition.public_note})
        return True
    if entry["act"] == "guide":
        body = guidance(disposition, entry["mark"])
        request(f"{ROOT}/issues/{disposition.pr}/comments", {"body": body})
        return True
    if entry["act"] == "takeover":
        item = read(f"{ROOT}/issues/{number}")
        if not isinstance(item, dict):
            return False
        body = takeover_question(disposition, item["user"]["login"], entry["mark"])
        request(f"{ROOT}/issues/{number}/comments", {"body": body})
        return True
    if entry["act"] == "ask":
        item = read(f"{ROOT}/issues/{number}")
        if not isinstance(item, dict):
            return False
        # A run that posted the question and then failed left the issue without its
        # label. This one adds it and says nothing twice.
        comments = read(f"{ROOT}/issues/{number}/comments?per_page=100")
        if not isinstance(comments, list):
            return False
        if not any(
            QUESTION_MARK in (comment.get("body") or "") for comment in comments
        ):
            body = question_to_reporter(disposition, item["user"]["login"])
            request(f"{ROOT}/issues/{number}/comments", {"body": body})
        request(f"{ROOT}/issues/{number}/labels", {"labels": [MRE_LABEL]})
        current = read(f"{ROOT}/issues/{number}")
        return isinstance(current, dict) and MRE_LABEL in labels_of(current)
    if entry["act"] == "flag_duplicate":
        # scripts/close_unanswered_issues.py closes it after its cooldown unless a
        # person comments or reacts 👎.
        request(
            f"{ROOT}/issues/{number}/comments",
            {"body": duplicate_notice(disposition)},
        )
        request(f"{ROOT}/issues/{number}/labels", {"labels": [DUPLICATE_LABEL]})
        current = read(f"{ROOT}/issues/{number}")
        return isinstance(current, dict) and DUPLICATE_LABEL in labels_of(current)
    note = request(
        f"{ROOT}/issues/{number}/comments",
        {"body": f"{disposition.public_note.strip()}\n\n{WAY_BACK}"},
    )
    body: dict = {"state": "closed"}
    if kind == "issue":
        body["state_reason"] = STATE_REASON[str(disposition.close_reason)]
    try:
        request(f"{ROOT}/issues/{number}", body, method="PATCH")
    except Exception:
        # Don't leave a closing note on an item that is still open.
        if isinstance(note, dict):
            request(f"{ROOT}/issues/comments/{note['id']}", method="DELETE")
        raise
    current = read(f"{ROOT}/issues/{number}")
    return isinstance(current, dict) and current.get("state") == "closed"


RELEASED = (
    "I'm taking the assignment off, since this has been assigned for a while without a "
    "pull request to show for it. The issue stays open."
)


def release(entry: dict, request: Callable[..., object]) -> None:
    """Free an issue. That changes it, so the next run judges it as unassigned."""
    root = f"{ROOT}/issues/{entry['disposition'].number}"
    try:
        request(f"{root}/assignees", {"assignees": entry["release"]}, method="DELETE")
        request(f"{root}/comments", {"body": RELEASED})
    except (OSError, ValueError) as error:
        print(f"#{entry['disposition'].number}: not released: {error}")


def duplicate_notice(disposition: Disposition) -> str:
    """The comment the duplicate lifecycle recognizes ("possible duplicate issue")."""
    return (
        f"Possible duplicate issue: #{disposition.canonical}\n\n"
        f"{disposition.public_note}\n\n"
        "This will close in 3 days unless someone comments here or reacts 👎 "
        "to this comment."
    )


def record(entry: dict, mode: str, now: datetime, done: bool | None) -> dict:
    disposition: Disposition = entry["disposition"]
    return {
        **disposition.model_dump(mode="json"),
        "at": now.isoformat(),
        "item_updated_at": entry["item_updated_at"],
        "upheld": entry["upheld"],
        "challenge": entry["challenge"],
        "act": entry["act"],
        "held": entry["held"],
        "came_back": entry["came_back"],
        "head_sha": entry["head_sha"],
        "proof": entry["proof"],
        "mode": mode,
        "done": done,
    }


def decision(entry: dict, now: datetime, done: bool) -> dict:
    """What the audit follows for one write (see audit.outcome)."""
    disposition: Disposition = entry["disposition"]
    base = {
        "at": now.isoformat(),
        "issue_number": disposition.number,
        "reason": disposition.why[:1000],
        "confidence": disposition.confidence,
        "source": "backlog",
    }
    if entry["act"] == "assign":
        return {
            **base,
            "action": "assign_issue",
            "pr_number": disposition.pr,
            "assignee": disposition.assignee,
            "assigned": done and not entry.get("bypassed"),
            "bypassed": bool(entry.get("bypassed")),
            # The author's contributor-graph standing when triage assigned them,
            # so the audit judges the decision with what triage knew.
            "standing": entry.get("standing", "unknown"),
        }
    return {
        **base,
        "action": "close",
        "close_reason": disposition.close_reason,
        "canonical": disposition.canonical,
        "closed": done,
        **({"via": DUPLICATE_LABEL} if entry["act"] == "flag_duplicate" else {}),
    }


GROUPS = (
    ("MERGE", "Merge (sound, CI green)"),
    ("TAKEOVER", "Take over with credit"),
    ("FIX", "Write the fix"),
    ("DECIDE", "Needs your yes or no"),
    ("CLOSE", "Close (not carried out)"),
    ("ASSIGN", "Assign (not carried out)"),
    ("GUIDE", "Guide the author"),
    ("ASK", "Ask the reporter"),
    ("DEFER", "Deferred breaking changes"),
    ("WAIT", "Waiting"),
)


# Upheld verdicts only the maintainer can carry out.
ASKED = frozenset({"MERGE", "DECIDE", "CLOSE"})


def asks(
    records: dict[int, dict],
    open_items: list[dict],
    parked: set[int],
    heads: dict[int, str],
) -> list[dict]:
    """What the pass wants a yes or no on, oldest verdict first. `heads` is each open
    pull request's latest commit: a merge is only recommended for the one it judged."""
    following = followed(open_items)
    found = []
    for item in open_items:
        number = item["number"]
        r = records.get(number)
        if (
            r is None
            or r.get("verdict") not in ASKED
            or r.get("close_reason")
            in (*WITHOUT_NEED, "competing")  # triage's own to do or leave
            or not r.get("upheld")
            or r.get("done")
            or number in parked | following
            or (
                r["verdict"] == "MERGE"
                and (r.get("held") or r.get("head_sha") != heads.get(number))
            )
            or security_related(item)
        ):
            continue
        found.append(
            {
                "number": number,
                "kind": "pr" if is_pr(item) else "issue",
                "title": item.get("title"),
                "verdict": r["verdict"],
                "case": r.get("case"),
                "why": trim(r.get("why"), 500),
                "at": r["at"],
            }
        )
    return sorted(found, key=lambda ask: ask["at"])


def summary(records: list[dict]) -> str:
    """The maintainer's batch: every current verdict nothing has carried out yet."""
    lines = ["# Backlog verdicts", ""]
    for verdict, title in GROUPS:
        rows = [r for r in records if r.get("verdict") == verdict and not r.get("done")]
        if not rows:
            continue
        lines.append(f"## {title} ({len(rows)})")
        for r in sorted(rows, key=lambda r: r["number"]):
            asked = (r.get("case") or {}).get("ask")
            detail = asked or r.get("change") or r.get("why") or ""
            extra = f" (held: {r['held']})" if r.get("held") else ""
            upheld = "" if r.get("upheld") else " [not upheld]"
            lines.append(
                f"- #{r['number']} {r.get('confidence')}{upheld}: "
                f"{trim(detail, 300)}{extra}"
            )
        lines.append("")
    return "\n".join(lines)


def without_writes(plans: list[dict]) -> list[dict]:
    """What is recorded while writes are off: the verdicts, with nothing to do. An item
    whose close got a reply is left out, so its record keeps saying so until a run that
    can act reads the reply."""
    return [
        {**entry, "act": None}
        for entry in plans
        if entry["act"] not in ("reopen", "stay_closed")
    ]


def deliver_plans(
    plans: list[dict],
    mode: str,
    request: Callable[..., object] | None,
    read: Read,
    kinds: dict[int, str],
    now: datetime,
    over_goal: Callable[[str], bool] = lambda kind: False,
    rerun: Callable[[str], None] | None = None,
) -> tuple[list[dict], list[dict]]:
    """(disposition records, decision records) after carrying out what may be.

    `over_goal` counts what is open right now. Another run can have closed items since
    this one gathered its batch, so each `not_now` close asks again first.
    """
    records, decisions = [], []
    for entry in plans:
        done = True if entry["held"] in (ALREADY_TOLD, ALREADY_ASKED) else None
        if entry["release"] and mode == "on" and request is not None:
            release(entry, request)
        if entry["act"] and mode == "on" and request is not None:
            kind = kinds.get(entry["disposition"].number, "issue")
            try:
                if (
                    entry["act"] == "close"
                    and entry["disposition"].close_reason == "not_now"
                    and not over_goal(kind)
                ):
                    entry["act"], entry["held"] = None, WITHIN_GOAL
                    records.append(record(entry, mode, now, None))
                    continue
                done = apply(entry, request, read, kind, rerun)
            except Exception as error:  # noqa: BLE001 - recorded, never fatal
                entry["held"] = f"the write failed ({type(error).__name__})"
                done = False
            # The audit follows closes and assignments. The rest decides nothing.
            if entry["act"] not in (
                "reopen",
                "stay_closed",
                "guide",
                "ask",
                "takeover",
            ):
                decisions.append(decision(entry, now, bool(done)))
        if entry["act"] in ("reopen", "stay_closed") and not done:
            continue  # the record of the close stands, so the next run tries again
        records.append(record(entry, mode, now, done))
    return records, decisions


# --- code node entry points --------------------------------------------------------


def latest_records() -> dict[int, dict]:
    """The latest disposition record per item."""
    from prefect.client.orchestration import get_client
    from prefect.client.schemas.filters import (
        ArtifactCollectionFilter,
        ArtifactCollectionFilterType,
    )

    found: dict[int, dict] = {}
    offset = 0
    with get_client(sync_client=True) as client:
        while True:
            page = client.read_latest_artifacts(
                artifact_filter=ArtifactCollectionFilter(
                    type=ArtifactCollectionFilterType(any_=[DISPOSITION_TYPE])
                ),
                limit=200,
                offset=offset,
            )
            for artifact in page:
                data = artifact.data
                if isinstance(data, dict) and isinstance(data.get("number"), int):
                    found[data["number"]] = data
            if len(page) < 200:
                return found
            offset += 200


def claimed(config: Settings) -> set[int]:
    """Items someone else holds a work claim on, when claims are on."""
    from flows.memory import work_claims

    claims = work_claims(config, "backlog")
    result = claims._try("active_work", {})
    rows = result.get("result") if isinstance(result, dict) else None
    held = set()
    for row in rows or []:
        target = str((row or {}).get("target", ""))
        if target.startswith(("issue:", "pr:")):
            held.add(int(target.split(":", 1)[1]))
    return held


def memory_leads(config: Settings) -> Callable[[dict], list[dict]]:
    """Nearest past items from triage memory, or nothing when it's off or down."""
    from flows.memory import work_claims

    if config.memory.mode != "on":
        return lambda item: []
    # The memory search tools live on the same triage MCP server as claims, behind
    # the same key, so reuse its caller (which turns itself off on a failure).
    claims = work_claims(
        config.model_copy(update={"work": WorkConfig(mode="on")}),
        "backlog-memory",
    )

    def leads(item: dict) -> list[dict]:
        query = f"{item.get('title') or ''}\n{(item.get('body') or '')[:500]}"
        rows: list[dict] = []
        for kind in ("issue", "pr"):
            result = claims._try(
                "search",
                {"query": query, "kind": kind, "exclude": [item["number"]], "limit": 3},
            )
            found = result.get("result") if isinstance(result, dict) else None
            rows += [
                {k: r.get(k) for k in ("number", "title", "state")}
                for r in found or []
                if isinstance(r, dict)
            ]
        return rows

    return leads


def gather_context(numbers: list[int], preview: bool) -> dict:
    """The gather code node. `numbers` picks items by hand; empty picks the batch.
    `preview` judges as if closing toward the goal were on, and changes nothing."""
    from flows import proof
    from flows.digest import artifacts, next_key
    from flows.github import GitHub
    from flows.runtime import secret_sync
    from flows.vouch import load_standing
    from flows.waiting import Maintainers, facts

    current = settings.load()
    read = GitHub(secret_sync("fastmcp-triage-gh-token"))

    def next_steps(number: int) -> str | None:
        found = artifacts(next_key(number), 1)
        return found[0].get("line") if found else None

    parked = current.fix_batch

    def not_ready(evidence: dict) -> str | None:
        return proof.why_not(read.request, read.pages, evidence, current.reviewer)

    now = datetime.now(UTC)
    records = latest_records()
    goals, release = None, None
    if preview or current.backlog.close_toward_goal:
        open_items = read.pages(f"{ROOT}/issues?state=open")
        goals = pressure.measure(pressure.fetch_goals(), open_items, records)
        listed = read.request(f"{ROOT}/releases?per_page=50")
        release = pressure.releases(
            listed if isinstance(listed, list) else [],
            [item for item in open_items if not security_related(item)],
        )
    standing = load_standing()
    maintainer = Maintainers(read.request)

    @cache
    def look_up(login: str) -> dict:
        if maintainer({"user": {"login": login}}):
            return {"login": login, "maintainer": True}
        return facts(login, read.request, standing)

    def cannot_assign(number: int, pr: str, pull: dict) -> str | None:
        if not pull.get("author") or not pull.get("head_sha"):
            return "the PR is unreadable"
        try:
            return live_refusal(
                read.request,
                lambda login: standing(login)["standing"] if standing else "unknown",
                current.burst,
                now,
                number=number,
                pr_number=int(pr),
                login=pull["author"],
                head_sha=pull["head_sha"],
            )
        except (RuntimeError, ValueError, OSError, KeyError, TypeError) as error:
            return f"a lookup failed ({type(error).__name__})"

    context = gather(
        read.request,
        read.pages,
        now,
        current.backlog,
        records,
        claimed(current) | set(parked.parked),
        next_steps,
        memory_leads(current),
        numbers,
        not_ready,
        cannot_assign,
        goals,
        pressure.pushed_back(
            pressure.recent_comments(read.pages, REPOSITORY, now), records
        ),
        # Without the contributor graph nobody can be told apart, so nobody is.
        look_up if standing else None,
    )
    main = read.request(f"{ROOT}/commits/main")
    assert isinstance(main, dict)
    context["main_sha"] = main["sha"]
    if release:
        context["release"] = release
    return {"context": {**context, "preview": preview}}


def foreseen(entry: dict) -> dict:
    """What a preview says it would do about one item, and why."""
    disposition: Disposition = entry["disposition"]
    return {
        **disposition.model_dump(mode="json"),
        "upheld": entry["upheld"],
        "challenge": entry["challenge"],
        "act": entry["act"],
        "held": entry["held"],
        "release": entry["release"],
    }


def deliver(context: dict, dispositions: dict, challenges: dict, proofs: dict) -> dict:
    """The deliver code node: record every verdict, carry out the checked writes."""
    from prefect.client.orchestration import get_client
    from prefect.client.schemas.actions import ArtifactCreate

    from flows.github import (
        LABEL_PERMISSIONS,
        RERUN_PERMISSIONS,
        GitHub,
        review_client,
    )
    from flows.runtime import secret_sync
    from flows.vouch import load_standing

    config = settings.load()
    preview = bool(context.get("preview"))
    current = "off" if preview else config.github_writes.backlog
    now = datetime.now(UTC)
    read = GitHub(secret_sync("fastmcp-triage-gh-token"))
    lookup = load_standing()

    def standing(login: str) -> str:
        return lookup(login)["standing"] if lookup else "unknown"

    plans = plan_writes(
        context,
        usable(dispositions),
        Challenges.model_validate(challenges),
        read.request,
        assign_checker(read.request, standing, config.burst, now),
        claimed(config) | set(config.fix_batch.parked),
        now,
        proofs,
    )
    if preview:
        return {"delivery": {"mode": "preview", "items": [foreseen(e) for e in plans]}}
    for entry in plans:
        if entry["act"] == "assign" and entry["disposition"].assignee:
            entry["standing"] = standing(str(entry["disposition"].assignee))
    kinds = {item["number"]: item["kind"] for item in context.get("items") or []}
    if current == "off":
        plans = without_writes(plans)

    def over_goal(kind: str) -> bool:
        live = read.pages(f"{ROOT}/issues?state=open")
        return pressure.is_over(
            pressure.measure(pressure.fetch_goals(), live, {}), kind
        )

    if current == "on" and any(entry["act"] for entry in plans):
        if config.pr_review is None:
            raise ValueError("The backlog pass writes as the reviewer's GitHub App")
        app = config.pr_review.app
        key = secret_sync(app.private_key_block)

        def rerun(head_sha: str) -> None:
            runs = failed_gate_runs(read.request, head_sha)
            if not runs:
                return
            with review_client(app, key, permissions=RERUN_PERMISSIONS) as actions:
                for run in runs:
                    actions.request(
                        f"repos/{REPOSITORY}/actions/runs/{run}/rerun-failed-jobs", {}
                    )

        with review_client(
            app,
            key,
            permissions={**LABEL_PERMISSIONS, "pull_requests": "write"},
        ) as client:
            records, decisions = deliver_plans(
                plans,
                current,
                client.request,
                read.request,
                kinds,
                now,
                over_goal,
                rerun,
            )
    else:
        records, decisions = deliver_plans(
            plans, current, None, read.request, kinds, now, over_goal
        )
    with get_client(sync_client=True) as client:
        for data in records:
            client.create_artifact(
                ArtifactCreate(
                    key=f"{DISPOSITION_TYPE}-{data['number']}",
                    type=DISPOSITION_TYPE,
                    data=data,
                )
            )
        for data in decisions:
            client.create_artifact(
                ArtifactCreate(
                    key=f"{DECISION_TYPE}-{data['issue_number']}",
                    type=DECISION_TYPE,
                    data=data,
                )
            )
        # A closed item's verdict asks nothing of anyone.
        still_open = {
            item["number"] for item in read.pages(f"{ROOT}/issues?state=open")
        }
        everything = {
            number: r
            for number, r in {
                **latest_records(),
                **{r["number"]: r for r in records},
            }.items()
            if number in still_open
        }
        client.create_artifact(
            ArtifactCreate(
                key=SUMMARY_KEY,
                type="markdown",
                data=summary(list(everything.values())),
            )
        )
    return {
        "delivery": {
            "mode": current,
            "items": [
                {
                    "number": r["number"],
                    "verdict": r["verdict"],
                    "act": r["act"],
                    "held": r["held"],
                    "done": r["done"],
                }
                for r in records
            ],
        }
    }


# --- local dry run -----------------------------------------------------------------


def gh_read(path: str) -> object:
    """A REST read through the gh CLI; a missing item reads as None."""
    done = subprocess.run(
        ["gh", "api", path], capture_output=True, text=True, timeout=120
    )
    if done.returncode != 0:
        if "Not Found" in done.stderr or "HTTP 404" in done.stderr:
            return None
        raise RuntimeError(f"gh api {path} failed: {done.stderr.strip()[:200]}")
    return json.loads(done.stdout or "null")


def gh_pages(path: str) -> list[dict]:
    result: list[dict] = []
    for page in range(1, 11):
        separator = "&" if "?" in path else "?"
        batch = gh_read(f"{path}{separator}per_page=100&page={page}")
        if not isinstance(batch, list):
            raise ValueError("Expected a GitHub collection")
        result.extend(batch)
        if len(batch) < 100:
            return result
    return result


def main() -> None:
    """Gather evidence for chosen items with gh and the Prefect API; write nothing
    to GitHub. Needs PREFECT_API_URL and PREFECT_API_KEY for triage's next steps."""
    parser = argparse.ArgumentParser()
    parser.add_argument("numbers", nargs="+", type=int)
    parser.add_argument("--out", type=Path, required=True)
    arguments = parser.parse_args()
    arguments.out.mkdir(parents=True, exist_ok=True)

    def next_steps(number: int) -> str | None:
        # Read the workspace's artifacts over REST: a local run has no Prefect
        # profile, and the key alone identifies the record.
        try:
            from flows.digest import next_key

            request = urllib.request.Request(
                os.environ["PREFECT_API_URL"] + "/artifacts/latest/filter",
                data=json.dumps(
                    {"artifacts": {"key": {"any_": [next_key(number)]}}, "limit": 1}
                ).encode(),
                headers={
                    "Content-Type": "application/json",
                    "Authorization": f"Bearer {os.environ.get('PREFECT_API_KEY', '')}",
                },
                method="POST",
            )
            with urllib.request.urlopen(request, timeout=60) as response:
                found = json.loads(response.read())
        except (OSError, ValueError):
            return None
        data = found[0].get("data") if found else None
        return data.get("line") if isinstance(data, dict) else None

    now = datetime.now(UTC)
    for number in arguments.numbers:
        context = gather(
            gh_read,
            gh_pages,
            now,
            BacklogConfig(),
            {},
            set(),
            next_steps,
            lambda item: [],
            [number],
        )
        for item in context["items"]:
            (arguments.out / f"{item['number']}.json").write_text(
                json.dumps(item, indent=1)
            )
            print(f"#{item['number']}: {len(json.dumps(item))} chars")
    (arguments.out / "policy.json").write_text(json.dumps(context["policy"], indent=1))


if __name__ == "__main__":
    main()

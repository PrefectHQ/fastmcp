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
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from functools import cache
from pathlib import Path
from typing import get_args

from pydantic import ValidationError

from flows import pressure, settings
from flows.github import (
    MRE_LABEL,
    followed,
    hold_reason,
    labels_of,
    referenced_issues,
)
from flows.plans import (
    SHAPES_CODE,
    Case,
    Challenges,
    Disposition,
    Dispositions,
    Verdict,
    Wording,
    covered_head,
)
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
# - the `backlog` agent picks one verdict: MERGE, CLOSE, ASSIGN, ASK or KEEP. It checks
#   out main, and a verdict that says what to build quotes the code it rests on;
# - the `backlog_challenge` agent applies the adversarial-review skill, reads the same
#   code and tries to refute each verdict;
# - `prove` (code, `proof.py`) runs the tests of each library fix they would merge on main
#   and on the pull request. A MERGE that isn't proven, or whose pull request isn't ready,
#   is held;
# - `deliver` (code) carries each upheld verdict out and records it as a
#   `fastmcp-triage-disposition-<n>` artifact.
#
# `ACTIONS` holds what each verdict does and when it can't be done, and this file doesn't
# load while a verdict has none. A verdict that only says what somebody else should do is
# how decided items used to pile up: five kinds of verdict had no action, and an agreed
# close could be stopped for reasons nothing ever looked at again. One that is refused or
# can't be done now is judged again soon, with the reason in front of the agents
# (`unsettled`). Only a merge waits on a person, and the morning digest asks for it.
#
# An ASK on an issue sets `needs MRE`, which closes it after seven days without an answer
# (scripts/close_unanswered_issues.py). One on a pull request is closed here after three.
# `not_now` closes stop at the goal (`pressure.py`).
#
# Writes follow `fastmcp_triage_config.github_writes` under `backlog` ("off", "dry_run" or
# "on"; default "dry_run"), each re-checked against GitHub right before it happens. Nothing
# caps their number: the second agent has to uphold each one. A person's reply to a close
# brings the item back (`pressure.pushed_back`). A run started with `preview` judges with
# the goals in view, writes nothing and records nothing; its output says what it would
# have done.
#
# Each close and assignment is also a `fastmcp-triage-decision` artifact, so the morning
# audit follows it and counts a reopen as an overruled decision. The plan is built in
# `plans.py`; `python -m flows.backlog` gathers evidence for chosen items locally without
# writing anything.

REPOSITORY = "PrefectHQ/fastmcp"
ROOT = f"repos/{REPOSITORY}"
DISPOSITION_TYPE = "fastmcp-triage-disposition"
SUMMARY_KEY = "fastmcp-triage-backlog"
MAINTAINERS = frozenset({"OWNER", "MEMBER", "COLLABORATOR"})
# Never handled here at all: security work stays private.
SECURITY_LABELS = frozenset({"security"})
SECURITY_TEXT = re.compile(
    r"(?i)\bGHSA-|\bCVE-\d|\bvulnerab|security advisor|\bexploit|security issue"
)
# Never closed or assigned by automation, whatever the verdict.
PROTECTED_LABELS = frozenset({"breaking change"})
# Closes that rest on judgment instead of another item. Never for one that came back.
JUDGMENT_CLOSES = frozenset({"not_planned", "low_value", "not_now", "not_shown"})
STATE_REASON = {
    "duplicate": "not_planned",
    "already_fixed": "completed",
    "superseded": "not_planned",
    "not_planned": "not_planned",
    "low_value": "not_planned",
    "not_now": "not_planned",
    "not_shown": "not_planned",
}
# True because `pressure.pushed_back` looks for replies every hour.
WAY_BACK = "If you still need this, reply here and it will be looked at again."
# On a pull request while `backlog.reopen_pull_requests` is off.
ASK_US = "If you still need this, reply here and a maintainer can reopen it."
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


# How long a verdict nothing came of stands before the item is judged again, at the goal.
UNSETTLED_AFTER = timedelta(days=2)
# How long a pull request's author has to answer before it closes.
ANSWER_TIME = timedelta(days=3)


def unsettled(record: dict) -> bool:
    """Whether a verdict came to nothing: the second agent refused it, or it couldn't be
    carried out. Only a merge that is ready waits on a person instead."""
    ready = record.get("verdict") == "MERGE" and record.get("upheld")
    return not record.get("done") and (bool(record.get("held")) or not ready)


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
    # A KEEP told nobody anything.
    told = record.get("done") and record["verdict"] != "KEEP"
    if not told and not by_todays_rules(record):
        return True
    kind = pressure.kind_of(item)
    stands = pressure.revisit_after(config, goals, kind)
    if unsettled(record):
        stands = min(stands, UNSETTLED_AFTER / pressure.times_goal(goals, kind))
    # Its author was asked. TAKEOVER is what that verdict was called until 2026-12-29.
    if record.get("done") and is_pr(item) and record["verdict"] in ("ASK", "TAKEOVER"):
        stands = min(stands, ANSWER_TIME)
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
    maintainer put on hold. A maintainer's own pull request is theirs to finish."""

    def answered(item: dict) -> bool:
        record = records.get(item["number"]) or {}
        return (
            record.get("verdict") in ("ASK", "MERGE")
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
        and not (is_pr(item) and item.get("author_association") in MAINTAINERS)
        and item["number"] not in held
        and item["number"] not in following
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


def reopened_by(events: list[dict], author: str | None) -> str | None:
    """The person who undid this item's last close, or None. GitHub lets nobody but its
    author and the people who can write here reopen an item, so it is a maintainer."""
    for event in reversed(events):
        if event.get("event") == "closed":
            return None
        actor = event.get("actor")
        if event.get("event") == "reopened" and actor and not is_bot(actor):
            return actor["login"] if actor["login"] != author else None
    return None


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
        "maintainer_reopened": reopened_by(
            pages(f"{ROOT}/issues/{number}/events"),
            (item.get("user") or {}).get("login"),
        ),
        "linked": linked(read, pages, item),
        "triage_next_step": next_step,
        "related": related[:5],
    }
    if is_pr(item):
        evidence["pull"] = pull_evidence(read, pages, number)
    else:
        # An issue's fix PRs decide ASSIGN and superseded closes, and the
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


def source_sha() -> str:
    """The commit this code was downloaded at (a code node unpacks it into
    `fastmcp-<sha>/`), or main when run from a checkout."""
    found = re.search(r"-([0-9a-f]{40})$", Path(__file__).resolve().parents[3].name)
    return found.group(1) if found else "main"


def file_text(read: Read, path: str, ref: str) -> str:
    """A file of the repository at a commit, empty when it isn't there."""
    found = read(f"{ROOT}/contents/{path}?ref={ref}")
    content = found.get("content") if isinstance(found, dict) else None
    return base64.b64decode(content or "").decode("utf-8", "replace")


def policy(read: Read, ref: str) -> dict:
    """The repository's rules, whole: the pass closes and assigns on them, so it stops
    rather than judge with part of them missing."""
    texts = {}
    for name, path in POLICY_FILES.items():
        texts[name] = file_text(read, path, ref)
        if not texts[name]:
            raise RuntimeError(f"Couldn't read {path} at {ref}")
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
                and (config.reopen_pull_requests or not is_pr(item))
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
        if record and unsettled(record):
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


CAME_BACK = "it came back after triage closed it"


def author_hold(read: Read, number: int) -> str | None:
    """Why a pull request's author wants it left alone, when they said so on it."""
    pull = read(f"{ROOT}/pulls/{number}")
    if not isinstance(pull, dict):
        return "the pull request is unreadable"
    hold = hold_reason(pull)
    if hold and hold != "it is a draft":
        return f"the author is holding it back: {hold}"
    return None


def close_refusal(
    read: Read, disposition: Disposition, item: dict, gathered: dict, now: datetime
) -> str | None:
    """Why this upheld CLOSE can't be carried out now, or None when it can."""
    reason = disposition.close_reason
    if why := protected(item):
        return why
    if is_pr(item) and (why := author_hold(read, item["number"])):
        return why
    if reason in JUDGMENT_CLOSES:
        return CAME_BACK if gathered.get("came_back") else None
    canonical = read(f"{ROOT}/issues/{disposition.canonical}")
    if not isinstance(canonical, dict):
        return "the canonical item is unreadable"
    merged = bool((canonical.get("pull_request") or {}).get("merged_at"))
    if reason == "already_fixed":
        return None if merged else "the fix it names hasn't merged"
    if merged:
        return None
    if canonical.get("state") == "open":
        # A pull request can give way to a better one, but an issue stays until its
        # fix lands.
        if is_pr(canonical) and not is_pr(item):
            return "the pull request it names hasn't merged"
        return None
    if canonical.get("state_reason") == "completed" and not is_pr(canonical):
        return None
    return "the canonical item was closed without landing"


def unread(
    read: Read, disposition: Disposition, gathered: dict, main_sha: str
) -> str | None:
    """Why a recommendation doesn't rest on the repository's code, or None. Each line it
    quotes has to be there, on main or on the pull request."""
    asks_for_change = disposition.verdict == "ASK" and gathered["kind"] == "pr"
    if disposition.verdict not in SHAPES_CODE and not asks_for_change:
        return None
    if not disposition.code:
        return "it says what to change without naming any code"
    # An ASSIGN is on the issue, and what it quotes can be in the fix it reopens.
    fix = (gathered.get("fix_pulls") or {}).get(str(disposition.pr))
    heads = [
        main_sha,
        *((pull or {}).get("head_sha") for pull in (gathered.get("pull"), fix)),
    ]
    for place in disposition.code:
        line = " ".join(place.line.split())
        if ".." in place.path or not any(
            line in " ".join(file_text(read, place.path, ref).split())
            for ref in heads
            if ref
        ):
            return f"the line it quotes isn't in {place.path}"
    return None


WITHIN_GOAL = "no more is open than the goal allows"
REOPENING_OFF = "reopening pull requests is switched off"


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


@dataclass
class Step:
    """One upheld verdict on its way to being carried out."""

    read: Read
    disposition: Disposition
    # The item as it is on GitHub now, and what the agents read about it.
    item: dict
    gathered: dict
    now: datetime
    # `triage.live_refusal` against the pull request the agents read.
    assign_refusal: Callable[[Disposition, dict, int], str | None]
    # How many assignments each author already gets in this run.
    assigned: dict[str, int]


# What to do about an item, or why nothing can be done now. The first is a key of WRITES.
Planned = tuple[str | None, str | None]


def merge(step: Step) -> Planned:
    """The maintainer merges it: the morning digest asks (`asks`)."""
    return None, None


def close(step: Step) -> Planned:
    disposition = step.disposition
    why = close_refusal(step.read, disposition, step.item, step.gathered, step.now)
    return (None, why) if why else ("close", None)


def assign(step: Step) -> Planned:
    login = str(step.disposition.assignee).lower()
    why = assign_protected(step.item) or step.assign_refusal(
        step.disposition, step.gathered, step.assigned.get(login, 0)
    )
    if why:
        return None, why
    step.assigned[login] = step.assigned.get(login, 0) + 1
    return "assign", None


def ask(step: Step) -> Planned:
    if is_pr(step.item):
        return ask_author(step)
    why = ask_refusal(step.read, step.item)
    return (None, why) if why else ("ask", None)


def keep(step: Step) -> Planned:
    """Leaving an item open is only an answer when nothing about it is unfinished."""
    if why := step.gathered.get("not_ready"):
        return None, why
    return "keep", None


# What triage does about each verdict.
ACTIONS: dict[str, Callable[[Step], Planned]] = {
    "MERGE": merge,
    "CLOSE": close,
    "ASSIGN": assign,
    "ASK": ask,
    "KEEP": keep,
}
if set(ACTIONS) != set(get_args(Verdict)):
    raise TypeError("Every verdict needs an action, and every action a verdict")
# The verdicts that say something in public.
SAYS = frozenset({"CLOSE", "ASSIGN", "ASK"})


def reworded(disposition: Disposition, wording: Wording | None) -> Disposition:
    """The decision with the public text its challenger wrote again."""
    texts = {k: v for k, v in (wording.model_dump() if wording else {}).items() if v}
    case = disposition.case
    if case:
        changed = {k: v for k, v in texts.items() if k in Case.model_fields}
        case = case.model_copy(update=changed)
    own = {k: v for k, v in texts.items() if getattr(disposition, k, None)}
    return disposition.model_copy(update={**own, "case": case})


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
        number = disposition.number
        challenge = upheld.get(number)
        if challenge and challenge.upheld:
            disposition = reworded(disposition, challenge.wording)
        disposition = disposition.model_copy(
            update={"public_note": short_links(disposition.public_note)}
        )
        gathered = evidence.get(number) or {}
        entry = {
            "disposition": disposition,
            "upheld": bool(challenge and challenge.upheld),
            "challenge": challenge.why if challenge else "not challenged",
            "act": None,
            "held": None,
            "item_updated_at": gathered.get("updated_at"),
            "came_back": gathered.get("came_back"),
            "head_sha": (gathered.get("pull") or {}).get("head_sha"),
            "proof": None,
        }
        plans.append(entry)
        if not gathered:
            entry["held"] = "the item wasn't in the gathered batch"
            continue
        if gathered.get("state") == "closed":
            # Triage closed it and someone replied: anything but an agreed close
            # brings it back.
            agreed = disposition.verdict == "CLOSE" and entry["upheld"]
            entry["act"] = "stay_closed" if agreed else "reopen"
            if agreed:
                entry["came_back"] = None
            continue
        if not entry["upheld"]:
            entry["held"] = "the challenger didn't uphold it"
            continue
        if disposition.verdict == "MERGE":
            shown = (proofs or {}).get(str(number)) or {"ok": True, "why": None}
            entry["held"] = gathered.get("not_ready") or (
                None if shown["ok"] else shown["why"]
            )
            entry["proof"] = shown["why"] if shown["ok"] else None
            if entry["held"]:
                continue
        if disposition.verdict in SAYS and not note_ok(disposition.public_note):
            entry["held"] = "the public note is empty, too long or not plain"
            continue
        kind = gathered["kind"]
        if disposition.close_reason == "not_now" and room[kind] <= 0:
            entry["held"] = WITHIN_GOAL
            continue
        try:
            item = read(f"{ROOT}/issues/{number}")
            if not isinstance(item, dict) or item.get("state") != "open":
                entry["held"] = "the item is closed or unreadable"
            elif item.get("updated_at") != gathered.get("updated_at"):
                entry["held"] = "the item changed since the evidence was gathered"
            elif number in held:
                entry["held"] = "someone else claimed it"
            elif why := unread(read, disposition, gathered, context["main_sha"]):
                entry["held"] = why
            else:
                step = Step(
                    read, disposition, item, gathered, now, assign_refusal, assigned
                )
                entry["act"], entry["held"] = ACTIONS[disposition.verdict](step)
        except (RuntimeError, ValueError, OSError, KeyError, TypeError) as error:
            entry["held"] = f"a lookup failed ({type(error).__name__})"
        if entry["held"] == NO_ANSWER:
            entry.update(act="close", held=None)
            entry["disposition"] = disposition.model_copy(update=UNANSWERED)
        if entry["act"] == "close":
            room[kind] -= 1
    return plans


# The person already has this on GitHub, so the verdict counts as carried out.
ALREADY_ASKED = "it was already asked"
# Their time is up, so the pull request closes. That holds for one that came back after
# an earlier close too: nothing is judged here, and a reply reopens it.
NO_ANSWER = "its author didn't answer"
UNANSWERED = {
    "verdict": "CLOSE",
    "close_reason": "not_planned",
    "public_note": "Closing this, since the question here has had no answer for three days.",
}


def author_mark(number: int, pull: dict) -> str:
    """Hidden in the question, so the author hears it once about each commit."""
    return f"<!-- fastmcp-triage-takeover pr:{number} head:{pull['head_sha']} -->"


def asked_author(comments: list[dict], mark: str, author: int) -> datetime | None:
    """When triage asked a pull request's author about this commit, unless they have
    said something since."""

    def at(row: dict) -> str:
        return row.get("created_at") or row.get("submitted_at") or ""

    asked = None
    for comment in sorted(comments, key=at):
        user = comment.get("user") or {}
        if user.get("id") == author:
            asked = None
        elif is_bot(user) and mark in (comment.get("body") or ""):
            asked = parse_time(at(comment))
    return asked


def ask_author(step: Step) -> Planned:
    """Ask a pull request's author to finish it, or close it when they never answered."""
    item, number = step.item, step.item["number"]
    if why := protected(item) or author_hold(step.read, number):
        return None, why
    said: list[dict] = []
    # An author can answer in the conversation, on a review's lines or with a review.
    for path in (
        f"issues/{number}/comments",
        f"pulls/{number}/comments",
        f"pulls/{number}/reviews",
    ):
        rows = step.read(f"{ROOT}/{path}?per_page=100")
        if not isinstance(rows, list) or len(rows) >= 100:
            return None, "the pull request's comments are unreadable"
        said += rows
    mark = author_mark(number, step.gathered["pull"])
    if asked := asked_author(said, mark, item["user"]["id"]):
        time_is_up = step.now - asked >= ANSWER_TIME
        return None, NO_ANSWER if time_is_up else ALREADY_ASKED
    return "ask_author", None


def question_to_author(
    disposition: Disposition, login: str, mark: str, *, reopening: bool = True
) -> str:
    later = (
        "a later reply opens it again" if reopening else "a maintainer can reopen it"
    )
    return (
        f"@{login} This is worth landing and still needs a change.\n\n"
        f"{disposition.public_note.strip()}\n\n"
        f"Push it here, or reply if you need longer. Without an answer in three days "
        f"this closes, and {later}.\n\n{mark}"
    )


def ask_refusal(read: Read, item: dict) -> str | None:
    """Why the reporter can't be asked now, or None. Asking starts a closing clock."""
    if why := protected(item):
        return why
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
    *,
    reopening: bool = True,
) -> Callable[[Disposition, dict, int], str | None]:
    """`triage.live_refusal`, against the PR head the agents read.

    `pending` counts assignments to the same author this run already accepted.
    """

    def check(disposition: Disposition, evidence: dict, pending: int) -> str | None:
        if not reopening:
            return REOPENING_OFF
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
    *,
    reopening: bool = True,
) -> bool:
    """Carry out one checked write and read it back. `rerun` runs the issue-link
    gate's failed checks on a head again; `reopening` is whether a reply reopens a
    pull request."""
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
    if entry["act"] == "keep":
        return True
    if entry["act"] == "ask_author":
        item = read(f"{ROOT}/issues/{number}")
        if not isinstance(item, dict):
            return False
        mark = author_mark(number, {"head_sha": entry["head_sha"]})
        body = question_to_author(
            disposition, item["user"]["login"], mark, reopening=reopening
        )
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
    way_back = WAY_BACK if reopening or kind == "issue" else ASK_US
    note = request(
        f"{ROOT}/issues/{number}/comments",
        {"body": f"{disposition.public_note.strip()}\n\n{way_back}"},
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
    }


def asks(
    records: dict[int, dict],
    open_items: list[dict],
    parked: set[int],
    heads: dict[int, str],
) -> list[dict]:
    """The merges the pass wants a yes or no on, oldest verdict first. `heads` is each open
    pull request's latest commit: a merge is only recommended for the one it judged."""
    following = followed(open_items)
    found = []
    for item in open_items:
        number = item["number"]
        r = records.get(number)
        if (
            r is None
            or r.get("verdict") != "MERGE"
            or not r.get("upheld")
            or r.get("done")
            or r.get("held")
            or number in parked | following
            or r.get("head_sha") != heads.get(number)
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
    """Every current verdict nothing has carried out yet, and what stopped it."""
    lines = ["# Backlog verdicts", ""]
    for verdict in ACTIONS:
        rows = [r for r in records if r.get("verdict") == verdict and not r.get("done")]
        if not rows:
            continue
        lines.append(f"## {verdict} ({len(rows)})")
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
    *,
    reopening: bool = True,
) -> tuple[list[dict], list[dict]]:
    """(disposition records, decision records) after carrying out what may be.

    `over_goal` counts what is open right now. Another run can have closed items since
    this one gathered its batch, so each `not_now` close asks again first.
    """
    records, decisions = [], []
    for entry in plans:
        done = True if entry["held"] == ALREADY_ASKED else None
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
                done = apply(entry, request, read, kind, rerun, reopening=reopening)
                if done and entry["act"] in ("ask", "ask_author", "assign"):
                    # Triage's own comment isn't news about the item.
                    changed = read(f"{ROOT}/issues/{entry['disposition'].number}")
                    if isinstance(changed, dict):
                        entry["item_updated_at"] = changed.get("updated_at")
            except Exception as error:  # noqa: BLE001 - recorded, never fatal
                entry["held"] = f"the write failed ({type(error).__name__})"
                done = False
            # The audit follows closes and assignments.
            if entry["act"] in ("close", "assign"):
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


def dated(step: dict) -> str:
    """What triage found on an issue and when, since it can be long out of date."""
    return f"On {step['at'][:10]}: {step['line']}"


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
        return dated(found[0]) if found else None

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
        if not current.backlog.reopen_pull_requests:
            return REOPENING_OFF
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
        assign_checker(
            read.request,
            standing,
            config.burst,
            now,
            reopening=config.backlog.reopen_pull_requests,
        ),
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
                reopening=config.backlog.reopen_pull_requests,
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
        return dated(data) if isinstance(data, dict) else None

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

"""Publish where fastmcp's open work is stuck, for the live triage floor.

Every open issue and PR goes into exactly one group. Each group says who acts
next and what they need to do, and each item carries how long it has been in
that group. The floor shows the groups as they are, so it can point at the
items that are stuck instead of at an average.

Triage writes three kinds of record, and an item's group comes from the one that
decides it. A fix PR's comes from the fix batch, when the batch judged its latest
commit. Other PRs go by their author, labels and the triage reviewer's latest review. An
issue goes by its triage next-step record (`fastmcp-triage-next-<n>`). Between those, a
verdict the backlog pass settled on wins, because it read the whole item. What the maintainer put on hold waits on nobody. An open issue with
no record and no `needs:triage` label lands in "no next step recorded", which is itself
a problem the floor shows.

Each item also says what it needs, in triage's words: the question and the answer
triage recommends, or the change it settled on (`needs`). Anyone can pick an item up
from that (.agents/skills/triage). An item whose text might touch on security, name
another product or repeat private notes about a person is published without it.

The record also says how much is open against the goals in `.github/goals.json`, which
is what decides how readily triage closes things, and what triage's hourly health check
found wrong (`health`): the kind of problem and the job, workflow or item it is on.

`sections` is the short version: one entry per section of triage, with how much is in
it, what came and left in the last day, and what is late. Their names and which groups
each holds come from `.github/agentic/sections.toml`.

`receipts` says how many items triage handled by its own rules, and which ones it didn't
(triage_receipts.py).

The same run publishes how triage's own jobs are doing (triage_floor_jobs.py).
"""

import argparse
import json
import os
import re
import subprocess
import sys
import tomllib
import urllib.error
import urllib.request
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Any

sys.path.insert(0, str(Path(__file__).parent))

from backlog_status import declared_goals  # noqa: E402
from triage_floor_feed import (  # noqa: E402
    GATE_LABEL,
    ITEM_PLAN,
    NSID,
    PLAN_FILE,
    REPO,
    REPO_KEY,
    gh,
    parse_time,
    plan_edges,
    session,
    snapshot,
    xrpc,
    xrpc_get,
)
from triage_floor_jobs import (  # noqa: E402
    AGENTIC,
    ENTRIES,
    FINISHED,
    JOBS,
    LIMIT,
    jobs_record,
)
from triage_receipts import (  # noqa: E402
    RUN,
    behind,
    failed,
    guide,
    names_rule,
    recent_writes,
    tally,
)

PREFECT_API = (
    "https://api.prefect.cloud/api/accounts/12242a57-9f05-4bf5-8853-9bff595d4bab"
    "/workspaces/b2ae5e38-e3b3-420c-a774-60b1b582b581"  # prefect-technologies/fastmcp-oss
)
MAINTAINERS = {"OWNER", "MEMBER", "COLLABORATOR"}
# each item run costs one more request for its steps
ITEM_RUNS = 60
TRIAGE_REVIEWER = "fastmcp-triage-reviewer[bot]"
REVIEW_MARK = re.compile(r"<!-- fastmcp-triage-review:v1 pr:\d+ head:([a-f0-9]{40}) ")
# The reviewer adds this when a later head has the same changes.
REVIEW_COVERS = re.compile(
    r"<!-- fastmcp-triage-review-covers:v1 head:([a-f0-9]{40}) -->"
)
REVIEW_OUTCOME = re.compile(r'"outcome":\s*"([a-z_]+)"')

# Text that stays out of the public record. It errs toward leaving out: the item is
# published either way, and reads like any other item without text.
KEPT_PRIVATE = re.compile(
    r"(?i)secure|security|vulnerab|exploit|\bGHSA\b|\bCVE\b|disclos|\bprivate(ly)?\b|\bpublicly\b"
    r"|\bleak|horizon|prefect|skeptical|contributor graph|reputation|\bspam"
)
REPO_LINK = re.compile(
    rf"https://github\.com/{REPO}/(?:pull|issues)/(\d+)\b", re.IGNORECASE
)
NEEDS_LENGTH = 1500

# The sections of triage, in order: their names, who acts in each and which groups it holds.
SECTIONS = tomllib.loads((AGENTIC / "sections.toml").read_text())["section"]
SECTION_OF = {group: section for section in SECTIONS for group in section["groups"]}

# id: (what the group holds, what has to happen)
GROUPS = {
    "batch-ready": (
        "fixes proven and ready to merge together",
        "say yes to the batch, or hold one back",
    ),
    "batch-question": (
        "fixes that need a decision before they can merge",
        "answer the question in the batch",
    ),
    "batch-unwanted": (
        "fixes the batch advises against",
        "close the PR, or say it's wanted",
    ),
    "batch-changes": (
        "fixes that need changes first",
        "tell the author what to change, or take it over",
    ),
    "batch-apart": (
        "fixes that pass alone and fail together",
        "read which check failed in the batch before merging any",
    ),
    "batch-unproven": (
        "fixes whose bug our own test couldn't show",
        "read why in the batch, then merge or close",
    ),
    "close": (
        "issues and PRs triage would close",
        "say yes to closing it, or keep it",
    ),
    "merge": (
        "PRs triage would merge",
        "say yes to merging it, or say what's wrong",
    ),
    "takeover": (
        "outside PRs worth landing that their author won't finish",
        "finish the PR here, with credit to its author",
    ),
    "gate-assign": (
        "contributor fixes closed by the issue-link gate",
        "assign the author so the PR reopens, or decline it",
    ),
    "guide": (
        "issues whose contributor fix needs changes first",
        "tell the author what to change",
    ),
    "ask": (
        "issues missing something only their reporter has",
        "ask the reporter for it",
    ),
    "decision": (
        "questions only a maintainer can answer",
        "answer yes or no",
    ),
    "reproduced": (
        "reproduced bugs nobody is fixing",
        "write the fix or ask for one",
    ),
    "pr-clean": (
        "outside PRs the triage reviewer passed",
        "merge or close",
    ),
    "pr-inconclusive": (
        "outside PRs the triage reviewer couldn't settle",
        "read the PR and decide",
    ),
    "pr-answered": (
        "outside PRs where the author answered review",
        "look at the new push or reply",
    ),
    "fix-pr-closed": (
        "issues whose fix PR is closed",
        "reopen the PR, fix it here, or close the issue",
    ),
    "own-prs": (
        "maintainers' own open PRs",
        "finish, merge or close",
    ),
    "own-issues": (
        "maintainers' own open issues",
        "work them or close them",
    ),
    "bot-prs": ("bot PRs", "merge or close"),
    "other": (
        "issues with a next step the floor does not sort",
        "read the issue's next step",
    ),
    "lost": (
        "open issues with no next step recorded",
        "run triage on them or close them",
    ),
    "repair": (
        "triage records the reviewer sent back for repair",
        "triage re-runs them",
    ),
    "not-assessed": (
        "issues triage has not assessed yet",
        "triage assesses them",
    ),
    "pr-unreviewed": (
        "outside PRs with no triage review on their latest commit",
        "the triage reviewer reviews them",
    ),
    "pr-findings": (
        "outside PRs waiting on the author after review",
        "the author pushes a fix or replies",
    ),
    "assigned": (
        "issues assigned to a contributor",
        "the contributor opens or finishes a PR; one quiet for two days is asked, "
        "and unassigned three days later",
    ),
    "asked": (
        "issues only their reporter can move",
        "the reporter answers; the issue closes after seven days without a reply",
    ),
    "guided": (
        "issues whose contributor was told what to change",
        "the contributor pushes the change and comments on the issue",
    ),
    "drafts": (
        "outside draft PRs",
        "the author marks them ready; triage closes a draft after 14 quiet days",
    ),
    "gated": (
        "PRs missing an issue link",
        "the author links an issue",
    ),
    "on-hold": (
        "issues and PRs a maintainer put on hold",
        "nothing until the hold is lifted",
    ),
    "waiting": (
        "issues waiting on a reporter, an author or a dependency",
        "nothing until what they wait for arrives",
    ),
    "has-pr": (
        "issues with an open fix PR",
        "they close when their PR lands",
    ),
    "bot-issues": (
        "issues a bot opened and keeps up to date",
        "nothing; the bot updates them",
    ),
}


def issue_group(line: str, open_prs: set[int]) -> str:
    """The group for an issue from its next-step line."""
    if "is gate-closed: assign" in line:
        return "gate-assign"
    if line.startswith("Reviewer found the triage record needs repair"):
        return "repair"
    if line.startswith("Reviewer recommends a fix, but reproduction"):
        return "decision"
    if line.startswith("Assigned work requires coordination"):
        return "assigned"
    if line.startswith("reproduced:"):
        return "reproduced"
    if re.match(r"(Should|Will you|close\?)", line):
        return "decision"
    if line == "review the linked contribution":
        # an issue with an open PR that closes it was grouped before this
        return "fix-pr-closed"
    if line.startswith("review PR") or (
        line.startswith("For issue #") and " PR #" in line
    ):
        refs = {int(m) for m in re.findall(r"#(\d+)", line)}
        return "has-pr" if refs & open_prs else "fix-pr-closed"
    return "other"


def triage_review(reviews: list[dict], head: str) -> str | None:
    """Outcome of the triage reviewer's latest review of this head, if any."""
    for review in reversed(reviews):
        if (review.get("user") or {}).get("login") != TRIAGE_REVIEWER:
            continue
        body = review.get("body") or ""
        mark = REVIEW_MARK.search(body)
        covers = REVIEW_COVERS.search(body)
        if not mark or head not in {mark.group(1), covers and covers.group(1)}:
            continue
        outcome = REVIEW_OUTCOME.search(body)
        return outcome.group(1) if outcome else "findings"
    return None


# The fix batch's verdict on a PR, by the status in its item record.
BATCH_GROUPS = {
    "ready": "batch-ready",
    "needs_decision": "batch-question",
    "user_error": "batch-unwanted",
    "not_worth_it": "batch-unwanted",
    "needs_work": "batch-changes",
    "unproven": "batch-unproven",
}
# The backlog pass's verdicts that ask a maintainer something, or wait on nobody.
VERDICT_GROUPS = {
    "DECIDE": "decision",
    "CLOSE": "close",
    "DEFER": "on-hold",
    "TAKEOVER": "takeover",
}
# On an issue the other verdicts say who acts next too. A PR's own state does that better.
ISSUE_VERDICT_GROUPS = {
    **VERDICT_GROUPS,
    "FIX": "reproduced",
    "ASSIGN": "gate-assign",
    "GUIDE": "guide",
    "ASK": "ask",
    "WAIT": "waiting",
}


def needs(
    row: dict, group: str, fix: dict | None = None, verdict: dict | None = None
) -> str | None:
    """What this item needs, in the words of the record that chose its group.

    Only fields the agents are told are public. A disposition's `why` and `challenge`
    are private notes and never leave the record.
    """
    fix, verdict = fix or {}, verdict or {}
    if group.startswith("batch-"):
        judged = fix.get("verdict") or {}
        text = judged.get("question") or fix.get("why")
    elif verdict.get("upheld") and group == (
        "merge"
        if verdict.get("verdict") == "MERGE"
        else ISSUE_VERDICT_GROUPS.get(verdict.get("verdict") or "")
    ):
        text = verdict.get("question") or verdict.get("change")
        if group == "close":
            text = verdict.get("public_note")
    else:
        return None
    text = REPO_LINK.sub(r"#\1", (text or "").strip())
    if not text or KEPT_PRIVATE.search(f"{row.get('t') or ''}\n{text}"):
        return None
    return text if len(text) <= NEEDS_LENGTH else text[: NEEDS_LENGTH - 1] + "…"


def verdict_group(
    verdict: dict | None, groups: dict[str, str] = VERDICT_GROUPS
) -> tuple[str, str | None] | None:
    """The group an upheld backlog verdict puts an item in, if it decides one."""
    if not verdict or not verdict.get("upheld"):
        return None
    if verdict.get("done"):
        # Triage told the author or asked the reporter. Its other finished verdicts are visible on GitHub.
        told = {"GUIDE": "guided", "ASK": "asked"}.get(verdict.get("verdict") or "")
        return (told, verdict.get("at")) if told and "GUIDE" in groups else None
    if verdict.get("close_reason") in ("not_now", "competing"):
        return None  # triage closes these itself or leaves them; it asks nobody
    group = groups.get(verdict.get("verdict") or "")
    return (group, verdict.get("at")) if group else None


def pr_group(
    row: dict,
    detail: dict | None,
    fix: dict | None = None,
    verdict: dict | None = None,
) -> tuple[str, str | None]:
    """The group for an open PR, and when its current wait began if known.

    `fix` is the fix batch's record of it and `verdict` the backlog pass's.
    """
    if GATE_LABEL in row["labels"]:
        return "gated", None
    if row["bot"]:
        return "bot-prs", None
    if fix and detail and fix.get("head_sha") == detail.get("head"):
        # A run that broke says nothing about the PR; the next batch judges it again.
        if not fix.get("broke") and fix.get("status") in BATCH_GROUPS:
            group = BATCH_GROUPS[fix["status"]]
            # Main can have moved under the PR since the batch judged it.
            if fix.get("conflicts") or detail.get("conflicts"):
                group = "batch-changes"
            elif fix.get("fails_together"):
                group = "batch-apart"
            return group, fix.get("at")
    if found := verdict_group(verdict):
        return found
    # A merge needs a clean review of the latest commit, so a new push takes it back.
    latest = detail or {}
    unready = row["draft"] or latest.get("conflicts")
    if not unready and latest.get("review") == "no_findings":
        if found := verdict_group(verdict, {"MERGE": "merge"}):
            return found
    if row["as"] in MAINTAINERS:
        return "own-prs", None
    if row["draft"]:
        return "drafts", None
    if not detail:
        return "pr-unreviewed", None
    outcome = detail.get("review")
    if outcome is None:
        return "pr-unreviewed", detail.get("pushed")
    if outcome == "no_findings":
        return "pr-clean", detail.get("reviewed")
    if outcome == "inconclusive":
        return "pr-inconclusive", detail.get("reviewed")
    # findings: the author's move until they reply or push
    replied = detail.get("author_last")
    if replied and replied > (detail.get("reviewed") or ""):
        return "pr-answered", replied
    return "pr-findings", detail.get("reviewed")


def pr_detail(number: int, author: str) -> dict:
    pull = gh(f"repos/{REPO}/pulls/{number}")
    head = pull["head"]["sha"]
    reviews = gh(f"repos/{REPO}/pulls/{number}/reviews?per_page=100", paginate=True)
    # the author answers with a push, a conversation comment, an inline reply
    # on a review thread, or a review of their own
    comments = gh(f"repos/{REPO}/issues/{number}/comments?per_page=100", paginate=True)
    comments += gh(f"repos/{REPO}/pulls/{number}/comments?per_page=100", paginate=True)
    commit = gh(f"repos/{REPO}/commits/{head}")
    pushed = commit["commit"]["committer"]["date"]
    reviewed = next(
        (
            r["submitted_at"]
            for r in reversed(reviews)
            if (r.get("user") or {}).get("login") == TRIAGE_REVIEWER
        ),
        None,
    )
    author_last = max(
        [
            c["created_at"]
            for c in comments
            if (c.get("user") or {}).get("login") == author
        ]
        + [
            r["submitted_at"]
            for r in reviews
            if (r.get("user") or {}).get("login") == author and r.get("submitted_at")
        ]
        + [pushed]
    )
    return {
        "head": head,
        # null while GitHub works it out, which isn't a conflict
        "conflicts": pull.get("mergeable") is False,
        "review": triage_review(reviews, head),
        "reviewed": reviewed,
        "pushed": pushed,
        "author_last": author_last,
    }


def prefect(path: str, body: dict | None = None) -> Any:
    """POST `body` to the Prefect API, or GET when there is none."""
    request = urllib.request.Request(
        f"{PREFECT_API}/{path}",
        data=None if body is None else json.dumps(body).encode(),
        headers={
            "Content-Type": "application/json",
            "Authorization": f"Bearer {os.environ.get('PREFECT_API_KEY', '')}",
        },
        method="GET" if body is None else "POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=60) as response:
            return json.loads(response.read())
    except urllib.error.HTTPError as exc:
        raise RuntimeError(f"Prefect {path} failed with HTTP {exc.code}") from None


def records(kind: str) -> dict[int, dict]:
    """The latest record of one type for every item: {number: data}."""
    out: dict[int, dict] = {}
    offset = 0
    while True:
        page = prefect(
            "artifacts/latest/filter",
            {
                "artifacts": {"type": {"any_": [kind]}},
                "limit": 200,
                "offset": offset,
            },
        )
        for artifact in page:
            number = artifact["key"].rsplit("-", 1)[-1]
            data = artifact.get("data")
            if number.isdigit() and isinstance(data, dict):
                out[int(number)] = data
        if len(page) < 200:
            return out
        offset += 200


def written_since(kind: str, since: datetime) -> dict[int, list[dict]]:
    """Every record of one type written since then: {number: [data, ...]}."""
    out: dict[int, list[dict]] = {}
    for offset in range(0, 10_000, 200):
        page = prefect(
            "artifacts/filter",
            {
                "artifacts": {"type": {"any_": [kind]}},
                "sort": "CREATED_DESC",
                "limit": 200,
                "offset": offset,
            },
        )
        for artifact in page:
            if parse_time(artifact["created"]) < since:
                return out
            number = (artifact.get("key") or "").rsplit("-", 1)[-1]
            if number.isdigit() and isinstance(artifact.get("data"), dict):
                out.setdefault(int(number), []).append(artifact["data"])
        if len(page) < 200:
            break
    return out


def pressure(rows: list[dict], goals: dict) -> dict:
    """How many issues and PRs are open, against how many are okay."""
    prs = sum(bool(row["pr"]) for row in rows)
    return {
        "issues": {"open": len(rows) - prs, "goal": goals["issues"]["goal"]},
        "prs": {"open": prs, "goal": goals["prs"]["goal"]},
    }


def departures(record: dict, previous: dict | None, now: datetime) -> list[dict]:
    """The items that left a section in the last day, and the group they were in."""
    here = {i["n"]: SECTION_OF[g["id"]] for g in record["groups"] for i in g["items"]}
    gone = [
        {"n": item["n"], "group": group["id"], "at": record["updatedAt"]}
        for group in (previous or {}).get("groups", [])
        for item in group["items"]
        if here.get(item["n"]) is not SECTION_OF.get(group["id"])
    ]
    recent = now - timedelta(days=1)
    kept = [
        left
        for left in (previous or {}).get("left", [])
        if parse_time(left["at"]) > recent
    ]
    return kept + gone


def sections(record: dict, now: datetime) -> list[dict]:
    """How each section is doing: what is in it, what moved in the last day, what is
    past its limit and which of its jobs the health check found a problem with."""
    day = now - timedelta(days=1)
    # The health check names a GitHub Action by its file.
    job_at = {job.get("workflow", name): name for name, job in ENTRIES.items()}
    found = [p["on"] for p in record.get("health", {}).get("problems", []) if "on" in p]
    broken = {job_at.get(on, on) for on in found}
    # A problem with no job of its own, such as a setting, goes with the health check.
    general = broken - ENTRIES.keys()
    out = []
    for section in SECTIONS:
        entry = {key: section[key] for key in ("id", "name", "what", "acts", "groups")}
        shown = ("flow", "workflow", "starts", "does")
        entry["jobs"] = [
            {"id": job}
            | {key: ENTRIES[job][key] for key in shown if key in ENTRIES[job]}
            for job in section["jobs"]
        ]
        mine = broken.intersection(section["jobs"])
        entry["problems"] = sorted(
            mine | (general if "health" in section["jobs"] else set())
        )
        if section["groups"]:
            since = sorted(
                item["since"]
                for group in record["groups"]
                if group["id"] in section["groups"]
                for item in group["items"]
            )
            entry["open"] = len(since)
            entry["cameToday"] = sum(parse_time(at) > day for at in since)
            entry["leftToday"] = sum(
                left["group"] in section["groups"] for left in record["left"]
            )
            if since:
                entry["oldest"] = since[0]
            if limit := section.get("limit"):
                late = now - timedelta(hours=limit)
                entry["limitHours"] = limit
                entry["late"] = sum(parse_time(at) < late for at in since)
        out.append(entry)
    return out


def receipts(
    record: dict,
    rows: list[dict],
    verdicts: dict[int, dict],
    writes: dict[int, datetime],
    written: dict[int, list[dict]],
    now: datetime,
) -> dict:
    """Every open item, and every one triage closed today, against the receipt checks."""
    rules = guide()
    origins = {n: behind(written.get(n, []), wrote) for n, wrote in writes.items()}
    open_rows = {row["n"]: row for row in rows}
    failures: dict[int, list[str]] = {}
    for group in record["groups"]:
        section = SECTION_OF[group["id"]]
        limit = timedelta(hours=section.get("limit", 0))
        for item in group["items"]:
            n = item["n"]
            failures[n] = failed(
                open_rows[n],
                verdicts.get(n),
                rules,
                n not in origins or origins[n] is not None,
                section["acts"] == "triage",
                bool(limit) and parse_time(item["since"]) < now - limit,
                now,
            )
    for n, receipt in origins.items():
        if n not in failures:
            if receipt is None:
                failures[n] = ["agreed"]
            else:
                failures[n] = [] if names_rule(receipt, rules) else ["rule"]
    return tally(failures)


def health(report: dict | None, shown: set[int]) -> dict | None:
    """What the hourly health check found, without its words.

    A problem's text can quote an error, so only its kind goes out, with the job or
    workflow it is on, or the item when the floor shows that item.
    """
    if not report:
        return None
    problems = []
    for problem in report["problems"]:
        kind, on = (problem["key"].split(":") + [""])[:2]
        if on.isdigit():
            if int(on) in shown:
                problems.append({"kind": kind, "n": int(on)})
        else:
            problems.append({"kind": kind, "on": on})
    return {"checkedAt": stamp(report["checked_at"]), "problems": problems}


def health_report() -> dict | None:
    """The health check's latest report."""
    found = prefect(
        "artifacts/latest/filter",
        {"artifacts": {"key": {"any_": ["fastmcp-triage-health"]}}, "limit": 1},
    )
    return found[0]["data"] if found else None


def on_hold() -> set[int]:
    """The PRs the maintainer put on hold (`fastmcp_triage_config.fix_batch.parked`)."""
    value = prefect("variables/name/fastmcp_triage_config")["value"]
    return {int(n) for n in (value.get("fix_batch") or {}).get("parked") or {}}


def finished_runs(flow: str, limit: int) -> list[dict]:
    """A flow's latest finished runs, newest first."""
    return prefect(
        "flow_runs/filter",
        {
            "flows": {"name": {"any_": [flow]}},
            "flow_runs": {
                "state": {"type": {"any_": list(FINISHED)}},
                "start_time": {"is_null_": False},
            },
            "sort": "START_TIME_DESC",
            "limit": limit,
        },
    )


def read_jobs(shown: set[int], now: datetime) -> dict:
    """The jobs record, from each job's runs and the item plan's."""
    runs = {job: finished_runs(flow, LIMIT) for job, (flow, _) in JOBS.items()}
    items = finished_runs(ITEM_PLAN, ITEM_RUNS)
    edges = plan_edges(json.loads(Path(PLAN_FILE).read_text())["plan"])
    plans = [prefect(f"flow_runs/{run['id']}/execution-plan") for run in items]
    return jobs_record(runs, list(zip(items, plans, strict=True)), edges, shown, now)


def maintainer_logins(open_items: list[dict]) -> set[str]:
    """Which of the open issues' assignees can write to the repo.

    A login whose permission can't be read counts as a maintainer, so an
    unknown never moves an issue off the maintainer's list.
    """
    logins = {login for row in open_items if not row["pr"] for login in row["asg"]}
    out = set()
    for login in sorted(logins):
        try:
            permission = gh(f"repos/{REPO}/collaborators/{login}/permission")
        except subprocess.CalledProcessError:
            out.add(login)
            continue
        if permission.get("permission") in {"admin", "maintain", "write"}:
            out.add(login)
    return out


def classify(
    open_items: list[dict],
    steps: dict[int, dict],
    details: dict[int, dict],
    maintainers: set[str] = frozenset(),
    fixes: dict[int, dict] | None = None,
    verdicts: dict[int, dict] | None = None,
    held: set[int] = frozenset(),
) -> dict[int, tuple[str, str | None]]:
    """{number: (group, wait start or None)} for every open item.

    What is true on GitHub right now wins over an issue's next-step record,
    which can be days old: an issue with an open PR that closes it follows
    that PR, and an issue assigned to someone other than a maintainer waits
    on them, whatever the record last said. `maintainers` holds the logins
    that can write to the repo (see `maintainer_logins`), `fixes` the fix batch's
    records, `verdicts` the backlog pass's and `held` the PRs on hold.
    """
    fixes, verdicts = fixes or {}, verdicts or {}
    open_prs = {row["n"] for row in open_items if row["pr"]}
    linked = {n for row in open_items if row["pr"] for n in row.get("links", ())}
    maintainers = set(maintainers) | {
        row["a"] for row in open_items if row["as"] in MAINTAINERS
    }
    out: dict[int, tuple[str, str | None]] = {}
    for row in open_items:
        n = row["n"]
        if n in held:
            out[n] = ("on-hold", None)
        elif row["pr"]:
            out[n] = pr_group(row, details.get(n), fixes.get(n), verdicts.get(n))
        elif row["bot"]:
            out[n] = ("bot-issues", None)
        elif n in linked:
            out[n] = ("has-pr", None)
        elif set(row.get("asg", ())) - maintainers:
            out[n] = ("assigned", None)
        elif found := verdict_group(verdicts.get(n), ISSUE_VERDICT_GROUPS):
            out[n] = found
        elif (steps.get(n) or {}).get("line"):
            out[n] = (issue_group(steps[n]["line"], open_prs), steps[n].get("at"))
        elif "needs:triage" in row["labels"]:
            out[n] = ("not-assessed", None)
        elif row["as"] in MAINTAINERS:
            out[n] = ("own-issues", None)
        else:
            out[n] = ("lost", None)
    return out


def stamp(value: str | None) -> str | None:
    if not value:
        return None
    return parse_time(value).astimezone(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


def queue_record(
    open_items: list[dict],
    groups: dict[int, tuple[str, str | None]],
    previous: dict | None,
    now: datetime,
    fixes: dict[int, dict] | None = None,
    verdicts: dict[int, dict] | None = None,
) -> dict:
    """The published record. An item keeps its `since` while its section holds."""
    fixes, verdicts = fixes or {}, verdicts or {}
    before: dict[int, tuple[str, str]] = {}
    for group in (previous or {}).get("groups", []):
        for item in group.get("items", []):
            before[item["n"]] = (group["id"], item["since"])
    rows = {row["n"]: row for row in open_items}
    by_group: dict[str, list[dict]] = {gid: [] for gid in GROUPS}
    for n, (gid, start) in groups.items():
        row = rows[n]
        kept = before.get(n)
        if kept and SECTION_OF.get(kept[0]) is SECTION_OF[gid]:
            since = kept[1]
        else:
            since = stamp(start) or stamp(row["updated"]) or stamp(row["created"])
            # a wait can't start before the item existed
            since = max(since, stamp(row["created"]))  # type: ignore[type-var]
        item = {"n": n, "since": since}
        if text := needs(row, gid, fixes.get(n), verdicts.get(n)):
            item["needs"] = text
        by_group[gid].append(item)
    out = []
    for gid, items in by_group.items():
        if not items:
            continue
        items.sort(key=lambda i: i["since"])
        label, action = GROUPS[gid]
        out.append(
            {
                "id": gid,
                "owner": SECTION_OF[gid]["acts"],
                "label": label,
                "action": action,
                "items": items,
            }
        )

    def weight(group: dict) -> float:
        # days waiting, summed over the group's items with each item capped at
        # 30 days, so a big group of recent items can outrank a few ancient ones
        if group["owner"] == "follows":
            return -1
        return sum(
            min(30.0, (now - parse_time(i["since"])).total_seconds() / 86400)
            for i in group["items"]
        )

    out.sort(key=weight, reverse=True)
    return {
        "$type": f"{NSID}.queue",
        "repo": REPO,
        "open": len(open_items),
        "groups": out,
        "updatedAt": now.strftime("%Y-%m-%dT%H:%M:%S.000Z"),
    }


def put_record(pds: str, did: str, token: str, record: dict, current: dict | None):
    body = {
        "repo": did,
        "collection": record["$type"],
        "rkey": REPO_KEY,
        "record": record,
        "validate": False,
    }
    if current:
        body["swapRecord"] = current["cid"]
    xrpc(pds, "com.atproto.repo.putRecord", body, token)


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--session-file")
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--did", help="read the previous record from this repo")
    args = parser.parse_args()
    now = datetime.now(UTC)
    snap = snapshot(now)
    open_items = [row for row in snap["open"] if "security" not in row["labels"]]
    steps = records("fastmcp-triage-next")
    fixes = records("fastmcp-fix-batch-item")
    verdicts = records("fastmcp-triage-disposition")
    details = {
        row["n"]: pr_detail(row["n"], row["a"])
        for row in open_items
        if row["pr"]
        and not row["bot"]
        and not row["draft"]
        and (
            row["as"] not in MAINTAINERS
            or row["n"] in fixes
            or verdicts.get(row["n"], {}).get("verdict") == "MERGE"
        )
        and GATE_LABEL not in row["labels"]
    }
    groups = classify(
        open_items,
        steps,
        details,
        maintainer_logins(open_items),
        fixes,
        verdicts,
        on_hold(),
    )
    pds = os.environ.get("ATPROTO_PDS", "")
    did = args.did
    token = None
    if not args.dry_run:
        did, token = session(pds, args.session_file, now)
    current = (
        xrpc_get(
            pds,
            "com.atproto.repo.getRecord",
            {"repo": did, "collection": f"{NSID}.queue", "rkey": REPO_KEY},
        )
        if pds and did
        else None
    )
    previous = (current or {}).get("value")
    shown = {row["n"] for row in open_items}
    record = {
        **queue_record(open_items, groups, previous, now, fixes, verdicts),
        "pressure": pressure(snap["open"], declared_goals()),
        # Open items the record leaves out, so the sections and this add up to what is open.
        "unplaced": len(snap["open"]) - len(open_items),
    }
    if checked := health(health_report(), shown):
        record["health"] = checked
    record["left"] = departures(record, previous, now)
    record["sections"] = sections(record, now)
    writes = recent_writes(now)
    # A write from early in the day can come from a receipt just before it.
    written = written_since("fastmcp-triage-disposition", now - timedelta(days=1) - RUN)
    record["receipts"] = receipts(record, open_items, verdicts, writes, written, now)
    if args.dry_run:
        print(json.dumps({"queue": record, "jobs": read_jobs(shown, now)}, indent=2))
        return 0
    if not did or not token:
        raise RuntimeError("no atproto session")
    put_record(pds, did, token, record, current)
    print(
        "published queue: "
        + ", ".join(f"{g['id']} {len(g['items'])}" for g in record["groups"])
    )
    # last, so a problem reading the runs never holds back the queue
    put_record(pds, did, token, read_jobs(shown, now), None)
    print("published jobs")
    return 0


if __name__ == "__main__":
    sys.exit(main())

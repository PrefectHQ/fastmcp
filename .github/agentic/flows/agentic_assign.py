"""Assign an outside contributor whose gate-closed PR triage found worth reviewing.

The issue-link gate closes an outside PR until its author is assigned to the issue
it fixes. Triage reproduces the issue, reviews that PR, and when the reviewer finds
it a sound, scoped fix from someone acting in good faith, it proposes assigning the
author (`assign_issue`). This module carries that proposal out instead of leaving
it in a maintainer's queue: the triage GitHub App assigns the author, and the
gate's own `issues.assigned` path reopens the PR for normal review. Assignment is a
commitment to review, never a merge.

GitHub won't assign someone who never commented on the issue, and drops the
assignee without an error. Then the App does what a maintainer does by hand: it
labels the PR `bypass-issue-check` (the gate's own sticky override), clears the
gate's label, and reopens the PR.

Only the reviewer's own proposal counts, and only when every check it names passed
and these hold on GitHub right now:

- the issue is open, a person opened it, and nobody is assigned;
- the PR is closed by the gate (not merged), its author is the proposed assignee,
  its head is the commit the reviewer read, it says it fixes the issue, and the
  author isn't holding it back;
- the PR changes nothing under `.github/`;
- no maintainer has answered on the PR since the gate closed it (usually a decline);
- the contributor graph neither denounces the author nor is skeptical of them;
- unless the graph vouches for the author: their account is at least
  `MIN_ACCOUNT_DAYS` old, they aren't in a burst of new issues and PRs, and they
  don't already hold `MAX_OPEN_ASSIGNMENTS` open assignments.

Every assignment made is recorded as a `fastmcp-triage-decision` artifact with its
evidence, and the daily audit judges each one and follows its outcome (merged,
abandoned, reverted, or unassigned by a person) so a maintainer can review them.

Anything else stays a next step for a maintainer, as before. Writes follow
`fastmcp_triage_config.github_writes` under the `assign` feature, so assignment can
be turned off or dry-run without a deploy.
"""

from __future__ import annotations

from collections.abc import Callable
from datetime import datetime

from flows.agentic_burst import BurstConfig, burst
from flows.agentic_digest import maintainer_answered
from flows.agentic_intake import directly_addresses, hold_reason
from flows.agentic_labels import labels_of, writable
from flows.agentic_outcome import GATE_LABEL

BYPASS_LABEL = "bypass-issue-check"

REPOSITORY = "PrefectHQ/fastmcp"
# Checks a reviewer must have passed, by name, before its proposal is carried out.
REQUIRED_CHECKS = frozenset(
    {"scope_contract", "prior_discussion", "public_history", "bot_feedback"}
)
MAX_OPEN_ASSIGNMENTS = 3
# An account younger than this is held for a person unless the graph vouches for it:
# fresh accounts are the cheapest way to farm assignments.
MIN_ACCOUNT_DAYS = 30
DECISION_TYPE = "fastmcp-triage-decision"
# Bounds one run's writes, whatever the review returned.
MAX_PER_RUN = 3

Read = Callable[[str], object]
Standing = Callable[[str], str]


def proposals(review: dict) -> list[dict]:
    """The reviewer's assignment proposals for issues filed under existing_review."""
    found = []
    for item in (review.get("bins") or {}).get("existing_review") or []:
        if not isinstance(item, dict):
            continue
        number = item.get("issue_number")
        verdict = item.get("adversarial_review")
        if not isinstance(number, int) or not isinstance(verdict, dict):
            continue
        if verdict.get("decision") != "review_existing":
            continue
        for recommendation in verdict.get("recommendations") or []:
            if (
                isinstance(recommendation, dict)
                and recommendation.get("action") == "assign_issue"
                and recommendation.get("target_number") == number
                and isinstance(recommendation.get("related_pr"), int)
                and recommendation.get("assignee")
                and recommendation.get("head_sha")
            ):
                found.append(
                    {
                        **recommendation,
                        "review_run_id": item.get("triage_review_run_id"),
                    }
                )
                break
    return found


def checks_passed(recommendation: dict) -> bool:
    evidence = recommendation.get("norm_evidence") or []
    passed = {e.get("check") for e in evidence if e.get("satisfied") is True}
    failed = [e for e in evidence if e.get("satisfied") is not True]
    return not failed and REQUIRED_CHECKS <= passed


def touches_workflows(read: Read, number: int) -> bool:
    """Whether the PR changes anything under .github/; unreadable counts as yes."""
    for page in range(1, 11):
        files = read(
            f"repos/{REPOSITORY}/pulls/{number}/files?per_page=100&page={page}"
        )
        if not isinstance(files, list):
            return True
        # A rename out of .github/ changes it too, so check the old path as well.
        if any(
            str(f.get(key) or "").startswith(".github/")
            for f in files
            for key in ("filename", "previous_filename")
        ):
            return True
        if len(files) < 100:
            return False
    return True


def open_assignments(read: Read, login: str) -> int:
    rows = read(f"repos/{REPOSITORY}/issues?assignee={login}&state=open&per_page=100")
    if not isinstance(rows, list):
        raise ValueError("Unreadable assignments")
    return sum(1 for row in rows if "pull_request" not in row)


def account_days(read: Read, login: str, now: datetime) -> int:
    user = read(f"users/{login}")
    created = user.get("created_at") if isinstance(user, dict) else None
    if not created:
        raise ValueError("Unreadable account")
    return (now - datetime.fromisoformat(created.replace("Z", "+00:00"))).days


def refusal(
    recommendation: dict,
    read: Read,
    standing: Standing,
    burst_limits: BurstConfig,
    now: datetime,
    pending: int = 0,
) -> str | None:
    """Why this proposal can't be carried out now, or None when it can.

    `pending` counts assignments to the same author this run already accepted.
    """
    if not checks_passed(recommendation):
        return "the reviewer's checks didn't all pass"
    return live_refusal(
        read,
        standing,
        burst_limits,
        now,
        number=recommendation["target_number"],
        pr_number=recommendation["related_pr"],
        login=str(recommendation["assignee"]),
        head_sha=recommendation["head_sha"],
        pending=pending,
    )


def live_refusal(
    read: Read,
    standing: Standing,
    burst_limits: BurstConfig,
    now: datetime,
    *,
    number: int,
    pr_number: int,
    login: str,
    head_sha: str,
    pending: int = 0,
) -> str | None:
    """Why assigning `login` to `number` for gate-closed PR `pr_number` can't happen
    now, from GitHub as it is, or None when it can. `head_sha` is the head that was
    reviewed."""
    issue = read(f"repos/{REPOSITORY}/issues/{number}")
    if not isinstance(issue, dict) or not writable(issue):
        return "the issue is closed or unreadable"
    if issue.get("assignees"):
        return "the issue is already assigned"
    pull = read(f"repos/{REPOSITORY}/pulls/{pr_number}")
    if not isinstance(pull, dict):
        return "the PR is unreadable"
    author = pull.get("user") or {}
    if (
        pull.get("state") != "closed"
        or pull.get("merged_at")
        or GATE_LABEL not in labels_of(pull)
    ):
        return "the PR isn't waiting on the gate"
    if (
        author.get("type") != "User"
        or str(author.get("login", "")).lower() != login.lower()
    ):
        return "the proposed assignee didn't write the PR"
    if (pull.get("head") or {}).get("sha") != head_sha:
        return "the PR changed since the review"
    if not directly_addresses(pull.get("body") or "", number):
        return "the PR doesn't say it fixes the issue"
    if hold_reason(pull):
        return "the author is holding the PR back"
    if touches_workflows(read, pr_number):
        return "the PR changes .github/"
    if maintainer_answered(read, pull, {}):
        return "a maintainer answered on the PR"
    known = standing(login)
    if known == "denounced":
        return "the contributor graph denounces the author"
    if known == "skeptical":
        return "the contributor graph is skeptical of the author"
    if known != "vouched":
        if account_days(read, login, now) < MIN_ACCOUNT_DAYS:
            return f"the author's account is under {MIN_ACCOUNT_DAYS} days old"
        if burst(read, login, 10**9, burst_limits, now):
            return "the author is in a burst"
        if open_assignments(read, login) + pending >= MAX_OPEN_ASSIGNMENTS:
            return f"the author already holds {MAX_OPEN_ASSIGNMENTS} open assignments"
    return None


def plan_assignments(
    review: dict,
    read: Read,
    standing: Standing,
    burst_limits: BurstConfig,
    now: datetime,
) -> tuple[list[dict], list[dict]]:
    """(assignments to make, proposals held with the reason), in review order."""
    ready, held = [], []
    accepted: dict[str, int] = {}
    for recommendation in proposals(review):
        entry = {
            "issue_number": recommendation["target_number"],
            "pr_number": recommendation["related_pr"],
            "assignee": str(recommendation["assignee"]),
        }
        evidence = {
            "head_sha": recommendation["head_sha"],
            "review_run_id": recommendation.get("review_run_id"),
            "reason": str(recommendation.get("reason") or "")[:1000],
            "checks": sorted(
                e.get("check")
                for e in recommendation.get("norm_evidence") or []
                if e.get("satisfied") is True
            ),
        }
        if len(ready) >= MAX_PER_RUN:
            held.append({**entry, "reason": "over this run's assignment bound"})
            continue
        try:
            login = str(recommendation["assignee"]).lower()
            why = refusal(
                recommendation,
                read,
                standing,
                burst_limits,
                now,
                accepted.get(login, 0),
            )
        except (RuntimeError, ValueError, OSError, KeyError, TypeError) as error:
            why = f"a lookup failed ({type(error).__name__})"
        if why:
            held.append({**entry, "reason": why})
        else:
            ready.append({**entry, "evidence": evidence})
            accepted[login] = accepted.get(login, 0) + 1
    return ready, held


def apply_assignments(
    assignments: list[dict],
    request: Callable[..., object],
    read: Read,
    rerun: Callable[[str], None] | None = None,
) -> list[dict]:
    """Assign each author, then read the issue back: GitHub drops an assignee it
    won't accept without an error. A dropped one gets the gate's bypass instead."""
    results = []
    for entry in assignments:
        number = entry["issue_number"]
        request(
            f"repos/{REPOSITORY}/issues/{number}/assignees",
            {"assignees": [entry["assignee"]]},
        )
        current = read(f"repos/{REPOSITORY}/issues/{number}")
        logins = (
            {
                str(a.get("login", "")).lower()
                for a in (current or {}).get("assignees") or []
            }
            if isinstance(current, dict)
            else set()
        )
        assigned = entry["assignee"].lower() in logins
        result = {**entry, "assigned": assigned}
        if not assigned:
            result["bypassed"] = bypass(entry["pr_number"], request, read, rerun)
        results.append(result)
    return results


def bypass(
    pr: int,
    request: Callable[..., object],
    read: Read,
    rerun: Callable[[str], None] | None = None,
) -> bool:
    """Reopen a gate-closed PR the way a maintainer would, then read it back.

    The gate skips events from bots and PRs carrying its bypass label, so neither
    the reopen nor its hourly sweep closes the PR again. The gate's label comes off
    only once the PR is open, so a failed reopen leaves the PR as the gate left it
    and the next intake can try again. Then the gate's failed runs on the head are
    re-run, which turns its check green as the gate's own reopen would.
    """
    path = f"repos/{REPOSITORY}/issues/{pr}/labels"
    try:
        request(path, {"labels": [BYPASS_LABEL]})
        request(f"repos/{REPOSITORY}/pulls/{pr}", {"state": "open"}, method="PATCH")
    except Exception:  # noqa: BLE001 - undone below, read back decides
        pass
    pull = read(f"repos/{REPOSITORY}/pulls/{pr}")
    if not isinstance(pull, dict) or pull.get("state") != "open":
        try:
            request(f"{path}/{BYPASS_LABEL}", method="DELETE")
        except Exception:  # noqa: BLE001 - the PR stays closed either way
            pass
        return False
    try:
        request(f"{path}/{GATE_LABEL}", method="DELETE")
        if rerun is not None and (pull.get("head") or {}).get("sha"):
            rerun(pull["head"]["sha"])
    except Exception:  # noqa: BLE001 - the PR is open; leftovers are cosmetic
        pass
    return BYPASS_LABEL in labels_of(pull)


def failed_gate_runs(read: Read, head_sha: str) -> list[int]:
    """The issue-link gate's failed runs on a head, to re-run after a bypass."""
    found = read(
        f"repos/{REPOSITORY}/actions/workflows/require-issue-link.yml/runs"
        f"?head_sha={head_sha}&per_page=100"
    )
    runs = found.get("workflow_runs") if isinstance(found, dict) else None
    return [
        run["id"]
        for run in runs or []
        if run.get("status") == "completed"
        and run.get("conclusion") in {"failure", "timed_out", "cancelled"}
    ]


def next_step(result: dict) -> str:
    who, pr = result["assignee"], result["pr_number"]
    if result.get("assigned"):
        return f"assigned @{who}, PR #{pr} reopens: review it"
    if result.get("bypassed"):
        return f"reopened PR #{pr} by @{who} (GitHub refused the assignment): review it"
    return f"GitHub didn't take the assignment of @{who}: assign by hand or decline PR #{pr}"


def assignment_summary(made: list[dict], held: list[dict], current_mode: str) -> str:
    lines = [f"# Contributor assignments ({current_mode})", ""]
    for entry in made:
        if current_mode != "on":
            verb = "Would assign"
        else:
            verb = (
                "Assigned"
                if entry.get("assigned")
                else "Reopened the PR of"
                if entry.get("bypassed")
                else "GitHub dropped"
            )
        lines.append(
            f"- {verb} @{entry['assignee']} to #{entry['issue_number']} "
            f"(PR #{entry['pr_number']})"
        )
    for entry in held:
        lines.append(
            f"- Held @{entry['assignee']} on #{entry['issue_number']} "
            f"(PR #{entry['pr_number']}): {entry['reason']}"
        )
    if not made and not held:
        lines.append("Nothing proposed.")
    return "\n".join(lines) + "\n"


def decision_record(result: dict, standing: str, now: datetime) -> dict:
    """What the audit needs to judge one assignment later and follow its outcome."""
    return {
        "action": "assign_issue",
        "at": now.isoformat(),
        "issue_number": result["issue_number"],
        "pr_number": result["pr_number"],
        "assignee": result["assignee"],
        "assigned": bool(result.get("assigned")),
        "bypassed": bool(result.get("bypassed")),
        "standing": standing,
        **(result.get("evidence") or {}),
    }

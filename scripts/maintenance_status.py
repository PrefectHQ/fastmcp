#!/usr/bin/env python
# /// script
# requires-python = ">=3.10"
# dependencies = []
# ///
"""
Public maintenance status for FastMCP.

Writes `status.json` (schema `fastmcp-maintenance/1`), `STATUS.md`, and a
shields.io `badge.json` into the output directory. Automation health comes
from each workflow's own GitHub Actions runs, so every claim links to public
evidence. Only facts are published: the contributor queue is the PRs the
issue-link gate closed in the window that are still closed. Judgments about individual PRs, even as counts,
stay private.

Entries published by other systems are merged in from OPERATOR_STATUS_URL
when it is set, each keeping its own `as_of`.

Requires `gh` authenticated with read access.
"""

import json
import os
import shutil
import subprocess
import sys
import urllib.request
from datetime import UTC, date, datetime, timedelta
from pathlib import Path
from urllib.parse import urlencode

UTC = UTC

REPO = "PrefectHQ/fastmcp"
SCHEMA = "fastmcp-maintenance/1"
WINDOW_DAYS = 7
STATUS_PAGE = f"https://github.com/{REPO}/blob/status/STATUS.md"

# What each GitHub automation does, checked against its workflow's triggers.
AUTOMATIONS = [
    {
        "id": "issue-link-gate",
        "name": "issue-link gate",
        "what": "closes an external PR unless it links an issue its author is assigned to, or one labeled `prs welcome`; assignment reopens it. A failed run is usually a PR it blocked, so this row shows only that the gate is running",
        "cadence": "on each external PR change and issue assignment, plus hourly",
        "workflows": ["require-issue-link.yml"],
        # A failed run is the gate blocking a PR, not the gate breaking.
        "outcomes": ("passed", "blocked"),
    },
    {
        "id": "approve-contributor-ci",
        "name": "contributor CI approval",
        "what": "approves the CI GitHub holds for first-time contributors, unless the PR is a draft or changes anything under .github/",
        "cadence": "every 30 minutes",
        "workflows": ["approve-contributor-ci.yml"],
    },
    {
        "id": "pr-type-label",
        "name": "PR labels and format",
        "what": "gives each PR a bug/enhancement/documentation label for release notes (linked issue, template box, docs-only, title prefix, then one model call) and a language label, and flags one that doesn't follow the PR format",
        "cadence": "on each new, edited or updated PR",
        "workflows": ["label-pr-type.yml"],
    },
    {
        "id": "issue-type-label",
        "name": "issue labels and format",
        "what": "labels an issue opened without a template bug, enhancement or documentation with one model call, adds the language label the form asks for, and flags one that doesn't follow the issue format",
        "cadence": "on each new or edited issue",
        "workflows": ["label-issue-type.yml"],
    },
    {
        "id": "auto-close",
        "name": "unanswered issues",
        "what": "closes issues flagged as duplicates after 3 days without a reply, and issues still missing a reproducible example after 7 days without one from the author; a reply from the author reopens them",
        "cadence": "daily, and on replies to issues it closed",
        "workflows": ["close-unanswered-issues.yml"],
    },
    {
        "id": "maintainer-commands",
        "name": "maintainer commands",
        "what": "hides resolved review threads on a PR; `/tidy` does it on demand",
        "cadence": "on each PR review, and on a maintainer's `/tidy` comment",
        "workflows": ["minimize-resolved-reviews.yml"],
    },
    {
        "id": "upgrade-checks",
        "name": "upgrade checks",
        "what": "runs the test suite against the newest dependency releases and opens an issue when it fails",
        "cadence": "nightly",
        "workflows": ["run-upgrade-checks.yml"],
    },
    {
        "id": "release-publish",
        "name": "release publishing",
        "what": "publishes fastmcp-slim, then fastmcp-tasks, fastmcp-events, fastmcp-remote, and fastmcp to PyPI when a release is cut",
        "cadence": "on each release",
        "workflows": [
            "publish-fastmcp-slim.yml",
            "publish-fastmcp-tasks.yml",
            "publish-fastmcp-events.yml",
            "publish-fastmcp-remote.yml",
            "publish-fastmcp.yml",
        ],
    },
    {
        "id": "docs-deploy",
        "name": "docs deploy",
        "what": "deploys gofastmcp.com when the published docs change",
        "cadence": "on each docs publication",
        "workflows": ["deploy-docs.yml"],
    },
]

JUDGMENT = [
    "whether to assign an external contributor, unless triage already did because its reviewer accepted their gate-closed fix",
    "merging, and marking agent-opened draft PRs ready",
    "changes to documented behavior or compatibility, and any API addition",
    "cutting a release, and its title and notes",
    "classifying and disclosing security reports",
]


def gh_json(*args: str):
    out = subprocess.run(["gh", *args], capture_output=True, text=True, check=True)
    return json.loads(out.stdout)


MAIN_WORKFLOWS = (
    "CI",
    "CodeQL",
    "Downstream smoke",
    "Schema Crash Test",
)


def main_health() -> dict:
    """Report main checks, including GitHub's automatic CodeQL runs."""
    commit = gh_json("api", f"repos/{REPO}/commits/main")
    sha = commit["sha"]
    runs = []
    for event in ("push", "dynamic"):
        runs.extend(
            gh_json(
                "api",
                "-X",
                "GET",
                f"repos/{REPO}/actions/runs",
                "-f",
                "branch=main",
                "-f",
                f"event={event}",
                "-f",
                f"head_sha={sha}",
                "-f",
                "per_page=100",
            )["workflow_runs"]
        )
    checks = []
    for name in MAIN_WORKFLOWS:
        matching = [
            r
            for r in runs
            if (
                r["name"] == name
                or (
                    name == "CodeQL"
                    and r.get("path") == "dynamic/github-code-scanning/codeql"
                )
            )
            and r["head_sha"] == sha
            and r.get("event") in {"push", "dynamic"}
        ]
        run = max(matching, key=lambda r: r["id"]) if matching else None
        if run is None and name in {"Downstream smoke", "Schema Crash Test"}:
            continue
        if run is None:
            state = "unknown"
        elif run["status"] != "completed":
            state = "pending"
        elif run["conclusion"] == "success":
            state = "ok"
        elif run["conclusion"] in {
            "failure",
            "timed_out",
            "startup_failure",
            "action_required",
        }:
            state = "failed"
        else:
            state = "unknown"
        checks.append(
            {"name": name, "state": state, "url": run["html_url"] if run else None}
        )
    return {"sha": sha, "url": commit["html_url"], "checks": checks}


# A skipped, cancelled or approval-pending run says nothing about the workflow.
# GitHub's docs leave out startup_failure as a filter, but the API accepts it.
FINISHED = ("success", "failure", "timed_out", "startup_failure")


def finished_runs(file: str, *options: str) -> list[dict]:
    """A workflow's finished runs, newest first.

    Asks GitHub for each outcome by name: a workflow that skips most of its runs
    can have none that finished among its latest, and GitHub returns at most
    1,000 runs for one query.
    """
    runs = []
    for conclusion in FINISHED:
        out = subprocess.run(
            [
                "gh",
                "api",
                "-X",
                "GET",
                f"repos/{REPO}/actions/workflows/{file}/runs",
                "-f",
                f"status={conclusion}",
                *options,
                "--jq",
                ".workflow_runs[] | {conclusion, created_at}",
            ],
            capture_output=True,
            text=True,
            check=True,
        ).stdout
        runs += [json.loads(line) for line in out.splitlines() if line.strip()]
    return sorted(runs, key=lambda r: r["created_at"], reverse=True)


def one_workflow(file: str, since: date) -> dict:
    """State, last success, and outcome counts for one workflow over the window."""
    enabled = (
        gh_json("api", f"repos/{REPO}/actions/workflows/{file}")["state"] == "active"
    )
    done = finished_runs(
        file, "--paginate", "-f", f"created=>={since.isoformat()}", "-f", "per_page=100"
    )
    ok = [r for r in done if r["conclusion"] == "success"]
    # The current state comes from the latest finished run even when it is
    # older than the window, so a failure doesn't age into "idle".
    latest = finished_runs(file, "-f", "per_page=1")
    last_ok = next((r for r in latest if r["conclusion"] == "success"), None)
    if not enabled:
        state = "off"
    elif not latest:
        state = "idle"
    elif latest[0]["conclusion"] != "success":
        state = "degraded"
    elif not done:
        state = "idle"
    else:
        state = "ok"
    return {
        "state": state,
        "last_ok_day": last_ok["created_at"][:10] if last_ok else None,
        "succeeded": len(ok),
        "failed": len(done) - len(ok),
        "daily": daily_runs(done, since),
    }


def daily_runs(runs: list[dict], since: date) -> list[dict]:
    days = []
    for offset in range((datetime.now(UTC).date() - since).days + 1):
        day = (since + timedelta(days=offset)).isoformat()
        matching = [r for r in runs if r["created_at"][:10] == day]
        days.append(
            {
                "day": day,
                "succeeded": sum(r["conclusion"] == "success" for r in matching),
                "failed": sum(r["conclusion"] != "success" for r in matching),
            }
        )
    return days


def workflow_health(
    files: list[str], since: date, outcomes: tuple[str, str] | None = None
) -> dict:
    """Combine a group's workflows; any failing or disabled member degrades it.

    With `outcomes`, a failed run is a legitimate result (the gate blocking a
    PR), so the workflow is ok whenever it ran, and counts use those names.
    """
    members = [one_workflow(f, since) for f in files]
    if outcomes:
        for m in members:
            if m["state"] == "degraded":
                m["state"] = "ok"
    states = {m["state"] for m in members}
    if states == {"off"}:
        state = "off"
    elif "degraded" in states or "off" in states:
        state = "degraded"
    elif states == {"idle"}:
        state = "idle"
    else:
        state = "ok"
    days = [m["last_ok_day"] for m in members if m["last_ok_day"]]
    daily = {}
    for member in members:
        for bucket in member["daily"]:
            row = daily.setdefault(
                bucket["day"],
                {"day": bucket["day"], "succeeded": 0, "failed": 0, "blocked": 0},
            )
            row["succeeded"] += bucket["succeeded"]
            row["blocked" if outcomes else "failed"] += bucket["failed"]
    return {
        "state": state,
        "last_ok_day": max(days) if days else None,
        "daily": list(daily.values()),
        "counts": {
            (outcomes or ("succeeded", "failed"))[0]: sum(
                m["succeeded"] for m in members
            ),
            (outcomes or ("succeeded", "failed"))[1]: sum(m["failed"] for m in members),
        },
    }


def contributor_queue(since: date) -> dict:
    """PRs the issue-link gate closed in the window and hasn't reopened. Facts only."""
    query = (
        f"repo:{REPO} is:pr is:closed is:unmerged "
        f"label:missing-issue-link closed:>={since.isoformat()}"
    )
    found = gh_json(
        "api",
        "-X",
        "GET",
        "search/issues",
        "-f",
        f"q={query}",
        "-f",
        "sort=created",
        "-f",
        "per_page=10",
    )
    now = datetime.now(UTC)
    return {
        "items": [
            {
                "number": p["number"],
                "title": p["title"],
                "url": p["html_url"],
                "age_days": (now - datetime.fromisoformat(p["created_at"])).days,
            }
            for p in found["items"]
        ],
        "id": "contributor-queue",
        "name": "contributor queue",
        "what": "external PRs the issue-link gate closed that are still closed; one reopens once its author links an issue and is assigned to it",
        "cadence": "twice daily",
        "runs_on": "github-actions",
        "state": "ok",
        "last_ok_day": date.today().isoformat(),
        "evidence_url": f"https://github.com/{REPO}/pulls?"
        + urlencode({"q": query.removeprefix(f"repo:{REPO} ")}),
        "window": f"{WINDOW_DAYS}d",
        "counts": {"closed_by_gate": found["total_count"]},
    }


OPERATOR_STATES = {"ok", "idle", "degraded", "off"}
OPERATOR_RUNS_ON = {"operator-server", "operator-laptop"}
OPERATOR_TEXT = ("id", "name", "what", "cadence", "window")
EVIDENCE_PREFIX = f"https://github.com/{REPO}/"
STALE_AFTER = timedelta(days=2)


def _text(value: object) -> str:
    """One table-safe line: no pipes or line breaks from another publisher."""
    return " ".join(str(value).replace("|", "/").split())[:300]


def _operator_entry(raw: dict, as_of: str, publisher: str, stale: bool) -> dict | None:
    """Keep only the schema's fields from another system's entry."""
    if (
        raw.get("state") not in OPERATOR_STATES
        or raw.get("runs_on") not in OPERATOR_RUNS_ON
    ):
        return None
    entry = {k: _text(raw.get(k, "")) for k in OPERATOR_TEXT}
    evidence = raw.get("evidence_url")
    counts = raw.get("counts") if isinstance(raw.get("counts"), dict) else {}
    entry.update(
        runs_on=raw["runs_on"],
        # A publisher that stopped reporting shows as idle, not ok; laptop-bound
        # work can be legitimately quiet, so it isn't called degraded.
        state="idle" if stale else raw["state"],
        stale=stale,
        last_ok_day=_text(raw["last_ok_day"])[:10] if raw.get("last_ok_day") else None,
        evidence_url=evidence
        if isinstance(evidence, str) and evidence.startswith(EVIDENCE_PREFIX)
        else None,
        counts={
            _text(k): v
            for k, v in counts.items()
            if isinstance(v, int) and not isinstance(v, bool)
        },
        as_of=as_of,
        publisher=publisher,
    )
    return entry


def operator_entries() -> list[dict]:
    """Entries another system publishes about itself, or one marker if it can't be read."""
    url = os.environ.get("OPERATOR_STATUS_URL")
    if not url:
        return []
    try:
        with urllib.request.urlopen(url, timeout=10) as resp:
            doc = json.load(resp)
        if not isinstance(doc, dict) or not isinstance(doc.get("automations"), list):
            raise ValueError("operator status is not a status document")
        if doc.get("schema") != SCHEMA:
            raise ValueError(f"unexpected schema {doc.get('schema')!r}")
        as_of = _text(doc["as_of"])
        publisher = _text(doc["publisher"])
        age = datetime.now(UTC) - datetime.fromisoformat(as_of.replace("Z", "+00:00"))
        stale = age > STALE_AFTER
        entries = [
            _operator_entry(raw, as_of, publisher, stale)
            for raw in doc["automations"]
            if isinstance(raw, dict)
        ]
        return [e for e in entries if e is not None]
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as e:
        print(f"operator status unavailable: {e}", file=sys.stderr)
        return [
            {
                "id": "operator-status",
                "name": "maintainer-run automations",
                "what": "status published by automations that run outside GitHub Actions",
                "cadence": "twice daily",
                "runs_on": "operator-server",
                "state": "degraded",
                "last_ok_day": None,
                "evidence_url": None,
                "window": "now",
                "counts": {},
            }
        ]


def build() -> dict:
    since = datetime.now(UTC).date() - timedelta(days=WINDOW_DAYS - 1)
    automations = []
    for a in AUTOMATIONS:
        try:
            h = workflow_health(a["workflows"], since, a.get("outcomes"))
        except (subprocess.CalledProcessError, ValueError, KeyError) as e:
            print(f"{a['id']}: could not read workflow runs: {e}", file=sys.stderr)
            h = {"state": "degraded", "last_ok_day": None, "counts": {}}
        automations.append(
            {
                "id": a["id"],
                "name": a["name"],
                "what": a["what"],
                "cadence": a["cadence"],
                "runs_on": "github-actions",
                "state": h["state"],
                "last_ok_day": h["last_ok_day"],
                "evidence_url": f"https://github.com/{REPO}/actions/workflows/{a['workflows'][0]}",
                "window": f"{WINDOW_DAYS}d",
                "counts": h["counts"],
                "daily": h.get("daily", []),
            }
        )
    try:
        automations.append(contributor_queue(since))
    except (subprocess.CalledProcessError, ValueError, KeyError) as e:
        print(f"contributor-queue: {e}", file=sys.stderr)
    try:
        main = main_health()
    except (subprocess.CalledProcessError, ValueError, KeyError) as e:
        print(f"main: could not read checks: {e}", file=sys.stderr)
        main = None
    return {
        "schema": SCHEMA,
        "publisher": "fastmcp-actions",
        "as_of": datetime.now(UTC)
        .replace(microsecond=0)
        .isoformat()
        .replace("+00:00", "Z"),
        "automations": automations + operator_entries(),
        "main": main,
        "needs_judgment": JUDGMENT,
        "docs": {
            "maintaining": f"https://github.com/{REPO}/blob/main/docs/development/contributing.mdx#maintenance-and-automation",
            "agents": f"https://github.com/{REPO}/blob/main/AGENTS.md",
        },
    }


def overall(doc: dict) -> str:
    mine = [
        a["state"] for a in doc["automations"] if a.get("runs_on") == "github-actions"
    ]
    return "degraded" if "degraded" in mine else "ok"


def markdown(doc: dict) -> str:
    lines = [
        "# FastMCP maintenance status",
        "",
        f"As of {doc['as_of']}. Generated twice a day by "
        f"[maintenance-status](https://github.com/{REPO}/actions/workflows/maintenance-status.yml); "
        "machine-readable as [status.json](status.json). "
        f"How the project is run: [Development guide]({doc['docs']['maintaining']}).",
        "",
        "| automation | state | last ok | runs on | cadence |",
        "|---|---|---|---|---|",
    ]
    for a in doc["automations"]:
        name = (
            f"[{a['name']}]({a['evidence_url']})"
            if a.get("evidence_url")
            else a["name"]
        )
        state = a["state"] + (" (stale)" if a.get("stale") else "")
        lines.append(
            f"| {name} | {state} | {a.get('last_ok_day') or '—'} | {a['runs_on']} | {a['cadence']} |"
        )
    queue = next(
        (a["counts"] for a in doc["automations"] if a["id"] == "contributor-queue"),
        None,
    )
    lines += [""]
    if queue:
        lines += [
            f"**Contributor queue:** the issue-link gate closed "
            f"{queue['closed_by_gate']} PRs in the last {WINDOW_DAYS} days that are "
            "still closed.",
            "",
        ]
    lines += [
        "**Needs a maintainer's judgment:**",
        "",
        *[f"- {j}" for j in doc["needs_judgment"]],
        "",
        "States: `ok` last run succeeded; `idle` nothing to do in the window; "
        "`degraded` last run failed; `off` disabled.",
    ]
    return "\n".join(lines) + "\n"


def badge(doc: dict) -> dict:
    state = overall(doc)
    return {
        "schemaVersion": 1,
        "label": "maintenance",
        "message": state,
        "color": "brightgreen" if state == "ok" else "orange",
    }


def main() -> None:
    out = Path(sys.argv[1] if len(sys.argv) > 1 else "status-out")
    out.mkdir(parents=True, exist_ok=True)
    doc = build()
    if len(sys.argv) > 2:
        doc["attention"] = json.loads(Path(sys.argv[2]).read_text())
    (out / "status.json").write_text(json.dumps(doc, indent=2) + "\n")
    (out / "STATUS.md").write_text(markdown(doc))
    (out / "badge.json").write_text(json.dumps(badge(doc)) + "\n")
    site = Path(__file__).resolve().parent.parent / "status-site"
    for path in site.iterdir():
        if path.suffix in {".html", ".css", ".js"}:
            shutil.copyfile(path, out / path.name)
    print(markdown(doc))


if __name__ == "__main__":
    main()

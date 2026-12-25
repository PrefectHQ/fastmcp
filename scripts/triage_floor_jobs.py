"""Publish how triage's own jobs are doing, for the live triage floor.

The floor marks a job that keeps failing or stopped running, and an item that
keeps failing at the same step. Both come from recent Prefect runs of the jobs in
`.github/agentic/jobs.toml`.

Only job names, plan step names, run states, times, counts and issue or PR
numbers are published: never an error message, a run name or a run id. Numbers
come only from the open items the floor already shows, so a security item's
never goes out.
"""

import tomllib
from collections import Counter
from datetime import UTC, datetime
from pathlib import Path

from triage_floor_feed import NSID, REPO, parse_time

AGENTIC = Path(__file__).resolve().parents[1] / ".github/agentic"
# Intake's and the item plan's runs are published on their own, step by step, and
# contributor-reassess only runs by hand.
LEFT_OUT = {"intake", "item", "contributor-reassess"}


def minutes_between(crons: list[str]) -> int | None:
    """The minutes between a job's runs, or None when its gaps vary."""
    if len(crons) != 1:
        return None
    minute, hour, *days = crons[0].split()[:5]
    if days != ["*"] * 3:
        return None
    if hour != "*":
        return 24 * 60
    return int(minute[2:]) if minute.startswith("*/") else 60


def floor_jobs() -> dict[str, tuple[str, int | None]]:
    """Each Prefect job the floor shows: its flow, and the minutes between runs."""
    entries = tomllib.loads((AGENTIC / "jobs.toml").read_text())
    return {
        name: (job["flow"], minutes_between(job.get("cron", [])))
        for name, job in entries.items()
        if "flow" in job and name not in LEFT_OUT
    }


JOBS = floor_jobs()
FINISHED = ("COMPLETED", "FAILED", "CRASHED", "CANCELLED")
BROKEN = {"FAILED", "CRASHED"}
RAN = {"completed", "failed"}
LIMIT = 100


def stamp(value: str) -> str:
    return parse_time(value).astimezone(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


def job_entry(job: str, every: int | None, runs: list[dict]) -> dict | None:
    """One job's entry from its finished runs, newest first."""
    if not runs:
        return None
    failed = 0
    for run in runs:
        if run["state_type"] not in BROKEN:
            break
        failed += 1
    entry = {
        "id": job,
        "lastAt": stamp(runs[0]["start_time"]),
        "lastState": runs[0]["state_type"].lower(),
        "failed": failed,
    }
    if every:
        entry["every"] = every
    if failed:
        entry["failingSince"] = stamp(runs[failed - 1]["start_time"])
    return entry


def stuck(tries: list[dict]) -> list[dict]:
    """Items that failed at least twice at one step and haven't got past it.

    `tries` are {n, at, passed, when} newest first: `at` is the step a run failed
    at, or None for a run that finished, and `passed` the steps it completed. A
    step's failures count only while no newer run of the item finished or passed
    that step.
    """
    finished: set[int] = set()
    passed: set[tuple[int, str]] = set()
    times: Counter[tuple[int, str]] = Counter()
    last: dict[tuple[int, str], str] = {}
    for attempt in tries:
        n, at = attempt["n"], attempt["at"]
        if at is None:
            finished.add(n)
        elif n not in finished and (n, at) not in passed:
            times[n, at] += 1
            last.setdefault((n, at), attempt["when"])
        passed.update((n, step) for step in attempt["passed"])
    return [
        {"n": n, "at": at, "times": count, "lastAt": stamp(last[n, at])}
        for (n, at), count in times.items()
        if count >= 2
    ]


def jobs_record(
    runs: dict[str, list[dict]],
    items: list[tuple[dict, dict]],
    edges: list[tuple[str, str]],
    shown: set[int],
    now: datetime,
) -> dict:
    """The published record, from each job's runs and the item runs with their steps.

    `shown` holds the open items the floor shows; no other number goes out.
    """
    jobs = [job_entry(job, every, runs[job]) for job, (_, every) in JOBS.items()]
    tries = [
        {
            "n": run["parameters"]["item"]["issue_number"],
            "at": None if run["state_type"] == "COMPLETED" else failed_step(plan),
            "passed": [s["node"] for s in plan["nodes"] if s["status"] == "completed"],
            "when": run["start_time"],
        }
        for run, plan in items
        if run["state_type"] == "COMPLETED" or failed_step(plan)
    ]
    reviews = [
        {
            "n": run["parameters"]["number"],
            "at": "pr-review" if run["state_type"] in BROKEN else None,
            "passed": [],
            "when": run["start_time"],
        }
        for run in runs["pr-review"]
        if run["state_type"] != "CANCELLED"
    ]
    return {
        "$type": f"{NSID}.jobs",
        "repo": REPO,
        "jobs": [job for job in jobs if job],
        "stuck": [s for s in stuck(tries) + stuck(reviews) if s["n"] in shown],
        "plan": {
            **plan_flow([plan for _, plan in items], edges),
            "paths": item_paths(items, shown),
        },
        "updatedAt": now.strftime("%Y-%m-%dT%H:%M:%S.000Z"),
    }


def item_paths(items: list[tuple[dict, dict]], shown: set[int]) -> list[dict]:
    """The steps each shown item's latest run went through, in the plan's order."""
    paths: dict[int, list[str]] = {}
    for run, plan in items:
        n = run["parameters"]["item"]["issue_number"]
        if n in shown and n not in paths:
            paths[n] = [s["node"] for s in plan["nodes"] if s["status"] in RAN]
    return [{"n": n, "steps": steps} for n, steps in paths.items()]


def failed_step(plan: dict) -> str | None:
    return next((n["node"] for n in plan["nodes"] if n["status"] == "failed"), None)


def plan_flow(plans: list[dict], edges: list[tuple[str, str]]) -> dict:
    """How many item runs got to each step, and took each way between steps."""
    steps: Counter[str] = Counter()
    ways: Counter[tuple[str, str]] = Counter()
    for plan in plans:
        ran = {n["node"] for n in plan["nodes"] if n["status"] in RAN}
        steps.update(ran)
        for a, b in edges:
            # a step skipped on the way is a different way through
            between = {m for x, m in edges if x == a} & {m for m, y in edges if y == b}
            if a in ran and b in ran and not between & ran:
                ways[a, b] += 1
    return {
        "runs": len(plans),
        "steps": [{"id": i, "n": n} for i, n in sorted(steps.items())],
        "edges": [{"from": a, "to": b, "n": n} for (a, b), n in sorted(ways.items())],
    }

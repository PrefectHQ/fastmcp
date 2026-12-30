"""What code checks before a pull request the backlog pass would merge counts as ready.

`why_not` runs while the pass gathers its evidence, and `prove` is a node of its plan.
"""

from __future__ import annotations

import subprocess
import tempfile
import time
from collections.abc import Callable
from pathlib import Path

from flows.github import REPOSITORY, hold_reason, labels_of
from flows.plans import covered_head, digest, is_library

# The PR reviewer answers "is this change correct?" and the backlog pass "do we want it?".
# Neither answer rests on what an agent says it ran. Two things are checked here:
#
# - `why_not`: it is on main or a release branch, nobody holds it, CI is green, and the
#   latest commit has a clean review;
# - `prove`: a library fix's own tests fail on main and pass on the pull request.
#
# Whoever merges it still brings it up to date with main, where CI runs once more.

ROOT = f"repos/{REPOSITORY}"
NOT_FIXES = frozenset({"enhancement", "feature", "breaking change", "proposal"})
PASSING = frozenset({"success", "skipped", "neutral"})
# No new proof starts this long into the step, so one slow test run can't use up the
# time the others need. What it leaves is judged again.
START_WITHIN = 30 * 60

Read = Callable[[str], object]


def review_outcome(reviews: list[dict], reviewer: str, number: int, head: str) -> str:
    """What the reviewer's newest review says about this head."""
    from flows.pr_review import review_state

    mine = [r for r in reviews if (r.get("user") or {}).get("login") == reviewer]
    if not mine:
        return "missing"
    latest = max(mine, key=lambda review: review["id"])
    if covered_head(latest) != head:
        return "stale"
    return review_state(latest.get("body") or "")[1] or "unreadable"


def changes_requested(reviews: list[dict]) -> str | None:
    """A person whose latest verdict on the PR asks for changes."""
    from flows.backlog import is_bot

    latest: dict[str, str] = {}
    for review in sorted(reviews, key=lambda r: r["id"]):
        if not is_bot(review.get("user")) and review.get("state") in (
            "APPROVED",
            "CHANGES_REQUESTED",
            "DISMISSED",
        ):
            latest[review["user"]["login"]] = review["state"]
    return next((who for who, s in latest.items() if s == "CHANGES_REQUESTED"), None)


def ci_problem(runs: list[dict], labels: set[str], library: bool) -> str | None:
    """Why CI doesn't vouch for this head, or None."""
    from flows.backlog import says_nothing

    latest: dict[str, dict] = {}
    for run in sorted(runs, key=lambda r: r["id"]):
        latest[run["name"]] = run
    if library and not any(
        run.get("conclusion") == "success"
        # CI's reusable workflows put their own name first: "Python / Tests: ...".
        and name.split(" / ")[-1].startswith(("Tests", "TS tests"))
        for name, run in latest.items()
    ):
        return "its tests never ran on the latest commit"
    for name, run in latest.items():
        if says_nothing(name, labels):
            continue
        outcome = run.get("conclusion") or run.get("status")
        if outcome not in PASSING:
            return f"CI isn't green ({name}: {outcome})"
    return None


def not_ready(
    pull: dict, reviews: list[dict], runs: list[dict], reviewer: str, library: bool
) -> str | None:
    """Why this pull request can't merge yet, from its base, reviews and CI."""
    if pull["base"]["ref"] != "main" and not pull["base"]["ref"].startswith("release/"):
        return "not based on main or a release branch"
    if why := hold_reason(pull):
        return why
    if pull.get("mergeable") is False:
        return "conflicts with main"
    if why := ci_problem(runs, labels_of(pull), library):
        return why
    if who := changes_requested(reviews):
        return f"{who} asked for changes"
    outcome = review_outcome(reviews, reviewer, pull["number"], pull["head"]["sha"])
    if outcome != "no_findings":
        return f"adversarial review of the latest commit: {outcome.replace('_', ' ')}"
    return None


def why_not(
    read: Read, pages: Callable[[str], list[dict]], item: dict, reviewer: str
) -> str | None:
    """Why the pull request in this evidence can't merge yet, or None when it can."""
    number = item["number"]
    pull = read(f"{ROOT}/pulls/{number}")
    assert isinstance(pull, dict)
    # GitHub works out whether a PR merges only after someone asks, and says null until
    # then.
    for _ in range(3):
        if pull.get("mergeable") is not None:
            break
        time.sleep(3)
        pull = read(f"{ROOT}/pulls/{number}")
        assert isinstance(pull, dict)
    checks = read(f"{ROOT}/commits/{pull['head']['sha']}/check-runs?per_page=100")
    assert isinstance(checks, dict)
    return not_ready(
        pull,
        pages(f"{ROOT}/pulls/{number}/reviews"),
        checks["check_runs"],
        reviewer,
        changes_library(item),
    )


def changes_library(item: dict) -> bool:
    return any(is_library(file["path"]) for file in item["pull"].get("files") or [])


def is_fix(item: dict) -> bool:
    """Whether this evidence is of a library fix, which has a bug to show on main."""
    return (
        item["kind"] == "pr"
        and changes_library(item)
        and item["pull"]["base"] == "main"
        and not set(item["labels"]) & NOT_FIXES
    )


def proof(outcome: dict) -> tuple[bool, str]:
    """Whether the tests show the bug on main and the fix on the PR, in plain words."""
    if outcome["status"] != "verification_recorded":
        reason = (outcome.get("reason") or outcome["status"]).splitlines()[0]
        return False, f"the test run didn't settle it: {reason[:300]}"
    compared = outcome["comparison"]
    if broke := compared["regressed_tests"]:
        return False, f"{len(broke)} test(s) pass on main and fail on the PR"
    for stage in ("head", "adjacent"):
        status = (outcome.get(stage) or {}).get("status", "not_run")
        if status not in ("passed", "not_run"):
            return False, f"tests on the PR ended as {status.replace('_', ' ')}"
    status = (outcome.get("base") or {}).get("status", "not_run")
    if status not in ("passed", "test_failure", "not_run"):
        return False, (
            f"the test run on main ended as {status.replace('_', ' ')}, so it can't "
            "show the bug either way"
        )
    fixed = compared["fixed_tests"]
    if not fixed:
        return False, "none of its tests fail on main, so no bug shown"
    return True, f"{len(fixed)} of its tests fail on main and pass on the PR"


def prove(context: dict, dispositions: dict, challenges: dict) -> dict:
    """The prove code node: run each upheld fix's own tests on main and on the PR.

    Contributor code runs here, so this step gets no credentials. It never raises: one
    broken PR must not cost the others their verdict.
    """
    upheld = {c["number"] for c in challenges["items"] if c["upheld"]}
    wanted = {
        d["number"]
        for d in dispositions["items"]
        if d["verdict"] == "MERGE" and d["number"] in upheld
    }
    started = time.monotonic()
    proofs = {}
    for item in context["items"]:
        if item["number"] not in wanted or not is_fix(item) or item["not_ready"]:
            continue
        if time.monotonic() - started > START_WITHIN:
            ok, why = False, "its tests weren't reached in this run"
        else:
            ok, why = run(item["number"], item["pull"]["head_sha"], context["main_sha"])
        proofs[str(item["number"])] = {"ok": ok, "why": why}
    return {"proofs": proofs}


def run(number: int, head: str, main: str) -> tuple[bool, str]:
    from flows.item import install_git
    from flows.verification import VerificationSpec, install_tools, verify

    try:
        with tempfile.TemporaryDirectory(prefix="fastmcp-proof-") as temporary:
            root = Path(temporary)
            install_git(root / "git")
            install_tools.fn(root / "tools")
            work = root / "work"
            work.mkdir()
            outcome = verify(
                VerificationSpec(
                    issue_number=number,
                    pr_number=number,
                    head_sha=head,
                    trunk_sha=main,
                    trunk_ref="main",
                    evidence_revision=digest([number, head, main]),
                ),
                work,
            )
        return proof(outcome)
    except (RuntimeError, ValueError, OSError, subprocess.SubprocessError) as error:
        print(f"#{number}: {error}")
        return False, f"the test run broke: {type(error).__name__}"

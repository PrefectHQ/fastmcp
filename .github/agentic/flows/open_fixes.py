"""Open a pull request for each fix triage finished, and close the ones that failed.

    GH_TOKEN=... python -m flows.open_fixes <checkout of the repository>

It runs on GitHub Actions (`.github/workflows/open-triage-fixes.yml`), the only place
with a token that may push. It runs no code from a fix; it only commits it.
"""

from __future__ import annotations

import os
import subprocess
import sys
from collections.abc import Callable
from pathlib import Path

from flows import settings
from flows.backlog import MAINTAINERS, is_bot
from flows.fix_batch import latest_items, review_outcome
from flows.fixes import ROOT, branch_of, latest_attempts, path_problem, unopened
from flows.github import GitHub, is_triage_fix

BOT = "marvin-context-protocol[bot]"
BOT_EMAIL = f"225465937+{BOT}@users.noreply.github.com"
WRITTEN_BY = (
    "_Written by FastMCP's triage workflow. A maintainer decides whether it merges._"
)
# Fix batch verdicts nobody would act on: triage doesn't rework its own pull requests.
TURNED_DOWN = frozenset({"user_error", "not_worth_it", "needs_work", "unproven"})
CLOSING = (
    "Closing this: {why}. The issue stays open, and triage tries again when someone adds "
    "to it."
)


def git(
    repo: Path, *arguments: str, text: str | None = None, env: dict | None = None
) -> str:
    return subprocess.run(
        ["git", *arguments],
        cwd=repo,
        input=text,
        env={**os.environ, **(env or {})},
        check=True,
        capture_output=True,
        text=True,
        timeout=300,
    ).stdout


def commit(repo: Path, attempt: dict) -> str:
    """Commit one fix on the main it was proven on; its branch."""
    branch = branch_of(attempt)
    git(repo, "fetch", "--quiet", "--depth=1", "origin", attempt["base_sha"])
    git(repo, "checkout", "--quiet", "--force", "-B", branch, attempt["base_sha"])
    git(repo, "apply", "--index", "-", text=attempt["patch"])
    changed = git(repo, "diff", "--cached", "--name-only", "-z").split("\0")
    # The attempt was checked when it was written. This is where it gets a token, so the
    # one rule that matters here is checked again: it can't touch CI or packaging.
    for path in filter(None, changed):
        if why := path_problem(path):
            raise ValueError(why)
    message = attempt["title"]
    if attempt.get("credit"):
        message += f"\n\n{attempt['credit']}"
    # The attempt's own time makes the commit the same one every run. A run that pushed
    # it and couldn't open the pull request is finished by the next, and a branch
    # someone else has pushed to since is refused.
    git(
        repo,
        *("-c", f"user.name={BOT}", "-c", f"user.email={BOT_EMAIL}"),
        *("-c", "core.hooksPath=/dev/null"),
        *("commit", "--quiet", "--file", "-"),
        text=message,
        env={"GIT_AUTHOR_DATE": attempt["at"], "GIT_COMMITTER_DATE": attempt["at"]},
    )
    return branch


def body(attempt: dict) -> str:
    parts = [attempt["body"].strip(), attempt.get("credit"), WRITTEN_BY]
    return "\n\n".join(part for part in parts if part)


def open_pull(github: GitHub, repo: Path, attempt: dict) -> int:
    branch = commit(repo, attempt)
    git(repo, "push", "--quiet", "origin", f"HEAD:refs/heads/{branch}")
    pull = github.request(
        f"{ROOT}/pulls",
        {
            "title": attempt["title"],
            "body": body(attempt),
            "head": branch,
            "base": "main",
        },
    )
    if not isinstance(pull, dict):
        raise ValueError("GitHub didn't return the pull request")
    return pull["number"]


def turned_down(
    pull: dict,
    pages: Callable[[str], list[dict]],
    verdict: dict | None,
    reviewer: str,
) -> str | None:
    """Why one of triage's own pull requests should close, or None to leave it.

    One a person has picked up, by assigning it, writing on it or pushing to it, is
    theirs to finish.
    """
    number, head = pull["number"], pull["head"]["sha"]
    if pull.get("assignees") or len(pages(f"{ROOT}/pulls/{number}/commits")) != 1:
        return None
    reviews = pages(f"{ROOT}/pulls/{number}/reviews")
    said = (
        reviews
        + pages(f"{ROOT}/issues/{number}/comments")
        + pages(f"{ROOT}/pulls/{number}/comments")
    )
    if any(
        not is_bot(row.get("user")) and row.get("author_association") in MAINTAINERS
        for row in said
    ):
        return None
    if review_outcome(reviews, reviewer, number, head) == "findings":
        return "the review found a problem with it"
    if verdict and verdict.get("head_sha") == head and not verdict.get("broke"):
        if verdict.get("status") in TURNED_DOWN:
            return "a second look decided against it"
    return None


def close(github: GitHub, pull: dict, why: str) -> None:
    number = pull["number"]
    github.request(
        f"{ROOT}/issues/{number}/comments", {"body": CLOSING.format(why=why)}
    )
    github.request(f"{ROOT}/pulls/{number}", {"state": "closed"}, method="PATCH")
    github.request(f"{ROOT}/git/refs/heads/{pull['head']['ref']}", method="DELETE")


def main(repo: Path) -> int:
    github = GitHub(os.environ["GH_TOKEN"])
    pages = github.pages
    reviewer, verdicts = settings.load().reviewer, latest_items()
    failed = 0
    for pull in pages(f"{ROOT}/pulls?state=open"):
        if not is_triage_fix(pull):
            continue
        if why := turned_down(pull, pages, verdicts.get(pull["number"]), reviewer):
            close(github, pull, why)
            print(f"closed #{pull['number']}: {why}")
    for attempt in unopened(
        latest_attempts(), pages(f"{ROOT}/issues?state=open"), pages
    ):
        try:
            number = open_pull(github, repo, attempt)
            print(f"opened #{number} for #{attempt['number']}")
        except (ValueError, OSError, subprocess.SubprocessError) as error:
            detail = getattr(error, "stderr", None) or error
            print(f"::error::no pull request for #{attempt['number']}: {detail}")
            failed += 1
    return min(failed, 1)


if __name__ == "__main__":
    sys.exit(main(Path(sys.argv[1]).resolve()))

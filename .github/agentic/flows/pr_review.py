"""Adversarial review of a ready PR at its current head.

It runs on every push to a maintainer's PR. A contributor's PR is reviewed by intake with
the issue it fixes, and here only when the hourly follow-through finds its head unreviewed.
"""

from __future__ import annotations

import http.client
import json
import re
import time
import urllib.error
from collections.abc import Callable
from datetime import UTC, datetime, timedelta

from prefect import flow, get_run_logger
from prefect.context import FlowRunContext

from flows import settings
from flows.github import (
    REPOSITORY,
    EvidenceChanged,
    GitHub,
    can_write,
    format_review,
    hold_reason,
    is_triage_fix,
    post_review,
    review_client,
    verdict,
)
from flows.plans import MARKER, covered_head, normalized, read_feedback
from flows.runtime import judge, secret_sync, skills

# An adversarial review of every PR head, posted by the reviewer App.
#
# Intake skips PRs from maintainers, and agents open PRs as a maintainer, so most
# PRs used to land without an independent review. This flow reviews every ready
# maintainer PR at its current head and posts the result as a
# comment-only review from the reviewer App. Contributor PRs keep their review
# from the issue lane, and the hourly follow-through pass starts this flow with
# `catch_up` for any ready PR head, a contributor's included, that is still
# unreviewed an hour after its latest commit. The review's marker names the head
# and base it judged, so a merge can check that the latest review covers the
# current head. A session can't post as the App, so the review is the record.
#
# A branch often moves only to catch up with main, because main requires that before a
# merge. When the PR's own diff is still the one the last review found clean, that review
# stands: the App adds a line to it naming the new head (`plans.COVERS`), and no agent
# runs. Everything that asks which head was reviewed reads it with `covered_head`.
#
# The reviewer's standards come from the PR's base, never its head: a PR can't
# rewrite the skill that judges it. A backport into a `release/` branch is judged by
# main's skills, since the maintenance branch may predate them.
#
# The agent plan and App come from `fastmcp_triage_config.pr_review`
# ({"plan": {"flow_id", "version_id"}, "app": {"app_id", "slug",
# "private_key_block"}}); without it the flow does nothing.

MAX_FILES = 300
# Past these GitHub may cut a diff short, and two cut diffs can match by accident.
MAX_DIFF_LINES = 20_000
MAX_DIFF_CHARS = 1_000_000
ISSUE_LANE = "contributor PR, reviewed with its issue"
# Contributor PRs get their review from the issue lane, which reviews them with
# the issue they fix. This lane takes the PRs intake skips: the maintainers'.
MAINTAINER_ASSOCIATIONS = frozenset({"OWNER", "MEMBER", "COLLABORATOR"})


def reviewed_base(ref: str) -> bool:
    return ref == "main" or ref.startswith("release/")


def skills_revision(pr: dict) -> str:
    """Where the reviewer's skills come from: the base on main, main for a backport.

    Both are outside the PR, so it can't change what judges it. A release branch
    can predate the skills, so a backport is judged by main's.
    """
    return pr["base"]["sha"] if pr["base"].get("ref") == "main" else "main"


def skip_reason(
    pr: dict,
    catch_up: bool = False,
    writes: Callable[[str], bool] = lambda login: False,
) -> str | None:
    """Why this PR gets no review right now, or None to review it.

    `catch_up` is the hourly follow-through pass picking up a head nobody reviewed,
    which takes contributor PRs too: the issue lane reviews those only when their
    issue runs, and a run can fail or a gate reopen can arrive from a bot.
    """
    if pr["state"] != "open" or pr.get("merged"):
        return "closed"
    if pr["draft"]:
        return "draft"
    if not reviewed_base(pr["base"].get("ref") or ""):
        # Stacked bases are reviewed when they retarget to main, and
        # published-docs only takes copies of main.
        return "not based on main or a release branch"
    ours = is_triage_fix(pr)
    if pr["user"].get("type") != "User" and not ours:
        return "bot author"
    # The app sees a maintainer whose org membership is private as a contributor,
    # so check write access before handing their PR to the issue lane (#6940).
    if (
        not catch_up
        and not ours
        and pr.get("author_association") not in MAINTAINER_ASSOCIATIONS
        and not writes(pr["user"]["login"])
    ):
        return ISSUE_LANE
    # Last, so "held" means a PR this lane would otherwise review.
    if hold_reason(pr):
        return "held"
    return None


def writer(github: GitHub, login: str) -> bool:
    """Whether `login` can write to the repository; a failed lookup says no."""
    try:
        return can_write(github.request, login)
    except (OSError, ValueError):
        return False


def transient(error: Exception) -> bool:
    """A GitHub failure worth trying again: a server error or a lost connection."""
    if isinstance(error, urllib.error.HTTPError):
        return error.code >= 500
    # A dropped connection (RemoteDisconnected, resets, timeouts) is an OSError or
    # an http.client.HTTPException.
    return isinstance(error, (OSError, http.client.HTTPException))


def with_retries(
    publish: Callable[[], dict],
    delays: tuple[float, ...] = (5, 15, 40),
    sleep: Callable[[float], None] = time.sleep,
) -> dict:
    """Publish, retrying GitHub server errors (#7217 and #7218 lost reviews to a 500).

    `post_review` adopts a review GitHub accepted but whose response was lost, so
    trying again never posts it twice.
    """
    for delay in delays:
        try:
            return publish()
        except (OSError, http.client.HTTPException) as error:
            if not transient(error):
                raise
            sleep(delay)
    return publish()


def latest_review(github: GitHub, number: int, reviewer: str) -> dict | None:
    """The reviewer's latest review on this PR."""
    reviews: list[dict] = [
        review
        for review in github.pages(f"repos/{REPOSITORY}/pulls/{number}/reviews")
        if review.get("user", {}).get("login") == reviewer
    ]
    return max(reviews, key=lambda review: review["id"]) if reviews else None


# A head the reviewer judged, then the public part of what it said. Reviews
# carry their tier and outcome in a hidden line; older ones led with them.
REVIEW_STATE = re.compile(r"<!-- fastmcp-pr-review:v1 (\{.*?\}) -->")
LEGACY_OUTCOME = re.compile(r"\*\*(Light|Standard|Heavy) · ([a-z ]+)\.\*\*")


def review_state(body: str) -> tuple[str | None, str | None, str]:
    """The tier, outcome and public text of a PR lane review body."""
    if found := REVIEW_STATE.search(body):
        try:
            state = json.loads(found.group(1))
        except ValueError:
            state = {}
        said = body[found.end() :].lstrip()
        return state.get("tier"), state.get("outcome"), said
    if found := LEGACY_OUTCOME.search(body):
        tier, outcome = found.group(1).lower(), found.group(2).replace(" ", "_")
        return tier, outcome, body[found.start() :]
    return None, None, body


def finished_outcome(review: dict, number: int) -> str | None:
    """What a review from either lane concluded about the head it was posted on."""
    body = review.get("body") or ""
    if feedback := read_feedback(body, number, review.get("commit_id") or ""):
        return str(feedback["outcome"])
    return review_state(body)[1]


def whole(diff: str | None) -> bool:
    """Whether a diff is complete and shows everything it changes."""
    if not diff or len(diff) > MAX_DIFF_CHARS:
        return False
    lines = diff.split("\n")
    return (
        len(lines) < MAX_DIFF_LINES
        and sum(line.startswith("diff --git ") for line in lines) < MAX_FILES
        and not any(line.startswith("Binary files ") for line in lines)
    )


def still_stands(
    github: GitHub, review: dict | None, number: int, base: str, head: str
) -> bool:
    """Whether the PR at `head` makes exactly the change this clean review judged.

    A review with findings never carries over: catching up with main can be what
    clears one, and the PR can't merge on it anyway.

    Each head is compared with where it left main, so merging main in, or rebasing onto
    it, leaves the diff alone. The diffs have to match to the character. They carry each
    file's hashes, modes and line numbers, so a file that main changed too gets a new
    review, as does anything that can't be read or compared.
    """
    if not review:
        return False
    marker = MARKER.fullmatch(normalized(review.get("body") or "").split("\n", 1)[0])
    if marker is None or (int(marker[1]), marker[2]) != (
        number,
        review.get("commit_id"),
    ):
        return False
    if finished_outcome(review, number) != "no_findings":
        return False
    try:
        judged = github.diff(marker[3], marker[2])
        return whole(judged) and github.diff(base, head) == judged
    except (OSError, ValueError, http.client.HTTPException):
        return False


def extend(github: GitHub, review: dict, number: int, head: str) -> None:
    """Record on the review itself that it covers `head` too."""
    body = (
        f"{normalized(review['body']).rstrip()}\n\n"
        f"<!-- fastmcp-triage-review-covers:v1 head:{head} -->\n"
        f"Also covers {head[:9]}, where this PR makes the same changes."
    )
    github.request(
        f"repos/{REPOSITORY}/pulls/{number}/reviews/{review['id']}",
        {"body": body},
        method="PUT",
    )


def previous_review(
    github: GitHub,
    review: dict | None,
    head: str,
    base_sha: str,
    pr_files: list[dict],
) -> dict:
    """What the last review of an older head said, and what changed since.

    A re-review checks the earlier findings and attacks the change, instead of
    starting over on the whole PR and finding a fresh corner each time.
    """
    if not review or not review.get("commit_id") or review["commit_id"] == head:
        return {}
    tier, outcome, said = review_state(review.get("body") or "")
    previous = {
        "previous_review": {
            "head_sha": review["commit_id"],
            "tier": tier,
            "outcome": outcome,
            "said": said[:4000],
        }
    }
    if previous["previous_review"]["outcome"] not in ("findings", "no_findings"):
        # An inconclusive or unreadable review never finished a first pass, so
        # the next one still owes the whole PR.
        return previous
    try:
        compared = github.request(
            f"repos/{REPOSITORY}/compare/{review['commit_id']}...{head}"
        )
        before = github.request(
            f"repos/{REPOSITORY}/compare/{base_sha}...{review['commit_id']}"
        )
    except Exception:  # force-pushed away or unreadable: review the whole PR
        return previous
    # Only a head built on the reviewed one: GitHub compares a diverged pair (a
    # rebase or force-push) from their merge base, so a fix dropped since the
    # review would be missing from the list. Those get a whole review.
    if not isinstance(compared, dict) or compared.get("status") != "ahead":
        return previous
    # Only the PR's own files, now or at the reviewed head (a file reverted since
    # is a change to check too): merging or rebasing onto main also brings main's
    # changes into the comparison, and those aren't this PR's to answer for.
    mine = {item["path"] for item in pr_files}
    if isinstance(before, dict):
        mine |= {item["filename"] for item in before.get("files") or []}
    files = [
        {
            "path": item["filename"],
            "status": item["status"],
            "additions": item["additions"],
            "deletions": item["deletions"],
        }
        for item in compared.get("files") or []
        if item["filename"] in mine
    ][:MAX_FILES]
    return {**previous, "changed_since": files}


def pr_context(github: GitHub, pr: dict) -> dict:
    number = pr["number"]
    files = [
        {
            "path": item["filename"],
            "status": item["status"],
            "additions": item["additions"],
            "deletions": item["deletions"],
        }
        # A huge PR (a vendored tree, a new language) lists thousands of files;
        # the review only reads the first MAX_FILES.
        for item in github.pages(
            f"repos/{REPOSITORY}/pulls/{number}/files", limit=MAX_FILES
        )
    ]
    return {
        "number": number,
        "title": pr["title"],
        "body": (pr.get("body") or "")[:20000],
        "author": pr["user"]["login"],
        "head_sha": pr["head"]["sha"],
        "base_sha": pr["base"]["sha"],
        "files": files,
    }


TIERS = ("light", "standard", "heavy")


def minimum_tier(standing: str) -> str | None:
    """The lowest review tier an author's standing allows: a PR from someone the
    contributor graph is skeptical of always gets the heavy review."""
    return "heavy" if standing == "skeptical" else None


def below_minimum(tier: str | None, minimum: str | None) -> bool:
    if not minimum or tier not in TIERS:
        return False
    return TIERS.index(tier) < TIERS.index(minimum)


def author_standing(login: str) -> str:
    from flows.vouch import load_standing

    lookup = load_standing()
    return lookup(login)["standing"] if lookup else "unknown"


def review_text(number: int, head: str, base: str, result: dict) -> str:
    # The verdict leads, worded like the issue lane's; tier and outcome ride in a
    # hidden line for the next review and the floor to read.
    state = json.dumps({"tier": result["tier"], "outcome": result["outcome"]})
    summary = (
        f"<!-- fastmcp-pr-review:v1 {state} -->\n\n"
        f"{verdict(result['outcome'])} {result['result']}"
    )
    if result["requested_change"].strip():
        summary += "\n\n" + result["requested_change"]
    details = f"{result['attacked']} {result['checks']}".strip()
    return format_review(number, head, base, summary, details)


@flow(name="fastmcp-pr-review", timeout_seconds=1200)
def pr_review(number: int, catch_up: bool = False) -> dict:
    logger = get_run_logger()
    config = settings.load().pr_review
    if config is None:
        logger.info("No PR review plan configured; nothing to do")
        return {"reviewed": False, "why": "no pr_review plan configured"}
    context = FlowRunContext.get()
    assert context is not None and context.flow_run is not None
    owner = context.flow_run.id
    reviewer = config.app.slug + "[bot]"
    with review_client(config.app, secret_sync(config.app.private_key_block)) as github:
        pr = github.request(f"repos/{REPOSITORY}/pulls/{number}")
        assert isinstance(pr, dict)
        why = skip_reason(pr, catch_up, lambda login: writer(github, login))
        if why not in (None, ISSUE_LANE):
            return {"reviewed": False, "why": why}
        head, base = pr["head"]["sha"], pr["base"]["sha"]
        latest = latest_review(github, number, reviewer)
        if latest and covered_head(latest) == head:
            return {"reviewed": False, "why": "head already reviewed"}
        floor = minimum_tier(author_standing(pr["user"]["login"]))
        if (
            latest
            and not below_minimum(review_state(latest.get("body") or "")[0], floor)
            and still_stands(github, latest, number, base, head)
        ):
            standing = latest
            with_retries(lambda: extend(github, standing, number, head) or {})
            return {
                "reviewed": False,
                "why": "the same changes were already reviewed",
                "head": head,
                "review_id": latest["id"],
            }
        if why:
            return {"reviewed": False, "why": why}
        state = pr_context(github, pr)
        if floor:
            state["minimum_tier"] = floor
        state |= previous_review(github, latest, head, base, state["files"])
        deadline = datetime.now(UTC) + timedelta(minutes=18)
        result, run_id = judge(
            "pr_review",
            config.plan,
            skills(skills_revision(pr))["pr_review_instructions"],
            state,
            owner,
            deadline,
            f"pr-{number}-{head[:12]}",
        )
        logger.info(
            "PR review agent (%s): %s %s", run_id, result["tier"], result["outcome"]
        )
        if below_minimum(result.get("tier"), state.get("minimum_tier")):
            logger.warning(
                "PR review agent picked %s under a %s minimum",
                result["tier"],
                state["minimum_tier"],
            )
        guard: Callable[[], None] = lambda: None  # noqa: E731
        try:
            receipt = with_retries(
                lambda: post_review(
                    github,
                    number,
                    head,
                    base,
                    reviewer,
                    review_text(number, head, base, result),
                    guard,
                )
            )
        except EvidenceChanged as error:
            # A new head gets its own run from its synchronize event.
            return {"reviewed": False, "why": str(error)}
    return {"reviewed": True, "head": head, "outcome": result["outcome"], **receipt}

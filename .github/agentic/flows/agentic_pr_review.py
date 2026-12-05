"""An adversarial review of every PR head, posted by the reviewer App.

Intake skips PRs from maintainers, and agents open PRs as a maintainer, so most
PRs used to land without an independent review. This flow reviews every ready
maintainer PR at its current head and posts the result as a
comment-only review from the reviewer App. Contributor PRs keep their review
from the issue lane, so between the two every PR gets one. The review's marker names the head
and base it judged, so a merge can check that the latest review covers the
current head. A session can't post as the App, so the review is the record.

The reviewer's standards come from the PR's base, never its head: a PR can't
rewrite the skill that judges it.

The agent plan and App come from `fastmcp_triage_config.pr_review`
({"plan": {"flow_id", "version_id"}, "app": {"app_id", "slug",
"private_key_block"}}); without it the flow does nothing.
"""

from __future__ import annotations

import tempfile
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from pathlib import Path

from prefect import flow, get_run_logger
from prefect.context import FlowRunContext
from prefect.variables import Variable
from pydantic import BaseModel, ConfigDict

from flows.agentic_github import REPOSITORY, GitHub
from flows.agentic_intake import HOLD
from flows.agentic_labels import CONFIG_VARIABLE
from flows.agentic_review_app import ReviewApp, review_client
from flows.agentic_review_publication import EvidenceChanged, format_review, post_review
from flows.agentic_stack_runtime import (
    AgentPlan,
    intake_tools,
    judge,
    secret_sync,
    skills,
)

MAX_FILES = 300
# Contributor PRs get their review from the issue lane, which reviews them with
# the issue they fix. This lane takes the PRs intake skips: the maintainers'.
MAINTAINER_ASSOCIATIONS = frozenset({"OWNER", "MEMBER", "COLLABORATOR"})


class PrReviewConfig(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)
    plan: AgentPlan
    app: ReviewApp


def review_config(config: object) -> PrReviewConfig | None:
    raw = config.get("pr_review") if isinstance(config, dict) else None
    return PrReviewConfig.model_validate(raw) if isinstance(raw, dict) else None


SKIP_NOTE = "<!-- fastmcp-triage-review-skipped:v1 -->"


def held(pr: dict) -> bool:
    """Whether the title or a label marks this PR do-not-merge.

    The body is left out: a description that explains drafts or the MCP draft
    spec is not a hold, and matching it skipped reviews nobody asked to skip.
    """
    return bool(
        HOLD.search("\n".join([pr["title"], *[x["name"] for x in pr["labels"]]]))
    )


def skip_reason(pr: dict) -> str | None:
    """Why this PR gets no review right now, or None to review it."""
    if pr["state"] != "open" or pr.get("merged"):
        return "closed"
    if pr["draft"]:
        return "draft"
    if held(pr):
        return "held"
    if pr["base"].get("ref") != "main":
        # Maintenance and stacked bases may predate the reviewer's skills.
        return "not based on main"
    if pr["user"].get("type") != "User":
        return "bot author"
    if pr.get("author_association") not in MAINTAINER_ASSOCIATIONS:
        return "contributor PR, reviewed with its issue"
    return None


def reviewed_at(github: GitHub, number: int, reviewer: str) -> str | None:
    """The head the reviewer's latest review on this PR judged."""
    reviews = [
        review
        for review in github.pages(f"repos/{REPOSITORY}/pulls/{number}/reviews")
        if review.get("user", {}).get("login") == reviewer
    ]
    latest = max(reviews, key=lambda review: review["id"], default=None)
    return latest.get("commit_id") if latest else None


def note_held(github: GitHub, number: int, reviewer: str) -> bool:
    """Say once on the PR that it was skipped as held, so the wait is visible."""
    path = f"repos/{REPOSITORY}/issues/{number}/comments"
    if any(
        comment.get("user", {}).get("login") == reviewer
        and (comment.get("body") or "").startswith(SKIP_NOTE)
        for comment in github.pages(path)
    ):
        return False
    github.request(
        path,
        {
            "body": SKIP_NOTE + "\n\nThe FastMCP triage reviewer bot didn't review "
            "this PR because its title or labels mark it do-not-merge. Remove the "
            "marker to get a review; merging waits for one."
        },
        method="POST",
    )
    return True


def pr_context(github: GitHub, pr: dict) -> dict:
    number = pr["number"]
    files = [
        {
            "path": item["filename"],
            "status": item["status"],
            "additions": item["additions"],
            "deletions": item["deletions"],
        }
        for item in github.pages(f"repos/{REPOSITORY}/pulls/{number}/files")
    ][:MAX_FILES]
    return {
        "number": number,
        "title": pr["title"],
        "body": (pr.get("body") or "")[:20000],
        "author": pr["user"]["login"],
        "head_sha": pr["head"]["sha"],
        "base_sha": pr["base"]["sha"],
        "files": files,
    }


def review_text(number: int, head: str, base: str, result: dict) -> str:
    summary = (
        f"**{result['tier'].capitalize()} · {result['outcome'].replace('_', ' ')}.** "
        f"{result['attacked']} {result['result']}"
    )
    if result["requested_change"].strip():
        summary += "\n\n" + result["requested_change"]
    return format_review(number, head, base, summary, result["checks"])


@flow(name="fastmcp-pr-review", timeout_seconds=1200)
def pr_review(number: int) -> dict:
    logger = get_run_logger()
    config = review_config(Variable.get(CONFIG_VARIABLE, default={}))
    if config is None:
        logger.info("No PR review plan configured; nothing to do")
        return {"reviewed": False, "why": "no pr_review plan configured"}
    context = FlowRunContext.get()
    assert context is not None and context.flow_run is not None
    owner = context.flow_run.id
    reviewer = config.app.slug + "[bot]"
    # The skills loader shells out to git and jq, which the managed image lacks.
    with tempfile.TemporaryDirectory(prefix="fastmcp-pr-review-") as temporary:
        intake_tools(Path(temporary))
        with review_client(
            config.app, secret_sync(config.app.private_key_block)
        ) as github:
            pr = github.request(f"repos/{REPOSITORY}/pulls/{number}")
            assert isinstance(pr, dict)
            if why := skip_reason(pr):
                noted = why == "held" and note_held(github, number, reviewer)
                return {"reviewed": False, "why": why, "noted": noted}
            head, base = pr["head"]["sha"], pr["base"]["sha"]
            if reviewed_at(github, number, reviewer) == head:
                return {"reviewed": False, "why": "head already reviewed"}
            state = pr_context(github, pr)
            deadline = datetime.now(UTC) + timedelta(minutes=18)
            result, run_id = judge(
                "pr_review",
                config.plan,
                skills(base)["pr_review_instructions"],
                state,
                owner,
                deadline,
                f"pr-{number}-{head[:12]}",
            )
            logger.info(
                "PR review agent (%s): %s %s", run_id, result["tier"], result["outcome"]
            )
            guard: Callable[[], None] = lambda: None  # noqa: E731
            try:
                receipt = post_review(
                    github,
                    number,
                    head,
                    base,
                    reviewer,
                    review_text(number, head, base, result),
                    guard,
                    held=held,
                )
            except EvidenceChanged as error:
                # A new head gets its own run from its synchronize event.
                return {"reviewed": False, "why": str(error)}
    return {"reviewed": True, "head": head, "outcome": result["outcome"], **receipt}

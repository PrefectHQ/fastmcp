import json
from pathlib import Path
from uuid import uuid4

import pytest
from pydantic import ValidationError

import flows.agentic_pr_review as pr_review
from flows.agentic_review_publication import MARKER
from flows.agentic_stack_plans import OUTPUTS, STANDALONE_ROLES, PrReview

HEAD = "a" * 40
BASE = "b" * 40
WORKFLOWS = Path(__file__).resolve().parents[1] / "workflows"


def pr(**changes) -> dict:
    value = {
        "number": 7,
        "title": "Fix teardown",
        "body": "",
        "labels": [],
        "state": "open",
        "merged": False,
        "draft": False,
        "user": {"login": "zzstoatzz", "type": "User"},
        "author_association": "MEMBER",
        "head": {"sha": HEAD},
        "base": {"sha": BASE, "ref": "main"},
    }
    return {**value, **changes}


def result(**changes) -> dict:
    value = {
        "tier": "heavy",
        "outcome": "no_findings",
        "attacked": "Tried Ctrl-C teardown and every caller of the lifespan manager.",
        "result": "All clean on head; main fails the timeout case.",
        "requested_change": "",
        "checks": "Four probes on head and main.",
        "reason": "private detail",
    }
    return {**value, **changes}


class Reviews:
    def __init__(self, reviews: list[dict]):
        self.reviews = reviews

    def pages(self, path: str) -> list[dict]:
        assert path.endswith("/pulls/7/reviews")
        return self.reviews


def test_config_reads_plan_and_app():
    config = pr_review.review_config(
        {
            "pr_review": {
                "plan": {"flow_id": str(uuid4()), "version_id": str(uuid4())},
                "app": {
                    "app_id": 1,
                    "slug": "fastmcp-triage-reviewer",
                    "private_key_block": "key",
                },
            }
        }
    )
    assert config is not None and config.app.slug == "fastmcp-triage-reviewer"
    assert pr_review.review_config({}) is None


@pytest.mark.parametrize(
    ("changes", "why"),
    [
        ({}, None),
        ({"author_association": "OWNER"}, None),
        ({"state": "closed"}, "closed"),
        ({"draft": True}, "draft"),
        ({"title": "[DNM] Fix teardown"}, "held"),
        ({"labels": [{"name": "do-not-merge"}]}, "held"),
        # Only the title and labels hold a PR: prose in the body is not a marker.
        ({"body": "Iterate while the PR is a draft."}, None),
        ({"body": "DNM until the docs land"}, None),
        ({"user": {"login": "renovate[bot]", "type": "Bot"}}, "bot author"),
        ({"base": {"sha": BASE, "ref": "release/3.x"}}, "not based on main"),
        (
            {"author_association": "CONTRIBUTOR"},
            "contributor PR, reviewed with its issue",
        ),
    ],
)
def test_skip_reason(changes, why):
    assert pr_review.skip_reason(pr(**changes)) == why


def test_reviewed_at_reads_the_reviewers_latest_head():
    bot = {"login": "fastmcp-triage-reviewer[bot]"}
    github = Reviews(
        [
            {"id": 1, "user": bot, "commit_id": BASE},
            {"id": 3, "user": bot, "commit_id": HEAD},
            {"id": 4, "user": {"login": "someone"}, "commit_id": BASE},
        ]
    )
    assert pr_review.reviewed_at(github, 7, bot["login"]) == HEAD
    assert pr_review.reviewed_at(Reviews([]), 7, bot["login"]) is None


def test_review_text_carries_marker_tier_and_change():
    body = pr_review.review_text(
        7,
        HEAD,
        BASE,
        result(outcome="findings", requested_change="Shield the inner scope."),
    )
    first = body.split("\n\n", 1)[0]
    marker = MARKER.fullmatch(first)
    assert marker is not None and marker[2] == HEAD and marker[3] == BASE
    assert "**Heavy · findings.**" in body
    assert "Shield the inner scope." in body
    assert "private detail" not in body


@pytest.mark.parametrize(
    "changes",
    [
        {"outcome": "no_findings", "requested_change": "Change it."},
        {"outcome": "findings", "requested_change": ""},
        {"checks": "ran uv run pytest"},
        {"result": "head " + HEAD},
        {"attacked": "word " * 181},
    ],
)
def test_public_text_rules(changes):
    with pytest.raises(ValidationError):
        PrReview.model_validate(result(**changes))


def test_role_is_standalone_and_its_plan_is_built():
    assert OUTPUTS["pr_review"] is PrReview
    assert "pr_review" in STANDALONE_ROLES
    plan = json.loads((WORKFLOWS / "fastmcp-stack-pr_review.plan.json").read_text())
    node = plan["nodes"]["pr_review"]
    assert node["model"]["id"] == "gpt-6.1-sol"
    assert "pull/NUMBER/head" in node["objective"]
    skills = json.loads((WORKFLOWS / "stack-skills.json").read_text())
    assert ".agents/skills/adversarial-review/SKILL.md" in skills["roles"]["pr_review"]


class Comments:
    def __init__(self, comments: list[dict]):
        self.comments = comments
        self.posted: list[dict] = []

    def pages(self, path: str) -> list[dict]:
        assert path.endswith("/issues/7/comments")
        return self.comments

    def request(self, path: str, body: dict | None = None, *, method=None):
        assert method == "POST" and path.endswith("/issues/7/comments")
        assert body is not None
        self.posted.append(body)
        return {"id": 1}


def test_held_pr_gets_one_note():
    bot = "fastmcp-triage-reviewer[bot]"
    github = Comments([{"user": {"login": "someone"}, "body": pr_review.SKIP_NOTE}])
    assert pr_review.note_held(github, 7, bot)
    assert github.posted[0]["body"].startswith(pr_review.SKIP_NOTE)
    assert "do-not-merge" in github.posted[0]["body"]
    github.comments.append({"user": {"login": bot}, "body": github.posted[0]["body"]})
    assert not pr_review.note_held(github, 7, bot)
    assert len(github.posted) == 1

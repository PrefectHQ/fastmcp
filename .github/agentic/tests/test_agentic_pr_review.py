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
        ({"user": {"login": "renovate[bot]", "type": "Bot"}}, "bot author"),
        ({"base": {"sha": BASE, "ref": "release/3.x"}}, None),
        (
            {"base": {"sha": BASE, "ref": "published-docs"}},
            "not based on main or a release branch",
        ),
        (
            {"base": {"sha": BASE, "ref": "events-sources"}},
            "not based on main or a release branch",
        ),
        (
            {"author_association": "CONTRIBUTOR"},
            "contributor PR, reviewed with its issue",
        ),
    ],
)
def test_skip_reason(changes, why):
    assert pr_review.skip_reason(pr(**changes)) == why


def test_backports_are_judged_by_mains_skills():
    assert pr_review.skills_revision(pr()) == BASE
    backport = pr(base={"sha": BASE, "ref": "release/3.x"})
    assert pr_review.skills_revision(backport) == "main"


def test_catch_up_reviews_contributor_prs_but_still_honors_holds():
    contributor = pr(author_association="CONTRIBUTOR")
    assert pr_review.skip_reason(contributor, catch_up=True) is None
    held = pr(author_association="CONTRIBUTOR", title="[DNM] Fix teardown")
    assert pr_review.skip_reason(held, catch_up=True) == "held"
    bot = pr(user={"login": "renovate[bot]", "type": "Bot"})
    assert pr_review.skip_reason(bot, catch_up=True) == "bot author"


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

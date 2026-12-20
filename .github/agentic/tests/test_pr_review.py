import json
from pathlib import Path
from uuid import uuid4

import pytest
from pydantic import ValidationError

import flows.pr_review as pr_review
from flows.github import MARKER
from flows.plans import OUTPUTS, STANDALONE_ROLES, PrReview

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


def test_a_maintainer_with_private_membership_is_reviewed_on_open():
    # The review app saw #6940's author, an org member, as a contributor.
    contributor = pr(author_association="CONTRIBUTOR")

    assert pr_review.skip_reason(contributor, writes=lambda login: True) is None
    assert pr_review.skip_reason(contributor, writes=lambda login: False) == (
        "contributor PR, reviewed with its issue"
    )


def test_a_failed_write_access_lookup_counts_as_no_access():
    class Broken:
        def request(self, path):
            raise OSError("504")

    assert pr_review.writer(Broken(), "someone") is False


def test_a_review_that_github_fails_to_accept_is_posted_again():
    import urllib.error

    calls = []

    def publish():
        calls.append(1)
        if len(calls) < 3:
            raise urllib.error.HTTPError("u", 500, "Internal Server Error", {}, None)
        return {"review_id": 1}

    assert pr_review.with_retries(publish, sleep=lambda _: None) == {"review_id": 1}
    assert len(calls) == 3


def test_a_dropped_connection_while_posting_is_retried():
    import http.client

    calls = []

    def publish():
        calls.append(1)
        if len(calls) == 1:
            raise http.client.RemoteDisconnected("closed without response")
        return {"review_id": 1}

    assert pr_review.with_retries(publish, sleep=lambda _: None) == {"review_id": 1}
    assert len(calls) == 2


def test_a_rejected_review_is_not_retried():
    import urllib.error

    calls = []

    def publish():
        calls.append(1)
        raise urllib.error.HTTPError("u", 422, "Unprocessable", {}, None)

    with pytest.raises(urllib.error.HTTPError):
        pr_review.with_retries(publish, sleep=lambda _: None)
    assert len(calls) == 1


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
    assert body.split("-->\n\n")[2].startswith("**Needs changes.**")
    assert pr_review.review_state(body)[:2] == ("heavy", "findings")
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


def test_an_inconclusive_review_can_say_what_would_settle_it():
    # #6857: the reviewer couldn't conclude because the head conflicts with main,
    # and said so; rejecting that failed the whole review run instead.
    review = PrReview.model_validate(
        result(outcome="inconclusive", requested_change="Rebase onto main.")
    )
    body = pr_review.review_text(7, HEAD, BASE, review.model_dump(mode="json"))
    assert "Rebase onto main." in body


def test_role_is_standalone_and_its_plan_is_built():
    assert OUTPUTS["pr_review"] is PrReview
    assert "pr_review" in STANDALONE_ROLES
    plan = json.loads((WORKFLOWS / "fastmcp-stack-pr_review.plan.json").read_text())
    node = plan["nodes"]["pr_review"]
    assert node["model"]["id"] == "gpt-6.1-sol"
    assert "pull/NUMBER/head" in node["objective"]
    skills = json.loads((WORKFLOWS / "stack-skills.json").read_text())
    assert ".agents/skills/adversarial-review/SKILL.md" in skills["roles"]["pr_review"]


class Compare:
    def __init__(self, since: object, before: object = None):
        self.answers = {"since": since, "before": before or {"files": []}}
        self.asked: list[str] = []

    def request(self, path: str) -> object:
        self.asked.append(path)
        answer = self.answers["since" if path.endswith(HEAD) else "before"]
        if isinstance(answer, Exception):
            raise answer
        return answer


OLD = "c" * 40


def earlier(body: str = "", commit: str = OLD) -> dict:
    marker = f"<!-- fastmcp-triage-review:v1 pr:7 head:{commit} base:{BASE} -->"
    return {
        "id": 3,
        "commit_id": commit,
        "body": marker + "\n\n" + (body or "**Heavy · findings.** Broke teardown."),
    }


def changed(*names: str) -> list[dict]:
    return [
        {"filename": n, "status": "modified", "additions": 1, "deletions": 0}
        for n in names
    ]


def test_a_new_head_carries_the_last_review_and_what_changed_since():
    github = Compare(
        {"status": "ahead", "files": changed("src/a.py", "src/b.py", "src/main.py")},
        {"files": changed("src/a.py", "src/b.py")},
    )
    found = pr_review.previous_review(
        github, earlier(), HEAD, BASE, [{"path": "src/a.py"}]
    )
    assert f"repos/PrefectHQ/fastmcp/compare/{OLD}...{HEAD}" in github.asked
    assert found["previous_review"]["head_sha"] == OLD
    assert found["previous_review"]["tier"] == "heavy"
    assert found["previous_review"]["outcome"] == "findings"
    assert found["previous_review"]["said"].startswith("**Heavy · findings.**")
    # src/b.py was reverted since the review: still a change to check. main's
    # own changes, brought in by a merge, aren't the PR's.
    assert [f["path"] for f in found["changed_since"]] == ["src/a.py", "src/b.py"]


def test_first_review_and_same_head_carry_nothing():
    github = Compare({})
    assert pr_review.previous_review(github, None, HEAD, BASE, []) == {}
    assert pr_review.previous_review(github, earlier(commit=HEAD), HEAD, BASE, []) == {}
    assert github.asked == []


@pytest.mark.parametrize(
    "answer",
    [
        RuntimeError("404"),
        {"status": "behind"},
        # a force-push that dropped a reviewed fix: GitHub diffs from the merge
        # base, so the list would show only what was kept
        {"status": "diverged", "files": changed("docs/a.mdx")},
    ],
)
def test_an_uncomparable_head_gets_a_whole_review(answer):
    found = pr_review.previous_review(Compare(answer), earlier(), HEAD, BASE, [])
    assert "previous_review" in found and "changed_since" not in found


def test_an_inconclusive_review_never_narrows_the_next_one():
    github = Compare({"status": "ahead", "files": changed("src/a.py")})
    review = earlier("**Heavy · inconclusive.** Could not install the wheel.")
    found = pr_review.previous_review(
        github, review, HEAD, BASE, [{"path": "src/a.py"}]
    )
    assert found["previous_review"]["outcome"] == "inconclusive"
    assert "changed_since" not in found and github.asked == []


def test_review_state_reads_reviews_posted_before_the_hidden_line():
    legacy = "<!-- marker -->\n\n**Light · no findings.** Checked the parser."
    assert pr_review.review_state(legacy) == (
        "light",
        "no_findings",
        "**Light · no findings.** Checked the parser.",
    )
    assert pr_review.review_state("free text") == (None, None, "free text")

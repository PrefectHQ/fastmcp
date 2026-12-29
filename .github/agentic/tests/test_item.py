"""The item plan's code steps: how settle bins an outcome and what deliver writes."""

from __future__ import annotations

from copy import deepcopy

import pytest

from flows import item
from flows.github import EvidenceChanged
from flows.settings import Settings

BASE = "c" * 40
HEAD = "a" * 40


def evidence(prs: list[dict] | None = None) -> dict:
    return {
        "schema_version": 2,
        "complete": True,
        "base_sha": BASE,
        "issue": {"number": 7529, "title": "generate-cli", "labels": []},
        "comments": [],
        "timeline": [],
        "stacks": [],
        "prs": prs or [],
    }


def contribution(**changes) -> dict:
    return {
        "number": 7530,
        "state": "open",
        "draft": False,
        "merged": False,
        "head_sha": HEAD,
        "base_ref": "main",
        "labels": [],
        **changes,
    }


def state(value: dict | None = None, route: str = "triage") -> dict:
    return {
        "issue_number": 7529,
        "requested": {"issue_number": 7529, "mode": "mre", "verification_probes": {}},
        "branch": "main",
        "item": {
            "evidence": value or evidence(),
            "route": {
                "route": route,
                "pull_requests": [{"number": 7530}]
                if route == "review_existing"
                else [],
            },
            "group_rationale": "Triage",
        },
        "revision": "rev",
        "settings": {},
        "fence": 3,
        "worker": "item-7529-b1",
    }


def assessment(decision: str, **changes) -> dict:
    return {
        "decision": decision,
        "reason": "Because",
        "contract": "",
        "prior_art": [],
        "question": "",
        **changes,
    }


def reproduction(decision: str = "reproduced", **changes) -> dict:
    return {
        "decision": decision,
        "base_sha": BASE,
        "regression_patch": "",
        "command": "pytest",
        "observed": "fails",
        "contract": "",
        "source_paths": [],
        **changes,
    }


class Claims:
    def __init__(self) -> None:
        self.fences: dict[int, int] = {}
        self.released: list[tuple[int, str, int | None]] = []
        self.worker = "w"

    def release(self, number: int, destination: str) -> None:
        self.released.append((number, destination, self.fences.get(number)))

    def claim(self, number: int) -> None:
        self.fences[number] = 3

    def progress(self, number: int, phase: str) -> None:
        pass


@pytest.fixture
def steps(monkeypatch):
    """Stub the reads and writes around the steps; return what they did."""
    seen = {"kept": [], "claims": Claims(), "current": None}
    monkeypatch.setattr(item, "announce", lambda *_: None)
    monkeypatch.setattr(item, "_github", lambda: type("G", (), {"request": None})())
    monkeypatch.setattr(
        item.instructions,
        "load",
        lambda *_: {"triage_review_instructions": {"files": {}}},
    )
    monkeypatch.setattr(item, "assessment_context", lambda record: {"projected": 1})
    monkeypatch.setattr(
        item.gather, "collect", lambda *_: seen["current"] or evidence()
    )
    monkeypatch.setattr(item, "keep_settled", lambda *a: seen["kept"].append(a))
    monkeypatch.setattr(item, "work_claims", lambda *_: seen["claims"])
    monkeypatch.setattr(item, "load_settings", Settings)
    return seen


def test_a_recorded_decision_goes_to_the_reviewer(steps):
    result = item.settle(state(), assessment=assessment("evidence_needed"))
    assert result["pending"]["destination"] == "evidence"
    assert result["review_request"]["context"]["outcome"]["decision"] == (
        "evidence_needed"
    )


def test_an_assessment_environment_failure_is_delivered_as_operational(steps):
    result = item.settle(state(), assessment=assessment("environment_failure"))
    assert result["done"]["destination"] == "operational"
    # Not reviewed, not settled, and the claim is released.
    assert steps["claims"].released == [(7529, "operational", 3)]


def test_a_contribution_moving_before_review_is_delivered_as_stale(steps, monkeypatch):
    def moved(record):
        raise EvidenceChanged("Contribution changed while collecting revision evidence")

    monkeypatch.setattr(item, "assessment_context", moved)
    result = item.settle(state(), assessment=assessment("evidence_needed"))
    assert result["done"]["destination"] == "operational"
    assert result["done"]["result"]["status"] == "stale"
    assert steps["claims"].released == [(7529, "operational", 3)]


def test_no_assessment_at_all_is_operational(steps):
    result = item.settle(state())
    assert result["done"]["destination"] == "operational"
    assert "step before this one failed" in result["done"]["result"]["reason"]


def test_reproduction_is_binned_with_its_assessment(steps):
    result = item.settle(
        state(),
        assessment=assessment("reproduce"),
        reproduction=reproduction("not_reproduced"),
    )
    pending = result["pending"]
    assert pending["destination"] == "evidence"
    assert pending["result"]["assessment"]["decision"] == "reproduce"
    assert pending["result"]["decision"] == "not_reproduced"


def test_a_reproduction_on_another_baseline_is_operational(steps):
    result = item.settle(
        state(),
        assessment=assessment("reproduce"),
        reproduction=reproduction(base_sha="e" * 40),
    )
    assert result["done"]["destination"] == "operational"


def test_a_failed_reproduce_node_is_operational(steps):
    result = item.settle(state(), assessment=assessment("reproduce"))
    assert result["done"]["destination"] == "operational"
    assert "did not produce" in result["done"]["result"]["reason"]


def test_verification_outside_the_route_goes_to_a_maintainer(steps):
    result = item.settle(state(), assessment=assessment("existing_review"))
    assert result["pending"]["destination"] == "decisions"
    assert result["pending"]["result"]["decision"] == "maintainer"


def verified(status: str = "verification_recorded") -> dict:
    return {
        "pr_number": 7530,
        "head_sha": HEAD,
        "baseline_sha": BASE,
        "status": status,
    }


def test_verification_is_reviewed_and_a_main_move_keeps_it(steps):
    value = evidence([contribution()])
    moved = deepcopy(value)
    moved["base_sha"] = "e" * 40
    steps["current"] = moved
    checked = {
        "assessment": assessment("existing_review", verification_prs=[7530]),
        "verification": [verified()],
    }
    result = item.settle(state(value, "review_existing"), checked=checked)
    assert result["pending"]["destination"] == "existing_review"
    assert result["pending"]["result"]["status"] == "verification_recorded"


def test_a_label_a_bot_adds_during_verification_keeps_it(steps):
    value = evidence([contribution()])
    labeled = deepcopy(value)
    labeled["timeline"].append(
        {
            "event": "labeled",
            "label": {"name": "server"},
            "actor": {"login": "fastmcp-triage[bot]", "type": "Bot"},
        }
    )
    steps["current"] = labeled
    checked = {
        "assessment": assessment("existing_review", verification_prs=[7530]),
        "verification": [verified()],
    }
    result = item.settle(state(value, "review_existing"), checked=checked)
    assert result["pending"]["result"]["status"] == "verification_recorded"


def test_a_push_during_verification_runs_again_without_a_reviewer(steps):
    value = evidence([contribution()])
    pushed = deepcopy(value)
    pushed["prs"][0]["head_sha"] = "f" * 40
    steps["current"] = pushed
    checked = {
        "assessment": assessment("existing_review", verification_prs=[7530]),
        "verification": [verified()],
    }
    result = item.settle(state(value, "review_existing"), checked=checked)
    assert "review_request" not in result
    assert result["done"]["destination"] == "operational"
    assert result["done"]["result"]["status"] == "stale"


def test_a_verification_that_could_not_run_is_operational(steps):
    value = evidence([contribution()])
    checked = {
        "assessment": assessment("existing_review", verification_prs=[7530]),
        "verification": [verified("environment_failure")],
    }
    result = item.settle(state(value, "review_existing"), checked=checked)
    assert result["done"]["destination"] == "operational"


def review(decision: str = "maintainer") -> dict:
    return {
        "decision": decision,
        "reason": "Checked",
        "next_action": "Decide",
        "findings": [],
    }


def test_deliver_without_a_review_never_acts(steps):
    pending = {**state(), "destination": "decisions", "result": {"issue_number": 7529}}
    done = item.deliver(pending)["done"]
    assert done["destination"] == "operational"
    assert steps["claims"].released == [(7529, "operational", 3)]


def test_deliver_applies_the_review_and_keeps_the_outcome(steps):
    pending = {
        **state(),
        "destination": "evidence",
        "result": {"issue_number": 7529, **assessment("evidence_needed")},
    }
    done = item.deliver(pending, review("maintainer"))["done"]
    assert done["destination"] == "decisions"
    assert done["result"]["adversarial_review"]["decision"] == "maintainer"
    ((number, key, destination, *_),) = steps["kept"]
    assert (number, key, destination) == (7529, "rev", "decisions")


def test_a_stale_publication_keeps_the_reviews_already_posted(steps, monkeypatch):
    def publish(*_):
        raise EvidenceChanged("Issue changed", [{"pr_number": 7530}])

    monkeypatch.setattr(item, "publish", publish)
    value = evidence([contribution()])
    pending = {
        **state(value, "review_existing"),
        "settings": {
            "publish_reviews": True,
            "reviewer_app": {"app_id": 1, "slug": "r", "private_key_block": "k"},
        },
        "destination": "existing_review",
        "result": {"issue_number": 7529, "verification": [verified()]},
    }
    done = item.deliver(pending, review("review_existing"))["done"]
    delivery = done["result"]["review_delivery"]
    assert delivery["status"] == "superseded"
    assert done["result"]["published_reviews"] == [{"pr_number": 7530}]


def test_verify_holds_no_credentials(monkeypatch):
    from flows.plans import AGENTIC_DIR, build_code_plans

    plan = build_code_plans(AGENTIC_DIR / "workflows")["item"]["plan"]
    assert plan["nodes"]["verify"]["runtime"]["env"] == {}
    # Only deliver and the steps before the agents hold a writer's key.
    keyed = {
        name
        for name, node in plan["nodes"].items()
        if node["kind"] == "CodeNode" and node["runtime"]["env"]
    }
    assert keyed == {"prepare", "settle", "deliver"}


def test_a_failed_publication_is_retried_not_triaged(steps, monkeypatch):
    def publish(*_):
        raise RuntimeError("GitHub 502")

    monkeypatch.setattr(item, "publish", publish)
    value = evidence([contribution()])
    pending = {
        **state(value, "review_existing"),
        "settings": {
            "publish_reviews": True,
            "reviewer_app": {"app_id": 1, "slug": "r", "private_key_block": "k"},
        },
        "destination": "existing_review",
        "result": {"issue_number": 7529, "verification": [verified()]},
    }
    done = item.deliver(pending, review("review_existing"))["done"]
    assert done["destination"] == "operational"
    assert done["result"]["review_delivery"]["status"] == "failed"


def test_publication_survives_a_main_move_but_not_an_issue_change(steps, monkeypatch):
    from contextlib import nullcontext

    monkeypatch.setattr(item, "review_client", lambda *_: nullcontext("gh"))
    monkeypatch.setattr(item, "secret_sync", lambda *_: "key")
    monkeypatch.setattr(item, "claim_work", lambda *_: nullcontext())
    monkeypatch.setattr(item, "review_body", lambda *_: "body")

    def post_review(github, number, head, base, login, body, guard):
        guard()
        return {"status": "posted", "pr_number": number}

    monkeypatch.setattr(item, "post_review", post_review)
    settings = {
        "reviewer_app": {"app_id": 1, "slug": "reviewer", "private_key_block": "k"}
    }
    original = evidence([contribution()])
    result = {
        "issue_number": 7529,
        "verification": [
            {
                "pr_number": 7530,
                "status": "verification_recorded",
                "head_sha": HEAD,
                "baseline_sha": BASE,
            }
        ],
    }

    steps["current"] = {**deepcopy(original), "base_sha": "f" * 40}
    done = item.publish(settings, result, original, "main")
    assert done["posted"] == [{"status": "posted", "pr_number": 7530}]

    steps["current"] = {
        **deepcopy(original),
        "comments": [{"id": 9, "body": "actually it's a different bug"}],
    }
    with pytest.raises(EvidenceChanged):
        item.publish(settings, result, original, "main")


def test_micromamba_download_retries_and_checks_its_hash(monkeypatch):
    import hashlib
    import io
    import urllib.error

    good = b"micromamba archive"
    replies = [
        urllib.error.HTTPError(item.MICROMAMBA, 404, "Not Found", {}, None),
        good,
    ]

    def urlopen(url, timeout):
        reply = replies.pop(0)
        if isinstance(reply, Exception):
            raise reply
        return io.BytesIO(reply)

    monkeypatch.setattr(item.urllib.request, "urlopen", urlopen)
    monkeypatch.setattr(item.time, "sleep", lambda _: None)
    monkeypatch.setattr(item, "MICROMAMBA_SHA256", hashlib.sha256(good).hexdigest())
    assert item.micromamba() == good

    replies.append(b"something else")
    with pytest.raises(RuntimeError, match="pinned hash"):
        item.micromamba()


def test_prepare_releases_its_claim_when_collection_fails(steps, monkeypatch):
    def moved(*_):
        raise item.gather.EvidenceError("Contribution changed during collection")

    monkeypatch.setattr(item.gather, "collect", moved)
    with pytest.raises(item.gather.EvidenceError):
        item.prepare({"issue_number": 7529, "key": "k"}, {})
    assert steps["claims"].released == [(7529, "operational", 3)]

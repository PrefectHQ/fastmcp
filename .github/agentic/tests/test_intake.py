from contextlib import nullcontext
from copy import deepcopy
from types import SimpleNamespace
from uuid import uuid4

import pytest

from flows import triage
from flows.assessment import publication_revision
from flows.github import (
    directly_addresses,
    evidence_revision,
    held,
    route_intake,
)
from flows.runtime import Runtime


@pytest.fixture
def evidence():
    return {
        "schema_version": 2,
        "complete": True,
        "collected_at": "2026-10-21T00:00:00Z",
        "base_sha": "a" * 40,
        "issue": {
            "number": 2692,
            "state": "open",
            "labels": [],
            "assignees": [],
            "user": {"login": "reporter"},
            "updated_at": "2026-10-20T00:00:00Z",
        },
        "comments": [],
        "timeline": [],
        "prs": [],
        "reactions": [],
    }


def comment(number, date, body, login="reporter", kind="User"):
    return {
        "id": number,
        "created_at": date,
        "body": body,
        "user": {"login": login, "type": kind},
    }


@pytest.mark.parametrize("revision", [evidence_revision, publication_revision])
def test_unrelated_repository_activity_does_not_invalidate_contribution(
    evidence, revision
):
    original = {
        **evidence,
        "stacks": [],
        "timeline": [
            {
                "event": "cross-referenced",
                "source": {
                    "issue": {
                        "number": 7,
                        "state": "open",
                        "repository": {
                            "id": 1,
                            "full_name": "PrefectHQ/fastmcp",
                            "stargazers_count": 28161,
                            "pushed_at": "2026-10-21T15:23:00Z",
                        },
                    }
                },
            }
        ],
    }
    original["prs"] = [{"number": 9, "timeline": deepcopy(original["timeline"])}]
    refreshed = deepcopy(original)
    for timeline in (refreshed["timeline"], refreshed["prs"][0]["timeline"]):
        repository = timeline[0]["source"]["issue"]["repository"]
        repository["stargazers_count"] += 1
        repository["pushed_at"] = "2026-10-21T16:28:29Z"
    assert revision(original) == revision(refreshed)
    assert (
        original["timeline"][0]["source"]["issue"]["repository"]["stargazers_count"]
        == 28161
    )
    changed = deepcopy(refreshed)
    changed["timeline"][0]["source"]["issue"]["state"] = "closed"
    assert revision(original) != revision(changed)
    changed = deepcopy(refreshed)
    changed["prs"][0]["timeline"][0]["source"]["issue"]["repository"]["id"] = 2
    assert revision(original) != revision(changed)


def test_intake_never_rejects_a_report_for_missing_labels(evidence):
    assert route_intake(evidence)["route"] == "triage"
    evidence["issue"]["labels"] = ["enhancement", "low-priority", "auth"]
    result = route_intake(evidence)
    assert result["route"] == "triage"
    assert result["areas"] == ["auth"]
    assert result["label_writes"] == []


def test_closed_gate_contribution_is_reviewed_without_new_fix(evidence):
    evidence["prs"] = [
        {
            "number": 1,
            "body": "Fixes #2692",
            "state": "closed",
            "merged": False,
            "labels": ["missing-issue-link"],
            "draft": False,
        }
    ]
    result = route_intake(evidence)
    assert result["route"] == "review_existing"
    assert result["pull_requests"] == [
        {"number": 1, "state": "closed", "held": False, "merged": False}
    ]


@pytest.mark.parametrize(
    "body",
    [
        "Fixes #26920",
        "Fixes other/repo#2692",
        "References #2692",
        "Fixes https://github.com/other/repo/issues/2692",
    ],
)
def test_related_or_foreign_references_need_semantic_matching(body):
    assert not directly_addresses(body, 2692)


@pytest.mark.parametrize(
    "body",
    [
        "Closes: #2692",
        "Fixes PrefectHQ/fastmcp#2692",
        "Resolves https://github.com/PrefectHQ/fastmcp/issues/2692",
    ],
)
def test_explicit_fixing_references_route_without_model(body):
    assert directly_addresses(body, 2692)


@pytest.mark.parametrize(
    "pr",
    [
        {"draft": True},
        {"title": "[DNM] fix"},
        {"body": "DO NOT MERGE"},
        {"labels": ["DON'T MERGE"]},
        {"labels": ["dont-merge"]},
    ],
)
def test_hold_survives_title_body_labels_and_draft_metadata(pr):
    assert held(pr)


@pytest.mark.parametrize(
    "marking",
    ["Found 2 possible duplicate issues:", "Found 1 possible duplicate issue:"],
)
@pytest.mark.parametrize(
    "activity", ["comment", "reaction", "reopened", "previous_closure"]
)
def test_duplicate_human_intervention_cannot_repeat_pruning(
    evidence, activity, marking
):
    evidence["issue"]["labels"] = ["potential-duplicate", "invalid"]
    evidence["comments"] = [
        comment(1, "2026-10-15T00:00:00Z", marking, "marvin", "Bot")
    ]
    if activity == "comment":
        evidence["comments"].append(
            comment(2, "2026-10-16T00:00:00Z", "Different bug", "another-human")
        )
    elif activity == "reaction":
        evidence["reactions"] = [{"comment_id": 1, "content": "confused"}]
    elif activity == "reopened":
        evidence["timeline"] = [
            {"event": "reopened", "created_at": "2026-10-17T00:00:00Z"}
        ]
    else:
        evidence["comments"].append(
            comment(
                2,
                "2026-10-18T00:00:00Z",
                "Closing this issue as a duplicate",
                "marvin",
                "Bot",
            )
        )
    result = route_intake(evidence)
    assert result["route"] == "triage"
    assert result["human_intervention"]


def test_mre_response_invalidates_waiting_route(evidence):
    evidence["issue"]["labels"] = ["needs MRE"]
    evidence["timeline"] = [
        {
            "event": "labeled",
            "created_at": "2026-10-20T00:00:00Z",
            "label": {"name": "needs MRE"},
        }
    ]
    assert route_intake(evidence)["route"] == "evidence_needed"
    evidence["comments"].append(comment(2, "2026-10-21T00:00:00Z", "Here is a repro"))
    assert route_intake(evidence)["route"] == "triage"


def test_failed_retrieval_is_an_operational_retry(evidence):
    evidence["complete"] = False
    assert route_intake(evidence)["route"] == "retry"


def test_evidence_cache_survives_scan_but_invalidates_new_information(evidence):
    original = evidence_revision(evidence)
    evidence["collected_at"] = "2026-10-22T00:00:00Z"
    assert evidence_revision(evidence) == original
    for field, value in [
        ("base_sha", "b" * 40),
        ("comments", [comment(1, "2026-10-21T00:00:00Z", "New evidence")]),
    ]:
        changed = deepcopy(evidence)
        changed[field] = value
        assert evidence_revision(changed) != original
    evidence["issue"]["labels"].append("needs MRE")
    assert evidence_revision(evidence) != original


def test_security_routes_before_public_contribution_review(evidence):
    evidence["issue"]["labels"] = ["security"]
    evidence["prs"] = [{"body": "Fixes #2692"}]
    assert route_intake(evidence)["route"] == "restricted_review"


def test_intake_labels_admitted_issues_before_running_them(monkeypatch):
    """A run that fails must still leave the issue where follow-through looks (#6814)."""
    from uuid import uuid4

    from flows import triage
    from flows.github import Intake

    calls = []
    plan = {
        "phase": "admitted",
        "batch": {
            "groups": [{"items": [{"issue_number": 6796}]}],
            "expires_at": "2999-01-01T00:00:00+00:00",
        },
    }
    monkeypatch.setattr(triage, "admit", lambda *_: plan)
    monkeypatch.setattr(triage, "claim_work", lambda *_: nullcontext())
    monkeypatch.setattr(
        triage,
        "admission_labels",
        lambda numbers, *_: [
            {"issue_number": n, "label": "needs:triage"} for n in numbers
        ],
    )

    def write_labels(owner, scope, runtime, writes):
        calls.append(("labels", scope.endswith("-admission"), writes()))

    def dispatch(_):
        calls.append(("dispatch",))
        raise ValueError("corrupt patch")

    monkeypatch.setattr(triage, "write_labels", write_labels)
    monkeypatch.setattr(triage, "dispatch", dispatch)
    monkeypatch.setattr(triage, "finish", lambda *_: {"review": None})

    triage.triage(Intake(issues=[6796]), None, uuid4())

    assert calls == [
        ("labels", True, [{"issue_number": 6796, "label": "needs:triage"}]),
        ("dispatch",),
    ]


def test_a_burst_is_held_on_github_not_dropped(monkeypatch):
    """Burst-guarded issues still get `needs:triage`, so follow-through picks them up."""
    from uuid import uuid4

    from flows import triage
    from flows.github import Intake

    calls = []
    monkeypatch.setattr(
        triage,
        "admission_labels",
        lambda numbers, *_: [
            {"issue_number": n, "label": "needs:triage"} for n in numbers
        ],
    )
    monkeypatch.setattr(
        triage,
        "write_labels",
        lambda owner, scope, runtime, writes: calls.append(writes()),
    )

    triage.hold_burst(Intake(issues=[7004], sender="someone"), None, uuid4())

    assert calls == [[{"issue_number": 7004, "label": "needs:triage"}]]
    # Follow-through's re-entry carries no sender, so the burst guard never stops it.
    assert Intake(issues=[7004]).sender is None


def intake_run(monkeypatch, *, version, pinned, config=None):
    """Run intake as deployed from `version` with an automation pinned to `pinned`.

    Returns what reached triage: (config, runtime), or None when intake skipped it."""
    run = SimpleNamespace(
        id=uuid4(),
        deployment_id=uuid4(),
        deployment_version=version,
        work_pool_name="managed",
    )
    deployment = SimpleNamespace(
        name="cloud-triage-intake", global_concurrency_limit=SimpleNamespace(limit=8)
    )
    client = SimpleNamespace(read_deployment=lambda _: deployment)
    used = []
    monkeypatch.setattr(
        triage.FlowRunContext, "get", lambda: SimpleNamespace(flow_run=run)
    )
    monkeypatch.setattr(triage, "get_client", lambda **_: nullcontext(client))
    monkeypatch.setattr(triage, "ignore_denounced", lambda *_: [])
    monkeypatch.setattr(triage, "claim_work", lambda *_: nullcontext())
    monkeypatch.setattr(
        triage,
        "triage",
        lambda config, runtime, *_: used.append((config, runtime)) or {},
    )
    triage.triage_intake.fn(
        config or triage.Intake(queue="events", issues=[7662]),
        Runtime(source_sha=pinned),
    )
    return used[0] if used else None


def test_an_event_during_a_deploy_runs_on_the_new_commit(monkeypatch):
    new, old = "b" * 40, "a" * 40
    _, runtime = intake_run(monkeypatch, version=new, pinned=old)
    assert runtime.source_sha == new


@pytest.mark.parametrize(
    ("author", "triaged"),
    [
        ({"login": "contributor", "type": "User"}, True),
        ({"login": "maintainer", "type": "User"}, False),
        ({"login": "dependabot[bot]", "type": "Bot"}, False),
        (None, True),  # GitHub couldn't say whose PR it is
    ],
)
def test_a_maintainer_push_is_triaged_only_on_a_contributors_pr(
    monkeypatch, author, triaged
):
    """The PR reviewer leaves a contributor's PR to intake (seen on #7745)."""

    def read(path):
        if path.endswith("/permission"):
            role = "write" if "/maintainer/" in path else "read"
            return {"permission": role, "role_name": role}
        return author and {"user": author}

    contributed, maintainer = triage.contributed, triage.maintainer
    monkeypatch.setattr(triage, "contributed", lambda number: contributed(number, read))
    monkeypatch.setattr(triage, "maintainer", lambda login: maintainer(login, read))
    sha = "b" * 40
    reached = intake_run(
        monkeypatch,
        version=sha,
        pinned=sha,
        config=triage.Intake(queue="events", pull_requests=[7745], sender="maintainer"),
    )

    assert (reached is not None) == triaged
    if reached:
        # The burst guard counts what a sender opened, so it doesn't apply here.
        assert reached[0].sender is None


def test_intake_refuses_a_deployment_without_a_commit(monkeypatch):
    with pytest.raises(ValueError, match="source_sha"):
        intake_run(monkeypatch, version=None, pinned="a" * 40)


def test_a_denounced_persons_issue_is_still_triaged_when_closing_it_is_off(monkeypatch):
    monkeypatch.setattr(
        triage, "load_standing", lambda: lambda _: {"standing": "denounced"}
    )
    monkeypatch.setattr(
        triage,
        "ignored_items",
        lambda numbers, *_: [{"issue_number": n, "author": "a"} for n in numbers],
    )
    monkeypatch.setattr(
        triage.Variable, "get", lambda *_, **__: {"github_writes": "dry_run"}
    )
    monkeypatch.setattr(triage, "retain_markdown", lambda *_: None)

    config = triage.Intake(issues=[7])
    assert triage.ignore_denounced(config, Runtime(source_sha="b" * 40), uuid4()) == []

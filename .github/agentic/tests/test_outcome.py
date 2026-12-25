import subprocess
from uuid import uuid4

import pytest
from pydantic import ValidationError

import flows.triage as triage
from flows.github import Intake, next_steps
from flows.triage import announce, maintainer

# Trimmed from retained controller review bins.
REVIEW = {
    "bins": {
        "existing_review": [
            {
                "issue_number": 6303,
                "route": {
                    "route": "review_existing",
                    "pull_requests": [
                        {
                            "number": 6309,
                            "held": False,
                            "merged": False,
                            "state": "closed",
                        }
                    ],
                },
                "verification": [
                    {"pr_number": 6309, "status": "verification_recorded"}
                ],
                "status": "verification_recorded",
                "merge_ready": False,
            }
        ],
        "decisions": [
            {
                "issue_number": 6316,
                "decision": "maintainer",
                "reason": "The report describes a credible production limitation.",
                "question": "Should FastMCP add and maintain a supported TasksExtension customization seam for alternate Docket Workers, given the reported ElastiCache Serverless Valkey limitation?",
                "verification_prs": [],
            },
            {
                "issue_number": 6295,
                "reason": "Security-labeled report requires restricted review",
                "route": {"route": "restricted_review"},
            },
        ],
        "pruning": [
            {
                "issue_number": 6344,
                "decision": "prune",
                "reason": "The request is promotional rather than a FastMCP defect. Maintaining vendor-specific instructions would create drift.",
                "question": "Confirm whether to close this promotional catalog request.",
                "verification_prs": [],
            }
        ],
        "evidence": [{"issue_number": 6400, "reason": "Needs a concrete reproduction"}],
        "unchanged": [{"issue_number": 6401, "reason": "Closed"}],
        "operational": [{"issue_number": 6402, "reason": "Verification setup failed"}],
    }
}


def step(name, item, live=None):
    (line,) = next_steps({"bins": {name: [{"issue_number": 9, **item}]}}, live).values()
    return line


def test_next_steps_cover_only_items_waiting_on_a_maintainer():
    assert next_steps(REVIEW) == {
        6303: "review PR #6309",
        6316: "Should FastMCP add and maintain a supported TasksExtension…",
        6295: "Security-labeled report requires restricted review",
        6344: "close? The request is promotional rather than a FastMCP defect.",
        6400: "needs repro info: Needs a concrete reproduction",
    }


def test_next_step_prefers_verified_then_open_pull_requests():
    route = {
        "pull_requests": [
            {"number": 1, "state": "closed"},
            {"number": 2, "state": "open"},
        ]
    }
    verified = [{"pr_number": n} for n in (5, 3, 5, 4, 6)]
    assert step("existing_review", {"route": route}) == "review PR #2"
    assert (
        step("existing_review", {"route": route, "verification": verified})
        == "review PRs #5, #3, #4"
    )
    assert step("existing_review", {"route": {}}) == "review the linked contribution"


@pytest.mark.parametrize(
    "review,recorded",
    [
        (REVIEW, True),
        ({"bins": {"unchanged": REVIEW["bins"]["unchanged"]}}, False),
        ({"bins": {"operational": REVIEW["bins"]["operational"]}}, False),
        (None, False),
    ],
)
def test_announce_records_next_steps_without_posting(monkeypatch, review, recorded):
    calls = []
    posted = []
    monkeypatch.setattr(triage, "record_next_step", lambda *args: calls.append(args))
    monkeypatch.setattr(triage, "emit_event", lambda **event: posted.append(event))
    monkeypatch.setattr(triage, "live_item", lambda number: None)
    owner = uuid4()
    announce(owner, {"review": review})
    assert posted == []
    if not recorded:
        assert calls == []
        return
    assert calls == [
        (owner, number, line)
        for number, line in next_steps(REVIEW, lambda number: None).items()
    ]


@pytest.mark.parametrize(
    "grant,expected",
    [
        ({"permission": "admin", "role_name": "admin"}, True),
        ({"permission": "write", "role_name": "maintain"}, True),
        ({"permission": "write", "role_name": "write"}, True),
        ({"permission": "read", "role_name": "triage"}, False),
        ({"permission": "read", "role_name": "read"}, False),
    ],
)
def test_maintainer_senders_have_write_access(grant, expected):
    paths = []

    def read(path):
        paths.append(path)
        return grant

    assert maintainer("zzstoatzz", read) is expected
    assert paths == ["repos/PrefectHQ/fastmcp/collaborators/zzstoatzz/permission"]


@pytest.mark.parametrize(
    "error",
    [
        RuntimeError("gh api exited 1: HTTP 403"),
        subprocess.TimeoutExpired("gh", 60),
        ValueError("Expecting value"),
    ],
)
def test_permission_lookup_failure_still_triages(error):
    def read(path):
        raise error

    assert maintainer("contributor", read) is False
    assert maintainer("contributor", lambda path: None) is False


def test_intake_sender_is_a_github_login():
    assert Intake().sender is None
    assert Intake(sender="zzstoatzz").sender == "zzstoatzz"
    for invalid in ("", "-leading", "has space", "bot[bot]"):
        with pytest.raises(ValidationError):
            Intake(sender=invalid)


def test_evidence_says_what_the_reproduction_found():
    assert (
        step(
            "evidence",
            {
                "decision": "reproduced",
                "observed": "Missing path param raises ValueError. More detail.",
                "next_step": "Fix OpenAPITool.run to raise ValidationError for user_id.",
            },
        )
        == "reproduced: Fix OpenAPITool.run to raise ValidationError for user_id."
    )
    assert (
        step("evidence", {"decision": "not_reproduced", "observed": "Works on main."})
        == "could not reproduce: Works on main."
    )
    assert step("evidence", {"decision": "evidence_needed"}) == "needs repro info"


def test_reproduced_issue_names_who_offered_a_fix():
    line = step(
        "evidence",
        {
            "decision": "reproduced",
            "observed": "Nested query values are sent as Python repr.",
            "assessment": {"fix_offered_by": "someone"},
        },
    )
    assert line.startswith("reproduced, @someone offered a fix: Nested query values")


def test_decision_without_question_or_reason_is_never_blank():
    assert step("decisions", {}) == "needs a maintainer decision"
    assert step("decisions", {"next_step": "Pick A or B."}) == "Pick A or B."


def live_from(items):
    return lambda number: items.get(number)


def gated(author):
    return {
        "state": "closed",
        "user": {"login": author},
        "labels": [{"name": "missing-issue-link"}],
        "pull_request": {"merged_at": None},
    }


def test_live_state_rewrites_stale_pull_request_advice():
    item = {"verification": [{"pr_number": 5}]}
    open_issue = {"state": "open"}

    # Closed by the issue-link gate before the outcome went out.
    live = live_from({9: open_issue, 5: gated("xDipzz")})
    assert (
        step("existing_review", item, live)
        == "PR #5 is gate-closed: assign @xDipzz to reopen it, or decline"
    )
    # Merged since intake.
    merged = {"state": "closed", "pull_request": {"merged_at": "2026-11-18T00:00:00Z"}}
    live = live_from({9: open_issue, 5: merged})
    assert step("existing_review", item, live) == "PR #5 merged: close the issue"
    # Still open.
    live = live_from({9: open_issue, 5: {"state": "open", "pull_request": {}}})
    assert step("existing_review", item, live) == "review PR #5"
    # Unreadable state falls back to what intake saw.
    assert step("existing_review", item, live_from({})) == "review PR #5"


def test_live_state_drops_issues_closed_since_intake():
    review = {"bins": {"evidence": [{"issue_number": 9}]}}
    assert next_steps(review, live_from({9: {"state": "closed"}})) == {}


def test_an_unchanged_issue_still_labeled_for_triage_keeps_its_next_step():
    # #7523: a skipped CVE request kept `needs:triage` with no next step, so the
    # health check called the hand-off missing.
    review = {
        "bins": {
            "unchanged": [
                {
                    "issue_number": 7523,
                    "next_step": "Request CVE IDs on both advisories.",
                },
                {"issue_number": 8, "next_step": "Nothing to do."},
            ]
        }
    }
    labeled = {7523: [{"name": "needs:triage"}], 8: []}

    def live(number):
        return {"state": "open", "labels": labeled[number]}

    assert next_steps(review, live) == {7523: "Request CVE IDs on both advisories."}

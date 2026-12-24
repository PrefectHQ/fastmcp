from __future__ import annotations

import json
from copy import deepcopy
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from threading import Thread
from urllib.request import urlopen

import pytest

from flows.runtime import (
    checks,
    comparison,
    contributions,
    project_assessment,
)

BASE, REVIEW, HEAD = (letter * 40 for letter in "abc")


@pytest.fixture
def source():
    responses = {}

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            value = responses.get(self.path)
            self.send_response(200 if value is not None else 404)
            self.end_headers()
            self.wfile.write(json.dumps(value).encode())

        def log_message(self, *args):
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = Thread(target=server.serve_forever, daemon=True)
    thread.start()

    def read(endpoint):
        with urlopen(
            f"http://127.0.0.1:{server.server_port}/{endpoint}", timeout=2
        ) as response:
            return json.load(response)

    try:
        yield responses, read
    finally:
        server.shutdown()
        thread.join()
        server.server_close()


def change(patch):
    return {
        "status": "ahead",
        "ahead_by": 1,
        "total_commits": 1,
        "commits": [{"sha": HEAD, "commit": {"message": "Fix reviewed binding"}}],
        "files": [{"filename": "source.py", "status": "modified", "patch": patch}],
    }


@pytest.mark.parametrize("state", ["open", "closed"])
def test_original_review_revision_and_human_history_survive_projection(source, state):
    responses, read = source
    responses[f"/repos/PrefectHQ/fastmcp/compare/{BASE}...{HEAD}?per_page=100"] = (
        change("+current implementation")
    )
    responses[f"/repos/PrefectHQ/fastmcp/compare/{REVIEW}...{HEAD}?per_page=100"] = (
        change("-ForwardRef('Root')\n+ForwardRef(enclosing_class)")
    )
    responses["/repos/PrefectHQ/fastmcp/pulls/10"] = {
        "head": {"sha": HEAD},
        "updated_at": "now",
    }
    raw = {
        "complete": True,
        "issue": {"number": 1},
        "comments": [
            {
                "id": 1,
                "body": "Superseded by #10, not a rejection.",
                "user": {"login": "maintainer"},
            }
        ],
        "timeline": [
            {
                "event": "reopened",
                "actor": {"login": "maintainer"},
                "source": {"issue": {"number": 10, "body": "redundant" * 10000}},
            }
        ],
        "prs": [
            {
                "number": 10,
                "state": state,
                "merged": False,
                "base_sha": BASE,
                "head_sha": HEAD,
                "updated_at": "now",
                "reviews": [],
                "review_comments": [
                    {
                        "body": "Root binding is broken",
                        "commit_id": HEAD,
                        "original_commit_id": REVIEW,
                    }
                ],
            }
        ],
    }
    original = deepcopy(raw)
    result = project_assessment(
        {"evidence": raw, "route": {"held": True}, "group_rationale": "schemas"}, read
    )
    pr = result["evidence"]["prs"][0]
    delta = pr["revision_evidence"]["changes_since_review"][0]
    assert delta["base_sha"] == REVIEW
    assert "+ForwardRef(enclosing_class)" in delta["files"][0]["patch"]
    assert delta["complete"] and not delta["tests_executed"]
    assert result["route"]["held"]
    assert result["evidence"]["comments"][0]["body"] == raw["comments"][0]["body"]
    assert result["evidence"]["timeline"][0]["event"] == "reopened"
    assert len(json.dumps(result)) < len(json.dumps(raw)) / 10
    assert raw == original
    responses["/repos/PrefectHQ/fastmcp/pulls/10"]["head"]["sha"] = BASE
    with pytest.raises(ValueError, match="changed"):
        project_assessment(
            {"evidence": raw, "route": {}, "group_rationale": "schemas"}, read
        )


def test_truncated_comparison_never_claims_complete_review(source):
    responses, read = source
    endpoint = f"/repos/PrefectHQ/fastmcp/compare/{REVIEW}...{HEAD}?per_page=100"
    responses[endpoint] = change("+large patch")
    result = comparison(read, REVIEW, HEAD, 1)
    assert not result["complete"]
    assert result["omitted_patches"] == ["source.py"]
    assert result["files"][0]["patch_unavailable"] == "budget"
    responses[endpoint]["files"][0].pop("patch")
    assert not comparison(read, REVIEW, HEAD, 100)["complete"]
    responses[endpoint] = {**change("+fixed"), "total_commits": 101}
    assert not comparison(read, REVIEW, HEAD, 100)["complete"]


def test_missing_checks_and_failed_gates_cannot_become_green():
    assert checks({"head_sha": HEAD})["absent"]
    result = checks(
        {
            "head_sha": HEAD,
            "checks": [
                {"name": "tests", "conclusion": "success"},
                {"name": "issue-gate", "conclusion": "failure"},
            ],
        }
    )
    assert not result["absent"]
    assert result["check_counts"] == {"success": 1, "failure": 1}
    assert result["checks"] == [{"name": "issue-gate", "conclusion": "failure"}]


def test_comparison_metadata_cannot_overrun_the_model_context(source):
    responses, read = source
    endpoint = f"/repos/PrefectHQ/fastmcp/compare/{REVIEW}...{HEAD}?per_page=100"
    responses[endpoint] = {
        **change("+fixed"),
        "total_commits": 100,
        "commits": [
            {"sha": f"{n:040x}", "commit": {"message": "Long history\n" * 500}}
            for n in range(100)
        ],
    }
    result = comparison(read, REVIEW, HEAD, 12000)
    assert len(json.dumps(result).encode()) <= 16096
    assert result["complete"] is False
    assert result["base_sha"] == REVIEW and result["head_sha"] == HEAD
    assert result["comparison_url"].endswith(f"{REVIEW}...{HEAD}")
    assert result["details_omitted"] == "comparison_exceeds_context_budget"
    assert result["total_commits"] == 100
    assert result["returned_file_count"] == 1
    assert not result["tests_executed"]


def test_title_search_matches_do_not_block_an_issue_with_few_linked_prs():
    def pr(number, linked, updated):
        row = {"number": number, "updated_at": f"2026-11-0{updated}T00:00:00Z"}
        return row if linked else {**row, "discussion_collected": False}

    prs = [pr(3, True, 1)] + [pr(n, False, n - 10) for n in range(11, 18)]
    evidence = {}
    kept = contributions(prs, evidence)
    assert [row["number"] for row in kept] == [3, 13, 14, 15, 16, 17]
    assert evidence["omitted_search_matches"] == [11, 12]


def test_many_linked_prs_are_bounded_instead_of_failing():
    def pr(number, state, updated, merged=False):
        return {
            "number": number,
            "state": state,
            "merged": merged,
            "updated_at": f"2026-11-0{updated}T00:00:00Z",
        }

    prs = [
        pr(1, "closed", 1),
        pr(2, "closed", 2),
        pr(3, "closed", 3),
        pr(4, "open", 1),
        pr(5, "closed", 1, merged=True),
        pr(6, "closed", 4),
        pr(7, "closed", 5),
        pr(8, "closed", 6),
    ]
    evidence = {}
    kept = contributions(prs, evidence)
    assert [row["number"] for row in kept] == [3, 4, 5, 6, 7, 8]
    assert evidence["other_linked_prs"] == [
        {"number": 1, "state": "closed", "merged": False},
        {"number": 2, "state": "closed", "merged": False},
    ]


def test_contribution_moving_during_collection_is_a_requeued_change():
    # Stale evidence is requeued quietly; it must not page as a skipped issue.
    from flows.github import EvidenceChanged
    from flows.runtime import revisions
    from flows.triage import attention

    def read(path):
        if path.endswith("/pulls/7"):
            return {"head": {"sha": "f" * 40}, "updated_at": "later"}
        return {"status": "ahead", "files": [], "commits": [], "total_commits": 0}

    pr = {"number": 7, "head_sha": "e" * 40, "base_sha": "d" * 40, "updated_at": "x"}
    with pytest.raises(EvidenceChanged):
        revisions(pr, read)
    review = {"bins": {"operational": [{"issue_number": 1, "status": "stale"}]}}
    assert attention(review, {1}) == []


def test_activity_on_the_same_head_keeps_revision_evidence():
    # A comment, label or our own review moves updated_at but not the diffs.
    from flows.runtime import revisions

    def read(path):
        if path.endswith("/pulls/7"):
            return {"head": {"sha": "e" * 40}, "updated_at": "later"}
        return {"status": "ahead", "files": [], "commits": [], "total_commits": 0}

    pr = {"number": 7, "head_sha": "e" * 40, "base_sha": "d" * 40, "updated_at": "x"}
    assert revisions(pr, read)["current_diff"]["head_sha"] == "e" * 40


def test_fixing_and_canonical_prs_outrank_prs_that_only_mention_the_issue():
    def pr(number, body="Related to #1", **extra):
        return {
            "number": number,
            "state": "open",
            "merged": False,
            "body": body,
            "updated_at": f"2026-11-0{number % 10}T00:00:00Z",
            **extra,
        }

    prs = [pr(n) for n in range(11, 17)] + [
        pr(2, state="closed", body="Fixes #1"),
        pr(3, state="closed", body="", canonical_references=[{"source_pr": 2}]),
    ]
    prs[-2]["state"] = "closed"
    evidence = {"issue": {"number": 1}}
    kept = contributions(prs, evidence)
    assert [row["number"] for row in kept] == [2, 3, 13, 14, 15, 16]
    assert [row["number"] for row in evidence["other_linked_prs"]] == [11, 12]


def budget_case(responses, states, comment):
    raw = {
        "complete": True,
        "issue": {"number": 1},
        "comments": [{"id": 1, "body": comment, "user": {"login": "reporter"}}],
        "timeline": [],
        "prs": [],
    }
    for number, state in enumerate(states, start=10):
        head = f"{number:040d}"
        responses[f"/repos/PrefectHQ/fastmcp/compare/{BASE}...{head}?per_page=100"] = (
            change("+" + "x" * 20000)
        )
        responses[f"/repos/PrefectHQ/fastmcp/pulls/{number}"] = {
            "head": {"sha": head},
            "updated_at": "now",
        }
        raw["prs"].append(
            {
                "number": number,
                "state": state,
                "merged": False,
                "base_sha": BASE,
                "head_sha": head,
                "updated_at": "now",
                "body": "Fixes #1",
                "reviews": [],
                "review_comments": [],
            }
        )
    return {"evidence": raw, "route": {}, "group_rationale": "budget"}


def test_closed_attempt_diffs_give_way_before_the_budget_fails(source):
    responses, read = source
    item = budget_case(responses, ["closed"] * 5 + ["open"], "x" * 100000)
    result = project_assessment(item, read)
    prs = {pr["number"]: pr for pr in result["evidence"]["prs"]}
    omitted = result["evidence"]["omitted_revision_evidence"]
    assert len(json.dumps(result).encode()) <= 160000
    assert omitted and omitted == list(range(10, 10 + len(omitted)))
    assert all("revision_evidence" not in prs[n] for n in omitted)
    assert "revision_evidence" in prs[15]


def test_context_still_fails_when_closed_diffs_are_not_enough(source):
    responses, read = source
    item = budget_case(responses, ["closed", "open"], "x" * 170000)
    with pytest.raises(ValueError, match="160 KB"):
        project_assessment(item, read)

import pytest

from flows import proof as proofs
from flows.proof import changes_requested, ci_problem, not_ready, proof, prove, why_not

HEAD = "a" * 40
BOT = "reviewer[bot]"


def pull(**changes) -> dict:
    return {
        "number": 1,
        "title": "Fix it",
        "body": "",
        "user": {"login": "someone", "type": "User"},
        "base": {"ref": "main"},
        "head": {"sha": HEAD},
        "labels": [{"name": "bug"}],
        "mergeable": True,
        **changes,
    }


def evidence(number: int = 1, **changes) -> dict:
    return {
        "number": number,
        "kind": "pr",
        "labels": ["bug"],
        "not_ready": None,
        "pull": {
            "base": "main",
            "head_sha": HEAD,
            "files": [{"path": "fastmcp_slim/fastmcp/server/server.py"}],
        },
        **changes,
    }


def review(outcome: str, head: str = HEAD, id: int = 1) -> dict:
    return {
        "id": id,
        "user": {"login": BOT, "type": "Bot"},
        "commit_id": head,
        "state": "COMMENTED",
        "body": f'<!-- fastmcp-pr-review:v1 {{"tier": "light", "outcome": "{outcome}"}} -->',
    }


def check(name: str, conclusion: str | None, id: int = 1) -> dict:
    return {"id": id, "name": name, "conclusion": conclusion, "status": "completed"}


GREEN = [check("Python / Tests: Python 3.12 on ubuntu-latest", "success")]


def ready(**changes) -> str | None:
    given = {
        "pull": pull(),
        "reviews": [review("no_findings")],
        "runs": GREEN,
        "library": True,
        **changes,
    }
    return not_ready(**given, reviewer=BOT)


def test_a_green_clean_pull_is_ready():
    assert ready() is None
    assert ready(pull=pull(base={"ref": "release/3.x"})) is None
    # CI skips the tests when nothing they cover changed.
    assert ready(runs=[check("static_analysis", "success")], library=False) is None


@pytest.mark.parametrize(
    ("changes", "why"),
    [
        ({"pull": pull(draft=True)}, "draft"),
        ({"pull": pull(base={"ref": "events"})}, "not based on main"),
        ({"pull": pull(labels=[{"name": "DON'T MERGE"}])}, "merge"),
        ({"pull": pull(mergeable=False)}, "conflicts"),
        ({"reviews": []}, "missing"),
        ({"reviews": [review("no_findings", "c" * 40)]}, "stale"),
        (
            {"reviews": [review("no_findings"), review("findings", id=2)]},
            "findings",
        ),
        ({"runs": []}, "never ran"),
        ({"runs": [*GREEN, check("static_analysis", "failure")]}, "static_analysis"),
        ({"runs": [*GREEN, check("static_analysis", None)]}, "static_analysis"),
    ],
)
def test_what_is_missing_keeps_a_pull_out(changes, why):
    assert why in (ready(**changes) or "").lower()


def test_the_issue_link_check_only_counts_without_a_bypass():
    runs = [*GREEN, check("check-issue-link", "failure")]
    assert ci_problem(runs, set(), True)
    assert ci_problem(runs, {"bypass-issue-check"}, True) is None


def test_a_rerun_replaces_the_failure_before_it():
    runs = [check("static_analysis", "failure", 1), *GREEN]
    again = [*runs, check("static_analysis", "success", 2)]
    assert ci_problem(again, set(), True) is None


def test_a_failed_labeler_does_not_drop_a_fix():
    tests = check("TypeScript / TS tests: Node 24", "success")
    assert ci_problem([tests, check("label", "failure")], set(), True) is None
    assert ci_problem([tests, check("static_analysis", "failure")], set(), True)


def test_a_later_approval_clears_requested_changes():
    person = {"login": "nate", "type": "User"}
    asked = {"id": 1, "user": person, "state": "CHANGES_REQUESTED"}
    assert changes_requested([asked]) == "nate"
    assert changes_requested([asked, {**asked, "id": 2, "state": "APPROVED"}]) is None


def test_why_not_waits_for_github_to_work_out_whether_it_merges(monkeypatch):
    monkeypatch.setattr(proofs.time, "sleep", lambda _: None)
    answers = iter([pull(mergeable=None), pull(mergeable=False)])

    def read(path):
        return {"check_runs": GREEN} if "check-runs" in path else next(answers)

    reviews = [review("no_findings")]
    why = why_not(read, lambda path: reviews, evidence(), BOT)
    assert why == "conflicts with main"


def outcome(**changes) -> dict:
    return {
        "status": "verification_recorded",
        "base": {"status": "test_failure"},
        "head": {"status": "passed"},
        "adjacent": {"status": "passed"},
        "comparison": {"fixed_tests": ["tests.x::y"], "regressed_tests": []},
        **changes,
    }


def test_proof_needs_a_test_that_fails_on_main():
    assert proof(outcome())[0]
    nothing = {"fixed_tests": [], "regressed_tests": []}
    assert not proof(outcome(comparison=nothing))[0]


@pytest.mark.parametrize(
    "changes",
    [
        {"status": "environment_failure", "reason": "no network"},
        {"head": {"status": "test_failure"}},
        {"adjacent": {"status": "test_timeout"}},
        {"base": {"status": "test_timeout"}},
        {
            "comparison": {
                "fixed_tests": ["tests.x::y"],
                "regressed_tests": ["tests.x::z"],
            }
        },
    ],
)
def test_anything_else_wrong_is_no_proof(changes):
    assert not proof(outcome(**changes))[0]


def test_only_fixes_both_agents_would_merge_are_run(monkeypatch):
    ran = []

    def run(number, head, main):
        ran.append(number)
        return number != 2, "ran"

    monkeypatch.setattr(proofs, "run", run)
    items = [
        evidence(1),
        evidence(2),
        evidence(3),  # refused by the second agent
        evidence(4),  # not a merge
        evidence(5, not_ready="CI isn't green"),
        evidence(6, labels=["enhancement"]),
        evidence(7, pull={"base": "main", "files": [{"path": "docs/x.mdx"}]}),
        {"number": 8, "kind": "issue"},
    ]
    context = {"items": items, "main_sha": "b" * 40}
    verdicts = [
        {"number": n, "verdict": "CLOSE" if n == 4 else "MERGE"} for n in range(1, 9)
    ]
    second = [{"number": n, "upheld": n != 3} for n in range(1, 9)]
    found = prove(context, {"items": verdicts}, {"items": second})["proofs"]
    assert ran == [1, 2]
    assert {n: shown["ok"] for n, shown in found.items()} == {"1": True, "2": False}


def test_a_long_run_leaves_the_rest_for_the_next_one(monkeypatch):
    clock = iter([0, 1, proofs.START_WITHIN + 1])
    monkeypatch.setattr(proofs.time, "monotonic", lambda: next(clock))
    monkeypatch.setattr(proofs, "run", lambda *_: (True, "ran"))
    verdicts = [{"number": n, "verdict": "MERGE"} for n in (1, 2)]
    second = [{"number": n, "upheld": True} for n in (1, 2)]
    context = {"items": [evidence(1), evidence(2)], "main_sha": "b" * 40}
    found = prove(context, {"items": verdicts}, {"items": second})["proofs"]
    assert found["1"]["ok"] and "weren't reached" in found["2"]["why"]

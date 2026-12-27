from datetime import UTC, datetime, timedelta

import pytest

from flows import fix_batch, verification
from flows.fix_batch import (
    POLICY,
    FixBatchConfig,
    changes_requested,
    check_together,
    ci_problem,
    collect,
    credit,
    finished_items,
    is_library_code,
    item_record,
    message,
    not_ready,
    out_of_scope,
    proof,
    report,
    reusable,
    settle,
    sort_verdicts,
    unposted,
    why_not,
)

HEAD = "a" * 40
BOT = "reviewer[bot]"
PROBE = "tests.agentic_probes.test_fix_batch_1::test_it"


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
LIBRARY = [{"filename": "fastmcp_slim/fastmcp/server/server.py"}]


def ready(**changes) -> str | None:
    given = {
        "pull": pull(),
        "files": LIBRARY,
        "reviews": [review("no_findings")],
        "runs": GREEN,
        **changes,
    }
    return not_ready(**given, reviewer=BOT)


def verdict(**changes) -> dict:
    return {
        "number": 1,
        "head_sha": HEAD,
        "verdict": "ship",
        "problem": "calls fail",
        "who": "a server with a renamed tool",
        "contract": "docs/servers/tools.mdx",
        "behavior_change": "none",
        "noticeable": False,
        "attacked": "tried an unset name; it still works",
        "why": "it is a real bug",
        "question": "",
        "probe": "def test_it(): assert False",
        "probe_note": "asserts the call works",
        **changes,
    }


CANDIDATE = {
    "number": 1,
    "head_sha": HEAD,
    "base_sha": "b" * 40,
    "title": "Fix it",
    "author": "someone",
    "evidence": {},
}


def test_a_green_clean_library_fix_is_ready():
    assert out_of_scope(pull(), FixBatchConfig()) is None
    assert ready() is None


@pytest.mark.parametrize(
    "changes",
    [
        {"draft": True},
        {"base": {"ref": "release/3.x"}},
        {"labels": [{"name": "enhancement"}]},
        {"labels": [{"name": "security"}]},
        {"labels": [{"name": "DON'T MERGE"}]},
        {"user": {"login": "renovate[bot]", "type": "Bot"}},
    ],
)
def test_out_of_scope_pulls_never_reach_the_judge(changes):
    assert out_of_scope(pull(**changes), FixBatchConfig())


def test_a_parked_pull_is_not_raised_again():
    config = FixBatchConfig.model_validate({"parked": {"1": "not yet"}})
    assert out_of_scope(pull(), config) == "parked: not yet"


@pytest.mark.parametrize(
    ("changes", "why"),
    [
        ({"files": [{"filename": "docs/x.mdx"}]}, "library code"),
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
    assert why in (ready(**changes) or "")


def test_the_issue_link_check_only_counts_without_a_bypass():
    runs = [*GREEN, check("check-issue-link", "failure")]
    assert ci_problem(runs, set())
    assert ci_problem(runs, {"bypass-issue-check"}) is None


def test_a_rerun_replaces_the_failure_before_it():
    runs = [check("static_analysis", "failure", 1), *GREEN]
    assert ci_problem([*runs, check("static_analysis", "success", 2)], set()) is None


def test_a_failed_labeler_does_not_drop_a_fix():
    tests = check("TypeScript / TS tests: Node 24", "success")
    assert ci_problem([tests, check("label", "failure")], set()) is None
    assert ci_problem([tests, check("static_analysis", "failure")], set())


def test_a_later_approval_clears_requested_changes():
    person = {"login": "nate", "type": "User"}
    asked = {"id": 1, "user": person, "state": "CHANGES_REQUESTED"}
    assert changes_requested([asked]) == "nate"
    assert changes_requested([asked, {**asked, "id": 2, "state": "APPROVED"}]) is None


def test_a_verdict_is_reused_only_for_the_same_commit_and_policy():
    now = datetime.now(UTC)
    record = {"head_sha": HEAD, "policy": POLICY, "at": now.isoformat()}
    assert reusable(record, HEAD, now)
    assert not reusable(record, "c" * 40, now)
    assert not reusable({**record, "policy": POLICY - 1}, HEAD, now)
    assert not reusable(record, HEAD, now + timedelta(days=15))
    assert not reusable(None, HEAD, now)


def test_only_ship_goes_on_to_be_proven():
    work, stripped = sort_verdicts([CANDIDATE], {1: verdict()})
    assert [w["number"] for w in work] == [1] and stripped == []
    work, stripped = sort_verdicts([CANDIDATE], {1: verdict(verdict="user_error")})
    assert work == [] and stripped[0]["status"] == "user_error"


@pytest.mark.parametrize(
    "results",
    [{}, {1: {"number": 1}}, {1: verdict(head_sha="c" * 40)}],
)
def test_a_missing_or_wrong_review_is_unproven_not_shipped(results):
    work, stripped = sort_verdicts([CANDIDATE], results)
    assert work == [] and stripped[0]["status"] == "unproven"


def test_one_rejected_review_does_not_cost_the_others(monkeypatch):
    run = {
        "snapshot": {"flow_run_id": "run"},
        "nodes": [
            {
                "node": "judge",
                "items": [
                    {"key": "1", "status": "completed", "activation_id": "x"},
                    {"key": "2", "status": "failed", "activation_id": "y"},
                ],
            }
        ],
    }
    monkeypatch.setattr(fix_batch, "own_run", lambda: run)
    monkeypatch.setattr("flows.runtime.api", lambda method, path: {"ok": True})
    assert list(finished_items(None, [CANDIDATE], "judge", "result")) == [1]
    assert finished_items(None, [], "judge", "result") == {}


def test_one_crashed_test_run_does_not_cost_the_others(monkeypatch):
    items = [
        {"key": "1", "status": "completed", "activation_id": "x"},
        {"key": "2", "status": "crashed", "activation_id": "y"},
    ]
    run = {
        "snapshot": {"flow_run_id": "run"},
        "nodes": [{"node": "prove", "items": items}],
    }
    monkeypatch.setattr(fix_batch, "own_run", lambda: run)
    monkeypatch.setattr("flows.runtime.api", lambda method, path: {"ok": True})
    proofs = collect([CANDIDATE, {**CANDIDATE, "number": 2}])["proofs"]
    assert proofs["1"]["ok"] and not proofs["2"]["ok"]
    assert proofs["2"]["broke"]


def test_a_broken_run_is_tried_again_the_next_day():
    now = datetime.now(UTC)
    record = item_record(CANDIDATE, "unproven", "no bug shown")
    assert reusable(record, CANDIDATE["head_sha"], now)
    assert not reusable({**record, "broke": True}, CANDIDATE["head_sha"], now)


def test_a_batch_with_typescript_fixes_runs_typescript_checks(monkeypatch, tmp_path):
    commands = []

    def execute(command, directory, *_args, **_kwargs):
        commands.append((" ".join(command), directory))
        return {"returncode": 0, "timed_out": False, "output_tail": "ok"}

    monkeypatch.setattr("flows.verification.execute", execute)
    (tmp_path / "node_modules").mkdir()
    checks = check_together(
        tmp_path, ["tests/server/test_a.py", "ts/tests/server/a.test.ts"], {}, {}
    )
    assert [c["name"] for c in checks if c["name"].startswith("TypeScript")] == [
        "TypeScript setup",
        "TypeScript types",
        "TypeScript tests",
    ]
    ran = "npx --no-install vitest run --maxWorkers=2 tests/server"
    assert commands[-1] == (ran, tmp_path / "ts")
    commands.clear()
    check_together(tmp_path, ["tests/server/test_a.py"], {}, {})
    assert not any(directory == tmp_path / "ts" for _, directory in commands)


@pytest.mark.parametrize("status", ["passed", "test_failure"])
def test_a_batch_with_go_fixes_runs_go_checks(monkeypatch, tmp_path, status):
    commands = []

    def execute(command, directory, *_args, **_kwargs):
        commands.append((" ".join(command), directory))
        return {"returncode": 0, "timed_out": False, "output_tail": "ok"}

    class Runner:
        def setup(self, repo, env):
            return execute(["setup"], repo)

        def run(self, repo, paths, env, report, cache, timeout):
            assert paths == ["go/client/client_test.go"]
            cases = [{"id": "client::TestClose", "state": "failure"}]
            return {
                **execute(["go test"], repo),
                "status": status,
                "reason": None,
                "cases": cases if status == "test_failure" else [],
            }

    monkeypatch.setattr("flows.verification.execute", execute)
    monkeypatch.setitem(verification.RUNNERS, "go", Runner())
    checks = check_together(tmp_path / "repo", ["go/client/client_test.go"], {}, {})
    ran = {c["name"]: c for c in checks if c["name"].startswith("Go")}
    assert list(ran) == ["Go setup", "Go types", "Go tests"]
    assert ("go vet ./...", tmp_path / "repo" / "go") in commands
    assert ran["Go tests"]["ok"] == (status == "passed")
    if status == "test_failure":
        assert ran["Go tests"]["output"] == "client::TestClose"


@pytest.mark.parametrize(
    "path, ships",
    [
        ("fastmcp_slim/fastmcp/server/server.py", True),
        ("go/client/client.go", True),
        ("go/client/client_test.go", False),
        ("go/docs/tools.md", False),
        ("rust/crates/fastmcp-sdk/src/lib.rs", True),
        ("rust/crates/fastmcp-sdk/tests/tools.rs", False),
        ("zig/src/server.zig", True),
        ("zig/src/mount_tests.zig", False),
        ("docs/servers/tools.mdx", False),
    ],
)
def test_library_code_is_what_ships(path, ships):
    assert is_library_code(path) == ships


@pytest.mark.parametrize(
    "name",
    [
        "TypeScript / TS tests: Node 24",
        "Go / test (go 1.27.x, ubuntu-latest, all)",
        "Rust / Test (ubuntu-latest, core)",
        "Zig / test (ubuntu-latest)",
    ],
)
def test_every_language_can_show_that_its_tests_ran(name):
    assert ci_problem([check(name, "success")], set()) is None


def outcome(**changes) -> dict:
    return {
        "status": "verification_recorded",
        "head": {"status": "passed"},
        "adjacent": {"status": "passed"},
        "comparison": {"fixed_tests": [PROBE, "tests.x::y"], "regressed_tests": []},
        **changes,
    }


def test_proof_needs_our_own_test_to_fail_on_main():
    assert proof(outcome(), True)[0]
    theirs = {"fixed_tests": ["tests.x::y"], "regressed_tests": []}
    assert not proof(outcome(comparison=theirs), True)[0]
    assert proof(outcome(comparison=theirs), False)[0]


@pytest.mark.parametrize(
    "changes",
    [
        {"status": "environment_failure", "reason": "no network"},
        {"head": {"status": "test_failure"}},
        {"adjacent": {"status": "test_timeout"}},
        {"comparison": {"fixed_tests": [PROBE], "regressed_tests": ["tests.x::z"]}},
    ],
)
def test_anything_else_wrong_is_no_proof(changes):
    assert not proof(outcome(**changes), True)[0]


POOL = {
    "at": "2026-12-22T13:00:00+00:00",
    "main_sha": "b" * 40,
    "kept": [],
    "out": [],
    "waiting": 0,
}


def test_the_batch_holds_only_what_was_proven_and_merged_cleanly():
    second = {**CANDIDATE, "number": 2}
    work, stripped = sort_verdicts(
        [CANDIDATE, second, {**CANDIDATE, "number": 3}],
        {
            1: verdict(),
            2: verdict(number=2),
            3: verdict(number=3, verdict="user_error"),
        },
    )
    proven = {"1": {"ok": True, "why": "proved"}, "2": {"ok": False, "why": "no bug"}}
    composed = {"merged": [1], "conflicts": [], "checks": [], "ok": True}
    pool = {**POOL, "stripped": stripped}
    records, batch = settle(work, pool, proven, composed)
    assert [r["number"] for r in batch] == [1]
    assert {r["number"]: r["status"] for r in records} == {
        1: "ready",
        2: "unproven",
        3: "user_error",
    }
    others = [r for r in records if r["number"] != 1]
    text = report(batch, others, pool, composed)
    assert "1 fixes are ready" not in text
    assert "User error" in text and "Couldn't be proven" in text
    posted = message(batch, others, composed, "https://example.com")
    assert "1 ready for one yes" in posted and "User error" in posted


def test_a_batch_that_fails_together_is_not_offered():
    records, batch = settle(
        [{**CANDIDATE, "verdict": verdict()}],
        {**POOL, "stripped": []},
        {"1": {"ok": True, "why": "proved"}},
        composed := {
            "merged": [1],
            "conflicts": [],
            "checks": [{"name": "tests", "ok": False, "output": "boom"}],
            "ok": False,
        },
    )
    assert "Don't merge" in report(batch, [], {**POOL, "stripped": []}, composed)
    assert "not ready" in message(batch, [], composed, "https://example.com")
    assert records[0]["fails_together"]
    composed["ok"] = True
    records, _ = settle([], {**POOL, "kept": records, "stripped": []}, {}, composed)
    assert not records[0]["fails_together"]


def test_a_main_run_that_never_finished_shows_nothing_either_way():
    hung = outcome(
        probe_base={"status": "test_timeout"},
        comparison={"fixed_tests": [], "regressed_tests": []},
    )
    ok, why = proof(hung, True)
    assert not ok and "test run on main ended as test timeout" in why


def test_a_conflict_is_noted_on_the_record_and_cleared_when_it_merges_again():
    kept = {**item_record(CANDIDATE, "ready", "proved"), "verdict": verdict()}
    pool = {**POOL, "kept": [kept], "stripped": []}
    clash = {"merged": [], "conflicts": [1], "checks": [], "ok": True}
    records, batch = settle([], pool, {}, clash)
    assert batch == [] and records[0]["conflicts"] and records[0]["status"] == "ready"
    fine = {"merged": [1], "conflicts": [], "checks": [], "ok": True}
    records, batch = settle([], pool, {}, fine)
    assert [r["number"] for r in batch] == [1] and not records[0]["conflicts"]
    # Nothing changed, so there is nothing to write.
    assert settle([], pool, {}, fine)[0] == []


def test_why_not_waits_for_github_to_work_out_whether_it_merges(monkeypatch):
    monkeypatch.setattr(fix_batch.time, "sleep", lambda _: None)
    answers = iter([pull(mergeable=None), pull(mergeable=False)])

    def read(path):
        return {"check_runs": GREEN} if "check-runs" in path else next(answers)

    def pages(path):
        return LIBRARY if path.endswith("files") else [review("no_findings")]

    assert why_not(read, pages, 1, FixBatchConfig(), BOT) == "conflicts with main"


def test_the_reporter_is_credited_unless_they_wrote_the_fix_or_maintain_it():
    def issue(login: str, association: str = "NONE") -> dict:
        user = {"login": login, "type": "User"}
        return {"user": user, "author_association": association}

    issues = {
        "2": issue("reporter"),
        "3": issue("someone"),
        "4": issue("nate", "MEMBER"),
    }
    fix = pull(body="Fixes #2, fixes #3, fixes #4. Related to #5.")
    assert credit(lambda path: issues[path.rsplit("/", 1)[1]], fix) == ["reporter"]


def test_a_noticeable_fix_is_listed_apart_from_the_rest():
    plain = {**CANDIDATE, "verdict": verdict(noticeable=False)}
    seen = {"noticeable": True, "behavior_change": "bad input is refused"}
    composed = {"merged": [1, 2], "conflicts": [], "checks": [], "ok": True}
    batch = [plain, {**CANDIDATE, "number": 2, "verdict": verdict(**seen)}]
    text = message(batch, [], composed, "https://example.com")
    ready, noticed = text.split("*In the batch, but someone could notice*")
    assert "#1>" in ready and "#2>" not in ready
    assert "bad input is refused" in noticed


def test_a_batch_is_posted_once_however_late_it_finished():
    record = {"at": "2026-12-22T14:20:00+00:00", "text": "Fix batch: 2 ready"}
    assert unposted(record, [{"text": "the morning digest"}]) == record
    assert unposted(record, [{"text": "Fix batch: 2 ready\n\nAnd review #3."}]) is None
    assert unposted({**record, "text": ""}, []) is None
    assert unposted(None, []) is None

import importlib
import json
import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path

SCRIPTS = Path(__file__).parents[1] / "scripts"
sys.path.insert(0, str(SCRIPTS))
jobs = importlib.import_module("triage_floor_jobs")
queue = importlib.import_module("triage_floor_queue")

NOW = datetime(2026, 12, 20, 7, 0, tzinfo=UTC)
EDGES = [
    ("assess", "settle"),
    ("assess", "verify"),
    ("prepare", "assess"),
    ("prepare", "settle"),
    ("settle", "deliver"),
    ("verify", "settle"),
]


def run(state: str, minutes_ago: int, **parameters) -> dict:
    started = NOW - timedelta(minutes=minutes_ago)
    return {
        "id": f"run-{minutes_ago}",
        "name": "private-run-name",
        "state_type": state,
        "state": {"message": "Traceback: a secret path"},
        "start_time": started.isoformat(),
        "parameters": parameters,
    }


def steps(**statuses: str) -> dict:
    return {"nodes": [{"node": n, "status": s} for n, s in statuses.items()]}


def item(state: str, minutes_ago: int, n: int, **statuses: str) -> tuple[dict, dict]:
    return run(state, minutes_ago, item={"issue_number": n}), steps(**statuses)


def record(runs: dict | None = None, items=(), shown=frozenset()) -> dict:
    every = {job: [] for job in jobs.JOBS} | (runs or {})
    return jobs.jobs_record(every, list(items), EDGES, set(shown), NOW)


def test_the_floor_shows_the_listed_jobs_with_their_gaps():
    # The floor's site looks jobs up by these names, so renaming one hides it.
    assert {job: every for job, (_, every) in jobs.JOBS.items()} == {
        "pr-review": None,
        "follow-through": 60,
        "backlog": 60,
        "fix-batch": 1440,
        "fixes": 60,
        "digest": None,
        "goals": 60,
        "waiting": 60,
        "health": 60,
        "memory-sync": 30,
        "stats": 1440,
    }


def test_failures_in_a_row_stop_at_the_latest_good_run():
    entry = jobs.job_entry(
        "backlog",
        60,
        [
            run("FAILED", 20),
            run("CRASHED", 80),
            run("COMPLETED", 140),
            run("FAILED", 200),
        ],
    )
    assert entry == {
        "id": "backlog",
        "every": 60,
        "lastAt": "2026-12-20T06:40:00Z",
        "lastState": "failed",
        "failed": 2,
        "failingSince": "2026-12-20T05:40:00Z",
    }


def test_a_job_with_no_runs_is_left_out():
    assert record({"health": [run("COMPLETED", 5)]})["jobs"] == [
        {
            "id": "health",
            "every": 60,
            "lastAt": "2026-12-20T06:55:00Z",
            "lastState": "completed",
            "failed": 0,
        }
    ]


def test_an_item_is_stuck_only_at_a_step_it_failed_twice_and_never_passed():
    failed = {"prepare": "completed", "deliver": "failed"}
    items = [
        item("FAILED", 10, 1, **failed),
        item("FAILED", 20, 1, prepare="failed"),
        item("FAILED", 30, 1, **failed),
        item("COMPLETED", 40, 2, prepare="completed", deliver="completed"),
        item("FAILED", 50, 2, **failed),
        item("FAILED", 60, 2, **failed),
        item("FAILED", 70, 3, **failed),
    ]
    assert record(items=items, shown={1, 2, 3})["stuck"] == [
        {"n": 1, "at": "deliver", "times": 2, "lastAt": "2026-12-20T06:50:00Z"}
    ]


def test_passing_a_step_clears_its_failures_even_if_the_run_fails_later():
    stuck_at_prepare = [item("FAILED", m, 1, prepare="failed") for m in (30, 40)]
    later = item("FAILED", 10, 1, prepare="completed", assess="failed")
    assert record(items=stuck_at_prepare, shown={1})["stuck"][0]["at"] == "prepare"
    assert record(items=[later, *stuck_at_prepare], shown={1})["stuck"] == []


def test_a_review_that_keeps_failing_is_stuck_at_the_reviewer():
    reviews = [
        run("FAILED", 10, number=5),
        run("CANCELLED", 20, number=5),
        run("COMPLETED", 30, number=6),
        run("CRASHED", 40, number=5),
    ]
    assert record({"pr-review": reviews}, shown={5, 6})["stuck"] == [
        {"n": 5, "at": "pr-review", "times": 2, "lastAt": "2026-12-20T06:50:00Z"}
    ]


def test_only_shown_items_and_no_run_details_are_published():
    items = [item("FAILED", m, 99, prepare="failed") for m in (10, 20)]
    reviews = [run("FAILED", m, number=98) for m in (10, 20)]
    out = record({"pr-review": reviews}, items, shown={1})
    assert out["stuck"] == []
    assert out["plan"]["paths"] == []
    text = json.dumps(out)
    for private in ("99", "98", "Traceback", "private-run-name", "run-10"):
        assert private not in text


def test_a_run_counts_on_the_way_it_took():
    """prepare feeds settle directly too, but a run through assess didn't go that way."""
    ran = {"prepare": "completed", "assess": "completed", "settle": "completed"}
    items = [
        item("COMPLETED", 10, 1, **ran, verify="completed", deliver="completed"),
        item("COMPLETED", 20, 2, **ran, verify="unreached", deliver="completed"),
        item("COMPLETED", 30, 3, prepare="completed", settle="completed"),
    ]
    plan = record(items=items, shown={1, 2})["plan"]
    assert plan["runs"] == 3
    ways = {(e["from"], e["to"]): e["n"] for e in plan["edges"]}
    assert ways == {
        ("assess", "settle"): 1,
        ("assess", "verify"): 1,
        ("prepare", "assess"): 2,
        ("prepare", "settle"): 1,
        ("settle", "deliver"): 2,
        ("verify", "settle"): 1,
    }
    assert plan["paths"][1] == {
        "n": 2,
        "steps": ["prepare", "assess", "settle", "deliver"],
    }


def test_the_record_fits_its_lexicon():
    items = [item("FAILED", m, 1, prepare="completed", settle="failed") for m in (1, 2)]
    out = record({"backlog": [run("FAILED", 20)]}, items, shown={1})
    path = SCRIPTS.joinpath("lexicons", *out["$type"].split(".")).with_suffix(".json")
    defs = json.loads(path.read_text())["defs"]

    def fits(value: dict, schema: dict) -> None:
        assert set(schema["required"]) <= set(value) <= set(schema["properties"])

    fits({k: v for k, v in out.items() if k != "$type"}, defs["main"]["record"])
    fits(out["jobs"][0], defs["job"])
    fits(out["stuck"][0], defs["stuck"])
    fits(out["plan"], defs["plan"])
    for name in ("step", "edge", "path"):
        fits(out["plan"][f"{name}s"][0], defs[name])


def test_jobs_are_read_from_each_flow_and_each_item_run(monkeypatch):
    asked = []

    def prefect(path: str, body: dict | None = None):
        asked.append((path, body["flows"]["name"]["any_"][0] if body else None))
        if body is None:
            return steps(prepare="completed", assess="failed")
        flow = body["flows"]["name"]["any_"][0]
        if flow == queue.ITEM_PLAN:
            return [run("FAILED", m, item={"issue_number": 7}) for m in (5, 10)]
        return []

    monkeypatch.setattr(queue, "prefect", prefect)
    out = queue.read_jobs({7}, NOW)
    assert out["stuck"][0]["at"] == "assess"
    assert {flow for _, flow in asked if flow} == {
        *(flow for flow, _ in jobs.JOBS.values()),
        queue.ITEM_PLAN,
    }
    assert ("flow_runs/run-5/execution-plan", None) in asked
    assert out["plan"]["edges"] == [{"from": "prepare", "to": "assess", "n": 2}]

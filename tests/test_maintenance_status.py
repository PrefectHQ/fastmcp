import importlib.util
import json
from pathlib import Path
from types import SimpleNamespace

import pytest


@pytest.fixture
def status_module():
    path = Path(__file__).parents[1] / "scripts" / "maintenance_status.py"
    spec = importlib.util.spec_from_file_location("maintenance_status", path)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_main_health_never_reuses_old_commit_success(status_module, monkeypatch):
    def github(*args):
        if args[-1].endswith("commits/main"):
            return {
                "sha": "new",
                "html_url": "https://github.com/PrefectHQ/fastmcp/commit/new",
            }
        return {
            "workflow_runs": [
                {
                    "name": "CI",
                    "head_sha": "old",
                    "event": "push",
                    "id": 1,
                    "status": "completed",
                    "conclusion": "success",
                    "html_url": "old-run",
                }
            ]
        }

    monkeypatch.setattr(status_module, "gh_json", github)
    result = status_module.main_health()
    assert result["sha"] == "new"
    assert all(check["state"] == "unknown" for check in result["checks"])


def test_main_health_recognizes_automatic_codeql(status_module, monkeypatch):
    def github(*args):
        if args[-1].endswith("commits/main"):
            return {"sha": "head", "html_url": "commit"}
        return {
            "workflow_runs": [
                {
                    "name": "Push on main",
                    "path": "dynamic/github-code-scanning/codeql",
                    "event": "dynamic",
                    "head_sha": "head",
                    "id": 1,
                    "status": "completed",
                    "conclusion": "success",
                    "html_url": "codeql-run",
                }
            ]
        }

    monkeypatch.setattr(status_module, "gh_json", github)
    assert status_module.main_health()["checks"][1] == {
        "name": "CodeQL",
        "state": "ok",
        "url": "codeql-run",
    }


@pytest.mark.parametrize(
    "status,conclusion,expected",
    [
        ("in_progress", None, "pending"),
        ("completed", "success", "ok"),
        ("completed", "failure", "failed"),
        ("completed", "cancelled", "unknown"),
        ("completed", "skipped", "unknown"),
    ],
)
def test_main_health_uses_latest_attempt(
    status_module, monkeypatch, status, conclusion, expected
):
    def github(*args):
        if args[-1].endswith("commits/main"):
            return {"sha": "head", "html_url": "commit"}
        return {
            "workflow_runs": [
                {
                    "name": "CI",
                    "head_sha": "head",
                    "event": "push",
                    "id": 2,
                    "status": status,
                    "conclusion": conclusion,
                    "html_url": "new-run",
                },
                {
                    "name": "CI",
                    "head_sha": "head",
                    "event": "push",
                    "id": 1,
                    "status": "completed",
                    "conclusion": "success",
                    "html_url": "old-run",
                },
            ]
        }

    monkeypatch.setattr(status_module, "gh_json", github)
    assert status_module.main_health()["checks"][0] == {
        "name": "CI",
        "state": expected,
        "url": "new-run",
    }


def test_missing_path_filtered_checks_are_not_reported(status_module, monkeypatch):
    monkeypatch.setattr(
        status_module,
        "gh_json",
        lambda *args: (
            {"sha": "head", "html_url": "commit"}
            if args[-1].endswith("commits/main")
            else {"workflow_runs": []}
        ),
    )
    assert [c["name"] for c in status_module.main_health()["checks"]] == [
        "CI",
        "CodeQL",
    ]


def test_daily_history_keeps_zero_days_and_utc_boundaries(status_module):
    today = status_module.datetime.now(status_module.UTC).date()
    yesterday = today - status_module.timedelta(days=1)
    runs = [
        {"created_at": yesterday.isoformat() + "T23:59:59Z", "conclusion": "success"},
        {"created_at": today.isoformat() + "T00:00:00Z", "conclusion": "failure"},
    ]
    result = status_module.daily_runs(runs, yesterday - status_module.timedelta(days=1))
    assert result[0]["succeeded"] == result[0]["failed"] == 0
    assert result[1] == {"day": yesterday.isoformat(), "succeeded": 1, "failed": 0}
    assert result[2] == {"day": today.isoformat(), "succeeded": 0, "failed": 1}


def fake_runs(monkeypatch, status_module, runs):
    """Answer `gh api .../runs` from `runs`, honoring its filters."""

    def run(command, **kwargs):
        options = dict(
            o.split("=", 1) for o in command if "=" in o and not o.startswith("repos/")
        )
        matching = [
            r
            for r in runs
            if r["conclusion"] == options["status"]
            and r["created_at"] >= options.get("created", ">=").removeprefix(">=")
        ]
        lines = [json.dumps(r) for r in matching[: int(options["per_page"])]]
        return SimpleNamespace(stdout="\n".join(lines))

    monkeypatch.setattr(status_module.subprocess, "run", run)
    monkeypatch.setattr(status_module, "gh_json", lambda *a: {"state": "active"})


def runs(*rows):
    return [{"conclusion": c, "created_at": f"{day}T12:00:00Z"} for c, day in rows]


@pytest.mark.parametrize(
    ("history", "state", "last_ok"),
    [
        # Runs that never started are not failures, however many there are.
        (
            [("skipped", "today")] * 60
            + [("action_required", "today"), ("success", "today")],
            "ok",
            "today",
        ),
        ([("failure", "today"), ("success", "yesterday")], "degraded", "yesterday"),
        ([("success", "today"), ("failure", "yesterday")], "ok", "today"),
        ([("failure", "2026-01-01")], "degraded", None),
        ([("success", "2026-01-01")], "idle", "2026-01-01"),
        ([("skipped", "today")], "idle", None),
    ],
)
def test_workflow_state_comes_from_its_latest_finished_run(
    status_module, monkeypatch, history, state, last_ok
):
    today = status_module.datetime.now(status_module.UTC).date()
    yesterday = today - status_module.timedelta(days=1)
    days = {"today": today.isoformat(), "yesterday": yesterday.isoformat()}
    fake_runs(
        monkeypatch,
        status_module,
        runs(*((conclusion, days.get(day, day)) for conclusion, day in history)),
    )
    result = status_module.one_workflow("x.yml", yesterday)
    assert result["state"] == state
    assert result["last_ok_day"] == days.get(last_ok, last_ok)


def test_contributor_queue_counts_closed_prs(status_module, monkeypatch):
    calls = []

    def github(*args):
        calls.append(args)
        return {
            "total_count": 12,
            "items": [
                {
                    "number": 4,
                    "title": "Fix it",
                    "html_url": "https://github.com/PrefectHQ/fastmcp/pull/4",
                    "created_at": "2026-01-01T00:00:00Z",
                }
            ],
        }

    monkeypatch.setattr(status_module, "gh_json", github)
    queue = status_module.contributor_queue(status_module.date(2026, 1, 2))
    query = next(a for a in calls[0] if a.startswith("q="))
    assert "is:closed is:unmerged label:missing-issue-link" in query
    assert "closed:>=2026-01-02" in query
    assert queue["counts"] == {"closed_by_gate": 12}
    assert [p["number"] for p in queue["items"]] == [4]
    assert "is%3Aclosed" in queue["evidence_url"]


def test_every_listed_workflow_exists(status_module):
    workflows = Path(__file__).parents[1] / ".github" / "workflows"
    listed = {f for a in status_module.AUTOMATIONS for f in a["workflows"]}
    assert listed <= {path.name for path in workflows.iterdir()}

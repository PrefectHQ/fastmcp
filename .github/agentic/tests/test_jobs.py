"""jobs.toml is held to what really starts each job."""

import importlib
import json
import re
from datetime import timedelta
from pathlib import Path

import pytest
import yaml

from flows.followup import RUN_WINDOW
from flows.jobs import DOCS, jobs, page

ROOT = Path(__file__).resolve().parents[1]
WORKFLOWS = ROOT.parent / "workflows"
# Deployed with triage and not part of it: it counts downloads for the status page.
NOT_TRIAGE = {"fastmcp-stats"}
BY_FLOW = {job.flow: job for job in jobs().values() if job.flow}
BY_WORKFLOW = {job.workflow: job for job in jobs().values() if job.workflow}


def test_every_deployment_is_a_job_with_its_schedule():
    for entry in yaml.safe_load((ROOT / "prefect.yaml").read_text())["deployments"]:
        module, function = entry["entrypoint"].split(":")
        flow = getattr(
            importlib.import_module(module.removesuffix(".py").replace("/", ".")),
            function,
        )
        if flow.name in NOT_TRIAGE:
            continue
        schedules = entry.get("schedules") or []
        assert list(BY_FLOW[flow.name].cron) == [
            f"{s['cron']} {s['timezone']}" for s in schedules
        ]


def test_every_code_plan_is_a_job_with_its_schedule():
    for path in (ROOT / "code-plans").glob("*.json"):
        entry = json.loads(path.read_text())
        schedules = [s["schedule"] for s in entry["schedules"]]
        assert list(BY_FLOW[entry["flow"]].cron) == [
            f"{s['cron']} {s['timezone']}" for s in schedules
        ]


def test_every_flow_job_exists():
    deployed = yaml.safe_load((ROOT / "prefect.yaml").read_text())["deployments"]
    plans = list((ROOT / "code-plans").iterdir())
    assert len(BY_FLOW) == len(deployed) - len(NOT_TRIAGE) + len(plans)


@pytest.mark.parametrize("job", BY_WORKFLOW.values(), ids=lambda job: job.name)
def test_every_action_exists_with_its_schedule(job):
    text = (WORKFLOWS / job.workflow).read_text()
    assert [f"{cron} UTC" for cron in re.findall(r'- cron: "([^"]+)"', text)] == list(
        job.cron
    )
    # The health check reads this many hours of an Action's runs.
    assert (job.late_after or timedelta()) <= RUN_WINDOW


def test_the_docs_page_is_current():
    assert DOCS.read_text() == page()

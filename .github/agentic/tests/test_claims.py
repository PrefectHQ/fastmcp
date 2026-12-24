import os
import subprocess
import sys
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path
from uuid import uuid4

import pytest
from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import GlobalConcurrencyLimitUpdate
from prefect.testing.utilities import prefect_test_harness

from flows.assessment import claim_work, ensure_claim

WORKER = """
import sys, time
from pathlib import Path
from uuid import UUID
from datetime import UTC, datetime, timedelta
from flows.assessment import claim_work
name, marker, release, owner, slots = sys.argv[1:]
with claim_work([name], UUID(owner), datetime.now(UTC)+timedelta(seconds=45), slots=int(slots)):
    Path(marker).touch()
    while not Path(release).exists():
        time.sleep(.02)
"""


def wait_for(path: Path, process: subprocess.Popen) -> None:
    deadline = time.monotonic() + 25
    while not path.exists():
        if process.poll() is not None:
            raise AssertionError(f"Worker exited {process.returncode}")
        if time.monotonic() > deadline:
            raise AssertionError(f"Worker did not reach {path.name}")
        time.sleep(0.05)


def test_same_issue_is_exclusive_while_other_issues_progress(tmp_path):
    processes = []
    with prefect_test_harness(), get_client(sync_client=True) as client:
        environment = {
            k: v
            for k, v in os.environ.items()
            if k not in {"PREFECT_API_KEY", "PREFECT_API_AUTH_STRING"}
        }
        environment["PREFECT_API_URL"] = str(client.api_url)
        environment["PYTHONPATH"] = str(Path.cwd())

        def start(label, issue):
            marker, release = tmp_path / label, tmp_path / (label + "-release")
            output = (tmp_path / (label + ".log")).open("w")
            p = subprocess.Popen(
                [
                    sys.executable,
                    "-c",
                    WORKER,
                    issue,
                    str(marker),
                    str(release),
                    str(uuid4()),
                    "1",
                ],
                env=environment,
                stdout=output,
                stderr=subprocess.STDOUT,
            )
            output.close()
            processes.append(p)
            return p, marker, release

        try:
            a, entered_a, release_a = start("first", "fastmcp-issue-1")
            wait_for(entered_a, a)
            b, entered_b, release_b = start("overlap", "fastmcp-issue-1")
            c, entered_c, release_c = start("independent", "fastmcp-issue-2")
            wait_for(entered_c, c)
            assert not entered_b.exists()
            assert b.poll() is None
            assert (
                client.read_global_concurrency_limit_by_name(
                    "fastmcp-issue-1"
                ).active_slots
                == 1
            )
            release_a.touch()
            assert a.wait(timeout=15) == 0
            wait_for(entered_b, b)
            release_b.touch()
            release_c.touch()
            assert b.wait(timeout=15) == 0
            assert c.wait(timeout=15) == 0
            assert (
                client.read_global_concurrency_limit_by_name(
                    "fastmcp-issue-1"
                ).active_slots
                == 0
            )
            assert (
                client.read_global_concurrency_limit_by_name(
                    "fastmcp-issue-2"
                ).active_slots
                == 0
            )

            ensure_claim("disabled")
            client.update_global_concurrency_limit(
                "disabled", GlobalConcurrencyLimitUpdate(active=False)
            )
            with pytest.raises(ValueError, match="misconfigured"):
                with claim_work(
                    ["disabled"], uuid4(), datetime.now(UTC) + timedelta(minutes=1)
                ):
                    pytest.fail("Inactive claim admitted work")
            with pytest.raises(RuntimeError, match="worker failed"):
                with claim_work(
                    ["fastmcp-issue-1"],
                    uuid4(),
                    datetime.now(UTC) + timedelta(minutes=1),
                ):
                    raise RuntimeError("worker failed")
            assert (
                client.read_global_concurrency_limit_by_name(
                    "fastmcp-issue-1"
                ).active_slots
                == 0
            )
        finally:
            for process in processes:
                if process.poll() is None:
                    process.kill()
                process.wait(timeout=10)

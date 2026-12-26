"""Stopping a reloaded server must also stop the processes it started."""

import asyncio
import sys
from pathlib import Path

import psutil
import pytest

from fastmcp.cli.run import _terminate_process

# Stands in for `uv run` or a reload watcher: it starts the server as a child
# process, records the child's PID and waits for it.
LAUNCHER = """
import pathlib, subprocess, sys
server = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
pid_file = pathlib.Path(sys.argv[1])
pid_file.with_suffix(".tmp").write_text(str(server.pid))
pid_file.with_suffix(".tmp").rename(pid_file)
server.wait()
"""


async def _start_and_terminate(pid_file: Path) -> None:
    process = await asyncio.create_subprocess_exec(
        sys.executable,
        "-c",
        LAUNCHER,
        str(pid_file),
        start_new_session=sys.platform != "win32",
    )
    while not pid_file.exists():
        await asyncio.sleep(0.05)
    server = psutil.Process(int(pid_file.read_text()))
    try:
        await _terminate_process(process)

        assert process.returncode is not None
        _, alive = psutil.wait_procs([server], timeout=5)
        assert alive == []
    finally:
        if server.is_running():
            server.kill()


@pytest.mark.timeout(20)
def test_terminate_process_stops_descendants(tmp_path: Path):
    # The selector loop that conftest selects on Windows cannot run subprocesses.
    if sys.platform == "win32":
        loop = asyncio.ProactorEventLoop()
    else:
        loop = asyncio.new_event_loop()
    try:
        loop.run_until_complete(_start_and_terminate(tmp_path / "server.pid"))
    finally:
        loop.close()

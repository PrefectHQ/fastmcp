"""Lifespan teardown when an HTTP server process is stopped by a signal."""

import signal
import socket
import subprocess
import sys
import textwrap
import time
from collections.abc import Callable
from pathlib import Path

import pytest

from fastmcp.utilities.http import find_available_port

SERVER_SCRIPT = textwrap.dedent(
    """
    import sys
    from pathlib import Path

    import anyio

    from fastmcp import FastMCP
    from fastmcp.server.lifespan import lifespan

    events = Path(sys.argv[1])

    def record(event):
        with events.open("a") as f:
            f.write(event + "\\n")

    @lifespan
    async def app_lifespan(server):
        record("startup")
        try:
            yield {}
        finally:
            await anyio.sleep(0.05)
            record("shutdown")

    FastMCP("signal-shutdown", lifespan=app_lifespan).run(
        transport=sys.argv[2],
        host="127.0.0.1",
        port=int(sys.argv[3]),
        show_banner=False,
        log_level="error",
    )
    """
)


EMBEDDED_SCRIPT = textwrap.dedent(
    """
    import asyncio
    import sys
    from pathlib import Path

    from fastmcp import FastMCP
    from fastmcp.server.lifespan import lifespan

    events = Path(sys.argv[1])

    def record(event):
        with events.open("a") as f:
            f.write(event + "\\n")

    @lifespan
    async def app_lifespan(server):
        try:
            yield {}
        finally:
            await asyncio.sleep(0.05)
            record("lifespan")

    async def main():
        try:
            await FastMCP("embedded", lifespan=app_lifespan).run_http_async(
                transport=sys.argv[2],
                host="127.0.0.1",
                port=int(sys.argv[3]),
                show_banner=False,
                log_level="error",
            )
        except asyncio.CancelledError:
            record("cancelled")
            raise
        finally:
            await asyncio.sleep(0.05)
            record("caller")

    asyncio.run(main())
    """
)


def _wait_for(predicate: Callable[[], bool], timeout: float) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return True
        time.sleep(0.05)
    return predicate()


def _accepts_connections(port: int) -> bool:
    try:
        with socket.create_connection(("127.0.0.1", port), timeout=0.2):
            return True
    except OSError:
        return False


def _run_and_signal(
    script: str, tmp_path: Path, transport: str, sig: signal.Signals
) -> tuple[list[str], int]:
    """Start a server script, signal it once it serves, and return its events."""
    events = tmp_path / "events.txt"
    port = find_available_port()
    process = subprocess.Popen(
        [sys.executable, "-c", script, str(events), transport, str(port)],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    try:
        # Accepting connections means Uvicorn has installed its signal handlers.
        assert _wait_for(lambda: _accepts_connections(port), 15)
        process.send_signal(sig)
        returncode = process.wait(timeout=10)
    finally:
        if process.poll() is None:
            process.kill()
            process.wait()
    return events.read_text().splitlines(), returncode


@pytest.mark.subprocess_heavy
@pytest.mark.timeout(30)
@pytest.mark.skipif(sys.platform == "win32", reason="POSIX signals")
@pytest.mark.parametrize("transport", ["http", "sse"])
@pytest.mark.parametrize("sig", [signal.SIGTERM, signal.SIGINT])
def test_signal_runs_lifespan_teardown(
    tmp_path: Path, transport: str, sig: signal.Signals
) -> None:
    events, returncode = _run_and_signal(SERVER_SCRIPT, tmp_path, transport, sig)

    assert events == ["startup", "shutdown"]
    if sig == signal.SIGTERM:
        # The signal still ends the process once teardown has finished.
        assert returncode == -signal.SIGTERM


@pytest.mark.subprocess_heavy
@pytest.mark.timeout(30)
@pytest.mark.skipif(sys.platform == "win32", reason="POSIX signals")
@pytest.mark.parametrize("transport", ["http", "sse"])
def test_interrupt_cancels_caller_before_its_cleanup(
    tmp_path: Path, transport: str
) -> None:
    """The caller of `run_http_async()` sees the cancellation, then cleans up."""
    events, _ = _run_and_signal(EMBEDDED_SCRIPT, tmp_path, transport, signal.SIGINT)

    assert events == ["lifespan", "cancelled", "caller"]

"""Stateless stdio serves requests that arrive without a handshake (#6931)."""

import json
import subprocess
import sys
from pathlib import Path

import anyio
import pytest

SERVER = """
from fastmcp import FastMCP

mcp = FastMCP("s")


@mcp.tool
def add(a: int, b: int) -> int:
    return a + b


if __name__ == "__main__":
    mcp.run(transport="stdio", stateless={stateless}, show_banner=False)
"""

CALL = {
    "jsonrpc": "2.0",
    "id": 7,
    "method": "tools/call",
    "params": {"name": "add", "arguments": {"a": 1, "b": 2}},
}


async def _first_response(script: Path) -> dict:
    # A plain Popen read in a thread: Windows test loops can't spawn
    # subprocesses through asyncio.
    process = subprocess.Popen(
        [sys.executable, str(script)],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
    )
    try:
        assert process.stdin is not None and process.stdout is not None
        process.stdin.write((json.dumps(CALL) + "\n").encode())
        process.stdin.flush()
        with anyio.fail_after(30):
            line = await anyio.to_thread.run_sync(
                process.stdout.readline, abandon_on_cancel=True
            )
    finally:
        process.kill()
        process.wait()
        for pipe in (process.stdin, process.stdout):
            if pipe is not None:
                pipe.close()
    return json.loads(line)


@pytest.mark.parametrize("stateless", [True, False])
async def test_call_without_initialize(tmp_path: Path, stateless: bool):
    script = tmp_path / "server.py"
    script.write_text(SERVER.format(stateless=stateless))

    response = await _first_response(script)

    if stateless:
        assert response["result"]["structuredContent"] == {"result": 3}
    else:
        assert "error" in response

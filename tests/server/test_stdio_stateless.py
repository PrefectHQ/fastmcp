"""Stateless stdio serves requests that arrive without a handshake (#6931)."""

import json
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
    async with await anyio.open_process(
        [sys.executable, str(script)], stderr=None
    ) as process:
        assert process.stdin is not None and process.stdout is not None
        await process.stdin.send((json.dumps(CALL) + "\n").encode())
        buffer = b""
        with anyio.fail_after(20):
            while b"\n" not in buffer:
                buffer += await process.stdout.receive()
        process.terminate()
    return json.loads(buffer.split(b"\n", 1)[0])


@pytest.mark.parametrize("stateless", [True, False])
async def test_call_without_initialize(tmp_path: Path, stateless: bool):
    script = tmp_path / "server.py"
    script.write_text(SERVER.format(stateless=stateless))

    response = await _first_response(script)

    if stateless:
        assert response["result"]["structuredContent"] == {"result": 3}
    else:
        assert "error" in response

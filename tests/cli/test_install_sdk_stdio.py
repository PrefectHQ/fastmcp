"""Installed MCP client entries must launch official SDK servers over stdio."""

from __future__ import annotations

import asyncio
import io
import json
import sys
from contextlib import redirect_stdout
from pathlib import Path

import pytest

from fastmcp import Client
from fastmcp.cli.install.mcp_json import install_mcp_json
from fastmcp.cli.install.stdio import install_stdio
from fastmcp.client.transports import StdioTransport

SDK_SERVER = """\
from mcp.server import MCPServer

mcp = MCPServer("demo")

@mcp.tool()
def hello() -> str:
    return "hello"
"""

FASTMCP_SERVER = """\
from fastmcp import FastMCP

mcp = FastMCP("demo")

@mcp.tool()
def hello() -> str:
    return "hello"
"""


def _write_server(tmp_path: Path, source: str, name: str = "server.py") -> Path:
    server_file = tmp_path / name
    server_file.write_text(source, encoding="utf-8")
    return server_file


def _generated_mcp_json(server_file: Path) -> dict[str, object]:
    captured = io.StringIO()
    with redirect_stdout(captured):
        assert install_mcp_json(file=server_file, server_object=None, name="demo")
    return json.loads(captured.getvalue())


def _inner_run_args(config: dict[str, object]) -> list[str]:
    server = config["demo"]
    assert isinstance(server, dict)
    args = server["args"]
    assert isinstance(args, list)
    for index, part in enumerate(args[:-1]):
        if part == "fastmcp" and args[index + 1] == "run":
            return [str(item) for item in args[index + 1 :]]
    raise AssertionError(f"installed entry does not launch fastmcp run: {args}")


def _fastmcp_executable() -> str:
    sibling = Path(sys.executable).with_name("fastmcp")
    if sibling.is_file():
        return str(sibling)
    return "fastmcp"


async def _list_tools_from_installed_entry(run_args: list[str]) -> list[str]:
    transport = StdioTransport(
        command=_fastmcp_executable(),
        args=[*run_args, "--no-banner"],
    )
    async with asyncio.timeout(8):
        async with Client(transport) as client:
            tools = await client.list_tools()
    names = [tool.name for tool in tools]
    assert names == ["hello"]
    assert all(isinstance(name, str) for name in names)
    return names


@pytest.mark.client_process
@pytest.mark.subprocess_heavy
@pytest.mark.timeout(20)
async def test_installed_sdk_server_lists_tools_over_stdio(tmp_path: Path) -> None:
    """A client launching the mcp-json entry for an SDK server must connect."""
    server_file = _write_server(tmp_path, SDK_SERVER)
    config = _generated_mcp_json(server_file)
    await _list_tools_from_installed_entry(_inner_run_args(config))


@pytest.mark.client_process
@pytest.mark.subprocess_heavy
@pytest.mark.timeout(20)
async def test_installed_fastmcp_server_lists_tools_over_stdio(tmp_path: Path) -> None:
    """FastMCP servers installed the same way must keep connecting over stdio."""
    server_file = _write_server(tmp_path, FASTMCP_SERVER)
    config = _generated_mcp_json(server_file)
    await _list_tools_from_installed_entry(_inner_run_args(config))


@pytest.mark.client_process
@pytest.mark.subprocess_heavy
@pytest.mark.timeout(20)
async def test_existing_fastmcp_install_entry_without_transport_still_connects(
    tmp_path: Path,
) -> None:
    """Already-written FastMCP entries omit --transport and must keep working."""
    server_file = _write_server(tmp_path, FASTMCP_SERVER)
    await _list_tools_from_installed_entry(["run", str(server_file.resolve())])


def test_mcp_json_stdio_command_requests_stdio_transport(tmp_path: Path) -> None:
    server_file = _write_server(tmp_path, SDK_SERVER)
    config = _generated_mcp_json(server_file)
    run_args = _inner_run_args(config)
    assert run_args[-2:] == ["--transport", "stdio"]


def test_stdio_install_command_requests_stdio_transport(tmp_path: Path) -> None:
    server_file = _write_server(tmp_path, SDK_SERVER)
    captured = io.StringIO()
    with redirect_stdout(captured):
        assert install_stdio(file=server_file, server_object=None)
    assert "--transport stdio" in captured.getvalue()

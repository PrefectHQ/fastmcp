"""Clients start the servers that `fastmcp install` adds and talk to them over stdio."""

import base64
import json
import shlex
import sys
from pathlib import Path
from subprocess import CompletedProcess
from unittest.mock import Mock
from urllib.parse import parse_qs, urlparse

import pytest

from fastmcp import Client
from fastmcp.cli.install import (
    claude_code,
    codex_cli,
    cursor,
    gemini_cli,
    goose,
    install_app,
)
from fastmcp.client.transports import StdioTransport

FASTMCP_SERVER = """
from fastmcp import FastMCP

mcp = FastMCP("demo")


@mcp.tool
def hello() -> str:
    return "hello"
"""

SDK_SERVER = """
from mcp.server import MCPServer

mcp = MCPServer("demo")


@mcp.tool()
def hello() -> str:
    return "hello"
"""


async def install(*arguments: str) -> None:
    await install_app.run_async(
        list(arguments), exit_on_error=False, result_action="return_value"
    )


@pytest.fixture
def server_file(tmp_path: Path) -> Path:
    server_file = tmp_path / "server.py"
    server_file.write_text(FASTMCP_SERVER, encoding="utf-8")
    return server_file


class TestInstalledCommand:
    """Every install target writes a command that names the stdio transport."""

    def assert_runs_over_stdio(self, command: list[str], server_file: Path) -> None:
        assert command[-5:] == [
            "fastmcp",
            "run",
            f"{server_file.resolve()}:mcp",
            "--transport",
            "stdio",
        ]

    @pytest.mark.parametrize(
        "target,module,finder",
        [
            ("claude-code", claude_code, "find_claude_command"),
            ("codex-cli", codex_cli, "find_codex_command"),
            ("gemini-cli", gemini_cli, "find_gemini_command"),
        ],
    )
    async def test_client_cli(
        self,
        server_file: Path,
        monkeypatch: pytest.MonkeyPatch,
        target: str,
        module: object,
        finder: str,
    ):
        run = Mock(return_value=CompletedProcess([], 0, stdout="", stderr=""))
        monkeypatch.setattr(module, finder, lambda: target)
        monkeypatch.setattr(module, "run_cli_command", run)

        await install(target, f"{server_file}:mcp")

        self.assert_runs_over_stdio(run.call_args.args[0], server_file)

    @pytest.mark.parametrize(
        "target,option,config_name",
        [
            ("claude-desktop", "--config-path", "claude_desktop_config.json"),
            ("cursor", "--workspace", ".cursor/mcp.json"),
        ],
    )
    async def test_config_file(
        self,
        server_file: Path,
        tmp_path: Path,
        target: str,
        option: str,
        config_name: str,
    ):
        await install(target, f"{server_file}:mcp", option, str(tmp_path))

        config = json.loads((tmp_path / config_name).read_text(encoding="utf-8"))
        self.assert_runs_over_stdio(config["mcpServers"]["demo"]["args"], server_file)

    async def test_cursor_deeplink(
        self, server_file: Path, monkeypatch: pytest.MonkeyPatch
    ):
        open_deeplink = Mock(return_value=True)
        monkeypatch.setattr(cursor, "open_deeplink", open_deeplink)

        await install("cursor", f"{server_file}:mcp")

        query = parse_qs(urlparse(open_deeplink.call_args.args[0]).query)
        config = json.loads(base64.urlsafe_b64decode(query["config"][0]))
        self.assert_runs_over_stdio(config["args"], server_file)

    async def test_goose_deeplink(
        self, server_file: Path, monkeypatch: pytest.MonkeyPatch
    ):
        open_deeplink = Mock(return_value=True)
        monkeypatch.setattr(goose, "open_deeplink", open_deeplink)

        await install("goose", f"{server_file}:mcp")

        query = parse_qs(urlparse(open_deeplink.call_args.args[0]).query)
        self.assert_runs_over_stdio(query["arg"], server_file)

    async def test_mcp_json(
        self, server_file: Path, capsys: pytest.CaptureFixture[str]
    ):
        await install("mcp-json", f"{server_file}:mcp")

        config = json.loads(capsys.readouterr().out)
        self.assert_runs_over_stdio(config["demo"]["args"], server_file)

    async def test_stdio(self, server_file: Path, capsys: pytest.CaptureFixture[str]):
        await install("stdio", f"{server_file}:mcp")

        self.assert_runs_over_stdio(shlex.split(capsys.readouterr().out), server_file)


@pytest.mark.client_process
@pytest.mark.timeout(30)
@pytest.mark.parametrize(
    "source,env",
    [
        pytest.param(SDK_SERVER, {}, id="sdk-server"),
        pytest.param(
            FASTMCP_SERVER, {"FASTMCP_TRANSPORT": "http"}, id="http-by-default"
        ),
    ],
)
async def test_client_connects_to_installed_server(
    tmp_path: Path,
    capsys: pytest.CaptureFixture[str],
    source: str,
    env: dict[str, str],
):
    """The installed command answers over stdio even when `fastmcp run` defaults to HTTP."""
    server_file = tmp_path / "server.py"
    server_file.write_text(source, encoding="utf-8")
    await install("mcp-json", str(server_file), "--name", "demo")
    arguments = json.loads(capsys.readouterr().out)["demo"]["args"]
    # Skip the `uv run --with fastmcp` prefix so this runs the code under test.
    fastmcp_arguments = arguments[arguments.index("run", 1) :]

    transport = StdioTransport(
        sys.executable,
        ["-m", "fastmcp.cli", *fastmcp_arguments],
        env=env,
        log_file=tmp_path / "server.log",
    )
    async with Client(transport, init_timeout=20) as client:
        assert [tool.name for tool in await client.list_tools()] == ["hello"]

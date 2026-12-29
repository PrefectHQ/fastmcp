import json
from pathlib import Path
from typing import Any
from unittest.mock import patch

import pytest

import fastmcp.cli.generate as generate_module
from fastmcp import Client, FastMCP
from fastmcp.cli.discovery import discover_servers, expand_env_vars, resolve_name
from fastmcp.cli.generate import generate_cli_command
from fastmcp.client.transports import StdioTransport, StreamableHttpTransport


@pytest.fixture
def project(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    home = tmp_path / "home"
    home.mkdir()
    project = tmp_path / "project"
    project.mkdir()
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: home)
    monkeypatch.setenv("XDG_CONFIG_HOME", str(home / ".config"))
    monkeypatch.setenv("DEMO_KEY", "secret")
    monkeypatch.delenv("DEMO_UNSET", raising=False)
    return project


def write_config(path: Path, entry: dict[str, Any]) -> None:
    path.write_text(json.dumps({"mcpServers": {"demo": entry}}), encoding="utf-8")


@pytest.mark.parametrize(
    "value, expected",
    [
        ("Bearer ${DEMO_KEY}", "Bearer secret"),
        ("${DEMO_KEY}-${DEMO_KEY}", "secret-secret"),
        ("${DEMO_KEY:-other}", "secret"),
        ("${DEMO_UNSET:-https://example.com}/mcp", "https://example.com/mcp"),
        ("${DEMO_UNSET:-}", ""),
        ("${DEMO_EMPTY:-other}", ""),
        ("${DEMO_UNSET}", "${DEMO_UNSET}"),
        ("$DEMO_KEY", "$DEMO_KEY"),
        ("${env:DEMO_KEY}", "${env:DEMO_KEY}"),
    ],
)
def test_expand_env_vars(
    monkeypatch: pytest.MonkeyPatch, value: str, expected: str
) -> None:
    monkeypatch.setenv("DEMO_KEY", "secret")
    monkeypatch.setenv("DEMO_EMPTY", "")
    monkeypatch.delenv("DEMO_UNSET", raising=False)
    assert expand_env_vars(value) == expected


@pytest.mark.parametrize("name", ["demo", "claude-code:demo"])
def test_stdio_server_expands_variables(project: Path, name: str) -> None:
    write_config(
        project / ".mcp.json",
        {
            "command": "${DEMO_UNSET:-python}",
            "args": ["server.py", "--key=${DEMO_KEY}"],
            "env": {"API_KEY": "${DEMO_KEY}", "PORT": 8080},
        },
    )
    transport = resolve_name(name, start_dir=project)
    assert isinstance(transport, StdioTransport)
    assert transport.command == "python"
    assert transport.args == ["server.py", "--key=secret"]
    assert transport.env == {"API_KEY": "secret", "PORT": "8080"}


def test_remote_server_expands_variables(project: Path) -> None:
    write_config(
        project / ".mcp.json",
        {
            "type": "http",
            "url": "${DEMO_UNSET:-https://example.com}/mcp",
            "headers": {"Authorization": "Bearer ${DEMO_KEY}"},
        },
    )
    transport = resolve_name("claude-code:demo", start_dir=project)
    assert isinstance(transport, StreamableHttpTransport)
    assert transport.url == "https://example.com/mcp"
    assert transport.headers == {"Authorization": "Bearer secret"}


def test_user_config_expands_variables(project: Path) -> None:
    write_config(
        Path.home() / ".claude.json",
        {"command": "python", "env": {"API_KEY": "${DEMO_KEY}"}},
    )
    transport = resolve_name("claude-code:demo", start_dir=project)
    assert isinstance(transport, StdioTransport)
    assert transport.env == {"API_KEY": "secret"}


def test_other_sources_keep_their_text(project: Path) -> None:
    write_config(
        project / "mcp.json", {"command": "python", "env": {"API_KEY": "${DEMO_KEY}"}}
    )
    transport = resolve_name("project:demo", start_dir=project)
    assert isinstance(transport, StdioTransport)
    assert transport.env == {"API_KEY": "${DEMO_KEY}"}


def test_discovery_output_hides_values(project: Path) -> None:
    write_config(
        project / ".mcp.json", {"command": "python", "args": ["--key=${DEMO_KEY}"]}
    )
    (server,) = discover_servers(project)
    assert server.transport_summary == "stdio: python --key=${DEMO_KEY}"


@pytest.mark.parametrize(
    "entry, field, name",
    [
        (
            {
                "command": "python",
                "args": ["--key=${DEMO_KEY}"],
                "env": {"API_KEY": "${DEMO_KEY}"},
            },
            "env",
            "API_KEY",
        ),
        (
            {
                "type": "http",
                "url": "https://example.com/mcp",
                "headers": {"X-Api-Key": "${DEMO_KEY}"},
            },
            "headers",
            "X-Api-Key",
        ),
    ],
)
async def test_generated_cli_reads_variables_when_it_runs(
    project: Path,
    monkeypatch: pytest.MonkeyPatch,
    entry: dict[str, Any],
    field: str,
    name: str,
) -> None:
    write_config(project / ".mcp.json", entry)
    monkeypatch.chdir(project)
    output = project / "cli.py"
    with patch.object(
        generate_module, "_build_client", return_value=Client(FastMCP("demo"))
    ):
        await generate_cli_command("claude-code:demo", str(output), no_skill=True)

    script = output.read_text(encoding="utf-8")
    assert "secret" not in script

    monkeypatch.setenv("DEMO_KEY", "rotated")
    namespace: dict[str, Any] = {"__name__": "generated_cli"}
    exec(compile(script, str(output), "exec"), namespace)
    assert getattr(namespace["CLIENT_SPEC"], field)[name] == "rotated"

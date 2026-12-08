import json
from pathlib import Path

import pytest

from fastmcp.cli.discovery import _scan_claude_code, resolve_name
from fastmcp.client.transports import StreamableHttpTransport


def write_config(path: Path, servers: dict[str, dict]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps({"mcpServers": servers}), encoding="utf-8")


@pytest.mark.parametrize("user_config", [None, "{bad", "[]", "{}"])
def test_shared_claude_config_without_user_entries(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, user_config: str | None
) -> None:
    home = tmp_path / "home"
    home.mkdir()
    project = tmp_path / "project"
    shared_path = project / ".mcp.json"
    write_config(shared_path, {"shared": {"type": "http", "url": "http://shared/mcp"}})
    if user_config is not None:
        (home / ".claude.json").write_text(user_config, encoding="utf-8")
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: home)

    (server,) = _scan_claude_code(project)
    assert server.name == "shared"
    assert server.source == "claude-code"
    assert server.config_path == shared_path
    transport = resolve_name("claude-code:shared", start_dir=project)
    assert isinstance(transport, StreamableHttpTransport)
    assert transport.url == "http://shared/mcp"


@pytest.mark.parametrize("local_override", [False, True])
def test_claude_scope_precedence(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, local_override: bool
) -> None:
    home = tmp_path / "home"
    home.mkdir()
    project = tmp_path / "project"
    shared_path = project / ".mcp.json"
    write_config(
        shared_path,
        {
            "shared-only": {"type": "http", "url": "http://shared/mcp"},
            "same": {"type": "http", "url": "http://shared/mcp"},
        },
    )
    data = {
        "mcpServers": {
            "user-only": {"type": "http", "url": "http://user/mcp"},
            "same": {"type": "http", "url": "http://user/mcp"},
        },
        "projects": {
            str(project.resolve()): {
                "mcpServers": (
                    {"same": {"type": "http", "url": "http://local/mcp"}}
                    if local_override
                    else {}
                )
            }
        },
    }
    user_path = home / ".claude.json"
    user_path.write_text(json.dumps(data), encoding="utf-8")
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: home)

    servers = _scan_claude_code(project)
    assert {server.name for server in servers} == {"user-only", "shared-only", "same"}
    assert len(servers) == 3
    assert all(server.source == "claude-code" for server in servers)
    winner = next(server for server in servers if server.name == "same")
    assert winner.config_path == (user_path if local_override else shared_path)
    transport = resolve_name("claude-code:same", start_dir=project)
    assert isinstance(transport, StreamableHttpTransport)
    assert transport.url == (
        "http://local/mcp" if local_override else "http://shared/mcp"
    )

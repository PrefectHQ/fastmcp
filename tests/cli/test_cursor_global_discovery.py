import json
from pathlib import Path

import pytest

from fastmcp.cli.discovery import _scan_cursor_workspace, resolve_name
from fastmcp.client.transports import StreamableHttpTransport


def write_config(path: Path, servers: dict[str, dict]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps({"mcpServers": servers}), encoding="utf-8")


@pytest.mark.parametrize("inside_home", [True, False])
def test_cursor_merges_global_and_nearest_workspace(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, inside_home: bool
) -> None:
    home = tmp_path / "home"
    project = (home if inside_home else tmp_path / "outside") / "project"
    global_path = home / ".cursor" / "mcp.json"
    local_path = project / ".cursor" / "mcp.json"
    write_config(
        global_path,
        {
            "global-only": {"url": "http://global/mcp"},
            "same": {"url": "http://global/mcp"},
        },
    )
    write_config(
        local_path,
        {
            "project-only": {"url": "http://project/mcp"},
            "same": {"url": "http://project/mcp"},
        },
    )
    nested = project / "src" / "nested"
    nested.mkdir(parents=True)
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: home)

    found = _scan_cursor_workspace(nested)
    assert {server.name for server in found} == {"global-only", "project-only", "same"}
    assert len(found) == 3
    assert all(server.source == "cursor" for server in found)
    assert (
        next(server for server in found if server.name == "global-only").config_path
        == global_path
    )
    assert (
        next(server for server in found if server.name == "same").config_path
        == local_path
    )
    transport = resolve_name("cursor:same", start_dir=nested)
    assert isinstance(transport, StreamableHttpTransport)
    assert transport.url == "http://project/mcp"


def test_cursor_global_config_outside_home(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    home = tmp_path / "home"
    project = tmp_path / "outside"
    project.mkdir()
    global_path = home / ".cursor" / "mcp.json"
    write_config(global_path, {"global": {"url": "http://global/mcp"}})
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: home)
    is_file = Path.is_file
    monkeypatch.setattr(
        Path, "is_file", lambda path: path.is_relative_to(tmp_path) and is_file(path)
    )
    (server,) = _scan_cursor_workspace(project)
    assert server.name == "global"
    assert server.config_path == global_path
    assert len(_scan_cursor_workspace(home)) == 1

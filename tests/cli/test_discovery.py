"""Tests for MCP server discovery and name-based resolution."""

import json
from pathlib import Path
from typing import Any

import pytest
import yaml

from fastmcp.cli.client import _is_http_target, resolve_server_spec
from fastmcp.cli.discovery import (
    DiscoveredServer,
    _normalize_server_entry,
    _parse_mcp_config,
    _scan_claude_code,
    _scan_claude_desktop,
    _scan_cursor_workspace,
    _scan_gemini,
    _scan_goose,
    _scan_project_mcp_json,
    discover_servers,
    resolve_name,
)
from fastmcp.client.transports.http import StreamableHttpTransport
from fastmcp.client.transports.sse import SSETransport
from fastmcp.client.transports.stdio import StdioTransport
from fastmcp.mcp_config import RemoteMCPServer, StdioMCPServer

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------

_STDIO_CONFIG: dict[str, Any] = {
    "mcpServers": {
        "weather": {
            "command": "npx",
            "args": ["-y", "@mcp/weather"],
        },
        "github": {
            "command": "npx",
            "args": ["-y", "@mcp/github"],
            "env": {"GITHUB_TOKEN": "xxx"},
        },
    }
}

_REMOTE_CONFIG: dict[str, Any] = {
    "mcpServers": {
        "api": {
            "url": "http://localhost:8000/mcp",
        },
    }
}


def _write_config(path: Path, data: dict[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data))


# ---------------------------------------------------------------------------
# DiscoveredServer properties
# ---------------------------------------------------------------------------


class TestDiscoveredServer:
    def test_qualified_name(self):
        server = DiscoveredServer(
            name="weather",
            source="claude-desktop",
            config=StdioMCPServer(command="npx", args=["-y", "@mcp/weather"]),
            config_path=Path("/fake/config.json"),
        )
        assert server.qualified_name == "claude-desktop:weather"

    def test_transport_summary_stdio(self):
        server = DiscoveredServer(
            name="weather",
            source="cursor",
            config=StdioMCPServer(command="npx", args=["-y", "@mcp/weather"]),
            config_path=Path("/fake/config.json"),
        )
        assert server.transport_summary == "stdio: npx -y @mcp/weather"

    def test_transport_summary_remote(self):
        server = DiscoveredServer(
            name="api",
            source="project",
            config=RemoteMCPServer(url="http://localhost:8000/mcp"),
            config_path=Path("/fake/config.json"),
        )
        assert server.transport_summary == "http: http://localhost:8000/mcp"

    def test_transport_summary_remote_sse(self):
        server = DiscoveredServer(
            name="api",
            source="project",
            config=RemoteMCPServer(url="http://localhost:8000/sse", transport="sse"),
            config_path=Path("/fake/config.json"),
        )
        assert server.transport_summary == "sse: http://localhost:8000/sse"


# ---------------------------------------------------------------------------
# _parse_mcp_config
# ---------------------------------------------------------------------------


class TestParseMcpConfig:
    def test_valid_config(self, tmp_path: Path):
        path = tmp_path / "config.json"
        _write_config(path, _STDIO_CONFIG)
        servers = _parse_mcp_config(path, "test-source")
        assert len(servers) == 2
        names = {s.name for s in servers}
        assert names == {"weather", "github"}
        assert all(s.source == "test-source" for s in servers)
        assert all(s.config_path == path for s in servers)

    def test_missing_file(self, tmp_path: Path):
        path = tmp_path / "nonexistent.json"
        servers = _parse_mcp_config(path, "test")
        assert servers == []

    def test_invalid_json(self, tmp_path: Path):
        path = tmp_path / "bad.json"
        path.write_text("{not json")
        servers = _parse_mcp_config(path, "test")
        assert servers == []

    def test_no_mcp_servers_key(self, tmp_path: Path):
        path = tmp_path / "config.json"
        _write_config(path, {"something": "else"})
        servers = _parse_mcp_config(path, "test")
        assert servers == []

    def test_empty_mcp_servers(self, tmp_path: Path):
        path = tmp_path / "config.json"
        _write_config(path, {"mcpServers": {}})
        servers = _parse_mcp_config(path, "test")
        assert servers == []

    def test_invalid_server_does_not_hide_valid_servers(
        self, tmp_path: Path, caplog: pytest.LogCaptureFixture
    ):
        path = tmp_path / "config.json"
        _write_config(
            path,
            {
                "mcpServers": {
                    "working": {
                        "command": "python",
                        "args": ["server.py"],
                    },
                    "broken": {
                        "args": ["missing-command.py"],
                    },
                }
            },
        )

        servers = _parse_mcp_config(path, "test")

        assert [server.name for server in servers] == ["working"]
        assert "broken" in caplog.text

    def test_remote_server(self, tmp_path: Path):
        path = tmp_path / "config.json"
        _write_config(path, _REMOTE_CONFIG)
        servers = _parse_mcp_config(path, "test")
        assert len(servers) == 1
        assert isinstance(servers[0].config, RemoteMCPServer)
        assert servers[0].config.url == "http://localhost:8000/mcp"

    def test_reads_as_utf8_explicitly(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        """Regression test for GH-4689: config files must be read with an
        explicit UTF-8 encoding, not the platform's preferred encoding
        (e.g. cp949 on Windows with a non-UTF-8 locale), since that's what
        every tool that writes these files emits."""
        original_read_text = Path.read_text

        def _tracking_read_text(self: Path, *args: Any, **kwargs: Any) -> str:
            assert kwargs.get("encoding") == "utf-8-sig", (
                "path.read_text() must pass encoding='utf-8-sig' explicitly"
            )
            return original_read_text(self, *args, **kwargs)

        monkeypatch.setattr(Path, "read_text", _tracking_read_text)

        path = tmp_path / "config.json"
        path.write_bytes(
            json.dumps(
                {
                    "mcpServers": {
                        "demo": {
                            "command": "echo",
                            "args": ["hello — world"],
                        }
                    }
                }
            ).encode("utf-8")
        )
        servers = _parse_mcp_config(path, "test")
        assert len(servers) == 1
        assert servers[0].name == "demo"


# ---------------------------------------------------------------------------
# Scanner: Claude Desktop
# ---------------------------------------------------------------------------


class TestScanClaudeDesktop:
    def test_finds_config(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        config_dir = tmp_path / "Claude"
        config_path = config_dir / "claude_desktop_config.json"
        _write_config(config_path, _STDIO_CONFIG)

        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        # Force darwin for deterministic path
        monkeypatch.setattr("fastmcp.cli.discovery.sys.platform", "darwin")

        # We need to override the path construction. On macOS it's
        # ~/Library/Application Support/Claude — create that.
        mac_dir = tmp_path / "Library" / "Application Support" / "Claude"
        mac_path = mac_dir / "claude_desktop_config.json"
        _write_config(mac_path, _STDIO_CONFIG)

        servers = _scan_claude_desktop()
        assert len(servers) == 2
        assert all(s.source == "claude-desktop" for s in servers)

    def test_missing_config(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        monkeypatch.setattr("fastmcp.cli.discovery.sys.platform", "darwin")
        servers = _scan_claude_desktop()
        assert servers == []


# ---------------------------------------------------------------------------
# Normalize server entry
# ---------------------------------------------------------------------------


class TestNormalizeServerEntry:
    def test_remote_type_becomes_transport(self):
        entry = {"url": "http://localhost:8000/sse", "type": "sse"}
        result = _normalize_server_entry(entry)
        assert result["transport"] == "sse"
        assert "type" not in result

    def test_remote_with_transport_unchanged(self):
        entry = {"url": "http://localhost:8000/mcp", "transport": "http"}
        result = _normalize_server_entry(entry)
        assert result["transport"] == "http"

    def test_stdio_type_unchanged(self):
        """Stdio entries have ``type`` as a proper field — leave it alone."""
        entry = {"command": "npx", "args": [], "type": "stdio"}
        result = _normalize_server_entry(entry)
        assert result["type"] == "stdio"

    def test_gemini_http_url_becomes_url(self):
        entry = {"httpUrl": "https://api.example.com/mcp/"}
        result = _normalize_server_entry(entry)
        assert result["url"] == "https://api.example.com/mcp/"
        assert "httpUrl" not in result

    def test_gemini_http_url_does_not_override_url(self):
        entry = {"url": "http://real.com", "httpUrl": "http://other.com"}
        result = _normalize_server_entry(entry)
        assert result["url"] == "http://real.com"


# ---------------------------------------------------------------------------
# Scanner: Claude Code
# ---------------------------------------------------------------------------


def _claude_code_config(
    *,
    global_servers: dict[str, Any] | None = None,
    project_path: str | None = None,
    project_servers: dict[str, Any] | None = None,
) -> dict[str, Any]:
    """Build a minimal ~/.claude.json structure."""
    data: dict[str, Any] = {}
    if global_servers is not None:
        data["mcpServers"] = global_servers
    if project_path and project_servers is not None:
        data["projects"] = {project_path: {"mcpServers": project_servers}}
    return data


class TestScanClaudeCode:
    def test_global_servers(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        config_path = tmp_path / ".claude.json"
        _write_config(
            config_path,
            _claude_code_config(global_servers=_STDIO_CONFIG["mcpServers"]),
        )
        servers = _scan_claude_code(tmp_path)
        assert len(servers) == 2
        assert all(s.source == "claude-code" for s in servers)

    def test_project_servers(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        project_dir = tmp_path / "my-project"
        project_dir.mkdir()
        config_path = tmp_path / ".claude.json"
        _write_config(
            config_path,
            _claude_code_config(
                project_path=str(project_dir),
                project_servers={"api": {"url": "http://localhost:8000/mcp"}},
            ),
        )
        servers = _scan_claude_code(project_dir)
        assert len(servers) == 1
        assert servers[0].name == "api"

    def test_project_servers_match_posix_path_key(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        """Claude Code on Windows stores project keys with forward slashes."""
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        project_dir = tmp_path / "my-project"
        project_dir.mkdir()
        config_path = tmp_path / ".claude.json"
        _write_config(
            config_path,
            _claude_code_config(
                project_path=project_dir.resolve().as_posix(),
                project_servers={"api": {"url": "http://localhost:8000/mcp"}},
            ),
        )
        servers = _scan_claude_code(project_dir)
        assert len(servers) == 1
        assert servers[0].name == "api"

    def test_duplicate_project_key_spellings_use_one_entry(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        project_dir = tmp_path / "my-project"
        project_dir.mkdir()
        posix_dir = project_dir.resolve().as_posix()
        config_path = tmp_path / ".claude.json"
        _write_config(
            config_path,
            {
                "projects": {
                    f"{posix_dir}/": {
                        "mcpServers": {"api": {"url": "http://localhost:8000/mcp"}}
                    },
                    posix_dir.replace("/my-project", "/./my-project"): {
                        "mcpServers": {"api": {"url": "http://localhost:9000/mcp"}}
                    },
                }
            },
        )
        servers = _scan_claude_code(project_dir)
        assert len(servers) == 1
        assert servers[0].name == "api"

    def test_global_and_project_combined(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        project_dir = tmp_path / "proj"
        project_dir.mkdir()
        config_path = tmp_path / ".claude.json"
        _write_config(
            config_path,
            _claude_code_config(
                global_servers={"global-tool": {"command": "echo", "args": ["hi"]}},
                project_path=str(project_dir),
                project_servers={"local-tool": {"command": "cat", "args": []}},
            ),
        )
        servers = _scan_claude_code(project_dir)
        names = {s.name for s in servers}
        assert names == {"global-tool", "local-tool"}

    def test_type_normalized_to_transport(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        """Claude Code uses ``type: sse`` — verify it becomes ``transport``."""
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        config_path = tmp_path / ".claude.json"
        _write_config(
            config_path,
            _claude_code_config(
                global_servers={
                    "sse-server": {
                        "type": "sse",
                        "url": "http://localhost:8000/sse",
                    }
                }
            ),
        )
        servers = _scan_claude_code(tmp_path)
        assert len(servers) == 1
        assert isinstance(servers[0].config, RemoteMCPServer)
        assert servers[0].config.transport == "sse"

    def test_missing_file(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        servers = _scan_claude_code(tmp_path)
        assert servers == []

    def test_no_matching_project(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        config_path = tmp_path / ".claude.json"
        _write_config(
            config_path,
            _claude_code_config(
                project_path="/some/other/project",
                project_servers={"tool": {"command": "echo", "args": []}},
            ),
        )
        servers = _scan_claude_code(tmp_path)
        assert servers == []


# ---------------------------------------------------------------------------
# Claude Code environment variable expansion
# ---------------------------------------------------------------------------


class TestClaudeCodeEnvExpansion:
    """Claude Code expands ${VAR} / ${VAR:-default} in .mcp.json entries;

    discovery must expand them the same way instead of passing the
    literal placeholders through to servers.
    """

    def _scan_global(
        self,
        tmp_path: Path,
        monkeypatch: pytest.MonkeyPatch,
        servers: dict[str, Any],
    ) -> list[DiscoveredServer]:
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        _write_config(
            tmp_path / ".claude.json",
            _claude_code_config(global_servers=servers),
        )
        return _scan_claude_code(tmp_path)

    def test_plain_var_expanded_in_command_args_and_env(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setenv("FASTMCP_TEST_BIN_DIR", "/opt/test/bin")
        monkeypatch.setenv("FASTMCP_TEST_TOKEN", "sekrit")
        servers = self._scan_global(
            tmp_path,
            monkeypatch,
            {
                "tool": {
                    "command": "${FASTMCP_TEST_BIN_DIR}/tool-server",
                    "args": ["--home", "${FASTMCP_TEST_BIN_DIR}"],
                    "env": {"TOKEN": "${FASTMCP_TEST_TOKEN}"},
                }
            },
        )
        assert len(servers) == 1
        config = servers[0].config
        assert isinstance(config, StdioMCPServer)
        assert config.command == "/opt/test/bin/tool-server"
        assert config.args == ["--home", "/opt/test/bin"]
        assert config.env == {"TOKEN": "sekrit"}

    def test_default_used_when_var_unset(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.delenv("FASTMCP_TEST_UNSET_PORT", raising=False)
        servers = self._scan_global(
            tmp_path,
            monkeypatch,
            {
                "tool": {
                    "command": "tool-server",
                    "args": ["--port", "${FASTMCP_TEST_UNSET_PORT:-8080}"],
                }
            },
        )
        assert len(servers) == 1
        config = servers[0].config
        assert isinstance(config, StdioMCPServer)
        assert config.args == ["--port", "8080"]

    def test_set_var_wins_over_default(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setenv("FASTMCP_TEST_SET_PORT", "9090")
        servers = self._scan_global(
            tmp_path,
            monkeypatch,
            {
                "tool": {
                    "command": "tool-server",
                    "args": ["--port", "${FASTMCP_TEST_SET_PORT:-8080}"],
                }
            },
        )
        assert len(servers) == 1
        config = servers[0].config
        assert isinstance(config, StdioMCPServer)
        assert config.args == ["--port", "9090"]

    def test_undefined_var_without_default_left_literal(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.delenv("FASTMCP_TEST_MISSING", raising=False)
        servers = self._scan_global(
            tmp_path,
            monkeypatch,
            {
                "tool": {
                    "command": "tool-server",
                    "args": ["${FASTMCP_TEST_MISSING}"],
                }
            },
        )
        assert len(servers) == 1
        config = servers[0].config
        assert isinstance(config, StdioMCPServer)
        assert config.args == ["${FASTMCP_TEST_MISSING}"]

    def test_url_and_headers_expanded(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setenv("FASTMCP_TEST_HOST", "example.test")
        monkeypatch.setenv("FASTMCP_TEST_API_KEY", "key-123")
        servers = self._scan_global(
            tmp_path,
            monkeypatch,
            {
                "api": {
                    "type": "http",
                    "url": "https://${FASTMCP_TEST_HOST}/mcp",
                    "headers": {"Authorization": "Bearer ${FASTMCP_TEST_API_KEY}"},
                }
            },
        )
        assert len(servers) == 1
        config = servers[0].config
        assert isinstance(config, RemoteMCPServer)
        assert config.url == "https://example.test/mcp"
        assert config.headers == {"Authorization": "Bearer key-123"}

    def test_project_mcp_json_expanded(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setenv("FASTMCP_TEST_BIN_DIR", "/opt/test/bin")
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        project_dir = tmp_path / "project"
        _write_config(
            project_dir / ".mcp.json",
            {
                "mcpServers": {
                    "tool": {"command": "${FASTMCP_TEST_BIN_DIR}/tool-server"}
                }
            },
        )
        servers = _scan_claude_code(project_dir)
        assert len(servers) == 1
        config = servers[0].config
        assert isinstance(config, StdioMCPServer)
        assert config.command == "/opt/test/bin/tool-server"

    def test_other_sources_not_expanded(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setenv("FASTMCP_TEST_BIN_DIR", "/opt/test/bin")
        path = tmp_path / "config.json"
        _write_config(
            path,
            {
                "mcpServers": {
                    "tool": {"command": "${FASTMCP_TEST_BIN_DIR}/tool-server"}
                }
            },
        )
        servers = _parse_mcp_config(path, "cursor")
        assert len(servers) == 1
        config = servers[0].config
        assert isinstance(config, StdioMCPServer)
        assert config.command == "${FASTMCP_TEST_BIN_DIR}/tool-server"


# ---------------------------------------------------------------------------
# Scanner: Cursor workspace
# ---------------------------------------------------------------------------


class TestScanCursorWorkspace:
    def test_finds_config_in_cwd(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setattr(
            "fastmcp.cli.discovery.Path.home", lambda: tmp_path / "home"
        )
        cursor_path = tmp_path / ".cursor" / "mcp.json"
        _write_config(cursor_path, _STDIO_CONFIG)
        servers = _scan_cursor_workspace(tmp_path)
        assert len(servers) == 2
        assert all(s.source == "cursor" for s in servers)

    def test_finds_config_in_parent(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setattr(
            "fastmcp.cli.discovery.Path.home", lambda: tmp_path / "home"
        )
        cursor_path = tmp_path / ".cursor" / "mcp.json"
        _write_config(cursor_path, _STDIO_CONFIG)
        child = tmp_path / "src" / "deep"
        child.mkdir(parents=True)
        servers = _scan_cursor_workspace(child)
        assert len(servers) == 2

    def test_stops_at_home(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        # Place config above home — should not be found
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        above_home = tmp_path.parent / ".cursor" / "mcp.json"
        _write_config(above_home, _STDIO_CONFIG)
        child = tmp_path / "project"
        child.mkdir()
        servers = _scan_cursor_workspace(child)
        assert servers == []

    def test_no_config(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        # Confine walk to tmp_path so it doesn't find sibling test dirs
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        servers = _scan_cursor_workspace(tmp_path)
        assert servers == []


# ---------------------------------------------------------------------------
# Scanner: project mcp.json
# ---------------------------------------------------------------------------


class TestScanProjectMcpJson:
    def test_finds_config(self, tmp_path: Path):
        config_path = tmp_path / "mcp.json"
        _write_config(config_path, _STDIO_CONFIG)
        servers = _scan_project_mcp_json(tmp_path)
        assert len(servers) == 2
        assert all(s.source == "project" for s in servers)

    def test_no_config(self, tmp_path: Path):
        servers = _scan_project_mcp_json(tmp_path)
        assert servers == []


# ---------------------------------------------------------------------------
# Scanner: Gemini CLI
# ---------------------------------------------------------------------------


class TestScanGemini:
    def test_user_level_config(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        config_path = tmp_path / ".gemini" / "settings.json"
        _write_config(config_path, _STDIO_CONFIG)
        servers = _scan_gemini(tmp_path)
        assert len(servers) == 2
        assert all(s.source == "gemini" for s in servers)

    def test_project_level_config(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        project_dir = tmp_path / "my-project"
        project_dir.mkdir()
        config_path = project_dir / ".gemini" / "settings.json"
        _write_config(config_path, _STDIO_CONFIG)
        servers = _scan_gemini(project_dir)
        assert len(servers) == 2

    @pytest.mark.parametrize("name", ["weather", "gemini:weather"])
    def test_project_overrides_user(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch, name: str
    ):
        home = tmp_path / "home"
        project = home / "project"
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: home)
        monkeypatch.setenv("XDG_CONFIG_HOME", str(home / ".config"))
        user_path = home / ".gemini" / "settings.json"
        project_path = project / ".gemini" / "settings.json"
        _write_config(
            user_path,
            {
                "mcpServers": {
                    "weather": {"httpUrl": "https://user.example/mcp"},
                    "user-only": {"command": "user-command"},
                }
            },
        )
        _write_config(
            project_path,
            {
                "mcpServers": {
                    "weather": {"httpUrl": "https://project.example/mcp"},
                    "project-only": {"command": "project-command"},
                }
            },
        )

        servers = _scan_gemini(project)
        assert len(servers) == 3
        by_name = {server.name: server for server in servers}
        assert set(by_name) == {"weather", "user-only", "project-only"}
        assert by_name["weather"].config_path == project_path
        assert by_name["user-only"].config_path == user_path
        assert by_name["project-only"].config_path == project_path
        transport = resolve_name(name, project)
        assert isinstance(transport, StreamableHttpTransport)
        assert transport.url == "https://project.example/mcp"

    def test_project_replaces_entire_stdio_server(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        project = tmp_path / "project"
        _write_config(
            tmp_path / ".gemini" / "settings.json",
            {
                "mcpServers": {
                    "weather": {
                        "command": "user-command",
                        "args": ["user-arg"],
                        "env": {"USER_ONLY": "user-value"},
                    },
                }
            },
        )
        project_path = project / ".gemini" / "settings.json"
        _write_config(
            project_path,
            {
                "mcpServers": {
                    "weather": {"command": "project-command"},
                }
            },
        )

        servers = _scan_gemini(project)
        assert len(servers) == 1
        assert servers[0].config_path == project_path
        assert isinstance(servers[0].config, StdioMCPServer)
        assert servers[0].config.command == "project-command"
        assert servers[0].config.args == []
        assert servers[0].config.env == {}

    @pytest.mark.parametrize(
        "project_contents", ["{", '{"mcpServers": {"weather": {}}}']
    )
    def test_invalid_project_preserves_user_server(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch, project_contents: str
    ):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        user_path = tmp_path / ".gemini" / "settings.json"
        _write_config(
            user_path,
            {
                "mcpServers": {
                    "weather": {"command": "user-command"},
                }
            },
        )
        project = tmp_path / "project"
        project_path = project / ".gemini" / "settings.json"
        project_path.parent.mkdir(parents=True)
        project_path.write_text(project_contents)

        servers = _scan_gemini(project)
        assert len(servers) == 1
        assert servers[0].config_path == user_path
        assert isinstance(servers[0].config, StdioMCPServer)
        assert servers[0].config.command == "user-command"

    def test_http_url_normalized(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        """Gemini uses ``httpUrl`` — verify it becomes ``url``."""
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        config_path = tmp_path / ".gemini" / "settings.json"
        _write_config(
            config_path,
            {
                "mcpServers": {
                    "api": {"httpUrl": "https://api.example.com/mcp/"},
                }
            },
        )
        servers = _scan_gemini(tmp_path)
        assert len(servers) == 1
        assert isinstance(servers[0].config, RemoteMCPServer)
        assert servers[0].config.url == "https://api.example.com/mcp/"

    def test_missing_config(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        servers = _scan_gemini(tmp_path)
        assert servers == []


# ---------------------------------------------------------------------------
# Scanner: Goose
# ---------------------------------------------------------------------------

_GOOSE_CONFIG = {
    "extensions": {
        "developer": {
            "enabled": True,
            "name": "developer",
            "type": "builtin",
        },
        "tavily": {
            "cmd": "npx",
            "args": ["-y", "mcp-tavily-search"],
            "enabled": True,
            "envs": {"TAVILY_API_KEY": "xxx"},
            "type": "stdio",
        },
        "disabled-tool": {
            "cmd": "echo",
            "args": ["hi"],
            "enabled": False,
            "type": "stdio",
        },
    }
}


class TestScanGoose:
    @pytest.fixture(params=["linux", "win32"])
    def goose_config_path(
        self,
        request: pytest.FixtureRequest,
        tmp_path: Path,
        monkeypatch: pytest.MonkeyPatch,
    ) -> Path:
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        monkeypatch.setattr("fastmcp.cli.discovery.sys.platform", request.param)
        config_root = tmp_path / "config-root"
        monkeypatch.setenv("XDG_CONFIG_HOME", str(config_root))
        monkeypatch.setenv("APPDATA", str(config_root))
        if request.param == "win32":
            path = config_root / "Block" / "goose" / "config" / "config.yaml"
        else:
            path = config_root / "goose" / "config.yaml"
        path.parent.mkdir(parents=True)
        return path

    @pytest.mark.parametrize(
        "url", ["https://example.com/mcp", "https://example.com/sse"]
    )
    @pytest.mark.parametrize("headers", [None, {"X-Tenant": "test-only"}])
    def test_streamable_http_discovery_and_resolution(
        self,
        goose_config_path: Path,
        tmp_path: Path,
        url: str,
        headers: dict[str, str] | None,
    ):
        extension: dict[str, Any] = {
            "enabled": True,
            "type": "streamable_http",
            "uri": url,
        }
        if headers is not None:
            extension["headers"] = headers
        config = {"extensions": {**_GOOSE_CONFIG["extensions"], "remote": extension}}
        goose_config_path.write_text(yaml.dump(config), encoding="utf-8")

        servers = {s.name: s for s in _scan_goose()}
        assert set(servers) == {"tavily", "remote"}
        remote = servers["remote"]
        assert remote.qualified_name == "goose:remote"
        assert remote.config_path == goose_config_path
        assert isinstance(remote.config, RemoteMCPServer)
        assert remote.config.url == url
        assert remote.config.transport == "http"
        assert remote.config.headers == (headers or {})
        assert isinstance(servers["tavily"].config, StdioMCPServer)

        transport = resolve_name("goose:remote", start_dir=tmp_path)
        assert isinstance(transport, StreamableHttpTransport)
        assert transport.url == url
        assert transport.headers == (headers or {})

    def test_skips_disabled_and_invalid_http_extensions(self, goose_config_path: Path):
        goose_config_path.write_text(
            yaml.dump(
                {
                    "extensions": {
                        **_GOOSE_CONFIG["extensions"],
                        "disabled-remote": {
                            "enabled": False,
                            "type": "streamable_http",
                            "uri": "https://example.com/mcp",
                        },
                        "missing-uri": {"type": "streamable_http"},
                        "invalid-headers": {
                            "type": "streamable_http",
                            "uri": "https://example.com/mcp",
                            "headers": {"X-Tenant": []},
                        },
                        "legacy": {"type": "sse", "uri": "https://example.com/sse"},
                    }
                }
            ),
            encoding="utf-8",
        )
        servers = {s.name: s for s in _scan_goose()}
        assert set(servers) == {"tavily", "legacy"}
        assert isinstance(servers["legacy"].config, RemoteMCPServer)
        assert isinstance(servers["legacy"].config.to_transport(), SSETransport)

    def test_finds_stdio_extensions(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        monkeypatch.delenv("XDG_CONFIG_HOME", raising=False)
        config_dir = tmp_path / ".config" / "goose"
        config_path = config_dir / "config.yaml"
        config_path.parent.mkdir(parents=True)
        config_path.write_text(yaml.dump(_GOOSE_CONFIG))
        # Force non-windows platform for path logic
        monkeypatch.setattr("fastmcp.cli.discovery.sys.platform", "linux")
        servers = _scan_goose()
        assert len(servers) == 1
        assert servers[0].name == "tavily"
        assert servers[0].source == "goose"
        assert isinstance(servers[0].config, StdioMCPServer)
        assert servers[0].config.command == "npx"

    def test_skips_builtin_and_disabled(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        monkeypatch.delenv("XDG_CONFIG_HOME", raising=False)
        config_dir = tmp_path / ".config" / "goose"
        config_path = config_dir / "config.yaml"
        config_path.parent.mkdir(parents=True)
        config_path.write_text(yaml.dump(_GOOSE_CONFIG))
        monkeypatch.setattr("fastmcp.cli.discovery.sys.platform", "linux")
        servers = _scan_goose()
        names = {s.name for s in servers}
        assert "developer" not in names
        assert "disabled-tool" not in names

    def test_missing_config(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
        monkeypatch.setattr("fastmcp.cli.discovery.sys.platform", "linux")
        servers = _scan_goose()
        assert servers == []


# ---------------------------------------------------------------------------
# discover_servers
# ---------------------------------------------------------------------------


def _suppress_user_scanners(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    """Suppress user scanners and confine the Cursor home read to the test tree."""
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
    monkeypatch.setattr("fastmcp.cli.discovery._scan_claude_desktop", lambda: [])
    monkeypatch.setattr("fastmcp.cli.discovery._scan_claude_code", lambda start_dir: [])
    monkeypatch.setattr("fastmcp.cli.discovery._scan_gemini", lambda start_dir: [])
    monkeypatch.setattr("fastmcp.cli.discovery._scan_goose", lambda: [])


class TestDiscoverServers:
    def test_skips_non_utf8_cursor_config(
        self,
        tmp_path: Path,
        monkeypatch: pytest.MonkeyPatch,
        caplog: pytest.LogCaptureFixture,
    ) -> None:
        _write_config(tmp_path / "mcp.json", _STDIO_CONFIG)
        cursor_config = tmp_path / ".cursor" / "mcp.json"
        cursor_config.parent.mkdir()
        cursor_config.write_text(
            '{"mcpServers": {"café": {"command": "python"}}}', encoding="cp1252"
        )
        _suppress_user_scanners(monkeypatch, tmp_path)

        servers = discover_servers(start_dir=tmp_path)

        assert f"Invalid UTF-8 in {cursor_config}" in caplog.text
        assert {(server.source, server.name) for server in servers} == {
            ("project", "weather"),
            ("project", "github"),
        }

    def test_non_utf8_global_cursor_config_keeps_workspace_servers(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        global_config = tmp_path / ".cursor" / "mcp.json"
        global_config.parent.mkdir()
        global_config.write_text(
            '{"mcpServers": {"café": {"command": "python"}}}', encoding="cp1252"
        )
        workspace = tmp_path / "project"
        _write_config(workspace / ".cursor" / "mcp.json", _REMOTE_CONFIG)
        _suppress_user_scanners(monkeypatch, tmp_path)

        servers = discover_servers(start_dir=workspace)
        assert [(s.source, s.name) for s in servers] == [
            ("cursor", name) for name in _REMOTE_CONFIG["mcpServers"]
        ]
        assert resolve_name(servers[0].name, start_dir=workspace) is not None

    def test_combines_sources(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        # Set up project mcp.json
        project_config = tmp_path / "mcp.json"
        _write_config(project_config, _STDIO_CONFIG)

        # Set up cursor config
        cursor_config = tmp_path / ".cursor" / "mcp.json"
        _write_config(cursor_config, _REMOTE_CONFIG)

        _suppress_user_scanners(monkeypatch, tmp_path)

        servers = discover_servers(start_dir=tmp_path)
        sources = {s.source for s in servers}
        assert "project" in sources
        assert "cursor" in sources
        assert len(servers) == 3  # 2 from project + 1 from cursor

    def test_preserves_duplicates(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        """Same server name in multiple sources should appear multiple times."""
        project_config = tmp_path / "mcp.json"
        _write_config(project_config, _STDIO_CONFIG)

        cursor_config = tmp_path / ".cursor" / "mcp.json"
        _write_config(cursor_config, _STDIO_CONFIG)

        _suppress_user_scanners(monkeypatch, tmp_path)

        servers = discover_servers(start_dir=tmp_path)
        weather_servers = [s for s in servers if s.name == "weather"]
        assert len(weather_servers) == 2
        assert {s.source for s in weather_servers} == {"cursor", "project"}


# ---------------------------------------------------------------------------
# resolve_name
# ---------------------------------------------------------------------------


class TestResolveName:
    @pytest.fixture(autouse=True)
    def _isolate_scanners(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        """Suppress scanners that read real user configs and confine walks to tmp_path."""
        _suppress_user_scanners(monkeypatch, tmp_path)
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)

    def test_unique_match(self, tmp_path: Path):
        config_path = tmp_path / "mcp.json"
        _write_config(config_path, _STDIO_CONFIG)
        transport = resolve_name("weather", start_dir=tmp_path)
        assert isinstance(transport, StdioTransport)

    def test_qualified_match(self, tmp_path: Path):
        config_path = tmp_path / "mcp.json"
        _write_config(config_path, _STDIO_CONFIG)
        transport = resolve_name("project:weather", start_dir=tmp_path)
        assert isinstance(transport, StdioTransport)

    def test_not_found_with_servers(self, tmp_path: Path):
        config_path = tmp_path / "mcp.json"
        _write_config(config_path, _STDIO_CONFIG)
        with pytest.raises(ValueError, match="No server named 'nope'.*Available"):
            resolve_name("nope", start_dir=tmp_path)

    def test_not_found_no_servers(self, tmp_path: Path):
        with pytest.raises(ValueError, match="No server named 'nope'.*Searched"):
            resolve_name("nope", start_dir=tmp_path)

    def test_ambiguous_name(self, tmp_path: Path):
        project_config = tmp_path / "mcp.json"
        _write_config(project_config, _STDIO_CONFIG)
        cursor_config = tmp_path / ".cursor" / "mcp.json"
        _write_config(cursor_config, _STDIO_CONFIG)
        with pytest.raises(ValueError, match="Ambiguous server name 'weather'"):
            resolve_name("weather", start_dir=tmp_path)

    def test_ambiguous_resolved_by_qualified(self, tmp_path: Path):
        project_config = tmp_path / "mcp.json"
        _write_config(project_config, _STDIO_CONFIG)
        cursor_config = tmp_path / ".cursor" / "mcp.json"
        _write_config(cursor_config, _STDIO_CONFIG)
        transport = resolve_name("cursor:weather", start_dir=tmp_path)
        assert isinstance(transport, StdioTransport)

    def test_qualified_not_found(self, tmp_path: Path):
        config_path = tmp_path / "mcp.json"
        _write_config(config_path, _STDIO_CONFIG)
        with pytest.raises(
            ValueError, match="No server named 'nope' found in source 'project'"
        ):
            resolve_name("project:nope", start_dir=tmp_path)

    def test_remote_server_resolves_to_http_transport(self, tmp_path: Path):
        config_path = tmp_path / "mcp.json"
        _write_config(config_path, _REMOTE_CONFIG)
        transport = resolve_name("api", start_dir=tmp_path)
        assert isinstance(transport, StreamableHttpTransport)


# ---------------------------------------------------------------------------
# Integration: resolve_server_spec falls through to name resolution
# ---------------------------------------------------------------------------


class TestResolveServerSpecNameFallback:
    def test_bare_name_resolves(self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
        config_path = tmp_path / "mcp.json"
        _write_config(config_path, _STDIO_CONFIG)
        _suppress_user_scanners(monkeypatch, tmp_path)
        monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)

        # Monkeypatch resolve_name in client module to use our tmp_path
        original_resolve = resolve_name

        def patched_resolve(name: str, start_dir: Path | None = None) -> Any:
            return original_resolve(name, start_dir=tmp_path)

        monkeypatch.setattr("fastmcp.cli.client.resolve_name", patched_resolve)

        result = resolve_server_spec("weather")
        assert isinstance(result, StdioTransport)

    def test_url_takes_priority_over_name(self):
        """URLs should be resolved before name lookup."""
        result = resolve_server_spec("http://localhost:8000/mcp")
        assert result == "http://localhost:8000/mcp"


# ---------------------------------------------------------------------------
# Integration: _is_http_target detects transport objects
# ---------------------------------------------------------------------------


class TestIsHttpTargetTransports:
    def test_streamable_http_transport(self):
        transport = StreamableHttpTransport("http://localhost:8000/mcp")
        assert _is_http_target(transport) is True

    def test_sse_transport(self):
        transport = SSETransport("http://localhost:8000/sse")
        assert _is_http_target(transport) is True

    def test_stdio_transport(self):
        transport = StdioTransport(command="echo", args=["hello"])
        assert _is_http_target(transport) is False

    def test_string_url(self):
        assert _is_http_target("http://localhost:8000") is True

    def test_string_non_url(self):
        assert _is_http_target("server.py") is False

    def test_dict_config(self):
        assert _is_http_target({"mcpServers": {}}) is False

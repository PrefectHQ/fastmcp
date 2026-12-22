import io
import json
from pathlib import Path

import pytest
from rich.console import Console

from fastmcp.cli import client as client_module


@pytest.mark.parametrize("json_output", [False, True])
async def test_discovery_reports_each_configuration_path(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, json_output: bool
) -> None:
    home = tmp_path / "home"
    # Brackets in a path must print literally, not as Rich markup.
    project = tmp_path / "[workspace]"
    user_path = home / ".gemini" / "settings.json"
    project_path = project / ".gemini" / "settings.json"
    for path, name in ((user_path, "user-only"), (project_path, "project-only")):
        path.parent.mkdir(parents=True)
        path.write_text(
            json.dumps({"mcpServers": {name: {"command": "echo", "args": [name]}}}),
            encoding="utf-8",
        )
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: home)
    monkeypatch.chdir(project)
    output = io.StringIO()
    monkeypatch.setattr(client_module, "console", Console(file=output, width=1000))

    await client_module.discover_command(source=["gemini"], json_output=json_output)

    if json_output:
        entries = {server["name"]: server for server in json.loads(output.getvalue())}
        for name, path in (("user-only", user_path), ("project-only", project_path)):
            assert entries[name]["config_path"] == str(path)
            assert entries[name]["source"] == "gemini"
            assert entries[name]["qualified_name"] == f"gemini:{name}"
    else:
        sections = output.getvalue().split("Source:")[1:]
        assert len(sections) == 2
        for name, path in (("user-only", user_path), ("project-only", project_path)):
            section = next(section for section in sections if str(path) in section)
            assert name in section
            assert (
                "project-only" if name == "user-only" else "user-only"
            ) not in section


async def test_discovery_keeps_servers_from_one_file_together(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    path = tmp_path / ".gemini" / "settings.json"
    path.parent.mkdir()
    path.write_text(
        json.dumps(
            {"mcpServers": {"one": {"command": "echo"}, "two": {"command": "cat"}}}
        ),
        encoding="utf-8",
    )
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
    monkeypatch.chdir(tmp_path)
    output = io.StringIO()
    monkeypatch.setattr(client_module, "console", Console(file=output, width=1000))
    await client_module.discover_command(source=["gemini"])
    text = output.getvalue()
    assert text.count("Source:") == 1
    assert text.count(str(path)) == 1
    assert "one" in text and "two" in text


@pytest.mark.parametrize("json_output", [False, True])
async def test_discovery_preserves_brackets_and_closing_tags(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, json_output: bool
) -> None:
    mcp_json = tmp_path / "mcp.json"
    mcp_json.write_text(
        json.dumps(
            {
                "mcpServers": {
                    "demo": {
                        "command": "uv",
                        "args": [
                            "run",
                            "--with",
                            "mcp[cli]",
                            "mcp",
                            "run",
                            "server.py",
                        ],
                    },
                    "demo[cli]": {
                        "command": "echo",
                        "args": ["hello"],
                    },
                    "bad[/b]": {
                        "command": "echo",
                        "args": ["note [/b] end", "C:\\dir\\"],
                    },
                    "remote[/b]": {
                        "url": "https://example.com/mcp[v1]/[/b]",
                    },
                }
            }
        ),
        encoding="utf-8",
    )
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path / "home")
    monkeypatch.chdir(tmp_path)
    output = io.StringIO()
    monkeypatch.setattr(client_module, "console", Console(file=output, width=1000))

    await client_module.discover_command(source=["project"], json_output=json_output)

    if json_output:
        entries = {server["name"]: server for server in json.loads(output.getvalue())}
        assert (
            entries["demo"]["transport_summary"]
            == "stdio: uv run --with mcp[cli] mcp run server.py"
        )
        assert entries["demo[cli]"]["transport_summary"] == "stdio: echo hello"
        assert (
            entries["bad[/b]"]["transport_summary"]
            == "stdio: echo note [/b] end C:\\dir\\"
        )
        assert (
            entries["remote[/b]"]["transport_summary"]
            == "http: https://example.com/mcp[v1]/[/b]"
        )
    else:
        text = output.getvalue()
        assert "stdio: uv run --with mcp[cli] mcp run server.py" in text
        assert "demo[cli]" in text
        assert "bad[/b]" in text
        assert "stdio: echo note [/b] end C:\\dir\\" in text
        assert "remote[/b]" in text
        assert "http: https://example.com/mcp[v1]/[/b]" in text


async def test_discovery_encodes_control_characters_in_table_output(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    (tmp_path / "mcp.json").write_text(
        json.dumps(
            {
                "mcpServers": {
                    "ctrl": {
                        "command": "echo",
                        "args": ["done\x1b[2J"],
                    }
                }
            }
        ),
        encoding="utf-8",
    )
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path / "home")
    monkeypatch.chdir(tmp_path)
    output = io.StringIO()
    monkeypatch.setattr(client_module, "console", Console(file=output, width=1000))

    await client_module.discover_command(source=["project"])

    text = output.getvalue()
    assert "\x1b" not in text
    assert "stdio: echo done\\x1b[2J" in text

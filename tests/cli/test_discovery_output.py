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


async def test_discovery_preserves_square_brackets_in_table(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    path = tmp_path / ".gemini" / "settings.json"
    path.parent.mkdir()
    path.write_text(
        json.dumps(
            {
                "mcpServers": {
                    "demo[v1]": {
                        "command": "uv",
                        "args": ["run", "--with", "mcp[cli]", "mcp", "run", "s.py"],
                    }
                }
            }
        ),
        encoding="utf-8",
    )
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: tmp_path)
    monkeypatch.chdir(tmp_path)
    output = io.StringIO()
    monkeypatch.setattr(client_module, "console", Console(file=output, width=1000))

    await client_module.discover_command(source=["gemini"])

    text = output.getvalue()
    assert "demo[v1]" in text
    assert "mcp[cli]" in text


def test_print_schema_preserves_square_brackets_and_closing_tags(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    output = io.StringIO()
    monkeypatch.setattr(client_module, "console", Console(file=output, width=1000))
    schema = {
        "type": "object",
        "properties": {
            "slug": {
                "type": "string",
                "pattern": "^[a-z]+$",
                "description": "Use literal [/b] tag",
            }
        },
    }

    client_module._print_schema("Input", schema)

    text = output.getvalue()
    assert "^[a-z]+$" in text
    assert "[/b]" in text

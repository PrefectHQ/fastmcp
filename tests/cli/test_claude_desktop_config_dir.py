"""Finding the folder where Claude Desktop keeps `claude_desktop_config.json`."""

import json
import os
import sys
from pathlib import Path

import pytest

from fastmcp.cli.discovery import discover_servers
from fastmcp.cli.install.claude_desktop import install_claude_desktop

CONFIG_FILE = "claude_desktop_config.json"

CURRENT = "Local/Claude-Data/claude_abc123"
CLASSIC = "Roaming/Claude"
PACKAGED = "Local/Packages/Claude_abc123/LocalCache/Roaming/Claude"
PACKAGED_WINDOWS_10 = (
    "Local/Packages/Claude_abc123/LocalCache/Local/Claude-Data/claude_abc123"
)


@pytest.fixture
def app_data(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    """An empty Windows `AppData` folder."""
    app_data = tmp_path / "AppData"
    for name, variable in (("Local", "LOCALAPPDATA"), ("Roaming", "APPDATA")):
        (app_data / name).mkdir(parents=True)
        monkeypatch.setenv(variable, str(app_data / name))
    monkeypatch.setattr(Path, "home", lambda: tmp_path)
    monkeypatch.setattr(sys, "platform", "win32")
    return app_data


@pytest.fixture
def server_file(tmp_path: Path) -> Path:
    server_file = tmp_path / "server.py"
    server_file.write_text("# placeholder", encoding="utf-8")
    return server_file


def write_file(path: Path, *, day: int, content: str = "{}") -> None:
    """Write a file that was last modified on the given day."""
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content, encoding="utf-8")
    os.utime(path, (day * 86400, day * 86400))


def installed_in(app_data: Path) -> list[str]:
    """The folders whose config file lists the `demo` server."""
    return [
        path.parent.relative_to(app_data).as_posix()
        for path in app_data.rglob(CONFIG_FILE)
        if "demo" in json.loads(path.read_text(encoding="utf-8")).get("mcpServers", {})
    ]


@pytest.mark.parametrize(
    "folder", [CURRENT, CLASSIC, PACKAGED, PACKAGED_WINDOWS_10, "Local/Claude-Next/v2"]
)
def test_install_and_discover_use_the_same_folder(
    app_data: Path, server_file: Path, folder: str
):
    """The last folder is one Claude Desktop doesn't use today."""
    write_file(app_data / folder / "config.json", day=1)
    write_file(app_data / folder / CONFIG_FILE, day=1)

    assert install_claude_desktop(server_file, None, "demo")

    assert installed_in(app_data) == [folder]
    discovered = [s for s in discover_servers() if s.source == "claude-desktop"]
    assert [server.name for server in discovered] == ["demo"]


@pytest.mark.parametrize("folder", [CURRENT, CLASSIC, PACKAGED, PACKAGED_WINDOWS_10])
def test_install_before_the_config_file_exists(
    app_data: Path, server_file: Path, folder: str
):
    """Claude Desktop only creates the file once the user opens Edit Config."""
    write_file(app_data / folder / "config.json", day=1)

    assert install_claude_desktop(server_file, None, "demo")

    assert installed_in(app_data) == [folder]


@pytest.mark.parametrize(
    "used,left_behind",
    [
        (CURRENT, CLASSIC),
        (CURRENT, PACKAGED),
        (PACKAGED, CLASSIC),
        (CLASSIC, CURRENT),
        ("Local/Claude-Next/v2", CURRENT),
    ],
)
def test_install_skips_a_folder_left_behind_by_an_update(
    app_data: Path, server_file: Path, used: str, left_behind: str
):
    """A hand-edited config file or a marker doesn't make the old folder current."""
    write_file(app_data / left_behind / "config.json", day=1)
    write_file(app_data / left_behind / CONFIG_FILE, day=9)
    write_file(app_data / left_behind / ".user-data-left", day=9)
    write_file(app_data / used / "config.json", day=5)
    write_file(app_data / used / CONFIG_FILE, day=5)

    assert install_claude_desktop(server_file, None, "demo")

    assert installed_in(app_data) == [used]


@pytest.mark.parametrize(
    "other_file",
    [
        # Another app whose name starts with "Claude"
        "Roaming/Claude Usage Tracker/config.json",
        # Claude Desktop's separate third-party inference mode
        f"Local/Claude-3p/{CONFIG_FILE}",
        f"Local/Claude-3p.2026-12-01/{CONFIG_FILE}",
    ],
)
def test_install_leaves_other_apps_alone(
    app_data: Path,
    server_file: Path,
    capsys: pytest.CaptureFixture[str],
    other_file: str,
):
    write_file(app_data / other_file, day=1)

    assert not install_claude_desktop(server_file, None, "demo")

    assert installed_in(app_data) == []
    assert "--config-path" in capsys.readouterr().out

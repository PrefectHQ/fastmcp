"""Find the folder where Claude Desktop keeps its configuration."""

import contextlib
import os
import sys
from pathlib import Path

CONFIG_FILE_NAME = "claude_desktop_config.json"


def find_claude_desktop_config_dir() -> Path | None:
    """Return Claude Desktop's configuration folder, or None if there isn't one."""
    if sys.platform == "win32":
        return _find_windows_config_dir()
    if sys.platform == "darwin":
        config_dir = Path(Path.home(), "Library", "Application Support", "Claude")
    elif sys.platform.startswith("linux"):
        config_dir = Path(
            os.environ.get("XDG_CONFIG_HOME", Path.home() / ".config"), "Claude"
        )
    else:
        return None
    return config_dir if config_dir.exists() else None


def _find_windows_config_dir() -> Path | None:
    """Return the folder that Claude Desktop for Windows used most recently.

    The folder depends on the installer and the app version, and an update can
    leave the previous one behind, so more than one may exist.
    """
    home = Path.home()
    local = Path(os.environ.get("LOCALAPPDATA", home / "AppData" / "Local"))
    roaming = Path(os.environ.get("APPDATA", home / "AppData" / "Roaming"))
    # Windows can redirect a packaged app's AppData into the package's own folder.
    app_data = [(local, roaming)] + [
        (cache / "Local", cache / "Roaming")
        for cache in local.glob("Packages/Claude_*/LocalCache")
    ]

    candidates: list[Path] = []
    for local_dir, roaming_dir in app_data:
        candidates.extend(local_dir.glob("Claude-Data/claude_*"))
        candidates.append(roaming_dir / "Claude")
        # In case Claude Desktop moves again, also look for the config file itself.
        # Claude-3p belongs to its separate third-party inference mode.
        for parent in (local_dir, roaming_dir):
            for folder in ("Claude*", "Claude*/*"):
                candidates.extend(
                    path.parent
                    for path in parent.glob(f"{folder}/{CONFIG_FILE_NAME}")
                    if not any(part.startswith("Claude-3p") for part in path.parts)
                )

    return max(filter(Path.is_dir, candidates), key=_last_used, default=None)


def _last_used(config_dir: Path) -> float:
    """Return when Claude Desktop last wrote a file in this folder.

    The config file doesn't count because people and installers edit it too, and
    hidden files don't because an update can leave a marker in the old folder.
    """
    last_used = 0.0
    with contextlib.suppress(OSError), os.scandir(config_dir) as entries:
        for entry in entries:
            if entry.name == CONFIG_FILE_NAME or entry.name.startswith("."):
                continue
            if entry.is_file():
                last_used = max(last_used, entry.stat().st_mtime)
    return last_used

import importlib.util
import subprocess
import sys
from pathlib import Path
from types import ModuleType

import pytest

SCRIPT = Path(__file__).parents[2] / ".agents/skills/release/scripts/compat_diff.py"

ROOT = """
[project]
name = "fastmcp"
dependencies = ["fastmcp-slim[server]"]

[project.optional-dependencies]
events = ["fastmcp-events"]

[tool.uv.workspace]
members = ["fastmcp_slim", "fastmcp_events"]
"""

SLIM = """
[project]
name = "fastmcp-slim"
dependencies = ["pydantic>=2"]

[project.optional-dependencies]
server = ["starlette"]

[tool.hatch.build.targets.wheel]
packages = ["fastmcp"]
"""

EVENTS = """
[project]
name = "fastmcp-events"
dynamic = ["dependencies", "optional-dependencies"]

[tool.hatch.build.targets.wheel]
packages = ["fastmcp_events"]

[tool.hatch.metadata.hooks.uv-dynamic-versioning]
dependencies = ["fastmcp-slim=={{ version }}", {deps}]

[tool.hatch.metadata.hooks.uv-dynamic-versioning.optional-dependencies]
redis = ["redis"]
"""


@pytest.fixture
def compat_diff() -> ModuleType:
    spec = importlib.util.spec_from_file_location("compat_diff", SCRIPT)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    sys.modules["compat_diff"] = module
    spec.loader.exec_module(module)
    return module


def write(repo: Path, files: dict[str, str]) -> None:
    for path, text in files.items():
        (repo / path).parent.mkdir(parents=True, exist_ok=True)
        (repo / path).write_text(text)


def commit(repo: Path, tag: str) -> None:
    git = ["git", "-c", "user.name=t", "-c", "user.email=t@t", "-C", str(repo)]
    subprocess.run([*git, "add", "-A"], check=True, capture_output=True)
    subprocess.run([*git, "commit", "-qm", tag], check=True, capture_output=True)
    subprocess.run([*git, "tag", tag], check=True, capture_output=True)


@pytest.fixture
def repo(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    subprocess.run(["git", "init", "-q", str(tmp_path)], check=True)
    write(
        tmp_path,
        {
            "pyproject.toml": ROOT,
            "fastmcp_slim/pyproject.toml": SLIM,
            "fastmcp_slim/fastmcp/__init__.py": '__all__ = ["FastMCP"]\n',
            "fastmcp_events/pyproject.toml": EVENTS.replace("{deps}", '"anyio>=4"'),
            "fastmcp_events/fastmcp_events/__init__.py": (
                '__all__ = ["EventLog", "RedisEventLog"]\n'
            ),
        },
    )
    commit(tmp_path, "before")
    monkeypatch.chdir(tmp_path)
    return tmp_path


def test_events_dependency_removal_is_reported(compat_diff: ModuleType, repo: Path):
    write(repo, {"fastmcp_events/pyproject.toml": EVENTS.replace(", {deps}", "")})
    commit(repo, "after")

    assert compat_diff.dependency_lines("before", "after") == [
        "- `anyio` (>=4) no longer installed by `fastmcp[events]`, "
        "`fastmcp-events`, `fastmcp-events[redis]`"
    ]


def test_events_package_is_not_a_third_party_dependency(
    compat_diff: ModuleType, repo: Path
):
    graph = compat_diff.graph("before")

    assert set(graph) == {"fastmcp", "fastmcp-slim", "fastmcp-events"}
    assert "fastmcp-events" not in compat_diff.installed(graph, "fastmcp", "events")


def test_dropped_events_export_is_reported(compat_diff: ModuleType, repo: Path):
    write(
        repo,
        {"fastmcp_events/fastmcp_events/__init__.py": '__all__ = ["EventLog"]\n'},
    )
    commit(repo, "after")

    assert compat_diff.export_lines("before", "after") == [
        "- `fastmcp_events` no longer exports `RedisEventLog`"
    ]

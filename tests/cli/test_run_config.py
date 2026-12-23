"""Integration tests for FastMCP configuration with run command."""

import json
import os
from pathlib import Path
from unittest.mock import AsyncMock, patch

import pytest

from fastmcp import FastMCP
from fastmcp.cli.cli import inspect, run
from fastmcp.cli.run import load_mcp_server_config
from fastmcp.utilities.cli import load_and_merge_config
from fastmcp.utilities.mcp_server_config import (
    Deployment,
    MCPServerConfig,
)
from fastmcp.utilities.mcp_server_config.v1.environments.uv import UVEnvironment
from fastmcp.utilities.mcp_server_config.v1.sources.filesystem import FileSystemSource


@pytest.fixture
def sample_config(tmp_path):
    """Create a sample fastmcp.json configuration file with nested structure."""
    config_data = {
        "$schema": "https://gofastmcp.com/public/schemas/fastmcp.json/v1.json",
        "source": {"path": "server.py"},
        "environment": {"python": "3.11", "dependencies": ["requests"]},
        "deployment": {"transport": "stdio", "env": {"TEST_VAR": "test_value"}},
    }

    config_file = tmp_path / "fastmcp.json"
    config_file.write_text(json.dumps(config_data, indent=2))

    # Create a simple server file
    server_file = tmp_path / "server.py"
    server_file.write_text("""
from fastmcp import FastMCP

mcp = FastMCP("Test Server")

@mcp.tool
def test_tool(message: str) -> str:
    return f"Echo: {message}"
""")

    return config_file


def test_load_mcp_server_config(sample_config, monkeypatch):
    """Test loading configuration and returning config subsets."""

    # Capture environment changes
    original_env = dict(os.environ)

    try:
        config = load_mcp_server_config(sample_config)

        # Check that we got the right types
        assert isinstance(config, MCPServerConfig)
        assert isinstance(config.source, FileSystemSource)
        assert isinstance(config.deployment, Deployment)
        assert isinstance(config.environment, UVEnvironment)

        # Source paths are anchored when the configuration is loaded.
        assert config.source.path == os.path.abspath(sample_config.parent / "server.py")
        assert config.source.entrypoint is None

        # Check environment config
        assert config.environment.python == "3.11"
        assert config.environment.dependencies == ["requests"]

        # Check deployment config
        assert config.deployment.transport == "stdio"
        assert config.deployment.env == {"TEST_VAR": "test_value"}

        # Check that environment variables were applied
        assert os.environ.get("TEST_VAR") == "test_value"

    finally:
        # Restore original environment
        os.environ.clear()
        os.environ.update(original_env)


def test_load_config_with_entrypoint_source(tmp_path):
    """Test loading config with entrypoint-format source."""
    config_data = {
        "source": {"path": "src/server.py", "entrypoint": "app"},
        "deployment": {"transport": "http", "port": 8000},
    }

    config_file = tmp_path / "fastmcp.json"
    config_file.write_text(json.dumps(config_data))

    # Create the server file in subdirectory
    src_dir = tmp_path / "src"
    src_dir.mkdir()
    server_file = src_dir / "server.py"
    server_file.write_text("# Server")

    config = load_mcp_server_config(config_file)

    # Source paths are anchored when the configuration is loaded.
    assert config.source.path == os.path.abspath(tmp_path / "src/server.py")
    assert config.source.entrypoint == "app"

    # Check deployment
    assert config.deployment.transport == "http"
    assert config.deployment.port == 8000


def test_load_config_with_cwd(tmp_path):
    """Test that Deployment applies working directory change."""

    # Create a subdirectory
    subdir = tmp_path / "subdir"
    subdir.mkdir()

    config_data = {"source": {"path": "server.py"}, "deployment": {"cwd": "subdir"}}

    config_file = tmp_path / "fastmcp.json"
    config_file.write_text(json.dumps(config_data))

    # Create server file in subdirectory
    server_file = subdir / "server.py"
    server_file.write_text("# Test server")

    original_cwd = os.getcwd()

    try:
        config = load_mcp_server_config(config_file)  # noqa: F841

        # Check that working directory was changed
        assert Path.cwd() == subdir.resolve()

    finally:
        # Restore original working directory
        os.chdir(original_cwd)


def test_load_config_with_relative_cwd(tmp_path):
    """Test configuration with relative working directory."""

    # Create nested subdirectories
    subdir1 = tmp_path / "dir1"
    subdir2 = subdir1 / "dir2"
    subdir2.mkdir(parents=True)

    config_data = {
        "source": {"path": "server.py"},
        "deployment": {
            "cwd": "../"  # Relative to config file location
        },
    }

    config_file = subdir2 / "fastmcp.json"
    config_file.write_text(json.dumps(config_data))

    # Create server file in parent directory
    server_file = subdir1 / "server.py"
    server_file.write_text("# Server")

    original_cwd = os.getcwd()

    try:
        config = load_mcp_server_config(config_file)  # noqa: F841

        # Should change to parent directory of config file
        assert Path.cwd() == subdir1.resolve()

    finally:
        os.chdir(original_cwd)


def test_load_minimal_config(tmp_path):
    """Test loading minimal configuration with only source."""
    config_data = {"source": {"path": "server.py"}}

    config_file = tmp_path / "fastmcp.json"
    config_file.write_text(json.dumps(config_data))

    # Create server file
    server_file = tmp_path / "server.py"
    server_file.write_text("# Server")

    config = load_mcp_server_config(config_file)

    # Source paths are anchored when the configuration is loaded.
    assert isinstance(config.source, FileSystemSource)
    assert config.source.path == os.path.abspath(tmp_path / "server.py")


def test_load_config_with_server_args(tmp_path):
    """Test configuration with server arguments."""
    config_data = {
        "source": {"path": "server.py"},
        "deployment": {"args": ["--debug", "--config", "custom.json"]},
    }

    config_file = tmp_path / "fastmcp.json"
    config_file.write_text(json.dumps(config_data))

    # Create server file
    server_file = tmp_path / "server.py"
    server_file.write_text("# Server")

    config = load_mcp_server_config(config_file)

    assert config.deployment.args == ["--debug", "--config", "custom.json"]


def test_load_config_with_log_level(tmp_path):
    """Test configuration with log_level setting."""
    config_data = {
        "source": {"path": "server.py"},
        "deployment": {"log_level": "DEBUG"},
    }

    config_file = tmp_path / "fastmcp.json"
    config_file.write_text(json.dumps(config_data))

    # Create server file
    server_file = tmp_path / "server.py"
    server_file.write_text("# Server")

    config = load_mcp_server_config(config_file)

    assert config.deployment.log_level == "DEBUG"


def test_load_config_with_various_log_levels(tmp_path):
    """Test that all valid log levels are accepted."""
    valid_levels = ["DEBUG", "INFO", "WARNING", "ERROR", "CRITICAL"]

    for level in valid_levels:
        config_data = {
            "source": {"path": "server.py"},
            "deployment": {"log_level": level},
        }

        config_file = tmp_path / f"fastmcp_{level}.json"
        config_file.write_text(json.dumps(config_data))

        # Create server file
        server_file = tmp_path / "server.py"
        server_file.write_text("# Server")

        config = load_mcp_server_config(config_file)

        assert config.deployment.log_level == level


def test_config_subset_independence(tmp_path):
    """Test that config subsets can be used independently."""
    config_data = {
        "source": {"path": "server.py"},
        "environment": {"python": "3.12", "dependencies": ["pandas"]},
        "deployment": {"transport": "http", "host": "0.0.0.0", "port": 3000},
    }

    config_file = tmp_path / "fastmcp.json"
    config_file.write_text(json.dumps(config_data))

    # Create server file
    server_file = tmp_path / "server.py"
    server_file.write_text("# Server")

    config = load_mcp_server_config(config_file)

    # Each subset should be independently usable
    # The source is usable independently of the caller working directory.
    assert config.source.path == os.path.abspath(tmp_path / "server.py")
    assert config.source.entrypoint is None

    assert config.environment.python == "3.12"
    assert config.environment.dependencies == ["pandas"]
    assert config.environment._must_run_with_uv()  # Has dependencies

    assert config.deployment.transport == "http"
    assert config.deployment.host == "0.0.0.0"
    assert config.deployment.port == 3000


def test_environment_config_path_resolution(tmp_path):
    """Test that paths in environment config are resolved correctly."""
    # Create requirements file
    reqs_file = tmp_path / "requirements.txt"
    reqs_file.write_text("fastmcp>=2.0")

    config_data = {
        "source": {"path": "server.py"},
        "environment": {
            "requirements": "requirements.txt",
            "project": ".",
            "editable": ["../other-project"],
        },
    }

    config_file = tmp_path / "fastmcp.json"
    config_file.write_text(json.dumps(config_data))

    # Create server file
    server_file = tmp_path / "server.py"
    server_file.write_text("# Server")

    config = load_mcp_server_config(config_file)

    # Check that UV command is built with resolved paths
    uv_cmd = config.environment.build_command(["fastmcp", "run", "server.py"])

    assert "--with-requirements" in uv_cmd
    assert "--project" in uv_cmd
    # Path should be resolved relative to config file
    req_idx = uv_cmd.index("--with-requirements") + 1
    assert Path(uv_cmd[req_idx]).is_absolute() or uv_cmd[req_idx] == "requirements.txt"


@pytest.mark.parametrize("skip_env", [False, True])
async def test_run_expands_inherited_env_once(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, skip_env: bool
) -> None:
    """The server must see a single prefix when it extends an inherited value."""
    monkeypatch.chdir(tmp_path)
    monkeypatch.setenv("DEMO_LABEL", "base")
    monkeypatch.setattr(FastMCP, "run_async", AsyncMock())
    (tmp_path / "runtime").mkdir()
    (tmp_path / "server.py").write_text(
        "import os\nfrom pathlib import Path\nfrom fastmcp import FastMCP\n"
        'Path("label.txt").write_text(os.environ["DEMO_LABEL"])\n'
        'mcp = FastMCP("demo")\n',
        encoding="utf-8",
    )
    (tmp_path / "fastmcp.json").write_text(
        json.dumps(
            {
                "source": {"path": "server.py"},
                "deployment": {
                    "cwd": "runtime",
                    "env": {"DEMO_LABEL": "prefix-${DEMO_LABEL}"},
                },
            }
        ),
        encoding="utf-8",
    )

    await run("fastmcp.json", skip_env=skip_env)

    assert (tmp_path / "runtime" / "label.txt").read_text() == "prefix-base"


@pytest.mark.parametrize("command", [run, inspect])
async def test_uv_child_inherits_expanded_env_once(tmp_path, monkeypatch, command):
    """The uv wrapper needs the configured environment before Python starts."""
    monkeypatch.setenv("DEMO_LABEL", "base")
    monkeypatch.delenv("FASTMCP_UV_SPAWNED", raising=False)
    config = tmp_path / "fastmcp.json"
    config.write_text(
        json.dumps(
            {
                "source": {"path": "server.py"},
                "environment": {"python": "3.11"},
                "deployment": {"env": {"DEMO_LABEL": "prefix-${DEMO_LABEL}"}},
            }
        )
    )
    with (
        patch("fastmcp.cli.cli.subprocess.run") as spawn,
        pytest.raises(SystemExit) as exc,
    ):
        spawn.return_value.returncode = 0
        await command(str(config))

    assert exc.value.code == 0
    child_env = spawn.call_args.kwargs["env"]
    assert child_env["DEMO_LABEL"] == "prefix-base"
    with patch.dict(os.environ, child_env, clear=True):
        load_and_merge_config(str(config))
        assert os.environ["DEMO_LABEL"] == "prefix-base"
        # A later launch must still apply its own deployment settings.
        os.environ["DEMO_LABEL"] = "next"
        load_and_merge_config(str(config))
        assert os.environ["DEMO_LABEL"] == "prefix-next"

    other = tmp_path / "other.json"
    other.write_text(config.read_text())
    with patch.dict(os.environ, child_env, clear=True):
        os.environ["DEMO_LABEL"] = "other"
        load_and_merge_config(str(other))
        assert os.environ["DEMO_LABEL"] == "prefix-other"


def test_relative_config_path_survives_deployment_cwd(tmp_path, monkeypatch):
    """A relative config path must still resolve after deployment.cwd changes the cwd."""
    work_dir = tmp_path / "work"
    work_dir.mkdir()
    (work_dir / "server.py").write_text("# Server")
    (tmp_path / "fastmcp.json").write_text(
        json.dumps({"source": {"path": "server.py"}, "deployment": {"cwd": "work"}})
    )
    monkeypatch.chdir(tmp_path)

    _, server_spec = load_and_merge_config("fastmcp.json")

    assert Path.cwd() == work_dir.resolve()
    # run_command re-opens the spec after the working directory changed
    config = load_mcp_server_config(Path(server_spec))
    assert config.deployment.cwd == "work"
    assert Path.cwd() == work_dir.resolve()


def test_config_symlink_keeps_its_own_name(tmp_path, monkeypatch):
    """A symlinked config keeps the link's name, so the spec is still read as JSON."""
    target = tmp_path / "config.txt"
    target.write_text(json.dumps({"source": {"path": "server.py"}}))
    (tmp_path / "server.py").write_text("# Server")
    link = tmp_path / "fastmcp.json"
    try:
        link.symlink_to(target)
    except (OSError, NotImplementedError):
        pytest.skip("symlinks are not available")
    monkeypatch.chdir(tmp_path)

    _, server_spec = load_and_merge_config("fastmcp.json")

    assert Path(server_spec) == link


def test_load_and_merge_config_anchors_paths_to_config_dir(tmp_path, monkeypatch):
    """Relative source and requirements paths resolve beside fastmcp.json, not the cwd."""
    config_dir = tmp_path / "project" / "config"
    config_dir.mkdir(parents=True)
    caller_dir = tmp_path / "caller"
    caller_dir.mkdir()
    config_file = config_dir / "fastmcp.json"
    config_file.write_text(
        json.dumps(
            {
                "source": {"path": "../src/server.py"},
                "environment": {"requirements": "requirements.txt"},
            }
        )
    )
    monkeypatch.chdir(caller_dir)

    config, _ = load_and_merge_config(os.path.relpath(config_file, caller_dir))

    assert config.source.path == os.path.abspath(tmp_path / "project/src/server.py")
    assert config.environment.requirements == config_dir / "requirements.txt"


def test_symlinked_config_anchors_paths_beside_the_link(tmp_path, monkeypatch):
    """A symlinked fastmcp.json resolves relative paths beside the link, not its target."""
    shared = tmp_path / "shared"
    shared.mkdir()
    target = shared / "fastmcp.json"
    target.write_text(json.dumps({"source": {"path": "server.py"}}))
    project = tmp_path / "project"
    project.mkdir()
    link = project / "fastmcp.json"
    try:
        link.symlink_to(target)
    except (OSError, NotImplementedError):
        pytest.skip("symlinks are not available")
    monkeypatch.chdir(tmp_path)

    merged, _ = load_and_merge_config("project/fastmcp.json")
    loaded = MCPServerConfig.from_file(Path("project/fastmcp.json"))

    assert merged.source.path == os.path.abspath(project / "server.py")
    assert loaded.source.path == os.path.abspath(project / "server.py")

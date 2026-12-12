"""Tests for carrying fastmcp.json environment fields through `fastmcp install`."""

import base64
import json
import shlex
import subprocess
import sys
from pathlib import Path
from typing import Any
from unittest.mock import Mock, patch
from urllib.parse import parse_qs, urlparse

import pytest

from fastmcp.cli.install import claude_code, gemini_cli, shared
from fastmcp.cli.install.claude_code import claude_code_command
from fastmcp.cli.install.claude_desktop import claude_desktop_command
from fastmcp.cli.install.cursor import cursor_command
from fastmcp.cli.install.gemini_cli import gemini_cli_command
from fastmcp.cli.install.goose import goose_command
from fastmcp.cli.install.mcp_json import mcp_json_command
from fastmcp.cli.install.shared import (
    ResolvedInstallArgs,
    process_common_args,
    resolve_install_args,
)
from fastmcp.cli.install.stdio import stdio_command


def _write_server_project(
    tmp_path: Path,
    environment: dict[str, Any],
    *,
    entrypoint: str | None = None,
) -> tuple[Path, Path, Path]:
    """Create a server project with fastmcp.json and a separate caller cwd.

    Returns `(config_file, app_dir, caller_dir)`.
    """
    app_dir = tmp_path / "workspace" / "app"
    app_dir.mkdir(parents=True)
    shared_pkg = tmp_path / "workspace" / "shared-pkg"
    shared_pkg.mkdir(parents=True)
    caller_dir = tmp_path / "caller"
    caller_dir.mkdir()

    (app_dir / "server.py").write_text(
        'from fastmcp import FastMCP\n\nmcp = FastMCP("demo")\n',
        encoding="utf-8",
    )
    (app_dir / "requirements.txt").write_text("httpx>=0.27\n", encoding="utf-8")

    source: dict[str, Any] = {"path": "server.py"}
    if entrypoint is not None:
        source["entrypoint"] = entrypoint

    config_file = app_dir / "fastmcp.json"
    config_file.write_text(
        json.dumps({"source": source, "environment": environment}),
        encoding="utf-8",
    )
    return config_file, app_dir, caller_dir


def _extract_flag_values(args: list[str], flag: str) -> list[str]:
    """Return every value following `flag` in a CLI argument list."""
    return [args[i + 1] for i, token in enumerate(args[:-1]) if token == flag]


def _decode_cursor_deeplink(url: str) -> dict[str, Any]:
    """Decode the base64-encoded JSON payload from a Cursor install deeplink."""
    config_b64 = parse_qs(urlparse(url).query)["config"][0]
    return json.loads(base64.urlsafe_b64decode(config_b64).decode("utf-8"))


class TestResolveInstallArgs:
    """Unit tests for resolve_install_args merging and path anchoring."""

    async def test_reads_all_environment_fields_and_anchors_relative_paths(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        config_file, app_dir, caller_dir = _write_server_project(
            tmp_path,
            {
                "project": ".",
                "requirements": "requirements.txt",
                "editable": [".", "../shared-pkg"],
                "python": "3.12",
                "dependencies": ["rich", "httpx"],
            },
        )
        monkeypatch.chdir(caller_dir)

        resolved = await resolve_install_args(str(config_file))

        assert isinstance(resolved, ResolvedInstallArgs)
        assert resolved.file == (app_dir / "server.py").resolve()
        assert resolved.name == "demo"
        assert resolved.python_version == "3.12"
        assert resolved.with_packages == ["rich", "httpx"]
        assert resolved.project is not None
        assert resolved.project.resolve() == app_dir.resolve()
        assert resolved.with_requirements is not None
        assert (
            resolved.with_requirements.resolve()
            == (app_dir / "requirements.txt").resolve()
        )
        assert [p.resolve() for p in resolved.with_editable] == [
            app_dir.resolve(),
            (tmp_path / "workspace" / "shared-pkg").resolve(),
        ]

    async def test_cli_flags_override_scalars_and_merge_lists(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        config_file, app_dir, caller_dir = _write_server_project(
            tmp_path,
            {
                "project": ".",
                "requirements": "requirements.txt",
                "editable": [".", "../shared-pkg"],
                "python": "3.11",
                "dependencies": ["httpx", "rich"],
            },
        )
        cli_project = caller_dir / "cli-proj"
        cli_project.mkdir()
        cli_reqs = caller_dir / "cli-reqs.txt"
        cli_reqs.write_text("pydantic\n", encoding="utf-8")
        cli_editable = caller_dir / "cli-editable"
        cli_editable.mkdir()
        monkeypatch.chdir(caller_dir)

        resolved = await resolve_install_args(
            str(config_file),
            with_packages=["pandas", "httpx"],
            with_editable=[Path("cli-editable"), app_dir],
            python_version="3.12",
            with_requirements=Path("cli-reqs.txt"),
            project=Path("cli-proj"),
        )

        # Scalar CLI flags take precedence over fastmcp.json and keep cwd-relative paths
        assert resolved.python_version == "3.12"
        assert resolved.project == Path("cli-proj")
        assert resolved.with_requirements == Path("cli-reqs.txt")
        # List CLI flags merge with fastmcp.json and deduplicate
        assert resolved.with_packages == ["pandas", "httpx", "rich"]
        assert [p.resolve() for p in resolved.with_editable] == [
            app_dir.resolve(),
            (tmp_path / "workspace" / "shared-pkg").resolve(),
            cli_editable.resolve(),
        ]

    async def test_symlinked_config_anchors_environment_paths_beside_link(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        shared_dir = tmp_path / "shared"
        shared_dir.mkdir()
        target = shared_dir / "fastmcp.json"
        target.write_text(
            json.dumps(
                {
                    "source": {"path": "server.py"},
                    "environment": {
                        "project": ".",
                        "requirements": "requirements.txt",
                        "editable": ["pkg"],
                    },
                }
            ),
            encoding="utf-8",
        )

        project_dir = tmp_path / "project"
        project_dir.mkdir()
        (project_dir / "server.py").write_text(
            'from fastmcp import FastMCP\n\nmcp = FastMCP("demo")\n',
            encoding="utf-8",
        )
        (project_dir / "requirements.txt").write_text("httpx\n", encoding="utf-8")
        (project_dir / "pkg").mkdir()

        link = project_dir / "fastmcp.json"
        try:
            link.symlink_to(target)
        except (OSError, NotImplementedError):
            pytest.skip("symlinks are not available")

        caller_dir = tmp_path / "caller"
        caller_dir.mkdir()
        monkeypatch.chdir(caller_dir)

        resolved = await resolve_install_args(str(link))

        assert resolved.file == (project_dir / "server.py").resolve()
        assert resolved.project is not None
        assert resolved.project.resolve() == project_dir.resolve()
        assert resolved.with_requirements is not None
        assert (
            resolved.with_requirements.resolve()
            == (project_dir / "requirements.txt").resolve()
        )
        assert [p.resolve() for p in resolved.with_editable] == [
            (project_dir / "pkg").resolve()
        ]

    async def test_process_common_args_remains_backwards_compatible(
        self, tmp_path: Path
    ):
        config_file, app_dir, _ = _write_server_project(
            tmp_path,
            {"project": ".", "python": "3.12", "dependencies": ["httpx"]},
        )

        file, server_object, name, packages, env_dict = await process_common_args(
            str(config_file), None, ["rich"], ["FOO=bar"], None
        )

        assert file == (app_dir / "server.py").resolve()
        assert server_object is None
        assert name == "demo"
        assert set(packages) == {"rich", "httpx"}
        assert env_dict == {"FOO": "bar"}


class TestInstallTargetsRespectFastmcpJsonEnvironment:
    """End-to-end tests ensuring all install targets carry fastmcp.json env fields."""

    async def test_stdio_command_with_project_requirements_editable(
        self,
        tmp_path: Path,
        monkeypatch: pytest.MonkeyPatch,
        capsys: pytest.CaptureFixture[str],
    ):
        config_file, app_dir, caller_dir = _write_server_project(
            tmp_path,
            {
                "project": ".",
                "requirements": "requirements.txt",
                "editable": [".", "../shared-pkg"],
                "dependencies": ["rich"],
            },
        )
        monkeypatch.chdir(caller_dir)

        await stdio_command(str(config_file))

        tokens = shlex.split(capsys.readouterr().out.strip())
        assert tokens[:2] == ["uv", "run"]
        assert _extract_flag_values(tokens, "--project") == [str(app_dir.resolve())]
        assert _extract_flag_values(tokens, "--with-requirements") == [
            str((app_dir / "requirements.txt").resolve())
        ]
        assert _extract_flag_values(tokens, "--with-editable") == [
            str(app_dir.resolve()),
            str((tmp_path / "workspace" / "shared-pkg").resolve()),
        ]
        assert set(_extract_flag_values(tokens, "--with")) == {"fastmcp", "rich"}
        assert tokens[-3:] == ["fastmcp", "run", str((app_dir / "server.py").resolve())]

    async def test_stdio_command_with_python_without_project(
        self,
        tmp_path: Path,
        monkeypatch: pytest.MonkeyPatch,
        capsys: pytest.CaptureFixture[str],
    ):
        config_file, _, caller_dir = _write_server_project(
            tmp_path,
            {"python": "3.12", "requirements": "requirements.txt"},
        )
        monkeypatch.chdir(caller_dir)

        await stdio_command(str(config_file))

        tokens = shlex.split(capsys.readouterr().out.strip())
        assert _extract_flag_values(tokens, "--python") == ["3.12"]
        assert "--project" not in tokens

    async def test_stdio_command_cli_overrides_fastmcp_json(
        self,
        tmp_path: Path,
        monkeypatch: pytest.MonkeyPatch,
        capsys: pytest.CaptureFixture[str],
    ):
        config_file, app_dir, caller_dir = _write_server_project(
            tmp_path,
            {
                "python": "3.11",
                "requirements": "requirements.txt",
                "editable": ["."],
                "dependencies": ["rich"],
            },
        )
        override_reqs = caller_dir / "override.txt"
        override_reqs.write_text("httpx\n", encoding="utf-8")
        extra_editable = caller_dir / "extra"
        extra_editable.mkdir()
        monkeypatch.chdir(caller_dir)

        await stdio_command(
            str(config_file),
            python="3.12",
            with_requirements=Path("override.txt"),
            with_editable=[Path("extra")],
            with_packages=["pandas"],
        )

        tokens = shlex.split(capsys.readouterr().out.strip())
        assert _extract_flag_values(tokens, "--python") == ["3.12"]
        assert _extract_flag_values(tokens, "--with-requirements") == [
            str(override_reqs.resolve())
        ]
        assert _extract_flag_values(tokens, "--with-editable") == [
            str(app_dir.resolve()),
            str(extra_editable.resolve()),
        ]
        assert set(_extract_flag_values(tokens, "--with")) == {
            "fastmcp",
            "pandas",
            "rich",
        }

    async def test_mcp_json_command_carries_environment_fields(
        self,
        tmp_path: Path,
        monkeypatch: pytest.MonkeyPatch,
        capsys: pytest.CaptureFixture[str],
    ):
        config_file, app_dir, caller_dir = _write_server_project(
            tmp_path,
            {
                "project": ".",
                "requirements": "requirements.txt",
                "editable": ["../shared-pkg"],
                "dependencies": ["rich"],
            },
        )
        monkeypatch.chdir(caller_dir)

        await mcp_json_command(str(config_file))

        payload = json.loads(capsys.readouterr().out)
        server_cfg = payload["demo"]
        assert server_cfg["command"] == "uv"
        args = server_cfg["args"]
        assert _extract_flag_values(args, "--project") == [str(app_dir.resolve())]
        assert _extract_flag_values(args, "--with-requirements") == [
            str((app_dir / "requirements.txt").resolve())
        ]
        assert _extract_flag_values(args, "--with-editable") == [
            str((tmp_path / "workspace" / "shared-pkg").resolve())
        ]
        assert set(_extract_flag_values(args, "--with")) == {"fastmcp", "rich"}

    async def test_mcp_json_command_carries_python_field(
        self,
        tmp_path: Path,
        monkeypatch: pytest.MonkeyPatch,
        capsys: pytest.CaptureFixture[str],
    ):
        config_file, _, caller_dir = _write_server_project(
            tmp_path,
            {"python": "3.11"},
        )
        monkeypatch.chdir(caller_dir)

        await mcp_json_command(str(config_file))

        payload = json.loads(capsys.readouterr().out)
        assert _extract_flag_values(payload["demo"]["args"], "--python") == ["3.11"]

    async def test_claude_desktop_command_carries_environment_fields(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        config_file, app_dir, caller_dir = _write_server_project(
            tmp_path,
            {
                "project": ".",
                "requirements": "requirements.txt",
                "editable": ["."],
                "dependencies": ["rich"],
            },
        )
        claude_dir = tmp_path / "claude"
        claude_dir.mkdir()
        monkeypatch.chdir(caller_dir)

        await claude_desktop_command(str(config_file), config_path=claude_dir)

        saved = json.loads(
            (claude_dir / "claude_desktop_config.json").read_text(encoding="utf-8")
        )
        args = saved["mcpServers"]["demo"]["args"]
        assert _extract_flag_values(args, "--project") == [str(app_dir.resolve())]
        assert _extract_flag_values(args, "--with-requirements") == [
            str((app_dir / "requirements.txt").resolve())
        ]
        assert _extract_flag_values(args, "--with-editable") == [str(app_dir.resolve())]
        assert set(_extract_flag_values(args, "--with")) == {"fastmcp", "rich"}

    async def test_claude_desktop_command_carries_python_field(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        config_file, _, caller_dir = _write_server_project(
            tmp_path,
            {"python": "3.12"},
        )
        claude_dir = tmp_path / "claude"
        claude_dir.mkdir()
        monkeypatch.chdir(caller_dir)

        await claude_desktop_command(str(config_file), config_path=claude_dir)

        saved = json.loads(
            (claude_dir / "claude_desktop_config.json").read_text(encoding="utf-8")
        )
        assert _extract_flag_values(
            saved["mcpServers"]["demo"]["args"], "--python"
        ) == ["3.12"]

    @pytest.mark.parametrize(
        ("module", "command_fn", "find_attr", "binary"),
        [
            (
                claude_code,
                claude_code_command,
                "find_claude_command",
                "/usr/bin/claude",
            ),
            (gemini_cli, gemini_cli_command, "find_gemini_command", "/usr/bin/gemini"),
        ],
        ids=["claude-code", "gemini-cli"],
    )
    async def test_cli_installers_carry_project_requirements_editable(
        self,
        tmp_path: Path,
        monkeypatch: pytest.MonkeyPatch,
        module: Any,
        command_fn: Any,
        find_attr: str,
        binary: str,
    ):
        config_file, app_dir, caller_dir = _write_server_project(
            tmp_path,
            {
                "project": ".",
                "requirements": "requirements.txt",
                "editable": ["../shared-pkg"],
                "dependencies": ["rich"],
            },
        )
        run_mock = Mock(return_value=subprocess.CompletedProcess([], 0, stdout=""))
        monkeypatch.setattr(sys, "platform", "linux")
        monkeypatch.setattr(module, find_attr, lambda: binary)
        monkeypatch.setattr(shared.subprocess, "run", run_mock)
        monkeypatch.chdir(caller_dir)

        await command_fn(str(config_file))

        argv = run_mock.call_args.args[0]
        assert _extract_flag_values(argv, "--project") == [str(app_dir.resolve())]
        assert _extract_flag_values(argv, "--with-requirements") == [
            str((app_dir / "requirements.txt").resolve())
        ]
        assert _extract_flag_values(argv, "--with-editable") == [
            str((tmp_path / "workspace" / "shared-pkg").resolve())
        ]
        assert set(_extract_flag_values(argv, "--with")) == {"fastmcp", "rich"}

    @pytest.mark.parametrize(
        ("module", "command_fn", "find_attr", "binary"),
        [
            (
                claude_code,
                claude_code_command,
                "find_claude_command",
                "/usr/bin/claude",
            ),
            (gemini_cli, gemini_cli_command, "find_gemini_command", "/usr/bin/gemini"),
        ],
        ids=["claude-code", "gemini-cli"],
    )
    async def test_cli_installers_carry_python(
        self,
        tmp_path: Path,
        monkeypatch: pytest.MonkeyPatch,
        module: Any,
        command_fn: Any,
        find_attr: str,
        binary: str,
    ):
        config_file, _, caller_dir = _write_server_project(
            tmp_path,
            {"python": "3.12"},
        )
        run_mock = Mock(return_value=subprocess.CompletedProcess([], 0, stdout=""))
        monkeypatch.setattr(sys, "platform", "linux")
        monkeypatch.setattr(module, find_attr, lambda: binary)
        monkeypatch.setattr(shared.subprocess, "run", run_mock)
        monkeypatch.chdir(caller_dir)

        await command_fn(str(config_file))

        argv = run_mock.call_args.args[0]
        assert _extract_flag_values(argv, "--python") == ["3.12"]

    async def test_cursor_command_deeplink_and_workspace_carry_environment_fields(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        config_file, app_dir, caller_dir = _write_server_project(
            tmp_path,
            {
                "project": ".",
                "requirements": "requirements.txt",
                "editable": ["../shared-pkg"],
                "dependencies": ["rich"],
            },
        )
        monkeypatch.chdir(caller_dir)

        # Deeplink mode
        with patch(
            "fastmcp.cli.install.cursor.open_deeplink", return_value=True
        ) as mock_open:
            await cursor_command(str(config_file))

        deeplink_cfg = _decode_cursor_deeplink(mock_open.call_args.args[0])
        assert _extract_flag_values(deeplink_cfg["args"], "--project") == [
            str(app_dir.resolve())
        ]
        assert _extract_flag_values(deeplink_cfg["args"], "--with-requirements") == [
            str((app_dir / "requirements.txt").resolve())
        ]
        assert _extract_flag_values(deeplink_cfg["args"], "--with-editable") == [
            str((tmp_path / "workspace" / "shared-pkg").resolve())
        ]

        # Workspace mode
        cursor_workspace = tmp_path / "cursor-ws"
        cursor_workspace.mkdir()
        await cursor_command(str(config_file), workspace=cursor_workspace)

        ws_cfg = json.loads(
            (cursor_workspace / ".cursor" / "mcp.json").read_text(encoding="utf-8")
        )
        ws_args = ws_cfg["mcpServers"]["demo"]["args"]
        assert _extract_flag_values(ws_args, "--project") == [str(app_dir.resolve())]
        assert _extract_flag_values(ws_args, "--with-requirements") == [
            str((app_dir / "requirements.txt").resolve())
        ]
        assert _extract_flag_values(ws_args, "--with-editable") == [
            str((tmp_path / "workspace" / "shared-pkg").resolve())
        ]

    async def test_cursor_command_carries_python_field(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        config_file, _, caller_dir = _write_server_project(
            tmp_path,
            {"python": "3.12"},
        )
        monkeypatch.chdir(caller_dir)

        with patch(
            "fastmcp.cli.install.cursor.open_deeplink", return_value=True
        ) as mock_open:
            await cursor_command(str(config_file))

        deeplink_cfg = _decode_cursor_deeplink(mock_open.call_args.args[0])
        assert _extract_flag_values(deeplink_cfg["args"], "--python") == ["3.12"]

    async def test_goose_command_carries_python_and_dependencies(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        config_file, _, caller_dir = _write_server_project(
            tmp_path,
            {"python": "3.12", "dependencies": ["rich"]},
        )
        monkeypatch.chdir(caller_dir)

        with (
            patch(
                "fastmcp.cli.install.goose.open_deeplink", return_value=True
            ) as mock_open,
            patch("fastmcp.cli.install.goose.print") as mock_print,
        ):
            await goose_command(str(config_file))

        params = parse_qs(urlparse(mock_open.call_args.args[0]).query)
        assert params["cmd"] == ["uvx"]
        assert _extract_flag_values(params["arg"], "--python") == ["3.12"]
        assert _extract_flag_values(params["arg"], "--with") == ["rich"]
        # No unsupported-field warning when only python + dependencies are set
        assert not any(
            "do not support" in str(call) for call in mock_print.call_args_list
        )

    async def test_goose_command_cli_python_overrides_fastmcp_json(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        config_file, _, caller_dir = _write_server_project(
            tmp_path,
            {"python": "3.11"},
        )
        monkeypatch.chdir(caller_dir)

        with patch(
            "fastmcp.cli.install.goose.open_deeplink", return_value=True
        ) as mock_open:
            await goose_command(str(config_file), python="3.13")

        params = parse_qs(urlparse(mock_open.call_args.args[0]).query)
        assert _extract_flag_values(params["arg"], "--python") == ["3.13"]

    async def test_goose_command_warns_on_unsupported_uv_project_fields(
        self, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
    ):
        config_file, _, caller_dir = _write_server_project(
            tmp_path,
            {
                "python": "3.12",
                "project": ".",
                "requirements": "requirements.txt",
                "editable": ["."],
                "dependencies": ["rich"],
            },
        )
        monkeypatch.chdir(caller_dir)

        with (
            patch(
                "fastmcp.cli.install.goose.open_deeplink", return_value=True
            ) as mock_open,
            patch("fastmcp.cli.install.goose.print") as mock_print,
        ):
            await goose_command(str(config_file))

        # Still installs with supported fields
        params = parse_qs(urlparse(mock_open.call_args.args[0]).query)
        assert _extract_flag_values(params["arg"], "--python") == ["3.12"]
        assert _extract_flag_values(params["arg"], "--with") == ["rich"]
        # Warns clearly about the unsupported fields
        warning_messages = [
            str(call)
            for call in mock_print.call_args_list
            if "do not support" in str(call)
        ]
        assert len(warning_messages) == 1
        assert "project" in warning_messages[0]
        assert "requirements" in warning_messages[0]
        assert "editable" in warning_messages[0]

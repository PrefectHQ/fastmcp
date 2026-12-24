"""Regression tests for UVEnvironment.prepare() ephemeral directory handling."""

import subprocess
import tempfile

import pytest

from fastmcp.utilities.mcp_server_config.v1.environments.uv import UVEnvironment


async def test_ephemeral_prepare_removes_temp_dir_when_setup_fails(
    monkeypatch: pytest.MonkeyPatch, tmp_path
):
    """A failed ephemeral prepare() should not leave its fastmcp-env-* dir behind."""
    monkeypatch.setattr(tempfile, "tempdir", str(tmp_path))

    real_run = subprocess.run

    def run_failing_add(args, **kwargs):
        # Let the real `uv init` run, then fail the dependency step deterministically
        if list(args[:2]) == ["uv", "add"]:
            raise subprocess.CalledProcessError(1, args, stderr="simulated failure")
        return real_run(args, **kwargs)

    monkeypatch.setattr(subprocess, "run", run_failing_add)

    with pytest.raises(RuntimeError, match="Failed to add dependencies"):
        await UVEnvironment(dependencies=["requests"]).prepare()

    assert list(tmp_path.glob("fastmcp-env-*")) == []

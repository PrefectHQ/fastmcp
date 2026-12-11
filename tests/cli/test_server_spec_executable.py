"""Server specs for ``.py`` files spawn the fastmcp installed beside this interpreter."""

import sys
from pathlib import Path

from fastmcp.cli.client import resolve_server_spec
from fastmcp.client.transports.stdio import StdioTransport


def test_py_spec_uses_fastmcp_next_to_interpreter(tmp_path, monkeypatch):
    """Spawning must not depend on PATH, so an unactivated venv still works."""
    venv_bin = tmp_path / "bin"
    venv_bin.mkdir()
    fake_python = venv_bin / "python"
    fake_python.write_text("")
    fake_fastmcp = venv_bin / "fastmcp"
    fake_fastmcp.write_text("")
    monkeypatch.setattr(sys, "executable", str(fake_python))

    server = tmp_path / "server.py"
    server.write_text("")

    transport = resolve_server_spec(str(server))

    assert isinstance(transport, StdioTransport)
    assert Path(transport.command) == fake_fastmcp

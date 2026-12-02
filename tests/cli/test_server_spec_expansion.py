import json
import os
from pathlib import Path

import pytest

from fastmcp.cli.client import resolve_server_spec
from fastmcp.client.transports import StreamableHttpTransport
from fastmcp.client.transports.stdio import NodeStdioTransport, StdioTransport


@pytest.mark.parametrize("suffix", [".py", ".js", ".json"])
def test_server_file_spec_expands_home(tmp_path: Path, suffix: str) -> None:
    script = tmp_path / f"server{suffix}"
    config = {"mcpServers": {"demo": {"url": "http://server/mcp"}}}
    script.write_text(json.dumps(config) if suffix == ".json" else "", encoding="utf-8")
    spec = str(Path("~") / os.path.relpath(script, Path.home()))
    resolved = resolve_server_spec(spec)
    if suffix == ".json":
        assert resolved == config
    else:
        assert isinstance(resolved, StdioTransport)
        if suffix == ".js":
            assert isinstance(resolved, NodeStdioTransport)
        assert str(script.resolve()) in resolved.args


def test_unknown_home_name_still_resolves_as_server(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    expected = StreamableHttpTransport("http://server/mcp")
    monkeypatch.setattr("fastmcp.cli.client.resolve_name", lambda name: expected)
    assert resolve_server_spec("~fastmcp-named-server") is expected

import json
from pathlib import Path
from typing import Any

import pytest

from fastmcp.cli.discovery import _parse_mcp_config, _scan_gemini, resolve_name
from fastmcp.client.transports import SSETransport, StreamableHttpTransport


@pytest.mark.parametrize(
    ("entry", "expected"),
    [
        ({"url": "http://server/events"}, SSETransport),
        ({"httpUrl": "http://server/sse"}, StreamableHttpTransport),
        ({"url": "http://server/events", "transport": "http"}, StreamableHttpTransport),
        ({"httpUrl": "http://server/mcp", "transport": "sse"}, SSETransport),
        ({"url": "http://server/events", "type": "http"}, StreamableHttpTransport),
    ],
)
def test_gemini_endpoint_fields_select_transport(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    entry: dict[str, Any],
    expected: type[SSETransport] | type[StreamableHttpTransport],
) -> None:
    home = tmp_path / "home"
    project = tmp_path / "project"
    project.mkdir()
    config_path = home / ".gemini" / "settings.json"
    config_path.parent.mkdir(parents=True)
    config_path.write_text(
        json.dumps(
            {"mcpServers": {"endpoint": {**entry, "headers": {"X-Test": "kept"}}}}
        ),
        encoding="utf-8",
    )
    monkeypatch.setattr("fastmcp.cli.discovery.Path.home", lambda: home)
    (server,) = _scan_gemini(project)
    assert server.source == "gemini"
    assert server.config_path == config_path
    transport = resolve_name("gemini:endpoint", start_dir=project)
    assert isinstance(transport, expected)
    assert transport.headers == {"X-Test": "kept"}


@pytest.mark.parametrize(
    ("url", "expected"),
    [
        ("http://server/events", StreamableHttpTransport),
        ("http://server/sse", SSETransport),
    ],
)
def test_generic_url_keeps_transport_inference(
    tmp_path: Path,
    url: str,
    expected: type[SSETransport] | type[StreamableHttpTransport],
) -> None:
    path = tmp_path / "mcp.json"
    path.write_text(
        json.dumps({"mcpServers": {"endpoint": {"url": url}}}), encoding="utf-8"
    )
    (server,) = _parse_mcp_config(path, "project")
    assert isinstance(server.config.to_transport(), expected)

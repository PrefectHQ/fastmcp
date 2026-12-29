"""A generated CLI writes non-ASCII text when its output is redirected on Windows."""

import io
import sys
from typing import Any

import pytest

from fastmcp.cli.generate import generate_cli_script

TEXT = "\u3053\u3093\u306b\u3061\u306f \U0001f389"


def _script(server_name: str = "demo") -> str:
    return generate_cli_script(
        server_name=server_name,
        server_spec="server.py",
        transport_code='"http://localhost"',
        extra_imports=set(),
        tools=[],
    )


def _cp1252_stream() -> tuple[io.TextIOWrapper, io.BytesIO]:
    buffer = io.BytesIO()
    return io.TextIOWrapper(buffer, encoding="cp1252", errors="strict"), buffer


@pytest.fixture
def generated() -> dict[str, Any]:
    namespace: dict[str, Any] = {}
    exec(_script(), namespace)
    return namespace


def test_helper_switches_legacy_windows_streams_to_utf8(
    generated: dict[str, Any], monkeypatch: pytest.MonkeyPatch
):
    stdout, stdout_buffer = _cp1252_stream()
    stderr, stderr_buffer = _cp1252_stream()
    monkeypatch.setattr(sys, "platform", "win32")
    monkeypatch.setattr(sys, "stdout", stdout)
    monkeypatch.setattr(sys, "stderr", stderr)

    generated["_configure_output_streams"]()

    for stream, buffer in ((stdout, stdout_buffer), (stderr, stderr_buffer)):
        stream.write(TEXT)
        stream.flush()
        assert buffer.getvalue().decode("utf-8") == TEXT


def test_helper_is_windows_only(
    generated: dict[str, Any], monkeypatch: pytest.MonkeyPatch
):
    stdout, _ = _cp1252_stream()
    monkeypatch.setattr(sys, "platform", "linux")
    monkeypatch.setattr(sys, "stdout", stdout)

    generated["_configure_output_streams"]()

    assert stdout.encoding == "cp1252"


def test_helper_leaves_utf8_and_unusual_streams_alone(
    generated: dict[str, Any], monkeypatch: pytest.MonkeyPatch
):
    utf8 = io.TextIOWrapper(io.BytesIO(), encoding="utf-8", errors="surrogateescape")
    monkeypatch.setattr(sys, "platform", "win32")
    monkeypatch.setattr(sys, "stdout", utf8)
    monkeypatch.setattr(sys, "stderr", None)

    generated["_configure_output_streams"]()

    assert utf8.errors == "surrogateescape"

    monkeypatch.setattr(sys, "stdout", io.StringIO())
    generated["_configure_output_streams"]()


def test_running_the_script_prints_non_ascii_help(monkeypatch: pytest.MonkeyPatch):
    """Running the script as __main__ configures the streams before printing."""
    stdout, stdout_buffer = _cp1252_stream()
    monkeypatch.setattr(sys, "platform", "win32")
    monkeypatch.setattr(sys, "stdout", stdout)
    monkeypatch.setattr(sys, "argv", ["cli.py", "--help"])

    namespace: dict[str, Any] = {"__name__": "__main__"}
    try:
        exec(_script(server_name=TEXT), namespace)
    except SystemExit as exc:
        assert exc.code in (0, None)

    sys.stdout.flush()
    assert TEXT in stdout_buffer.getvalue().decode("utf-8")

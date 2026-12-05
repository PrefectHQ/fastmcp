"""Regression tests for CLI output encoding."""

import io
import os
import subprocess
import sys

import pytest

from fastmcp.cli.cli import _configure_output_streams, app


@pytest.mark.parametrize("errors", ["strict", "surrogateescape"])
def test_configure_output_streams_reconfigures_legacy_windows_encoding(
    monkeypatch, errors
):
    stdout_buffer = io.BytesIO()
    stderr_buffer = io.BytesIO()
    stdout = io.TextIOWrapper(stdout_buffer, encoding="cp1252", errors=errors)
    stderr = io.TextIOWrapper(stderr_buffer, encoding="cp1252", errors=errors)
    monkeypatch.setattr(sys, "platform", "win32")
    monkeypatch.setattr(sys, "stdout", stdout)
    monkeypatch.setattr(sys, "stderr", stderr)

    _configure_output_streams()

    text = "\u2713 \u0645\u0631\u062d\u0628\u0627"
    stdout.write(text)
    stdout.flush()
    stderr.write(text)
    stderr.flush()

    assert stdout_buffer.getvalue().decode("utf-8") == text
    assert stderr_buffer.getvalue().decode("utf-8") == text


def test_configure_output_streams_leaves_utf8_streams_alone(monkeypatch):
    stream = io.TextIOWrapper(io.BytesIO(), encoding="utf-8", errors="surrogateescape")
    monkeypatch.setattr(sys, "platform", "win32")
    monkeypatch.setattr(sys, "stdout", stream)
    monkeypatch.setattr(sys, "stderr", stream)

    _configure_output_streams()

    assert stream.encoding.lower().replace("_", "-") == "utf-8"
    assert stream.errors == "surrogateescape"


def test_configure_output_streams_is_windows_only(monkeypatch):
    stream = io.TextIOWrapper(io.BytesIO(), encoding="cp1252", errors="surrogateescape")
    monkeypatch.setattr(sys, "platform", "linux")
    monkeypatch.setattr(sys, "stdout", stream)
    monkeypatch.setattr(sys, "stderr", stream)

    _configure_output_streams()

    assert stream.encoding == "cp1252"


def test_configure_output_streams_ignores_non_reconfigurable_streams(monkeypatch):
    monkeypatch.setattr(sys, "platform", "win32")
    monkeypatch.setattr(sys, "stdout", io.StringIO())
    monkeypatch.setattr(sys, "stderr", None)

    _configure_output_streams()


def test_app_reconfigures_streams_before_printing(monkeypatch):
    stdout_buffer = io.BytesIO()
    stderr_buffer = io.BytesIO()
    stdout = io.TextIOWrapper(
        stdout_buffer, encoding="cp1252", errors="surrogateescape"
    )
    stderr = io.TextIOWrapper(
        stderr_buffer, encoding="cp1252", errors="surrogateescape"
    )
    monkeypatch.setattr(sys, "platform", "win32")
    monkeypatch.setattr(sys, "stdout", stdout)
    monkeypatch.setattr(sys, "stderr", stderr)
    monkeypatch.setattr("fastmcp.cli.cli.pyperclip.copy", lambda _text: None)

    app(["version", "--copy"], result_action="return_value")

    stdout.flush()
    output = stdout_buffer.getvalue().decode("utf-8")
    assert "\u2713" in output
    assert "Version information copied to clipboard" in output


@pytest.mark.skipif(
    sys.platform != "win32",
    reason="Redirected Windows stdio defaults to the ANSI code page",
)
@pytest.mark.parametrize("pythonioencoding", [None, "cp1252", "cp1252:surrogateescape"])
def test_cli_survives_redirected_cp1252_output(pythonioencoding):
    script = (
        "import fastmcp.cli.cli as cli\n"
        "cli.pyperclip.copy = lambda text: None\n"
        "cli.app(['version', '--copy'], result_action='return_value')\n"
    )
    env = {**os.environ}
    env.pop("PYTHONUTF8", None)
    env.pop("PYTHONIOENCODING", None)
    if pythonioencoding is not None:
        env["PYTHONIOENCODING"] = pythonioencoding

    result = subprocess.run(
        [sys.executable, "-c", script],
        capture_output=True,
        env=env,
    )

    assert result.returncode == 0, result.stderr.decode("utf-8", errors="replace")
    output = result.stdout.decode("utf-8")
    assert "\u2713" in output
    assert "Version information copied to clipboard" in output

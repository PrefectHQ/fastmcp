import json
import sys
from pathlib import Path

import pytest

from fastmcp.cli.cli import inspect as inspect_command
from fastmcp.utilities.inspect import InspectFormat


@pytest.mark.parametrize("factory", [False, True])
@pytest.mark.parametrize("format", [InspectFormat.FASTMCP, InspectFormat.MCP])
async def test_inspect_uses_declared_server_arguments(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
    factory: bool,
    format: InspectFormat,
) -> None:
    source = tmp_path / "server.py"
    header = (
        "import argparse\nfrom fastmcp import FastMCP\n"
        "parser=argparse.ArgumentParser()\n"
        "parser.add_argument('--configured-name',required=True)\n"
    )
    body = "args=parser.parse_args()\nmcp=FastMCP(args.configured_name)\n"
    if factory:
        source.write_text(
            header
            + "def create_server():\n    "
            + body.replace("\n", "\n    ")
            + "return mcp\n",
            encoding="utf-8",
        )
    else:
        source.write_text(header + body, encoding="utf-8")
    config = tmp_path / "fastmcp.json"
    source_config = {"path": str(source)}
    if factory:
        source_config["entrypoint"] = "create_server"
    config.write_text(
        json.dumps(
            {
                "source": source_config,
                "deployment": {"args": ["--configured-name", "Configured"]},
            }
        ),
        encoding="utf-8",
    )
    original_argv = ["fastmcp", "inspect", "outer-cli-argument"]
    monkeypatch.setattr(sys, "argv", original_argv.copy())
    await inspect_command(str(config), format=format, skip_env=True)
    result = json.loads(capsys.readouterr().out)
    assert (
        result["server" if format == InspectFormat.FASTMCP else "serverInfo"]["name"]
        == "Configured"
    )
    assert sys.argv == original_argv


async def test_inspect_restores_arguments_after_loading_error(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    source = tmp_path / "server.py"
    record = tmp_path / "arguments.json"
    source.write_text(
        "import sys,json\nfrom pathlib import Path\n"
        f"Path({str(record)!r}).write_text(json.dumps(sys.argv[1:]))\n"
        "raise RuntimeError('load failed')\n",
        encoding="utf-8",
    )
    config = tmp_path / "fastmcp.json"
    config.write_text(
        json.dumps({"source": {"path": str(source)}, "deployment": {"args": []}}),
        encoding="utf-8",
    )
    original_argv = ["fastmcp", "inspect", "outer-cli-argument"]
    monkeypatch.setattr(sys, "argv", original_argv.copy())
    with pytest.raises(SystemExit) as exc:
        await inspect_command(str(config), format=InspectFormat.FASTMCP, skip_env=True)
    assert exc.value.code == 1
    assert json.loads(record.read_text()) == []
    assert sys.argv == original_argv

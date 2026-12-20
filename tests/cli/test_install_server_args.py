import json
import shlex
import sys
from pathlib import Path

import pytest

from fastmcp.cli.install.mcp_json import mcp_json_command
from fastmcp.cli.install.stdio import stdio_command


@pytest.mark.parametrize("target", ["stdio", "mcp-json"])
@pytest.mark.parametrize(
    "args", [None, [], ["--region", "west coast", "--host", "a'b", ""]]
)
async def test_exported_server_arguments(
    target: str,
    args: list[str] | None,
    tmp_path: Path,
    capsys: pytest.CaptureFixture[str],
) -> None:
    source = tmp_path / "report server.py"
    marker = tmp_path / "imported"
    source.write_text(
        f"from pathlib import Path\nPath({str(marker)!r}).touch()\n", encoding="utf-8"
    )
    config = tmp_path / "fastmcp.json"
    config.write_text(
        json.dumps(
            {
                "source": {"path": source.name, "entrypoint": "app"},
                "environment": {"dependencies": ["httpx"]},
                "deployment": {} if args is None else {"args": args},
            }
        ),
        encoding="utf-8",
    )

    if target == "stdio":
        await stdio_command(str(config), server_name="reports")
        command = shlex.split(capsys.readouterr().out)
    else:
        await mcp_json_command(str(config), server_name="reports")
        entry = json.loads(capsys.readouterr().out)["reports"]
        command = [entry["command"], *entry["args"]]

    assert not marker.exists()
    assert "httpx" in command
    start = command.index(f"{source.resolve()}:app")
    assert command[start - 2 : start] == ["fastmcp", "run"]
    assert command[start + 1 :] == (["--", *args] if args else [])


async def test_install_infers_name_with_configured_args(
    tmp_path: Path, capsys: pytest.CaptureFixture[str]
) -> None:
    (tmp_path / "service.py").write_text(
        "import argparse\n"
        "from fastmcp import FastMCP\n"
        "parser = argparse.ArgumentParser()\n"
        "parser.add_argument('--region', required=True)\n"
        "mcp = FastMCP('Inventory-' + parser.parse_args().region)\n",
        encoding="utf-8",
    )
    config = tmp_path / "fastmcp.json"
    config.write_text(
        json.dumps(
            {
                "source": {"path": "service.py"},
                "deployment": {"args": ["--region", "west"]},
            }
        ),
        encoding="utf-8",
    )
    original = sys.argv.copy()
    await mcp_json_command(str(config))
    assert sys.argv == original
    entry = json.loads(capsys.readouterr().out)["Inventory-west"]
    assert entry["args"][-3:] == ["--", "--region", "west"]

"""Server text printed by a generated CLI is shown literally, not as Rich markup."""

from typing import Any

import mcp_types
import pytest

from fastmcp.cli.generate import generate_cli_script
from fastmcp.client.client import CallToolResult


@pytest.fixture
def generated() -> dict[str, Any]:
    script = generate_cli_script(
        server_name="demo",
        server_spec="server.py",
        transport_code='"http://localhost"',
        extra_imports=set(),
        tools=[],
    )
    namespace: dict[str, Any] = {}
    exec(script, namespace)
    return namespace


def text_result(text: str, *, is_error: bool = False) -> CallToolResult:
    return CallToolResult(
        content=[mcp_types.TextContent(type="text", text=text)],
        structured_content=None,
        meta=None,
        data=None,
        is_error=is_error,
    )


@pytest.mark.parametrize(
    "text", ["see [/docs] for details", "[bold]5[/bold]", "[red]x[/red] [/]"]
)
def test_tool_result_is_printed_literally(
    generated: dict[str, Any], capsys: pytest.CaptureFixture[str], text: str
):
    generated["_print_tool_result"](text_result(text))

    assert capsys.readouterr().out.strip() == text


def test_tool_error_is_printed_literally(
    generated: dict[str, Any], capsys: pytest.CaptureFixture[str]
):
    with pytest.raises(SystemExit):
        generated["_print_tool_result"](text_result("no [/docs] here", is_error=True))

    assert "Error: no [/docs] here" in capsys.readouterr().out


def test_control_characters_are_encoded(
    generated: dict[str, Any], capsys: pytest.CaptureFixture[str]
):
    generated["_print_tool_result"](text_result("done\x1b[2J"))

    out = capsys.readouterr().out
    assert "\x1b" not in out
    assert "done\\x1b[2J" in out

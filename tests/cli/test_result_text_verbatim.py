"""`fastmcp call` and generated CLIs print text from the server unchanged."""

from collections.abc import Awaitable, Callable
from typing import Any

import mcp_types
import pytest

from fastmcp import Client, FastMCP
from fastmcp.cli import client as client_module
from fastmcp.cli.client import call_command
from fastmcp.cli.generate import generate_cli_script
from fastmcp.exceptions import ToolError
from fastmcp.tools import ToolResult

LONG_LINE = "id,name,url " + "column " * 30 + "end"
TEXTS = [
    pytest.param(LONG_LINE, id="longer-than-the-terminal"),
    pytest.param("ratio 1:100:5", id="emoji-code"),
    pytest.param("name\tqty\nbolt\t4", id="tabs"),
    pytest.param("see [/docs] and [bold]x[/bold]", id="rich-markup"),
]


def build_server(text: str) -> FastMCP:
    server = FastMCP("demo")

    @server.tool
    def show() -> ToolResult:
        return ToolResult(content=[mcp_types.TextContent(type="text", text=text)])

    @server.tool
    def fail() -> str:
        raise ToolError(text)

    @server.resource("data://text")
    def read() -> str:
        return text

    @server.prompt
    def ask() -> str:
        return text

    return server


Run = Callable[..., Awaitable[None]]


@pytest.fixture(params=["fastmcp-call", "generated-cli"])
def cli(request: pytest.FixtureRequest, monkeypatch: pytest.MonkeyPatch):
    """Return a function that points one of the two CLIs at a server."""

    def connect(server: FastMCP) -> dict[str, Run]:
        if request.param == "fastmcp-call":
            monkeypatch.setattr(
                client_module, "resolve_server_spec", lambda *args, **kwargs: server
            )
            monkeypatch.setattr(
                client_module, "_build_client", lambda *args, **kwargs: Client(server)
            )
            return {
                "tool": lambda name: call_command("server.py", name),
                "resource": lambda uri: call_command("server.py", uri),
                "prompt": lambda name: call_command("server.py", name, prompt=True),
            }

        script = generate_cli_script(
            server_name="demo",
            server_spec="server.py",
            transport_code='"http://localhost"',
            extra_imports=set(),
            tools=[],
        )
        namespace: dict[str, Any] = {}
        exec(script, namespace)
        namespace["CLIENT_SPEC"] = server
        return {
            "tool": lambda name: namespace["_call_tool"](name, {}),
            "resource": namespace["read_resource"],
            "prompt": namespace["get_prompt"],
        }

    return connect


@pytest.mark.parametrize("text", TEXTS)
async def test_tool_text(cli, capsys: pytest.CaptureFixture[str], text: str):
    await cli(build_server(text))["tool"]("show")

    assert capsys.readouterr().out == f"{text}\n"


@pytest.mark.parametrize("text", TEXTS)
async def test_tool_error_text(cli, capsys: pytest.CaptureFixture[str], text: str):
    with pytest.raises(SystemExit):
        await cli(build_server(text))["tool"]("fail")

    assert capsys.readouterr().out == f"Error: {text}\n"


@pytest.mark.parametrize("text", TEXTS)
async def test_resource_text(cli, capsys: pytest.CaptureFixture[str], text: str):
    await cli(build_server(text))["resource"]("data://text")

    assert capsys.readouterr().out == f"{text}\n"


@pytest.mark.parametrize("text", TEXTS)
async def test_prompt_text(cli, capsys: pytest.CaptureFixture[str], text: str):
    await cli(build_server(text))["prompt"]("ask")

    assert capsys.readouterr().out == f"user:\n  {text}\n\n"

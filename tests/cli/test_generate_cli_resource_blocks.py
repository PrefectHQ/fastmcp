"""Rendering tool results and prompt messages in generated CLIs."""

import io
from typing import Any

import pytest
from mcp_types import (
    AudioContent,
    EmbeddedResource,
    ImageContent,
    ResourceLink,
    TextResourceContents,
)
from rich.console import Console

from fastmcp import Client, FastMCP
from fastmcp.cli.generate import generate_cli_script
from fastmcp.prompts import Message


async def run_generated_cli(server: FastMCP, args: list[str]) -> str:
    async with Client(server) as client:
        tools = await client.list_tools()

    script = generate_cli_script(
        server_name="files",
        server_spec="files",
        transport_code="'http://unused/mcp'",
        extra_imports=set(),
        tools=tools,
    )
    script_globals: dict[str, Any] = {"__name__": "generated_cli"}
    exec(script, script_globals)

    output = io.StringIO()
    script_globals["CLIENT_SPEC"] = server
    script_globals["console"] = Console(file=output, width=200)

    await script_globals["app"].run_async(args, result_action="return_value")
    return output.getvalue()


async def test_resource_link_is_printed() -> None:
    server = FastMCP("Files")

    @server.tool
    def export_report() -> ResourceLink:
        return ResourceLink(
            type="resource_link",
            uri="file:///reports/2026-12.pdf",
            name="2026-12.pdf",
        )

    printed = await run_generated_cli(server, ["call-tool", "export_report"])

    assert "file:///reports/2026-12.pdf" in printed


async def test_embedded_resource_is_printed() -> None:
    server = FastMCP("Files")

    @server.tool
    def report_summary() -> EmbeddedResource:
        return EmbeddedResource(
            type="resource",
            resource=TextResourceContents(
                uri="file:///reports/2026-12.txt",
                text="Q4 revenue up 12%",
            ),
        )

    printed = await run_generated_cli(server, ["call-tool", "report_summary"])

    assert "Q4 revenue up 12%" in printed


@pytest.mark.parametrize(
    "mime_type", ["audio/wav", 'audio/wav; name="take[final].wav"']
)
async def test_get_prompt_summarizes_audio(mime_type: str) -> None:
    server = FastMCP("Files")
    payload = "YWJj"

    @server.prompt
    def listen() -> list[Message]:
        audio = AudioContent(type="audio", data=payload, mime_type=mime_type)
        image = ImageContent(type="image", data="MTIzNDU2", mime_type="image/png")
        return [
            Message("[bold]Listen[/bold]"),
            Message(audio, role="assistant"),
            Message(image),
        ]

    printed = await run_generated_cli(server, ["get-prompt", "listen"])

    assert printed == (
        "user:\n  [bold]Listen[/bold]\n\n"
        f"assistant:\n  [Audio: {mime_type}, ~3 bytes]\n\n"
        "user:\n  [Image: image/png, ~6 bytes]\n\n"
    )
    assert payload not in "".join(printed.split())

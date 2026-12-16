"""Generated CLIs must print resource links and embedded resources."""

import io
from typing import Any

from mcp_types import EmbeddedResource, ResourceLink, TextResourceContents
from rich.console import Console

from fastmcp import Client, FastMCP
from fastmcp.cli.generate import generate_cli_script


async def call_tool_through_generated_cli(server: FastMCP, tool_name: str) -> str:
    """Generate a CLI for the server, call one tool with it, and return what it printed."""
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

    await script_globals["_call_tool"](tool_name, {})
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

    printed = await call_tool_through_generated_cli(server, "export_report")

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

    printed = await call_tool_through_generated_cli(server, "report_summary")

    assert "Q4 revenue up 12%" in printed

import json
from typing import Any, Literal

import mcp_types
import pytest
from mcp.server import Server
from mcp.server.context import ServerRequestContext
from mcp.server.mcpserver import MCPServer

from fastmcp import Client
from fastmcp.cli import client as client_module
from fastmcp.cli.cli import app


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize("feature", ["tools", "resources", "prompts", "none"])
@pytest.mark.parametrize("json_output", [True, False])
async def test_list_respects_advertised_capabilities(
    mode: Literal["auto", "legacy"],
    feature: str,
    json_output: bool,
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
) -> None:
    called: list[str] = []

    async def tools(
        context: ServerRequestContext[Any],
        params: mcp_types.PaginatedRequestParams | None,
    ) -> mcp_types.ListToolsResult:
        called.append("tools")
        return mcp_types.ListToolsResult(
            tools=[mcp_types.Tool(name="echo", input_schema={"type": "object"})]
        )

    async def resources(
        context: ServerRequestContext[Any],
        params: mcp_types.PaginatedRequestParams | None,
    ) -> mcp_types.ListResourcesResult:
        called.append("resources")
        return mcp_types.ListResourcesResult(
            resources=[mcp_types.Resource(uri="data://catalog", name="catalog")]
        )

    async def prompts(
        context: ServerRequestContext[Any],
        params: mcp_types.PaginatedRequestParams | None,
    ) -> mcp_types.ListPromptsResult:
        called.append("prompts")
        return mcp_types.ListPromptsResult(prompts=[mcp_types.Prompt(name="welcome")])

    server = MCPServer("single-feature")
    server._lowlevel_server = Server(
        "single-feature",
        on_list_tools=tools if feature == "tools" else None,
        on_list_resources=resources if feature == "resources" else None,
        on_list_prompts=prompts if feature == "prompts" else None,
    )

    def build_client(*args: Any, **kwargs: Any) -> Client:
        return Client(server, mode=mode)

    monkeypatch.setattr(client_module, "resolve_server_spec", lambda *a, **k: "unused")
    monkeypatch.setattr(client_module, "_build_client", build_client)
    argv = ["list", "server", "--resources", "--prompts"]
    if json_output:
        argv.append("--json")
    await app.run_async(argv, result_action="return_value")
    text = capsys.readouterr().out
    if json_output:
        output = json.loads(text)
        for section, name in (
            ("tools", "echo"),
            ("resources", "catalog"),
            ("prompts", "welcome"),
        ):
            assert [item["name"] for item in output[section]] == (
                [name] if feature == section else []
            )
    else:
        assert ("Tools (1)" if feature == "tools" else "No tools found.") in text
        assert f"Resources ({int(feature == 'resources')})" in text
        assert f"Prompts ({int(feature == 'prompts')})" in text
    assert called == ([feature] if feature != "none" else [])

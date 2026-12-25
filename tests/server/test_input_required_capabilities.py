"""A server only asks for input the client said it can give.

SEP-2322: a server must not send an input request the client hasn't declared
support for. It answers `-32021` with the missing capabilities instead.
"""

from __future__ import annotations

from typing import Any

import httpx2
import mcp_types
import pytest
from mcp.shared.exceptions import MCPError
from mcp_types import MISSING_REQUIRED_CLIENT_CAPABILITY, InputRequiredResult

from fastmcp import Client, FastMCP
from fastmcp.server.providers.proxy import FastMCPProxy, ProxyClient
from fastmcp.utilities.tests import run_server_async

FORM = mcp_types.ElicitRequest(
    params=mcp_types.ElicitRequestFormParams(
        message="Name?",
        requested_schema={"type": "object", "properties": {"name": {"type": "string"}}},
    )
)
URL = mcp_types.ElicitRequest(
    params=mcp_types.ElicitRequestURLParams(
        message="Sign in", url="https://example.com/sign-in", elicitation_id="1"
    )
)
SAMPLE = mcp_types.CreateMessageRequest(
    params=mcp_types.CreateMessageRequestParams(messages=[], max_tokens=10)
)
SAMPLE_WITH_TOOLS = mcp_types.CreateMessageRequest(
    params=mcp_types.CreateMessageRequestParams(messages=[], max_tokens=10, tools=[])
)
ROOTS = mcp_types.ListRootsRequest()


def _server(**asks: Any) -> FastMCP:
    """A tool, a prompt, a resource and a template that all ask for `asks`."""
    mcp = FastMCP("asks")
    ask = InputRequiredResult(result_type="input_required", input_requests=asks)

    @mcp.tool
    def tool() -> InputRequiredResult:
        return ask

    @mcp.prompt
    def prompt() -> InputRequiredResult:
        return ask

    @mcp.resource("data://fixed")
    def fixed() -> InputRequiredResult:
        return ask

    @mcp.resource("data://{name}")
    def template(name: str) -> InputRequiredResult:
        return ask

    return mcp


async def _post_call(server: FastMCP, capabilities: dict[str, Any]) -> httpx2.Response:
    """Call `tool` over HTTP, declaring exactly `capabilities`."""
    async with run_server_async(server) as url, httpx2.AsyncClient() as http:
        return await http.post(
            url,
            headers={
                "accept": "application/json, text/event-stream",
                "mcp-protocol-version": "2026-07-28",
                "mcp-method": "tools/call",
                "mcp-name": "tool",
            },
            json={
                "jsonrpc": "2.0",
                "id": 1,
                "method": "tools/call",
                "params": {
                    "name": "tool",
                    "arguments": {},
                    "_meta": {
                        "io.modelcontextprotocol/protocolVersion": "2026-07-28",
                        "io.modelcontextprotocol/clientCapabilities": capabilities,
                    },
                },
            },
        )


@pytest.mark.parametrize("kind", ["tool", "prompt", "resource", "template"])
async def test_undeclared_elicitation_is_refused(kind: str):
    async with Client(_server(name=FORM), mode="auto") as client:
        with pytest.raises(MCPError, match="elicitation") as caught:
            if kind == "tool":
                await client.call_tool("tool")
            elif kind == "prompt":
                await client.get_prompt("prompt")
            elif kind == "resource":
                await client.read_resource("data://fixed")
            else:
                await client.read_resource("data://other")

    assert caught.value.error.code == MISSING_REQUIRED_CLIENT_CAPABILITY
    assert caught.value.error.data == {
        "requiredCapabilities": {"elicitation": {"form": {}}}
    }


async def test_a_proxy_checks_its_own_client():
    """The proxy can take the backend's ask, but its client still can't."""
    backend = _server(name=FORM)
    proxy = FastMCPProxy(client_factory=lambda: ProxyClient(backend, mode="auto"))

    async with Client(proxy, mode="auto") as client:
        with pytest.raises(MCPError, match="elicitation") as caught:
            await client.call_tool("tool")

    assert caught.value.error.code == MISSING_REQUIRED_CLIENT_CAPABILITY


@pytest.mark.parametrize(
    ("asks", "declared", "missing"),
    [
        ({"a": FORM}, {"elicitation": {"url": {}}}, {"elicitation": {"form": {}}}),
        ({"a": URL}, {"elicitation": {}}, {"elicitation": {"url": {}}}),
        ({"a": SAMPLE}, {}, {"sampling": {}}),
        ({"a": SAMPLE_WITH_TOOLS}, {"sampling": {}}, {"sampling": {"tools": {}}}),
        ({"a": ROOTS}, {}, {"roots": {}}),
        (
            {"a": FORM, "b": URL, "c": ROOTS, "d": SAMPLE},
            {"sampling": {}},
            {"elicitation": {"form": {}, "url": {}}, "roots": {}},
        ),
    ],
)
async def test_every_missing_capability_is_named(
    asks: dict[str, Any], declared: dict[str, Any], missing: dict[str, Any]
):
    response = await _post_call(_server(**asks), declared)

    assert response.status_code == 400
    error = response.json()["error"]
    assert error["code"] == MISSING_REQUIRED_CLIENT_CAPABILITY
    assert error["data"] == {"requiredCapabilities": missing}


@pytest.mark.parametrize(
    ("ask", "declared"),
    [
        (FORM, {"elicitation": {}}),
        (FORM, {"elicitation": {"form": {}}}),
        (URL, {"elicitation": {"url": {}}}),
        (SAMPLE, {"sampling": {}}),
        (SAMPLE_WITH_TOOLS, {"sampling": {"tools": {}}}),
        (ROOTS, {"roots": {}}),
    ],
)
async def test_a_declared_capability_is_asked_for(ask: Any, declared: dict[str, Any]):
    response = await _post_call(_server(a=ask), declared)

    assert response.status_code == 200
    assert '"resultType":"input_required"' in response.text.replace(" ", "")

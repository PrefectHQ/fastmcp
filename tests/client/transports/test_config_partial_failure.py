"""A failed backend session must not erase a sibling's successful discovery."""

import json

import httpx2
import pytest
from mcp import MCPError

from fastmcp import Client, Context, FastMCP
from fastmcp.server import create_proxy
from fastmcp.utilities.tests import temporary_settings


@pytest.mark.parametrize("error", [httpx2.ReadTimeout, httpx2.ConnectError])
async def test_partial_discovery_after_http_failure(
    monkeypatch: pytest.MonkeyPatch, error: type[httpx2.TransportError]
) -> None:
    failing: set[str] = set()

    async def respond(request: httpx2.Request) -> httpx2.Response:
        message = json.loads(request.content)
        assert message["method"] == "tools/list"
        if request.url.host in failing:
            raise error("unavailable", request=request)
        return httpx2.Response(
            200,
            json={
                "jsonrpc": "2.0",
                "id": message["id"],
                "result": {
                    "resultType": "complete",
                    "cacheScope": "private",
                    "ttlMs": 0,
                    "tools": [{"name": "echo", "inputSchema": {"type": "object"}}],
                },
            },
        )

    monkeypatch.setattr(
        httpx2.AsyncHTTPTransport,
        "handle_async_request",
        httpx2.MockTransport(respond).handle_async_request,
    )
    servers = {name: {"url": f"https://{name}.test/mcp"} for name in ("a", "b")}
    # Pin modern so that the first HTTP request is discovery, not initialization.
    proxy = create_proxy({"mcpServers": servers}, mode="2026-07-28")
    assert sorted(t.name for t in await proxy.list_tools()) == ["a_echo", "b_echo"]

    failing.add("b.test")
    assert [t.name for t in await proxy.list_tools()] == ["a_echo"]

    proxy.provider_error_strategy = "raise"
    with pytest.raises(MCPError, match="unavailable"):
        await proxy.list_tools()
    proxy.provider_error_strategy = "warn"
    with temporary_settings(mounted_components_raise_on_load_error=True):
        with pytest.raises(MCPError):
            await proxy.list_tools()

    # An ordinary client inside a server must keep its own error semantics.
    unrelated_server = FastMCP()
    async with Context(fastmcp=unrelated_server):
        with pytest.raises(error, match="unavailable"):
            async with Client({"mcpServers": servers}, mode="2026-07-28") as client:
                await client.list_tools()

    failing.add("a.test")
    assert await proxy.list_tools() == []
    failing.clear()
    assert sorted(t.name for t in await proxy.list_tools()) == ["a_echo", "b_echo"]

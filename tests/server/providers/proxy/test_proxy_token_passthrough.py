from fastmcp import Client, FastMCP
from fastmcp.client.transports import StreamableHttpTransport
from fastmcp.server import create_proxy
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
from fastmcp.server.dependencies import get_http_headers
from fastmcp.utilities.tests import run_server_async


async def test_authenticated_proxy_does_not_pass_the_client_token_through():
    """A token the proxy's own auth accepted was issued for the proxy."""
    backend = FastMCP("Backend")

    @backend.tool
    def headers() -> dict[str, str]:
        return get_http_headers(include_all=True)

    async with run_server_async(backend) as url:
        proxy = create_proxy(
            url,
            auth=StaticTokenVerifier(
                tokens={"proxy-token": {"client_id": "c", "scopes": []}}
            ),
        )
        async with run_server_async(proxy) as proxy_url:
            transport = StreamableHttpTransport(
                proxy_url,
                headers={"authorization": "Bearer proxy-token", "x-caller": "in"},
            )
            async with Client(transport) as client:
                received = (await client.call_tool("headers", {})).data

    assert "authorization" not in received
    assert received["x-caller"] == "in"

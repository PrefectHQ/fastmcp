"""List handlers must translate FastMCPError to MCPError on 2026-07-28."""

import pytest
from mcp.shared.exceptions import MCPError

from fastmcp import Client, FastMCP
from fastmcp.exceptions import AuthorizationError
from fastmcp.server.middleware import Middleware


class DenyListMiddleware(Middleware):
    def __init__(self, message: str) -> None:
        self.message = message

    async def on_list_tools(self, context, call_next):
        raise AuthorizationError(self.message)

    async def on_list_resources(self, context, call_next):
        raise AuthorizationError(self.message)

    async def on_list_resource_templates(self, context, call_next):
        raise AuthorizationError(self.message)

    async def on_list_prompts(self, context, call_next):
        raise AuthorizationError(self.message)


@pytest.mark.parametrize(
    "method_name",
    [
        "list_tools",
        "list_resources",
        "list_resource_templates",
        "list_prompts",
    ],
)
async def test_list_handler_preserves_fastmcp_error_message(method_name: str) -> None:
    mcp = FastMCP("deny-lists", middleware=[DenyListMiddleware("Missing auth context")])

    async with Client(mcp) as client:
        with pytest.raises(MCPError, match="Missing auth context"):
            await getattr(client, method_name)()

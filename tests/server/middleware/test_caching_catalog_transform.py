"""ResponseCachingMiddleware must not share list caches with catalog transforms.

A CatalogTransform reads the real catalog through the same middleware chain,
so the nested read must not be served from (or written to) the cache that
holds the client-facing transformed listing.
"""

from fastmcp import Client, FastMCP
from fastmcp.server.middleware.caching import ResponseCachingMiddleware
from fastmcp.server.transforms.search import RegexSearchTransform


async def test_search_after_list_tools_finds_underlying_tools():
    mcp = FastMCP("demo", middleware=[ResponseCachingMiddleware()])

    @mcp.tool
    def add(a: int, b: int) -> int:
        """Add two numbers."""
        return a + b

    mcp.add_transform(RegexSearchTransform())

    async with Client(mcp) as client:
        listed = [t.name for t in await client.list_tools()]
        assert listed == ["search_tools", "call_tool"]

        search = await client.call_tool("search_tools", {"pattern": "add"})
        found = [tool["name"] for tool in search.structured_content["result"]]
        assert found == ["add"], f"search returned {found!r}"

        result = await client.call_tool(
            "call_tool", {"name": "add", "arguments": {"a": 2, "b": 3}}
        )
        assert result.data == 5


async def test_list_tools_after_search_still_exposes_transform_tools():
    mcp = FastMCP("demo", middleware=[ResponseCachingMiddleware()])

    @mcp.tool
    def add(a: int, b: int) -> int:
        """Add two numbers."""
        return a + b

    mcp.add_transform(RegexSearchTransform())

    async with Client(mcp) as client:
        search = await client.call_tool("search_tools", {"pattern": "add"})
        found = [tool["name"] for tool in search.structured_content["result"]]
        assert found == ["add"], f"search returned {found!r}"

        listed = [t.name for t in await client.list_tools()]
        assert listed == ["search_tools", "call_tool"], f"list returned {listed!r}"

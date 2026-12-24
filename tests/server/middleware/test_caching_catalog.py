"""Response caching beside transforms that replace the catalog clients see."""

from collections.abc import Sequence

import pytest

from fastmcp import Client, Context, FastMCP
from fastmcp.prompts.base import Prompt
from fastmcp.resources.base import Resource
from fastmcp.server.middleware.caching import ResponseCachingMiddleware
from fastmcp.server.transforms.catalog import CatalogTransform
from fastmcp.server.transforms.search import BM25SearchTransform


@pytest.fixture
def server() -> FastMCP:
    mcp = FastMCP("catalog", middleware=[ResponseCachingMiddleware()])

    @mcp.tool
    def add_numbers(a: int, b: int) -> int:
        """Add two numbers together."""
        return a + b

    @mcp.resource("data://report")
    def report() -> str:
        return "report"

    @mcp.prompt
    def greeting() -> str:
        return "hello"

    return mcp


@pytest.mark.parametrize("list_first", [True, False], ids=["listed", "searched"])
async def test_search_and_listing_do_not_share_a_cache_entry(
    server: FastMCP, list_first: bool
):
    server.add_transform(BM25SearchTransform())

    async def list_names() -> set[str]:
        return {tool.name for tool in await client.list_tools()}

    async def search_text() -> str:
        result = await client.call_tool("search_tools", {"query": "add numbers"})
        return str(result.content)

    async with Client(server) as client:
        for _ in range(2):
            if list_first:
                names, found = await list_names(), await search_text()
            else:
                found, names = await search_text(), await list_names()
            assert names == {"search_tools", "call_tool"}
            assert "add_numbers" in found


class HiddenCatalog(CatalogTransform):
    """Shows clients no resources or prompts."""

    async def transform_resources(
        self, resources: Sequence[Resource]
    ) -> Sequence[Resource]:
        return []

    async def transform_prompts(self, prompts: Sequence[Prompt]) -> Sequence[Prompt]:
        return []


async def test_resource_and_prompt_catalogs_do_not_share_a_cache_entry(
    server: FastMCP,
):
    hidden = HiddenCatalog()
    server.add_transform(hidden)

    @server.tool
    async def catalog(ctx: Context) -> list[str]:
        resources = await hidden.get_resource_catalog(ctx)
        prompts = await hidden.get_prompt_catalog(ctx)
        return [str(r.uri) for r in resources] + [p.name for p in prompts]

    async with Client(server) as client:
        for _ in range(2):
            assert await client.list_resources() == []
            assert await client.list_prompts() == []
            assert (await client.call_tool("catalog")).data == [
                "data://report",
                "greeting",
            ]

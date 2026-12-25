"""Session visibility must preserve explicit empty component selections."""

from typing import Literal

import pytest

from fastmcp import Client, FastMCP
from fastmcp.server.context import Context


@pytest.mark.parametrize("selector", ["names", "keys"])
@pytest.mark.parametrize("selection", ["empty", "matching", "nonmatching", "omitted"])
@pytest.mark.parametrize("enabled", [True, False])
async def test_session_selection_matches_global_selection(
    selector: Literal["names", "keys"],
    selection: Literal["empty", "matching", "nonmatching", "omitted"],
    enabled: bool,
) -> None:
    server = FastMCP("Selection")
    names: set[str] | None = None
    keys: set[str] | None = None
    if selection != "omitted":
        name = "report" if selection == "matching" else "other"
        value = name if selector == "names" else f"tool:{name}@"
        selected = set() if selection == "empty" else {value}
        if selector == "names":
            names = selected
        else:
            keys = selected

    @server.tool(tags={"finance"})
    def report() -> str:
        return "report"

    @server.tool
    async def update_visibility(ctx: Context) -> list[str]:
        if enabled:
            await ctx.enable_components(tags={"finance"}, names=names, keys=keys)
        else:
            await ctx.disable_components(tags={"finance"}, names=names, keys=keys)
        return sorted(tool.name for tool in await ctx.fastmcp.list_tools())

    if enabled:
        server.disable(tags={"finance"})
        server.enable(tags={"finance"}, names=names, keys=keys)
    else:
        server.disable(tags={"finance"}, names=names, keys=keys)

    async with Client(server) as client:
        expected = sorted(tool.name for tool in await client.list_tools())
        result = await client.call_tool("update_visibility")

    assert result.data == expected
    should_match = selection in {"matching", "omitted"}
    assert ("report" in result.data) is (enabled if should_match else not enabled)


@pytest.mark.parametrize("selector", ["tags", "components"])
@pytest.mark.parametrize("selection", ["empty", "matching", "nonmatching", "omitted"])
@pytest.mark.parametrize("enabled", [True, False])
async def test_session_tag_and_component_selection_matches_global_selection(
    selector: Literal["tags", "components"],
    selection: Literal["empty", "matching", "nonmatching", "omitted"],
    enabled: bool,
) -> None:
    server = FastMCP("Selection")
    tags: set[str] | None = {"finance"}
    components: set[Literal["tool", "resource", "template", "prompt"]] | None = {"tool"}
    if selection != "omitted":
        if selector == "tags":
            tags = (
                set()
                if selection == "empty"
                else {"finance" if selection == "matching" else "other"}
            )
        else:
            components = (
                set()
                if selection == "empty"
                else {"tool" if selection == "matching" else "prompt"}
            )

    @server.tool(tags={"finance"})
    def report() -> str:
        return "report"

    @server.tool
    async def update_visibility(ctx: Context) -> list[str]:
        if enabled:
            await ctx.enable_components(tags=tags, components=components)
        else:
            await ctx.disable_components(tags=tags, components=components)
        return sorted(tool.name for tool in await ctx.fastmcp.list_tools())

    if enabled:
        server.disable(tags={"finance"})
        server.enable(tags=tags, components=components)
    else:
        server.disable(tags=tags, components=components)

    async with Client(server) as client:
        expected = sorted(tool.name for tool in await client.list_tools())
        result = await client.call_tool("update_visibility")

    assert result.data == expected
    should_match = selection in {"matching", "omitted"}
    assert ("report" in result.data) is (enabled if should_match else not enabled)


async def test_empty_tags_with_component_filter_matches_no_components() -> None:
    server = FastMCP("EmptyTags")

    @server.tool(tags={"admin"})
    def delete_all() -> str:
        return "deleted"

    @server.tool(tags={"public"})
    async def configure(ctx: Context) -> list[str]:
        await ctx.enable_components(tags=set(), components={"tool"})
        return sorted(tool.name for tool in await ctx.fastmcp.list_tools())

    server.disable(tags={"admin"}, components={"tool"})

    async with Client(server) as client:
        assert [t.name for t in await client.list_tools()] == ["configure"]
        result = await client.call_tool("configure")

    assert result.data == ["configure"]


@pytest.mark.parametrize("enabled", [True, False])
async def test_match_all_with_empty_components_still_notifies(enabled: bool) -> None:
    server = FastMCP("Notifications")
    received: list[str] = []

    async def handler(message: object) -> None:
        method = getattr(message, "method", None)
        if isinstance(method, str):
            received.append(method)

    @server.tool
    async def update(ctx: Context) -> None:
        if enabled:
            await ctx.enable_components(components=set(), match_all=True)
        else:
            await ctx.disable_components(components=set(), match_all=True)

    async with Client(server, message_handler=handler) as client:
        await client.call_tool("update")

    assert "notifications/tools/list_changed" in received
    assert "notifications/resources/list_changed" in received
    assert "notifications/prompts/list_changed" in received

"""Tests for search transforms."""

from __future__ import annotations

from collections.abc import Sequence
from typing import Any, Literal
from unittest.mock import MagicMock

import mcp_types
import pytest
from mcp_types import TextContent

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError
from fastmcp.server.context import Context
from fastmcp.server.middleware.middleware import CallNext, Middleware, MiddlewareContext
from fastmcp.server.providers import LocalProvider
from fastmcp.server.transforms import Namespace, ToolTransform, Visibility
from fastmcp.server.transforms.search.bm25 import (
    BM25SearchTransform,
    _BM25Index,
    _catalog_hash,
)
from fastmcp.server.transforms.search.regex import RegexSearchTransform
from fastmcp.tools.base import Tool, ToolResult
from fastmcp.tools.tool_transform import ToolTransformConfig

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------


def _parse_tool_result(result: ToolResult) -> list[dict[str, Any]]:
    """Extract tool list from a ToolResult's structured content."""
    assert result.structured_content is not None
    return result.structured_content["result"]


def _make_server_with_tools() -> FastMCP:
    mcp = FastMCP("test")

    @mcp.tool
    def add(a: int, b: int) -> int:
        """Add two numbers together."""
        return a + b

    @mcp.tool
    def multiply(x: float, y: float) -> float:
        """Multiply two numbers."""
        return x * y

    @mcp.tool
    def search_database(query: str, limit: int = 10) -> str:
        """Search the database for records matching the query."""
        return f"results for {query}"

    @mcp.tool
    def delete_record(record_id: str) -> str:
        """Delete a record from the database by its ID."""
        return f"deleted {record_id}"

    @mcp.tool
    def send_email(to: str, subject: str, body: str) -> str:
        """Send an email to the given recipient."""
        return "sent"

    return mcp


# ---------------------------------------------------------------------------
# Shared behavior tests (parameterized across both transforms)
# ---------------------------------------------------------------------------


class TestBaseTransformBehavior:
    """Tests for behavior shared by all search transforms."""

    async def test_list_tools_hides_tools_regex(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        tools = await mcp.list_tools()
        names = {t.name for t in tools}
        assert names == {"search_tools", "call_tool"}

    async def test_list_tools_hides_tools_bm25(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(BM25SearchTransform())
        tools = await mcp.list_tools()
        names = {t.name for t in tools}
        assert names == {"search_tools", "call_tool"}

    async def test_always_visible_pins_tools(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform(always_visible=["add"]))
        tools = await mcp.list_tools()
        names = {t.name for t in tools}
        assert "add" in names
        assert "search_tools" in names
        assert "call_tool" in names
        assert "multiply" not in names

    async def test_get_tool_returns_synthetic(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        search = await mcp.get_tool("search_tools")
        assert search is not None
        assert search.name == "search_tools"
        call = await mcp.get_tool("call_tool")
        assert call is not None
        assert call.name == "call_tool"

    async def test_get_tool_passes_through_hidden(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        tool = await mcp.get_tool("add")
        assert tool is not None
        assert tool.name == "add"

    async def test_call_tool_proxy_executes(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        # Need to call list_tools to populate catalog
        await mcp.list_tools()
        result = await mcp.call_tool(
            "call_tool", {"name": "add", "arguments": {"a": 2, "b": 3}}
        )
        assert any("5" in c.text for c in result.content if isinstance(c, TextContent))

    async def test_custom_tool_names(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(
            RegexSearchTransform(
                search_tool_name="find_tools",
                call_tool_name="run_tool",
            )
        )
        tools = await mcp.list_tools()
        names = {t.name for t in tools}
        assert names == {"find_tools", "run_tool"}
        assert await mcp.get_tool("find_tools") is not None
        assert await mcp.get_tool("run_tool") is not None

    @pytest.mark.parametrize(
        "transform_cls", [RegexSearchTransform, BM25SearchTransform]
    )
    async def test_synthetic_tools_have_titles(self, transform_cls):
        """Synthetic search/call tools must carry a title.

        Some MCP clients (e.g. ChatGPT) drop tools with no `title` field,
        which breaks tool-search discovery entirely. See #4414.
        """
        mcp = _make_server_with_tools()
        mcp.add_transform(
            transform_cls(
                search_tool_name="find_tools", call_tool_name="call_read_tool"
            )
        )
        tools = await mcp.list_tools()
        titles = {t.name: t.to_mcp_tool().title for t in tools}
        assert titles == {
            "find_tools": "Find Tools",
            "call_read_tool": "Call Read Tool",
        }

    async def test_search_respects_visibility_filtering(self):
        """Tools disabled via Visibility transform should not appear in search."""
        mcp = _make_server_with_tools()
        mcp.add_transform(Visibility(False, names={"delete_record"}))
        mcp.add_transform(RegexSearchTransform())

        tools = await mcp.list_tools()
        names = {t.name for t in tools}
        assert "delete_record" not in names

        result = await mcp.call_tool("search_tools", {"pattern": "delete"})
        found = _parse_tool_result(result)
        assert not any(t["name"] == "delete_record" for t in found)

    async def test_search_respects_auth_middleware(self):
        """Tools filtered by auth middleware should not appear in search."""

        class BlockAdminTools(Middleware):
            async def on_list_tools(
                self,
                context: MiddlewareContext[mcp_types.ListToolsRequest],
                call_next: CallNext[mcp_types.ListToolsRequest, Sequence[Tool]],
            ) -> Sequence[Tool]:
                tools = await call_next(context)
                return [t for t in tools if t.name != "delete_record"]

        mcp = _make_server_with_tools()
        mcp.add_middleware(BlockAdminTools())
        mcp.add_transform(RegexSearchTransform())

        async with Client(mcp) as client:
            tools = await client.list_tools()
            names = {t.name for t in tools}
            assert "delete_record" not in names
            assert "search_tools" in names

            result = await client.call_tool("search_tools", {"pattern": "delete"})
            found = _parse_tool_result(result)
            assert not any(t["name"] == "delete_record" for t in found)

    async def test_search_respects_session_visibility(self):
        """Tools disabled via session visibility should not appear in search."""
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())

        @mcp.tool
        async def disable_delete(ctx: Context) -> str:
            """Helper tool to disable delete_record for this session."""
            await ctx.disable_components(names={"delete_record"})
            return "disabled"

        # Session visibility rules only persist across requests on the
        # handshake era (see `test_session_visibility.py`); the modern
        # protocol version has no session for them to persist in.
        async with Client(mcp, mode="legacy") as client:
            # Before disabling, search should find delete_record
            result = await client.call_tool("search_tools", {"pattern": "delete"})
            found = _parse_tool_result(result)
            assert any(t["name"] == "delete_record" for t in found)

            # Disable via session visibility
            await client.call_tool("disable_delete", {})

            # After disabling, search should NOT find it
            result = await client.call_tool("search_tools", {"pattern": "delete"})
            found = _parse_tool_result(result)
            assert not any(t["name"] == "delete_record" for t in found)


# ---------------------------------------------------------------------------
# Regex-specific tests
# ---------------------------------------------------------------------------


class TestRegexSearch:
    async def test_search_by_name(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"pattern": "add"})
        tools = _parse_tool_result(result)
        assert any(t["name"] == "add" for t in tools)

    async def test_search_by_description(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"pattern": "email"})
        tools = _parse_tool_result(result)
        assert any(t["name"] == "send_email" for t in tools)

    async def test_search_by_param_name(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"pattern": "record_id"})
        tools = _parse_tool_result(result)
        assert any(t["name"] == "delete_record" for t in tools)

    async def test_search_by_param_description(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"pattern": "recipient"})
        tools = _parse_tool_result(result)
        assert any(t["name"] == "send_email" for t in tools)

    async def test_search_or_pattern(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform(max_results=10))
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"pattern": "add|multiply"})
        tools = _parse_tool_result(result)
        names = {t["name"] for t in tools}
        assert "add" in names
        assert "multiply" in names

    async def test_search_case_insensitive(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"pattern": "ADD"})
        tools = _parse_tool_result(result)
        assert any(t["name"] == "add" for t in tools)

    async def test_search_invalid_pattern(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"pattern": "[invalid"})
        tools = _parse_tool_result(result)
        assert tools == []

    async def test_search_max_results(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform(max_results=2))
        await mcp.list_tools()
        # Match everything
        result = await mcp.call_tool("search_tools", {"pattern": ".*"})
        tools = _parse_tool_result(result)
        assert len(tools) == 2

    async def test_search_no_matches(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"pattern": "zzz_nonexistent"})
        tools = _parse_tool_result(result)
        assert tools == []

    async def test_search_returns_full_schema(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"pattern": "add"})
        tools = _parse_tool_result(result)
        add_tool = next(t for t in tools if t["name"] == "add")
        assert "inputSchema" in add_tool
        assert "properties" in add_tool["inputSchema"]


# ---------------------------------------------------------------------------
# BM25-specific tests
# ---------------------------------------------------------------------------


class TestBM25Search:
    @pytest.mark.parametrize("version", ["1", "2"], ids=["replacement", "new-version"])
    async def test_search_returns_current_schema(self, version: str) -> None:
        mcp = FastMCP("test", on_duplicate="replace")
        mcp.add_transform(BM25SearchTransform())

        @mcp.tool(name="job_status", version="1")
        def old(state: Literal["queued"]) -> str:
            """Check job status."""
            return state

        await mcp.call_tool("search_tools", {"query": "status"})

        @mcp.tool(name="job_status", version=version)
        def new(state: Literal["running"]) -> int:
            """Check job status."""
            return 1

        result = await mcp.call_tool("search_tools", {"query": "status"})
        current = await mcp.get_tool("job_status")
        assert current is not None
        (found,) = _parse_tool_result(result)
        assert found["inputSchema"] == current.parameters
        assert found["outputSchema"] == current.output_schema
        assert found["_meta"]["fastmcp"]["version"] == version

    async def test_cached_index_resolves_current_tools_after_reordering(self) -> None:
        def alpha() -> str:
            return "alpha"

        def beta() -> str:
            return "beta"

        first = Tool.from_function(alpha)
        second = Tool.from_function(beta)
        transform = BM25SearchTransform()
        assert await transform._search([first, second], "alpha") == [first]
        index = transform._index

        updated = first.model_copy(update={"title": "Updated alpha"})
        results = await transform._search([second, updated], "alpha")
        assert results == [updated]
        assert transform._index is index

    async def test_search_rebuilds_when_names_change_but_searchable_text_matches(
        self,
    ) -> None:
        def action() -> str:
            return "ok"

        first = Tool.from_function(action, name="foo", description="bar")
        other = Tool.from_function(action, name="baz")
        # "foo" with description "bar" and the bare name "foo bar" produce the
        # same searchable text, so a text-only staleness check would keep the
        # stale name list and fail to resolve the renamed tool.
        renamed = Tool.from_function(action, name="foo bar")

        transform = BM25SearchTransform()
        assert await transform._search([first, other], "bar") == [first]

        results = await transform._search([renamed, other], "bar")
        assert results == [renamed]

    async def test_search_rebuilds_when_description_contains_catalog_delimiter(
        self,
    ) -> None:
        def action() -> str:
            return "ok"

        first = Tool.from_function(action, name="get", description="user data")
        second = Tool.from_function(action, name="list", description="orders")
        replacement = Tool.from_function(
            action, name="get", description="user data|list orders"
        )
        transform = BM25SearchTransform()
        assert await transform._search([first, second], "orders") == [second]

        assert await transform._search([replacement], "orders") == [replacement]

    async def test_search_relevance(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(BM25SearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"query": "database"})
        tools = _parse_tool_result(result)
        # Database tools should rank highest
        assert len(tools) > 0
        names = {t["name"] for t in tools}
        assert "search_database" in names

    async def test_search_database_tools(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(BM25SearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool(
            "search_tools", {"query": "delete records from database"}
        )
        tools = _parse_tool_result(result)
        assert len(tools) > 0
        # delete_record should be highly relevant
        assert tools[0]["name"] == "delete_record"

    async def test_search_max_results(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(BM25SearchTransform(max_results=2))
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"query": "number"})
        tools = _parse_tool_result(result)
        assert len(tools) <= 2

    async def test_search_no_matches(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(BM25SearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"query": "zzz_nonexistent_xyz"})
        tools = _parse_tool_result(result)
        assert tools == []

    async def test_index_rebuilds_on_catalog_change(self):
        """When a new tool is added, the next list_tools + search sees it."""
        mcp = _make_server_with_tools()
        mcp.add_transform(BM25SearchTransform())
        await mcp.list_tools()

        # Search before adding tool
        result = await mcp.call_tool("search_tools", {"query": "weather forecast"})
        tools = _parse_tool_result(result)
        assert not any(t["name"] == "get_weather" for t in tools)

        # Add a new tool
        @mcp.tool
        def get_weather(city: str) -> str:
            """Get the weather forecast for a city."""
            return f"sunny in {city}"

        # Must call list_tools to refresh the catalog cache
        await mcp.list_tools()

        result = await mcp.call_tool("search_tools", {"query": "weather forecast"})
        tools = _parse_tool_result(result)
        assert any(t["name"] == "get_weather" for t in tools)

    async def test_search_empty_query(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(BM25SearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"query": ""})
        tools = _parse_tool_result(result)
        assert tools == []

    async def test_search_returns_full_schema(self):
        mcp = _make_server_with_tools()
        mcp.add_transform(BM25SearchTransform())
        await mcp.list_tools()
        result = await mcp.call_tool("search_tools", {"query": "add numbers"})
        tools = _parse_tool_result(result)
        add_tool = next(t for t in tools if t["name"] == "add")
        assert "inputSchema" in add_tool
        assert "properties" in add_tool["inputSchema"]


# ---------------------------------------------------------------------------
# BM25 index unit tests
# ---------------------------------------------------------------------------


class TestBM25Index:
    def test_basic_ranking(self):
        index = _BM25Index()
        index.build(
            [
                "search database query records",
                "add two numbers together",
                "send email recipient subject",
            ]
        )
        results = index.query("database records", 3)
        assert results[0] == 0  # Database doc should rank first

    def test_empty_corpus(self):
        index = _BM25Index()
        index.build([])
        assert index.query("anything", 5) == []

    def test_no_matching_tokens(self):
        index = _BM25Index()
        index.build(["alpha beta gamma"])
        assert index.query("zzz", 5) == []

    def test_unicode_tokens(self):
        index = _BM25Index()
        index.build(["show portfolio", "показать портфель"])
        assert index.query("портфель", 5) == [1]

    def test_unicode_normalization(self):
        index = _BM25Index()
        index.build(["Straße ＰＯＲＴＦＯＬＩＯ cafe\u0301"])
        assert index.query("STRASSE", 5) == [0]
        assert index.query("portfolio", 5) == [0]
        assert index.query("café", 5) == [0]

    def test_camel_case_words(self):
        index = _BM25Index()
        index.build(
            [
                "sendEmail to one address, with a subject, a body, any number of "
                "attachments, a reply address and the time when it should go out",
                "sendEmailTemplate",
                "getHTTPStatus",
                "listUserIDs",
            ]
        )
        assert set(index.query("send email", 5)) == {0, 1}
        assert index.query("http status", 5) == [2]
        assert index.query("ids", 5) == [3]
        # An exact name still ranks first when another tool shares its words.
        assert index.query("sendEmail", 5)[0] == 0


# ---------------------------------------------------------------------------
# call_tool self-reference guard
# ---------------------------------------------------------------------------


class TestCallToolGuard:
    async def test_call_tool_proxy_rejects_itself(self):
        """Calling call_tool(name='call_tool') must not recurse infinitely."""
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())

        async with Client(mcp) as client:
            with pytest.raises(Exception):
                await client.call_tool(
                    "call_tool", {"name": "call_tool", "arguments": {}}
                )

    async def test_call_tool_proxy_rejects_search_tool(self):
        """Calling call_tool(name='search_tools') must be rejected."""
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())

        async with Client(mcp) as client:
            with pytest.raises(Exception):
                await client.call_tool(
                    "call_tool",
                    {"name": "search_tools", "arguments": {"pattern": "add"}},
                )

    async def test_call_tool_proxy_rejects_custom_names(self):
        """Guard works when synthetic tools have custom names."""
        mcp = _make_server_with_tools()
        mcp.add_transform(
            RegexSearchTransform(
                search_tool_name="find_tools", call_tool_name="run_tool"
            )
        )

        async with Client(mcp) as client:
            with pytest.raises(Exception):
                await client.call_tool(
                    "run_tool", {"name": "run_tool", "arguments": {}}
                )
            with pytest.raises(Exception):
                await client.call_tool(
                    "run_tool", {"name": "find_tools", "arguments": {"pattern": "add"}}
                )

    @pytest.mark.parametrize(
        ("transform_cls", "query_key"),
        [
            (RegexSearchTransform, "pattern"),
            (BM25SearchTransform, "query"),
        ],
    )
    async def test_call_tool_proxy_rejects_namespaced_synthetic_tools(
        self, transform_cls, query_key: str
    ):
        """Guard resolves synthetic tools through an outer Namespace transform."""
        mcp = _make_server_with_tools()
        mcp.add_transform(transform_cls())
        mcp.add_transform(Namespace("api"))

        async with Client(mcp) as client:
            with pytest.raises(ToolError, match="is a synthetic search tool"):
                await client.call_tool(
                    "api_call_tool", {"name": "api_call_tool", "arguments": {}}
                )
            with pytest.raises(ToolError, match="is a synthetic search tool"):
                await client.call_tool(
                    "api_call_tool",
                    {"name": "api_search_tools", "arguments": {query_key: "add"}},
                )

    async def test_call_tool_proxy_rejects_shadowed_backend_under_namespace(self):
        """Shadowed backend tools under a Namespace still hit the synthetic guard."""
        mcp = FastMCP("test")

        @mcp.tool
        def search_tools(query: str) -> str:
            return f"backend:{query}"

        @mcp.tool
        def call_tool(x: int) -> int:
            return x + 1

        mcp.add_transform(BM25SearchTransform())
        mcp.add_transform(Namespace("api"))

        async with Client(mcp) as client:
            with pytest.raises(ToolError, match="is a synthetic search tool"):
                await client.call_tool(
                    "api_call_tool",
                    {"name": "api_search_tools", "arguments": {"query": "call"}},
                )
            with pytest.raises(ToolError, match="is a synthetic search tool"):
                await client.call_tool(
                    "api_call_tool",
                    {"name": "api_call_tool", "arguments": {"x": 1}},
                )
            with pytest.raises(ToolError, match="is a synthetic search tool"):
                await client.call_tool(
                    "api_call_tool",
                    {
                        "name": "api_call_tool",
                        "arguments": {"name": "api_call_tool", "arguments": {}},
                    },
                )

    async def test_call_tool_proxy_reaches_backend_when_synthetic_renamed_under_namespace(
        self,
    ):
        """A renamed synthetic tool under a Namespace does not block the backend tool."""
        mcp = FastMCP("test")

        @mcp.tool
        def search_tools(query: str) -> str:
            return f"backend:{query}"

        mcp.add_transform(BM25SearchTransform(search_tool_name="api_search_tools"))
        mcp.add_transform(Namespace("api"))

        async with Client(mcp) as client:
            result = await client.call_tool(
                "api_call_tool",
                {"name": "api_search_tools", "arguments": {"query": "docs"}},
            )
            assert any(
                "backend:docs" in c.text
                for c in result.content
                if isinstance(c, TextContent)
            )
            with pytest.raises(ToolError, match="is a synthetic search tool"):
                await client.call_tool(
                    "api_call_tool",
                    {"name": "api_api_search_tools", "arguments": {"query": "docs"}},
                )

    async def test_call_tool_proxy_rejects_tool_transform_renamed_synthetic_tool(self):
        """Guard catches synthetic tools renamed by an outer ToolTransform."""
        mcp = _make_server_with_tools()
        mcp.add_transform(RegexSearchTransform())
        mcp.add_transform(
            ToolTransform({"search_tools": ToolTransformConfig(name="find_tools")})
        )

        async with Client(mcp) as client:
            with pytest.raises(ToolError, match="is a synthetic search tool"):
                await client.call_tool(
                    "call_tool",
                    {"name": "find_tools", "arguments": {"pattern": "add"}},
                )

    @pytest.mark.parametrize(
        "transform_cls",
        [RegexSearchTransform, BM25SearchTransform],
    )
    async def test_call_tool_proxy_reaches_higher_version_sibling_backend_under_namespace(
        self, transform_cls
    ):
        """A losing synthetic hit must not block a higher-version sibling backend."""
        search_provider = LocalProvider()

        @search_provider.tool
        def add(a: int, b: int) -> int:
            return a + b

        search_provider.add_transform(transform_cls())

        sibling_provider = LocalProvider()

        @sibling_provider.tool(name="api_search_tools", version="2.0")
        def sibling_search(query: str) -> str:
            return f"sibling:{query}"

        mcp = FastMCP("parent")
        mcp.add_provider(search_provider, namespace="api")
        mcp.add_provider(sibling_provider)

        async with Client(mcp) as client:
            direct = await client.call_tool("api_search_tools", {"query": "docs"})
            assert any(
                "sibling:docs" in c.text
                for c in direct.content
                if isinstance(c, TextContent)
            )
            proxied = await client.call_tool(
                "api_call_tool",
                {"name": "api_search_tools", "arguments": {"query": "docs"}},
            )
            assert any(
                "sibling:docs" in c.text
                for c in proxied.content
                if isinstance(c, TextContent)
            )
            with pytest.raises(ToolError, match="is a synthetic search tool"):
                await client.call_tool(
                    "api_call_tool",
                    {"name": "api_call_tool", "arguments": {}},
                )

    async def test_call_tool_proxy_rejects_synthetic_when_search_provider_wins_tie_over_sibling(
        self,
    ):
        """When the search provider wins an unversioned tie, the guard still rejects it."""
        search_provider = LocalProvider()

        @search_provider.tool
        def add(a: int, b: int) -> int:
            return a + b

        search_provider.add_transform(RegexSearchTransform())

        sibling_provider = LocalProvider()

        @sibling_provider.tool(name="api_search_tools")
        def sibling_search(pattern: str) -> str:
            return f"sibling:{pattern}"

        mcp = FastMCP("parent")
        mcp.add_provider(search_provider, namespace="api")
        mcp.add_provider(sibling_provider)

        async with Client(mcp) as client:
            with pytest.raises(ToolError, match="is a synthetic search tool"):
                await client.call_tool(
                    "api_call_tool",
                    {"name": "api_search_tools", "arguments": {"pattern": "add"}},
                )


# ---------------------------------------------------------------------------
# catalog hash staleness
# ---------------------------------------------------------------------------


class TestCatalogHash:
    def test_hash_differs_for_same_name_different_description(self):
        """Hash must change when a tool's description changes, not just its name."""
        tool_a = MagicMock()
        tool_a.name = "search"
        tool_a.description = "find records in the database"
        tool_a.parameters = {}

        tool_b = MagicMock()
        tool_b.name = "search"
        tool_b.description = "send an email to a recipient"
        tool_b.parameters = {}

        assert _catalog_hash([tool_a]) != _catalog_hash([tool_b])

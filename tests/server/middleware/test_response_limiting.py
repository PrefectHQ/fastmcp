"""Tests for ResponseLimitingMiddleware."""

import pydantic_core
import pytest
from mcp_types import ImageContent, TextContent
from pydantic import BaseModel

from fastmcp import Client, Context, FastMCP, FastMCPApp
from fastmcp.server.middleware import CallNext, Middleware, MiddlewareContext
from fastmcp.server.middleware.response_limiting import ResponseLimitingMiddleware
from fastmcp.server.providers.addressing import hashed_backend_name
from fastmcp.tools.base import ToolResult


# Regression test model for #3717
class Answer(BaseModel):
    text: str


class TestResponseLimitingMiddleware:
    """Tests for ResponseLimitingMiddleware."""

    @pytest.fixture
    def mcp_server(self) -> FastMCP:
        """Create a basic MCP server for testing."""
        return FastMCP("test-server")

    async def test_response_under_limit_passes_unchanged(self, mcp_server: FastMCP):
        """Test that responses under the limit pass through unchanged."""
        mcp_server.add_middleware(ResponseLimitingMiddleware(max_size=1_000_000))

        @mcp_server.tool()
        def small_tool() -> ToolResult:
            return ToolResult(content=[TextContent(type="text", text="hello world")])

        async with Client(mcp_server) as client:
            result = await client.call_tool("small_tool", {})
            assert len(result.content) == 1
            assert result.content[0].text == "hello world"

    async def test_response_over_limit_is_truncated(self, mcp_server: FastMCP):
        """Test that responses over the limit are truncated."""
        mcp_server.add_middleware(ResponseLimitingMiddleware(max_size=500))

        @mcp_server.tool()
        def large_tool() -> ToolResult:
            return ToolResult(content=[TextContent(type="text", text="x" * 10_000)])

        async with Client(mcp_server) as client:
            result = await client.call_tool("large_tool", {})
            assert len(result.content) == 1
            assert "[Response truncated due to size limit]" in result.content[0].text
            # Verify truncated result fits within limit
            assert len(result.content[0].text.encode("utf-8")) < 500

    async def test_truncation_preserves_is_error(self, mcp_server: FastMCP):
        """Truncating an error result keeps it an error."""
        mcp_server.add_middleware(ResponseLimitingMiddleware(max_size=500))

        @mcp_server.tool()
        def failing_tool() -> ToolResult:
            return ToolResult(content="upstream failed: " + "x" * 1000, is_error=True)

        async with Client(mcp_server) as client:
            result = await client.call_tool("failing_tool", {}, raise_on_error=False)
            assert result.is_error is True
            assert "[Response truncated due to size limit]" in result.content[0].text

    async def test_tool_filtering(self, mcp_server: FastMCP):
        """Test that tool filtering only applies to specified tools."""
        mcp_server.add_middleware(
            ResponseLimitingMiddleware(max_size=100, tools=["limited_tool"])
        )

        @mcp_server.tool()
        def limited_tool() -> str:
            return "x" * 10_000

        @mcp_server.tool()
        def unlimited_tool() -> str:
            return "y" * 10_000

        async with Client(mcp_server) as client:
            tools = {tool.name: tool for tool in await client.list_tools()}
            assert tools["limited_tool"].output_schema is None
            assert tools["unlimited_tool"].output_schema is not None

            # Limited tool should be truncated
            result = await client.call_tool("limited_tool", {})
            assert "[Response truncated" in result.content[0].text

            # Unlimited tool should pass through
            result = await client.call_tool("unlimited_tool", {})
            assert "y" * 100 in result.content[0].text

    async def test_empty_tools_list_limits_nothing(self, mcp_server: FastMCP):
        """Test that empty tools list means no tools are limited."""
        mcp_server.add_middleware(ResponseLimitingMiddleware(max_size=100, tools=[]))

        @mcp_server.tool()
        def any_tool() -> str:
            return "x" * 10_000

        async with Client(mcp_server) as client:
            tools = await client.list_tools()
            assert tools[0].output_schema is not None

            result = await client.call_tool("any_tool", {})
            # Should NOT be truncated
            assert "[Response truncated" not in result.content[0].text

    async def test_custom_truncation_suffix(self, mcp_server: FastMCP):
        """Test that custom truncation suffix is applied."""
        mcp_server.add_middleware(
            ResponseLimitingMiddleware(max_size=200, truncation_suffix="\n[CUT]")
        )

        @mcp_server.tool()
        def large_tool() -> ToolResult:
            return ToolResult(content=[TextContent(type="text", text="x" * 10_000)])

        async with Client(mcp_server) as client:
            result = await client.call_tool("large_tool", {})
            assert "[CUT]" in result.content[0].text

    async def test_multiple_text_blocks_combined(self, mcp_server: FastMCP):
        """Test that multiple text blocks are combined when truncating."""
        mcp_server.add_middleware(ResponseLimitingMiddleware(max_size=300))

        @mcp_server.tool()
        def multi_block() -> ToolResult:
            return ToolResult(
                content=[
                    TextContent(type="text", text="First: " + "a" * 500),
                    TextContent(type="text", text="Second: " + "b" * 500),
                ]
            )

        async with Client(mcp_server) as client:
            result = await client.call_tool("multi_block", {})
            # Both blocks should be joined and truncated
            assert len(result.content) == 1
            assert "[Response truncated" in result.content[0].text

    async def test_binary_only_content_serialized(self, mcp_server: FastMCP):
        """Test that binary-only responses fall back to serialized content."""
        mcp_server.add_middleware(ResponseLimitingMiddleware(max_size=200))

        @mcp_server.tool()
        def binary_tool() -> ToolResult:
            return ToolResult(
                content=[
                    ImageContent(type="image", data="x" * 10_000, mime_type="image/png")
                ]
            )

        async with Client(mcp_server) as client:
            result = await client.call_tool("binary_tool", {})
            # Should be truncated (using serialized fallback)
            assert len(result.content) == 1
            assert "[Response truncated" in result.content[0].text

    async def test_default_max_size_is_1mb(self):
        """Test that the default max size is 1MB."""
        middleware = ResponseLimitingMiddleware()
        assert middleware.max_size == 1_000_000

    def test_invalid_max_size_raises(self):
        """Test that zero or negative max_size raises ValueError."""
        with pytest.raises(ValueError, match="max_size must be positive"):
            ResponseLimitingMiddleware(max_size=0)
        with pytest.raises(ValueError, match="max_size must be positive"):
            ResponseLimitingMiddleware(max_size=-100)

    async def test_truncation_does_not_break_output_schema_tools(
        self, mcp_server: FastMCP
    ):
        """Truncating a tool with outputSchema must not cause client validation errors.

        Regression test for #4926: an end-to-end client rejects truncated results
        when tools/list still advertises the original outputSchema.
        """
        mcp_server.add_middleware(ResponseLimitingMiddleware(max_size=1_000))

        @mcp_server.tool()
        def big_answer() -> Answer:
            return Answer(text="x" * 2_000)

        async with Client(mcp_server) as client:
            tools = await client.list_tools()
            assert tools[0].output_schema is None
            result = await client.call_tool("big_answer", {})

        assert result.is_error is False
        first = result.content[0]
        assert isinstance(first, TextContent)
        assert "[Response truncated" in first.text

    def test_utf8_truncation_preserves_characters(self):
        """Test that UTF-8 truncation doesn't break multi-byte characters."""
        middleware = ResponseLimitingMiddleware(max_size=100)
        # Text with multi-byte characters (emoji)
        text = "Hello 🌍 World 🎉 Test " * 100
        result = middleware._truncate_to_result(text)
        # Should not raise and should be valid UTF-8
        content = result.content[0]
        assert isinstance(content, TextContent)
        content.text.encode("utf-8")

    @pytest.mark.parametrize(
        "payload",
        ["A" * 10_000, '"quoted\\\\' * 2_000, "\x01" * 10_000],
        ids=["ascii", "escapes", "control-chars"],
    )
    async def test_truncated_result_fits_max_size_when_serialized(
        self, mcp_server: FastMCP, payload: str
    ):
        """Regression test for #5285: the truncated result must fit max_size."""
        max_size = 1_000
        middleware = ResponseLimitingMiddleware(max_size=max_size)
        mcp_server.add_middleware(middleware)

        @mcp_server.tool()
        def emit() -> str:
            return payload

        async with Client(mcp_server) as client:
            result = await client.call_tool("emit", {})

        first = result.content[0]
        assert isinstance(first, TextContent)
        assert first.text.endswith(middleware.truncation_suffix)
        truncated = middleware._truncate_to_result(payload)
        assert len(pydantic_core.to_json(truncated, fallback=str)) <= max_size
        # The cut keeps as much content as the limit allows.
        assert len(first.text) > len(middleware.truncation_suffix)

    @pytest.mark.parametrize("namespace", ["", "crm"])
    async def test_hashed_app_tool_name_respects_tools_filter(self, namespace: str):
        """Tools listed by name are still limited when called via hashed app address."""
        app = FastMCPApp("contacts")

        @app.tool
        def fetch() -> str:
            return "x" * 500

        @app.tool
        def other() -> str:
            return "y" * 500

        mcp_server = FastMCP("test")
        mcp_server.add_provider(app, namespace=namespace)
        listed_fetch = f"{namespace}_fetch" if namespace else "fetch"
        mcp_server.add_middleware(
            ResponseLimitingMiddleware(max_size=120, tools=[listed_fetch])
        )

        hashed_fetch = hashed_backend_name("contacts", "fetch")
        hashed_other = hashed_backend_name("contacts", "other")

        async with Client(mcp_server) as client:
            by_listed = await client.call_tool(listed_fetch, {})
            by_hashed = await client.call_tool(hashed_fetch, {})
            unlisted = await client.call_tool(hashed_other, {})

        listed_block = by_listed.content[0]
        hashed_block = by_hashed.content[0]
        unlisted_block = unlisted.content[0]
        assert isinstance(listed_block, TextContent)
        assert isinstance(hashed_block, TextContent)
        assert isinstance(unlisted_block, TextContent)
        assert "[Response truncated" in listed_block.text
        assert "[Response truncated" in hashed_block.text
        assert unlisted_block.text == "y" * 500

    async def test_hashed_app_tool_name_with_empty_tools_list_limits_nothing(self):
        """An empty tools filter still limits nothing for hashed app tool calls."""
        app = FastMCPApp("contacts")

        @app.tool
        def fetch() -> str:
            return "x" * 500

        mcp_server = FastMCP("test", providers=[app])
        mcp_server.add_middleware(ResponseLimitingMiddleware(max_size=120, tools=[]))
        hashed = hashed_backend_name("contacts", "fetch")

        async with Client(mcp_server) as client:
            result = await client.call_tool(hashed, {})

        first = result.content[0]
        assert isinstance(first, TextContent)
        assert first.text == "x" * 500

    async def test_hashed_app_tool_name_matched_directly_in_tools(self):
        """Naming the hashed address directly in `tools` continues to limit it."""
        app = FastMCPApp("contacts")

        @app.tool
        def fetch() -> str:
            return "x" * 500

        hashed = hashed_backend_name("contacts", "fetch")
        mcp_server = FastMCP("test", providers=[app])
        mcp_server.add_middleware(
            ResponseLimitingMiddleware(max_size=120, tools=[hashed])
        )

        async with Client(mcp_server) as client:
            result = await client.call_tool(hashed, {})

        first = result.content[0]
        assert isinstance(first, TextContent)
        assert "[Response truncated" in first.text

    async def test_nested_mounted_hashed_app_tool_respects_tools_filter(self):
        """Hashed app tools behind nested mounts resolve to the parent's listed name."""
        app = FastMCPApp("contacts")

        @app.tool
        def fetch() -> str:
            return "x" * 500

        child = FastMCP("child")
        child.add_provider(app, namespace="crm")
        parent = FastMCP("parent")
        parent.mount(child, namespace="sub")
        parent.add_middleware(
            ResponseLimitingMiddleware(max_size=120, tools=["sub_crm_fetch"])
        )

        hashed = hashed_backend_name("contacts", "fetch")
        async with Client(parent) as client:
            result = await client.call_tool(hashed, {})

        first = result.content[0]
        assert isinstance(first, TextContent)
        assert "[Response truncated" in first.text

    async def test_self_disabling_hashed_app_tool_still_truncates(self):
        """Resolving the tool before execution still truncates if the tool disables itself."""
        app = FastMCPApp("contacts")

        @app.tool
        async def fetch(ctx: Context) -> str:
            await ctx.disable_components(names={"fetch"})
            return "x" * 500

        mcp_server = FastMCP("test", providers=[app])
        mcp_server.add_middleware(
            ResponseLimitingMiddleware(max_size=120, tools=["fetch"])
        )

        hashed = hashed_backend_name("contacts", "fetch")
        async with Client(mcp_server) as client:
            result = await client.call_tool(hashed, {})

        first = result.content[0]
        assert isinstance(first, TextContent)
        assert "[Response truncated" in first.text

    async def test_downstream_inplace_tool_name_rewrite_is_honored(self):
        """Downstream in-place rewrites of context.message.name still drive filtering."""

        class RewriteToolName(Middleware):
            def __init__(self, mapping: dict[str, str]) -> None:
                self.mapping = mapping

            async def on_call_tool(
                self, context: MiddlewareContext, call_next: CallNext
            ):
                if context.message.name in self.mapping:
                    context.message.name = self.mapping[context.message.name]
                return await call_next(context)

        app = FastMCPApp("contacts")

        @app.tool
        def fetch() -> str:
            return "h" * 500

        hashed_fetch = hashed_backend_name("contacts", "fetch")
        mcp_server = FastMCP("test")
        mcp_server.add_provider(app, namespace="crm")

        @mcp_server.tool
        def limited() -> str:
            return "x" * 500

        @mcp_server.tool
        def unlimited() -> str:
            return "y" * 500

        mcp_server.add_middleware(
            ResponseLimitingMiddleware(max_size=120, tools=["limited", "crm_fetch"])
        )
        mcp_server.add_middleware(
            RewriteToolName(
                {
                    "alias_to_limited": "limited",
                    "limited": "unlimited",
                    "alias_to_hashed": hashed_fetch,
                }
            )
        )

        async with Client(mcp_server) as client:
            rewritten_limited = await client.call_tool("alias_to_limited", {})
            rewritten_unlimited = await client.call_tool("limited", {})
            rewritten_hashed = await client.call_tool("alias_to_hashed", {})

        limited_block = rewritten_limited.content[0]
        unlimited_block = rewritten_unlimited.content[0]
        hashed_block = rewritten_hashed.content[0]
        assert isinstance(limited_block, TextContent)
        assert isinstance(unlimited_block, TextContent)
        assert isinstance(hashed_block, TextContent)
        assert "[Response truncated" in limited_block.text
        assert unlimited_block.text == "y" * 500
        assert "[Response truncated" in hashed_block.text

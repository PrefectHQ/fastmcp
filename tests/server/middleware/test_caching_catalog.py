"""Regression tests for ResponseCachingMiddleware with CatalogTransform."""

from __future__ import annotations

import asyncio
import importlib.util
import json
import logging
from collections.abc import Generator, Sequence
from contextlib import contextmanager
from typing import Any

import mcp_types
import pytest
from mcp.server.auth.middleware.auth_context import auth_context_var
from mcp.server.auth.middleware.bearer_auth import AuthenticatedUser
from mcp_types import TextContent, TextResourceContents
from pydantic import AnyUrl

from fastmcp import Client, FastMCP
from fastmcp.apps.config import AppConfig
from fastmcp.exceptions import ToolError
from fastmcp.experimental.transforms.code_mode import CodeMode
from fastmcp.prompts.base import Prompt
from fastmcp.resources.base import Resource
from fastmcp.server.auth import AccessToken, restrict_tag
from fastmcp.server.context import Context
from fastmcp.server.dependencies import get_context
from fastmcp.server.middleware import AuthMiddleware
from fastmcp.server.middleware.caching import ResponseCachingMiddleware
from fastmcp.server.middleware.middleware import (
    CallNext,
    Middleware,
    MiddlewareContext,
)
from fastmcp.server.providers import LocalProvider
from fastmcp.server.transforms import GetPromptNext, GetResourceNext, GetToolNext
from fastmcp.server.transforms.catalog import CatalogTransform
from fastmcp.server.transforms.search import BM25SearchTransform, RegexSearchTransform
from fastmcp.tools.base import Tool
from fastmcp.utilities.versions import VersionSpec

requires_monty = pytest.mark.skipif(
    importlib.util.find_spec("pydantic_monty") is None,
    reason="pydantic-monty is required for the real Monty sandbox provider",
)

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------


def _search_result_names(result: Any) -> list[str]:
    """Extract tool names from a search_tools CallToolResult."""
    assert result.structured_content is not None
    return [item["name"] for item in result.structured_content["result"]]


def _text_from_call(result: Any) -> str:
    """Extract concatenated text content from a CallToolResult."""
    return "\n".join(
        block.text for block in result.content if isinstance(block, TextContent)
    )


@contextmanager
def _as_caller(scopes: frozenset[str] | None) -> Generator[None, None, None]:
    """Run inside an authenticated context for the given scopes."""
    if scopes is None:
        user = None
    else:
        token = AccessToken(
            token=f"token-{'-'.join(sorted(scopes))}",
            client_id="test-client",
            scopes=sorted(scopes),
            expires_at=None,
        )
        user = AuthenticatedUser(token)
    reset = auth_context_var.set(user)
    try:
        yield
    finally:
        auth_context_var.reset(reset)


def _register_math_tools(target: FastMCP | LocalProvider) -> None:
    @target.tool
    def add(a: int, b: int) -> int:
        """Add two numbers together."""
        return a + b

    @target.tool
    def multiply(x: int, y: int) -> int:
        """Multiply two integers."""
        return x * y


class _ResourcePromptIndexTransform(CatalogTransform):
    """CatalogTransform replacing resources and prompts with index components."""

    INDEX_URI = "index://resources"
    INDEX_PROMPT = "index_prompts"

    async def transform_resources(
        self, resources: Sequence[Resource]
    ) -> Sequence[Resource]:
        return [self._make_index_resource()]

    async def get_resource(
        self,
        uri: str,
        call_next: GetResourceNext,
        *,
        version: VersionSpec | None = None,
    ) -> Resource | None:
        if uri == self.INDEX_URI:
            return self._make_index_resource()
        return await call_next(uri, version=version)

    async def transform_prompts(self, prompts: Sequence[Prompt]) -> Sequence[Prompt]:
        return [self._make_index_prompt()]

    async def get_prompt(
        self,
        name: str,
        call_next: GetPromptNext,
        *,
        version: VersionSpec | None = None,
    ) -> Prompt | None:
        if name == self.INDEX_PROMPT:
            return self._make_index_prompt()
        return await call_next(name, version=version)

    def _make_index_resource(self) -> Resource:
        transform = self

        async def read_index(ctx: Context = None) -> str:  # type: ignore[assignment]  # ty:ignore[invalid-parameter-default]
            catalog = await transform.get_resource_catalog(ctx)
            return json.dumps(sorted(str(r.uri) for r in catalog))

        return Resource.from_function(
            fn=read_index,
            uri=AnyUrl(self.INDEX_URI),
            name="resource_index",
        )

    def _make_index_prompt(self) -> Prompt:
        transform = self

        async def prompt_index(ctx: Context = None) -> str:  # type: ignore[assignment]  # ty:ignore[invalid-parameter-default]
            catalog = await transform.get_prompt_catalog(ctx)
            return json.dumps(sorted(p.name for p in catalog))

        return Prompt.from_function(fn=prompt_index, name=self.INDEX_PROMPT)


# ---------------------------------------------------------------------------
# Search transforms & CodeMode
# ---------------------------------------------------------------------------


class TestSearchTransformsWithCaching:
    @pytest.mark.parametrize(
        ("transform_cls", "arg_name", "query"),
        [
            pytest.param(BM25SearchTransform, "query", "add numbers", id="bm25"),
            pytest.param(RegexSearchTransform, "pattern", "add", id="regex"),
        ],
    )
    async def test_normal_order_list_search_call_list(
        self,
        transform_cls: type[BM25SearchTransform] | type[RegexSearchTransform],
        arg_name: str,
        query: str,
    ) -> None:
        cache = ResponseCachingMiddleware()
        mcp = FastMCP("cached-search", middleware=[cache])
        _register_math_tools(mcp)
        mcp.add_transform(transform_cls())

        async with Client(mcp) as client:
            listed_1 = {t.name for t in await client.list_tools()}
            assert listed_1 == {"search_tools", "call_tool"}

            # Repeat list_tools should hit the response cache.
            listed_2 = {t.name for t in await client.list_tools()}
            assert listed_2 == {"search_tools", "call_tool"}
            list_stats = cache.statistics().list_tools
            assert list_stats is not None
            assert list_stats.get.hit == 1

            search_res = await client.call_tool("search_tools", {arg_name: query})
            found = _search_result_names(search_res)
            assert "add" in found
            assert "search_tools" not in found
            assert "call_tool" not in found

            call_res = await client.call_tool(
                "call_tool", {"name": "add", "arguments": {"a": 2, "b": 3}}
            )
            assert call_res.data == 5

            listed_3 = {t.name for t in await client.list_tools()}
            assert listed_3 == {"search_tools", "call_tool"}

    async def test_reverse_order_with_app_only_tool_and_no_warnings(
        self, caplog: pytest.LogCaptureFixture
    ) -> None:
        cache = ResponseCachingMiddleware()
        mcp = FastMCP("reverse-order", middleware=[cache])
        _register_math_tools(mcp)

        @mcp.tool(app=AppConfig(visibility=["app"]))
        def ui_save_add(a: int) -> str:
            """App-only helper to save an add result."""
            return f"saved {a}"

        mcp.add_transform(BM25SearchTransform())

        with caplog.at_level(logging.WARNING):
            async with Client(mcp) as client:
                # Call search_tools BEFORE any list_tools call.
                search_res = await client.call_tool("search_tools", {"query": "add"})
                found = _search_result_names(search_res)
                assert found == ["add"]
                assert "ui_save_add" not in found

                # Proxy rejects app-only tool and executes model-visible tool.
                with pytest.raises(ToolError, match="ui_save_add"):
                    await client.call_tool(
                        "call_tool",
                        {"name": "ui_save_add", "arguments": {"a": 1}},
                    )
                call_res = await client.call_tool(
                    "call_tool", {"name": "add", "arguments": {"a": 4, "b": 6}}
                )
                assert call_res.data == 10

                # Wire list_tools must still return only synthetic tools, never raw/app tools.
                listed = {t.name for t in await client.list_tools()}
                assert listed == {"search_tools", "call_tool"}

        assert "not listed by server" not in caplog.text

    @requires_monty
    @pytest.mark.parametrize("reverse_order", [False, True], ids=["normal", "reverse"])
    async def test_code_mode_with_caching(self, reverse_order: bool) -> None:
        cache = ResponseCachingMiddleware()
        mcp = FastMCP("code-mode-cached", middleware=[cache])
        _register_math_tools(mcp)
        mcp.add_transform(CodeMode())

        async with Client(mcp) as client:
            if not reverse_order:
                listed_before = {t.name for t in await client.list_tools()}
                assert listed_before == {"search", "get_schema", "execute"}

            search_res = await client.call_tool("search", {"query": "add numbers"})
            assert "add" in _text_from_call(search_res)

            schema_res = await client.call_tool("get_schema", {"tools": ["add"]})
            schema_text = _text_from_call(schema_res)
            assert "add" in schema_text
            assert "not found" not in schema_text.lower()

            exec_res = await client.call_tool(
                "execute",
                {"code": "return await call_tool('add', {'a': 7, 'b': 8})"},
            )
            assert exec_res.data == {"result": 15}

            listed_after = {t.name for t in await client.list_tools()}
            assert listed_after == {"search", "get_schema", "execute"}


# ---------------------------------------------------------------------------
# Resources & Prompts custom CatalogTransform
# ---------------------------------------------------------------------------


class TestResourcesAndPromptsCatalogWithCaching:
    def _make_server(self) -> tuple[FastMCP, ResponseCachingMiddleware]:
        cache = ResponseCachingMiddleware()
        mcp = FastMCP("res-prompt-catalog", middleware=[cache])

        @mcp.resource("data://alpha")
        def alpha() -> str:
            return "alpha-value"

        @mcp.resource("data://beta")
        def beta() -> str:
            return "beta-value"

        @mcp.prompt
        def greet() -> str:
            return "hello"

        @mcp.prompt
        def summarize() -> str:
            return "summary"

        mcp.add_transform(_ResourcePromptIndexTransform())
        return mcp, cache

    async def test_normal_order_resources_and_prompts(self) -> None:
        mcp, cache = self._make_server()

        async with Client(mcp) as client:
            res_list_1 = [str(r.uri) for r in await client.list_resources()]
            res_list_2 = [str(r.uri) for r in await client.list_resources()]
            assert res_list_1 == [_ResourcePromptIndexTransform.INDEX_URI]
            assert res_list_2 == [_ResourcePromptIndexTransform.INDEX_URI]

            res_contents = await client.read_resource(
                _ResourcePromptIndexTransform.INDEX_URI
            )
            assert isinstance(res_contents[0], TextResourceContents)
            assert json.loads(res_contents[0].text) == ["data://alpha", "data://beta"]

            res_list_3 = [str(r.uri) for r in await client.list_resources()]
            assert res_list_3 == [_ResourcePromptIndexTransform.INDEX_URI]

            prompt_list_1 = [p.name for p in await client.list_prompts()]
            prompt_list_2 = [p.name for p in await client.list_prompts()]
            assert prompt_list_1 == [_ResourcePromptIndexTransform.INDEX_PROMPT]
            assert prompt_list_2 == [_ResourcePromptIndexTransform.INDEX_PROMPT]

            prompt_res = await client.get_prompt(
                _ResourcePromptIndexTransform.INDEX_PROMPT
            )
            assert isinstance(prompt_res.messages[0].content, TextContent)
            assert json.loads(prompt_res.messages[0].content.text) == [
                "greet",
                "summarize",
            ]

            prompt_list_3 = [p.name for p in await client.list_prompts()]
            assert prompt_list_3 == [_ResourcePromptIndexTransform.INDEX_PROMPT]

        res_stats = cache.statistics().list_resources
        assert res_stats is not None
        assert res_stats.put.count == 1
        assert res_stats.get.hit == 2

        prompt_stats = cache.statistics().list_prompts
        assert prompt_stats is not None
        assert prompt_stats.put.count == 1
        assert prompt_stats.get.hit == 2

    async def test_reverse_order_resources_and_prompts(self) -> None:
        mcp, cache = self._make_server()

        async with Client(mcp) as client:
            res_contents = await client.read_resource(
                _ResourcePromptIndexTransform.INDEX_URI
            )
            assert isinstance(res_contents[0], TextResourceContents)
            assert json.loads(res_contents[0].text) == ["data://alpha", "data://beta"]
            assert cache.statistics().list_resources is None

            res_list = [str(r.uri) for r in await client.list_resources()]
            assert res_list == [_ResourcePromptIndexTransform.INDEX_URI]

            prompt_res = await client.get_prompt(
                _ResourcePromptIndexTransform.INDEX_PROMPT
            )
            assert isinstance(prompt_res.messages[0].content, TextContent)
            assert json.loads(prompt_res.messages[0].content.text) == [
                "greet",
                "summarize",
            ]
            assert cache.statistics().list_prompts is None

            prompt_list = [p.name for p in await client.list_prompts()]
            assert prompt_list == [_ResourcePromptIndexTransform.INDEX_PROMPT]


# ---------------------------------------------------------------------------
# AuthMiddleware in both orders
# ---------------------------------------------------------------------------


class TestCatalogCachingWithAuthMiddleware:
    def _make_auth_server(
        self, middleware_order: str, transform: CatalogTransform
    ) -> FastMCP:
        cache = ResponseCachingMiddleware()
        auth = AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"]))
        middleware: list[Middleware] = (
            [cache, auth] if middleware_order == "cache_first" else [auth, cache]
        )
        mcp = FastMCP("auth-cached-catalog", middleware=middleware)

        @mcp.tool
        def public_report() -> str:
            """Generate a public status report."""
            return "public-ok"

        @mcp.tool(tags={"admin"})
        def admin_report() -> str:
            """Generate a privileged admin status report."""
            return "admin-secret"

        mcp.add_transform(transform)
        return mcp

    @pytest.mark.parametrize("middleware_order", ["cache_first", "auth_first"])
    async def test_search_and_proxy_respect_auth_for_two_callers(
        self, middleware_order: str
    ) -> None:
        mcp = self._make_auth_server(middleware_order, BM25SearchTransform())

        async with Client(mcp) as client:
            with _as_caller(frozenset({"admin"})):
                assert {t.name for t in await client.list_tools()} == {
                    "search_tools",
                    "call_tool",
                }
                admin_found = _search_result_names(
                    await client.call_tool("search_tools", {"query": "status report"})
                )
                assert set(admin_found) == {"public_report", "admin_report"}
                admin_call = await client.call_tool(
                    "call_tool", {"name": "admin_report", "arguments": {}}
                )
                assert admin_call.data == "admin-secret"

            with _as_caller(frozenset({"read"})):
                assert {t.name for t in await client.list_tools()} == {
                    "search_tools",
                    "call_tool",
                }
                user_found = _search_result_names(
                    await client.call_tool("search_tools", {"query": "status report"})
                )
                assert user_found == ["public_report"]
                with pytest.raises(ToolError, match="admin_report"):
                    await client.call_tool(
                        "call_tool", {"name": "admin_report", "arguments": {}}
                    )
                public_call = await client.call_tool(
                    "call_tool", {"name": "public_report", "arguments": {}}
                )
                assert public_call.data == "public-ok"

    @requires_monty
    @pytest.mark.parametrize("middleware_order", ["cache_first", "auth_first"])
    async def test_code_mode_respects_auth_for_two_callers(
        self, middleware_order: str
    ) -> None:
        mcp = self._make_auth_server(middleware_order, CodeMode())

        async with Client(mcp) as client:
            with _as_caller(frozenset({"admin"})):
                assert {t.name for t in await client.list_tools()} == {
                    "search",
                    "get_schema",
                    "execute",
                }
                admin_search = _text_from_call(
                    await client.call_tool("search", {"query": "status report"})
                )
                assert "admin_report" in admin_search
                assert "public_report" in admin_search
                admin_exec = await client.call_tool(
                    "execute",
                    {"code": "return await call_tool('admin_report', {})"},
                )
                assert admin_exec.data == {"result": "admin-secret"}

            with _as_caller(frozenset({"read"})):
                assert {t.name for t in await client.list_tools()} == {
                    "search",
                    "get_schema",
                    "execute",
                }
                user_search = _text_from_call(
                    await client.call_tool("search", {"query": "status report"})
                )
                assert "public_report" in user_search
                assert "admin_report" not in user_search
                with pytest.raises(ToolError, match="admin_report"):
                    await client.call_tool(
                        "execute",
                        {"code": "return await call_tool('admin_report', {})"},
                    )


# ---------------------------------------------------------------------------
# Edge cases: nesting, exceptions, concurrency, provider-level, statistics
# ---------------------------------------------------------------------------


class TestCatalogCachingEdgeCases:
    async def test_stacked_nested_catalog_transforms(self) -> None:
        """Exiting an inner bypass must keep outer bypass active until it finishes."""
        cache = ResponseCachingMiddleware()
        mcp = FastMCP("nested-catalog", middleware=[cache])
        _register_math_tools(mcp)

        inner_saw_nested: list[str] = []
        post_nested_names: list[str] = []

        class InnerCatalog(CatalogTransform):
            def __init__(self) -> None:
                super().__init__()
                self.run_nested = False

            async def transform_tools(self, tools: Sequence[Tool]) -> Sequence[Tool]:
                if self.run_nested:
                    self.run_nested = False
                    ctx = get_context()
                    nested = await self.get_tool_catalog(ctx)
                    inner_saw_nested.extend(sorted(t.name for t in nested))
                    # Still inside outer bypass: this list_tools must also bypass cache.
                    still_outer = await ctx.fastmcp.list_tools(run_middleware=True)
                    post_nested_names.extend(sorted(t.name for t in still_outer))
                return tools

        class OuterCatalog(CatalogTransform):
            async def transform_tools(self, tools: Sequence[Tool]) -> Sequence[Tool]:
                return [self._make_probe()]

            async def get_tool(
                self,
                name: str,
                call_next: GetToolNext,
                *,
                version: VersionSpec | None = None,
            ) -> Tool | None:
                if name == "outer_probe":
                    return self._make_probe()
                return await call_next(name, version=version)

            def _make_probe(self) -> Tool:
                transform = self

                async def outer_probe(ctx: Context = None) -> list[str]:  # type: ignore[assignment]  # ty:ignore[invalid-parameter-default]
                    catalog = await transform.get_tool_catalog(ctx)
                    return sorted(t.name for t in catalog)

                return Tool.from_function(fn=outer_probe, name="outer_probe")

        inner = InnerCatalog()
        mcp.add_transform(inner)
        mcp.add_transform(OuterCatalog())

        async with Client(mcp) as client:
            # Prime wire list_tools cache first.
            assert [t.name for t in await client.list_tools()] == ["outer_probe"]

            # Trigger outer -> inner nested bypass -> post-nested list_tools.
            inner.run_nested = True
            probe_res = await client.call_tool("outer_probe", {})
            assert probe_res.data == ["add", "multiply"]
            assert inner_saw_nested == ["add", "multiply"]
            assert post_nested_names == ["add", "multiply"]

            # Bypass depth returned to 0: wire list_tools still hits cache cleanly.
            assert [t.name for t in await client.list_tools()] == ["outer_probe"]

        list_stats = cache.statistics().list_tools
        assert list_stats is not None
        assert list_stats.put.count == 1
        assert list_stats.get.count == 2
        assert list_stats.get.hit == 1

    async def test_exception_inside_list_tools_resets_bypass_depth(self) -> None:
        cache = ResponseCachingMiddleware()
        should_fail = True

        class FlakyListMiddleware(Middleware):
            async def on_list_tools(
                self,
                context: MiddlewareContext[mcp_types.ListToolsRequest],
                call_next: CallNext[mcp_types.ListToolsRequest, Sequence[Tool]],
            ) -> Sequence[Tool]:
                if should_fail:
                    raise RuntimeError("transient list failure")
                return await call_next(context)

        mcp = FastMCP("flaky-list", middleware=[cache, FlakyListMiddleware()])
        _register_math_tools(mcp)
        mcp.add_transform(BM25SearchTransform())

        async with Client(mcp) as client:
            with pytest.raises(ToolError):
                await client.call_tool("search_tools", {"query": "add"})

            should_fail = False

            # Bypass depth must be back to 0 so normal list_tools caches again.
            assert {t.name for t in await client.list_tools()} == {
                "search_tools",
                "call_tool",
            }
            assert {t.name for t in await client.list_tools()} == {
                "search_tools",
                "call_tool",
            }
            list_stats = cache.statistics().list_tools
            assert list_stats is not None
            assert list_stats.put.count == 1
            assert list_stats.get.hit == 1

            # And search_tools still bypasses cache to discover real tools.
            found = _search_result_names(
                await client.call_tool("search_tools", {"query": "add"})
            )
            assert "add" in found

    async def test_concurrent_list_tools_and_search_tools_isolated(self) -> None:
        cache = ResponseCachingMiddleware()
        entered = 0
        both_entered = asyncio.Event()

        class BarrierListMiddleware(Middleware):
            async def on_list_tools(
                self,
                context: MiddlewareContext[mcp_types.ListToolsRequest],
                call_next: CallNext[mcp_types.ListToolsRequest, Sequence[Tool]],
            ) -> Sequence[Tool]:
                nonlocal entered
                entered += 1
                if entered >= 2:
                    both_entered.set()
                else:
                    await asyncio.wait_for(both_entered.wait(), timeout=2.0)
                return await call_next(context)

        mcp = FastMCP("concurrent-catalog", middleware=[cache, BarrierListMiddleware()])
        _register_math_tools(mcp)
        mcp.add_transform(BM25SearchTransform())

        # Call directly on the server so ClientSession's lazy output-schema
        # list_tools() fetch cannot race the barrier or inflate cache stats.
        listed, search_res = await asyncio.gather(
            mcp.list_tools(),
            mcp.call_tool("search_tools", {"query": "add numbers"}),
        )
        assert both_entered.is_set()
        assert {t.name for t in listed} == {"search_tools", "call_tool"}
        assert "add" in _search_result_names(search_res)

        # Subsequent wire list_tools hits cache and still returns synthetic tools.
        listed_again = await mcp.list_tools()
        assert {t.name for t in listed_again} == {"search_tools", "call_tool"}

        list_stats = cache.statistics().list_tools
        assert list_stats is not None
        assert list_stats.put.count == 1
        assert list_stats.get.count == 2
        assert list_stats.get.hit == 1

    @pytest.mark.parametrize("reverse_order", [False, True], ids=["normal", "reverse"])
    async def test_provider_level_catalog_transform(self, reverse_order: bool) -> None:
        cache = ResponseCachingMiddleware()
        provider = LocalProvider()
        _register_math_tools(provider)
        provider.add_transform(BM25SearchTransform())

        mcp = FastMCP("provider-catalog", middleware=[cache])
        mcp.add_provider(provider)

        async with Client(mcp) as client:
            if not reverse_order:
                assert {t.name for t in await client.list_tools()} == {
                    "search_tools",
                    "call_tool",
                }

            found = _search_result_names(
                await client.call_tool("search_tools", {"query": "add numbers"})
            )
            assert "add" in found

            call_res = await client.call_tool(
                "call_tool", {"name": "add", "arguments": {"a": 3, "b": 9}}
            )
            assert call_res.data == 12

            assert {t.name for t in await client.list_tools()} == {
                "search_tools",
                "call_tool",
            }

    async def test_statistics_wire_list_tools_caches_without_search_pollution(
        self,
    ) -> None:
        cache = ResponseCachingMiddleware()
        mcp = FastMCP("stats-check", middleware=[cache])
        _register_math_tools(mcp)
        mcp.add_transform(BM25SearchTransform())

        # Internal catalog reads before any wire list_tools do not touch tools/list cache.
        direct_search = await mcp.call_tool("search_tools", {"query": "add"})
        assert "add" in _search_result_names(direct_search)
        assert cache.statistics().list_tools is None

        async with Client(mcp) as client:
            # First wire list_tools misses and populates cache.
            assert {t.name for t in await client.list_tools()} == {
                "search_tools",
                "call_tool",
            }
            stats_after_first = cache.statistics().list_tools
            assert stats_after_first is not None
            assert stats_after_first.get.count == 1
            assert stats_after_first.get.miss == 1
            assert stats_after_first.get.hit == 0
            assert stats_after_first.put.count == 1

            # Further search_tools / call_tool calls do not pollute tools/list stats.
            await client.call_tool("search_tools", {"query": "multiply"})
            await client.call_tool(
                "call_tool", {"name": "multiply", "arguments": {"x": 3, "y": 4}}
            )
            stats_after_search = cache.statistics().list_tools
            assert stats_after_search is not None
            assert stats_after_search.get.count == 1
            assert stats_after_search.get.hit == 0
            assert stats_after_search.put.count == 1

            # Second wire list_tools hits cache cleanly.
            assert {t.name for t in await client.list_tools()} == {
                "search_tools",
                "call_tool",
            }
            stats_after_second = cache.statistics().list_tools
            assert stats_after_second is not None
            assert stats_after_second.get.count == 2
            assert stats_after_second.get.hit == 1
            assert stats_after_second.put.count == 1

"""Cached lists must follow per-session visibility rules."""

from typing import Any

import pytest
from key_value.aio.stores.memory import MemoryStore

from fastmcp import Context, FastMCP
from fastmcp.client.client import Client
from fastmcp.server.middleware.caching import (
    CallToolSettings,
    ResponseCachingMiddleware,
)
from tests.server.middleware.test_caching import CountingDownstream


class UnavailableStore(MemoryStore):
    """A session state store whose backend can go down."""

    down = False

    async def get(self, *args: Any, **kwargs: Any) -> dict[str, Any] | None:
        if self.down:
            raise ConnectionError("store is down")
        return await super().get(*args, **kwargs)


class TestSessionVisibilityListCaching:
    """A cached list must match the caller's own session visibility rules."""

    LISTS = ("tools", "resources", "prompts")

    @staticmethod
    def _caching() -> ResponseCachingMiddleware:
        # `unlock` and `reset` have side effects, so their calls must not be cached.
        return ResponseCachingMiddleware(
            call_tool_settings=CallToolSettings(enabled=False)
        )

    @staticmethod
    def _add_components(mcp: FastMCP) -> None:
        @mcp.tool(tags={"premium"})
        def premium_tool() -> str:
            return "tool"

        @mcp.resource("data://premium", tags={"premium"})
        def premium_resource() -> str:
            return "resource"

        @mcp.prompt(tags={"premium"})
        def premium_prompt() -> str:
            return "prompt"

        @mcp.tool
        async def unlock(ctx: Context) -> str:
            await ctx.enable_components(tags={"premium"})
            return "unlocked"

        @mcp.tool
        async def reset(ctx: Context) -> str:
            await ctx.reset_visibility()
            return "reset"

        mcp.disable(tags={"premium"})

    @pytest.fixture(params=["direct", "mounted", "nested"])
    def server(self, request: pytest.FixtureRequest) -> FastMCP:
        """A caching server whose session rules live on it or on a mounted child."""
        mcp = FastMCP("components")
        self._add_components(mcp)
        if request.param != "direct":
            for _ in range(1 if request.param == "mounted" else 2):
                parent = FastMCP("parent")
                parent.mount(mcp)
                mcp = parent
        mcp.add_middleware(self._caching())
        return mcp

    async def _premium(self, client: Client) -> list[bool]:
        """Whether the premium tool, resource and prompt are listed."""
        return [
            any("premium" in item.name for item in await getattr(client, f"list_{k}")())
            for k in self.LISTS
        ]

    async def test_rule_changes_apply_to_cached_lists(self, server: FastMCP):
        async with Client(server) as client:
            assert await self._premium(client) == [False, False, False]
            await client.call_tool("unlock", {})
            assert await self._premium(client) == [True, True, True]
            await client.call_tool("reset", {})
            assert await self._premium(client) == [False, False, False]

    async def test_lists_are_not_shared_across_sessions(self, server: FastMCP):
        # Only handshake-era connections have a session to tell clients apart.
        async with (
            Client(server, mode="legacy") as unlocked,
            Client(server, mode="legacy") as other,
        ):
            await unlocked.call_tool("unlock", {})
            assert await self._premium(unlocked) == [True, True, True]
            assert await self._premium(other) == [False, False, False]
            assert await self._premium(unlocked) == [True, True, True]

    async def test_sessions_with_the_same_rules_share_cached_lists(self):
        counter = CountingDownstream()
        mcp = FastMCP("test", middleware=[self._caching(), counter])
        self._add_components(mcp)

        for unlock in (False, True):
            counter.list_calls = 0
            for _ in range(2):
                async with Client(mcp, mode="legacy") as client:
                    if unlock:
                        await client.call_tool("unlock", {})
                    assert await self._premium(client) == [unlock] * 3
            assert counter.list_calls == len(self.LISTS)

    async def test_failing_mount_does_not_break_or_poison_lists(self):
        """The parent still lists the rest, and caches nothing built meanwhile."""
        store = UnavailableStore()
        child = FastMCP("child", session_state_store=store)
        self._add_components(child)
        child.enable(tags={"premium"})
        parent = FastMCP("parent", middleware=[self._caching()])
        parent.mount(child)

        @parent.tool
        def healthy() -> str:
            return "ok"

        async with Client(parent) as client:
            store.down = True
            assert [tool.name for tool in await client.list_tools()] == ["healthy"]
            assert await self._premium(client) == [False, False, False]
            store.down = False
            assert await self._premium(client) == [True, True, True]

    @pytest.mark.parametrize("nested", [False, True])
    @pytest.mark.parametrize("kind", LISTS)
    async def test_unlock_during_cache_miss_does_not_expose_another_sessions_list(
        self, kind: str, nested: bool
    ):
        import asyncio

        entered = asyncio.Event()
        resume = asyncio.Event()

        class SlowCache(MemoryStore):
            async def get(self, *args: Any, **kwargs: Any) -> dict[str, Any] | None:
                if not entered.is_set():
                    entered.set()
                    await resume.wait()
                return await super().get(*args, **kwargs)

        cache = ResponseCachingMiddleware(
            cache_storage=SlowCache(),
            call_tool_settings=CallToolSettings(enabled=False),
        )
        mcp = FastMCP("test", middleware=[cache])
        if nested:
            child = FastMCP("child", middleware=[self._caching()])
            self._add_components(child)
            mcp.mount(child)
        else:
            self._add_components(mcp)
        async with Client(mcp, mode="legacy") as a, Client(mcp, mode="legacy") as b:
            listing = asyncio.create_task(getattr(a, f"list_{kind}")())
            try:
                await asyncio.wait_for(entered.wait(), 5)
                await asyncio.wait_for(a.call_tool_mcp("unlock", {}), 5)
            finally:
                resume.set()
            assert any("premium" in item.name for item in await listing)
            assert await self._premium(b) == [False] * 3
            assert await self._premium(a) == [True] * 3

"""Cache hint forwarding (`ttl_ms`, `cache_scope`) for proxied resource reads."""

from __future__ import annotations

from fastmcp import Client, FastMCP
from fastmcp.resources import ResourceResult
from fastmcp.server import create_proxy
from fastmcp.server.providers.proxy import ProxyClient, ProxyProvider


async def test_proxy_preserves_static_and_templated_resource_cache_hints():
    """Per-read `ttl_ms` and `cache_scope` from backend resources survive `create_proxy()`."""
    backend = FastMCP("backend")

    @backend.resource("data://static")
    def static_resource() -> ResourceResult:
        return ResourceResult("hello", ttl_ms=60000, cache_scope="public")

    @backend.resource("data://items/{id}")
    def templated_resource(id: str) -> ResourceResult:
        return ResourceResult(f"item-{id}", ttl_ms=30000, cache_scope="public")

    proxy = create_proxy(backend)

    async with Client(proxy, mode="auto") as client:
        static_read = await client.session.read_resource("data://static")
        templated_read = await client.session.read_resource("data://items/42")

    assert static_read.ttl_ms == 60000
    assert static_read.cache_scope == "public"
    assert templated_read.ttl_ms == 30000
    assert templated_read.cache_scope == "public"


async def test_proxy_preserves_backend_server_level_cache_hints():
    """Server-level `cache_ttl`/`cache_scope` on the backend survive proxying."""
    backend = FastMCP("backend", cache_ttl=120, cache_scope="public")

    @backend.resource("data://config")
    def config() -> str:
        return "value"

    @backend.resource("data://items/{id}")
    def item(id: str) -> str:
        return f"item-{id}"

    proxy = create_proxy(backend)

    async with Client(proxy, mode="auto") as client:
        static_read = await client.session.read_resource("data://config")
        templated_read = await client.session.read_resource("data://items/7")

    assert static_read.ttl_ms == 120000
    assert static_read.cache_scope == "public"
    assert templated_read.ttl_ms == 120000
    assert templated_read.cache_scope == "public"


async def test_proxy_respects_backend_ttl_zero_over_proxy_cache_ttl():
    """A modern backend's `ttl_ms=0` / `private` is not widened by the proxy's `cache_ttl`."""
    backend = FastMCP("backend")

    @backend.resource("data://stale")
    def stale_resource() -> ResourceResult:
        return ResourceResult("stale", ttl_ms=0, cache_scope="private")

    @backend.resource("data://items/{id}")
    def stale_template(id: str) -> ResourceResult:
        return ResourceResult(f"stale-{id}", ttl_ms=0, cache_scope="private")

    provider = ProxyProvider(lambda: ProxyClient(backend, mode="auto"))
    proxy = FastMCP("gateway", providers=[provider], cache_ttl=60, cache_scope="public")

    async with Client(proxy, mode="auto") as client:
        static_read = await client.session.read_resource("data://stale")
        templated_read = await client.session.read_resource("data://items/1")

    assert static_read.ttl_ms == 0
    assert static_read.cache_scope == "private"
    assert templated_read.ttl_ms == 0
    assert templated_read.cache_scope == "private"


async def test_proxy_cache_ttl_still_applies_to_legacy_backend():
    """A legacy backend omits cache hints on the wire, so the proxy's own `cache_ttl` applies."""
    backend = FastMCP("legacy-backend")

    @backend.resource("data://legacy")
    def legacy_resource() -> str:
        return "legacy"

    @backend.resource("data://legacy/{id}")
    def legacy_template(id: str) -> str:
        return f"legacy-{id}"

    provider = ProxyProvider(lambda: ProxyClient(backend, mode="legacy"))
    proxy = FastMCP("gateway", providers=[provider], cache_ttl=45, cache_scope="public")

    async with Client(proxy, mode="auto") as client:
        static_read = await client.session.read_resource("data://legacy")
        templated_read = await client.session.read_resource("data://legacy/9")

    assert static_read.ttl_ms == 45000
    assert static_read.cache_scope == "public"
    assert templated_read.ttl_ms == 45000
    assert templated_read.cache_scope == "public"


async def test_mounted_proxy_preserves_resource_cache_hints():
    """Mounting a proxy onto a parent server preserves backend resource cache hints."""
    backend = FastMCP("backend")

    @backend.resource("data://static")
    def static_resource() -> ResourceResult:
        return ResourceResult("hello", ttl_ms=60000, cache_scope="public")

    @backend.resource("data://items/{id}")
    def templated_resource(id: str) -> ResourceResult:
        return ResourceResult(f"item-{id}", ttl_ms=30000, cache_scope="private")

    parent = FastMCP("parent")
    parent.mount(create_proxy(backend), namespace="ns")

    async with Client(parent, mode="auto") as client:
        static_read = await client.session.read_resource("data://ns/static")
        templated_read = await client.session.read_resource("data://ns/items/42")

    assert static_read.ttl_ms == 60000
    assert static_read.cache_scope == "public"
    assert templated_read.ttl_ms == 30000
    assert templated_read.cache_scope == "private"

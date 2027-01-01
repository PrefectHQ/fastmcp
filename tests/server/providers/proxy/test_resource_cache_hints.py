from fastmcp import Client, FastMCP
from fastmcp.resources import ResourceResult
from fastmcp.server import create_proxy
from fastmcp.server.providers.proxy import ProxyClient, ProxyProvider


async def test_proxy_forwards_resource_and_template_cache_hints():
    backend = FastMCP("backend")

    @backend.resource("data://static")
    def static_resource() -> ResourceResult:
        return ResourceResult("hello", ttl_ms=60_000, cache_scope="public")

    @backend.resource("data://items/{item_id}")
    def templated_resource(item_id: str) -> ResourceResult:
        return ResourceResult(f"item-{item_id}", ttl_ms=30_000, cache_scope="public")

    proxy = create_proxy(backend)

    async with Client(proxy, mode="auto") as client:
        static_read = await client.session.read_resource("data://static")
        templated_read = await client.session.read_resource("data://items/1")

    assert static_read.ttl_ms == 60_000
    assert static_read.cache_scope == "public"
    assert templated_read.ttl_ms == 30_000
    assert templated_read.cache_scope == "public"


async def test_proxy_preserves_explicit_zero_ttl_over_proxy_default():
    backend = FastMCP("backend", cache_ttl=30)

    @backend.resource("data://live")
    def live_resource() -> ResourceResult:
        return ResourceResult("fresh", ttl_ms=0, cache_scope="private")

    @backend.resource("data://live/{item_id}")
    def live_template(item_id: str) -> ResourceResult:
        return ResourceResult(f"fresh-{item_id}", ttl_ms=0, cache_scope="private")

    proxy = FastMCP(
        "proxy",
        providers=[ProxyProvider(lambda: ProxyClient(backend, mode="auto"))],
        cache_ttl=120,
        cache_scope="public",
    )

    async with Client(proxy, mode="auto") as client:
        static_read = await client.session.read_resource("data://live")
        templated_read = await client.session.read_resource("data://live/1")

    assert static_read.ttl_ms == 0
    assert static_read.cache_scope == "private"
    assert templated_read.ttl_ms == 0
    assert templated_read.cache_scope == "private"


async def test_proxy_applies_own_cache_hint_for_legacy_backend():
    backend = FastMCP("backend")

    @backend.resource("data://legacy")
    def legacy_resource() -> ResourceResult:
        return ResourceResult("hello")

    @backend.resource("data://legacy/{item_id}")
    def legacy_template(item_id: str) -> ResourceResult:
        return ResourceResult(f"hello-{item_id}")

    proxy = FastMCP(
        "proxy",
        providers=[ProxyProvider(lambda: ProxyClient(backend, mode="legacy"))],
        cache_ttl=15,
        cache_scope="public",
    )

    async with Client(proxy, mode="auto") as client:
        static_read = await client.session.read_resource("data://legacy")
        templated_read = await client.session.read_resource("data://legacy/1")

    assert static_read.ttl_ms == 15_000
    assert static_read.cache_scope == "public"
    assert templated_read.ttl_ms == 15_000
    assert templated_read.cache_scope == "public"

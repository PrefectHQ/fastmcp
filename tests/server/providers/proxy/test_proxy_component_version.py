"""Regression tests: proxy components preserve backend ``version`` metadata.

The proxy reads ``tags`` out of the ``fastmcp`` namespace on the wire but
historically dropped ``version``, so versioned backend components arrived at
the proxy as unversioned. ``VersionFilter`` then treated them as unversioned,
which silently hid them (with ``include_unversioned=False``) or refused to
exclude them.
"""

from __future__ import annotations

from typing import Any

import mcp_types
import pytest

from fastmcp import Client, FastMCP
from fastmcp.client.transports import FastMCPTransport
from fastmcp.exceptions import NotFoundError
from fastmcp.server.context import Context
from fastmcp.server.providers.proxy import (
    ClientFactoryT,
    ProxyClient,
    ProxyPrompt,
    ProxyProvider,
    ProxyResource,
    ProxyTemplate,
    ProxyTool,
)
from fastmcp.server.transforms import VersionFilter
from fastmcp.utilities.versions import VersionSpec


def _wire_meta(version: str, tags: list[str] | None = None) -> dict[str, Any]:
    return {"fastmcp": {"tags": tags or [], "version": version}}


def _client_factory(backend: FastMCP | None = None) -> ClientFactoryT:
    server = backend or FastMCP("unused-backend")
    return lambda: ProxyClient(FastMCPTransport(server))


class TestProxyComponentFactories:
    """Each factory copies ``version`` off the raw component's wire meta."""

    def test_tool_factory_preserves_version(self):
        tool = ProxyTool.from_mcp_tool(
            _client_factory(),
            mcp_types.Tool(
                name="calc",
                input_schema={"type": "object"},
                meta=_wire_meta("2.0", ["math"]),
            ),
        )

        assert tool.version == "2.0"
        assert tool.tags == {"math"}

    def test_resource_factory_preserves_version(self):
        resource = ProxyResource.from_mcp_resource(
            _client_factory(),
            mcp_types.Resource(
                name="data",
                uri="resource://data",
                meta=_wire_meta("2.0", ["data"]),
            ),
        )

        assert resource.version == "2.0"
        assert resource.tags == {"data"}

    def test_template_factory_preserves_version(self):
        template = ProxyTemplate.from_mcp_template(
            _client_factory(),
            mcp_types.ResourceTemplate(
                name="item",
                uri_template="resource://items/{item_id}",
                meta=_wire_meta("3.0", ["items"]),
            ),
        )

        assert template.version == "3.0"
        assert template.tags == {"items"}

    def test_prompt_factory_preserves_version(self):
        prompt = ProxyPrompt.from_mcp_prompt(
            _client_factory(),
            mcp_types.Prompt(
                name="greet",
                meta=_wire_meta("4.0", ["chat"]),
            ),
        )

        assert prompt.version == "4.0"
        assert prompt.tags == {"chat"}

    def test_factories_leave_unversioned_components_unversioned(self):
        meta = {"fastmcp": {"tags": ["plain"]}}

        tool = ProxyTool.from_mcp_tool(
            _client_factory(),
            mcp_types.Tool(name="plain", input_schema={"type": "object"}, meta=meta),
        )
        resource = ProxyResource.from_mcp_resource(
            _client_factory(),
            mcp_types.Resource(name="plain", uri="resource://plain", meta=meta),
        )
        template = ProxyTemplate.from_mcp_template(
            _client_factory(),
            mcp_types.ResourceTemplate(
                name="plain", uri_template="resource://plain/{id}", meta=meta
            ),
        )
        prompt = ProxyPrompt.from_mcp_prompt(
            _client_factory(), mcp_types.Prompt(name="plain", meta=meta)
        )

        assert tool.version is None
        assert resource.version is None
        assert template.version is None
        assert prompt.version is None


class TestProxyTemplateCreateResource:
    """Resources created from a proxied template inherit its version."""

    async def test_create_resource_propagates_version(self):
        backend = FastMCP("backend")

        @backend.resource("resource://items/{item_id}", version="3.0")
        def item(item_id: str) -> str:
            return f"item-{item_id}"

        template = ProxyTemplate.from_mcp_template(
            _client_factory(backend),
            mcp_types.ResourceTemplate(
                name="item",
                uri_template="resource://items/{item_id}",
                meta=_wire_meta("3.0"),
            ),
        )

        resource = await template.create_resource(
            "resource://items/42", {"item_id": "42"}, context=Context(fastmcp=backend)
        )

        assert resource.version == "3.0"
        assert str(resource.uri) == "resource://items/42"

    async def test_create_resource_guard_ask_propagates_version(self, monkeypatch):
        backend = FastMCP("backend")

        @backend.resource("resource://items/{item_id}", version="3.0")
        def item(item_id: str) -> str:
            return f"item-{item_id}"

        async def _input_required(*args: Any, **kwargs: Any):
            return mcp_types.InputRequiredResult(request_state="opaque")

        monkeypatch.setattr(
            "fastmcp.server.providers.proxy._relay_read_resource", _input_required
        )

        template = ProxyTemplate.from_mcp_template(
            _client_factory(backend),
            mcp_types.ResourceTemplate(
                name="item",
                uri_template="resource://items/{item_id}",
                meta=_wire_meta("3.0"),
            ),
        )

        resource = await template.create_resource(
            "resource://items/42", {"item_id": "42"}, context=Context(fastmcp=backend)
        )

        assert resource.version == "3.0"


def _versioned_backend() -> FastMCP:
    backend = FastMCP("backend")

    @backend.tool(name="calc", version="2.0")
    def calc() -> str:
        return "v2"

    @backend.resource("resource://static", version="2.0")
    def static_resource() -> str:
        return "static-v2"

    @backend.resource("resource://items/{item_id}", version="3.0")
    def item(item_id: str) -> str:
        return f"item-{item_id}"

    @backend.prompt(name="greet", version="4.0")
    def greet() -> str:
        return "hello"

    return backend


def _proxy_with_filter(*, version_filter: VersionFilter) -> FastMCP:
    proxy = FastMCP("proxy")
    proxy.add_provider(ProxyProvider(_client_factory(_versioned_backend())))
    proxy.add_transform(version_filter)
    return proxy


class TestVersionFilterOverProxy:
    """End-to-end: VersionFilter sees the proxied components' versions."""

    async def test_filter_lists_and_calls_proxied_tool(self):
        proxy = _proxy_with_filter(
            version_filter=VersionFilter(version_gte="2.0", include_unversioned=False)
        )

        tools = await proxy.list_tools()
        assert [(tool.name, tool.version) for tool in tools] == [("calc", "2.0")]

        result = await proxy.call_tool("calc")
        content = result.content[0]
        assert isinstance(content, mcp_types.TextContent)
        assert content.text == "v2"

    async def test_filter_excluding_version_hides_proxied_tool(self):
        proxy = _proxy_with_filter(
            version_filter=VersionFilter(version_gte="3.0", include_unversioned=False)
        )

        assert await proxy.list_tools() == []

        with pytest.raises(NotFoundError, match="Unknown tool"):
            await proxy.call_tool("calc")

    async def test_version_lt_excludes_proxied_tool_with_default_unversioned(self):
        # The default include_unversioned=True only rescues components that
        # really are unversioned; a proxied v2 tool must still be excluded.
        proxy = _proxy_with_filter(version_filter=VersionFilter(version_lt="1.0"))

        assert await proxy.list_tools() == []

    async def test_filter_lists_and_reads_proxied_resources_templates_prompts(self):
        proxy = _proxy_with_filter(
            version_filter=VersionFilter(version_gte="2.0", include_unversioned=False)
        )

        resources = await proxy.list_resources()
        assert [(str(r.uri), r.version) for r in resources] == [
            ("resource://static", "2.0")
        ]

        templates = await proxy.list_resource_templates()
        assert [(t.uri_template, t.version) for t in templates] == [
            ("resource://items/{item_id}", "3.0")
        ]

        prompts = await proxy.list_prompts()
        assert [(p.name, p.version) for p in prompts] == [("greet", "4.0")]

        resource = await proxy.read_resource("resource://static")
        assert resource.contents[0].content == "static-v2"

        templated = await proxy.read_resource("resource://items/42")
        assert templated.contents[0].content == "item-42"

        rendered = await proxy.render_prompt("greet")
        message_content = rendered.messages[0].content
        assert isinstance(message_content, mcp_types.TextContent)
        assert message_content.text == "hello"

    async def test_filter_excluding_version_hides_proxied_resources_and_prompts(self):
        proxy = _proxy_with_filter(version_filter=VersionFilter(version_lt="1.0"))

        assert await proxy.list_resources() == []
        assert await proxy.list_resource_templates() == []
        assert await proxy.list_prompts() == []

        with pytest.raises(NotFoundError):
            await proxy.read_resource("resource://static")
        with pytest.raises(NotFoundError):
            await proxy.render_prompt("greet")


def _schema_backend() -> FastMCP:
    """Same tool, different input/output schemas per version."""
    backend = FastMCP("backend")

    @backend.tool(name="greet", version="1.0")
    def greet_v1(name: str) -> int:
        return len(name)

    @backend.tool(name="greet", version="2.0")
    def greet_v2(count: int) -> str:
        return "x" * count

    return backend


class TestFilteredProxySchema:
    """A proxy only sees the highest version's schema on the wire.

    Exposing the collapsed entry under an older version's identity would
    advertise arguments that version does not accept, so an older-only filter
    must hide the component instead.
    """

    async def test_older_only_filter_does_not_replay_highest_schema(self):
        proxy = FastMCP("proxy")
        proxy.add_provider(ProxyProvider(_client_factory(_schema_backend())))
        proxy.add_transform(VersionFilter(version_lt="1.5", include_unversioned=False))

        assert await proxy.list_tools() == []
        with pytest.raises(NotFoundError, match="Unknown tool"):
            await proxy.call_tool("greet")

        async with Client(proxy) as client:
            assert await client.list_tools() == []

    async def test_highest_version_filter_exposes_its_own_schema(self):
        proxy = FastMCP("proxy")
        proxy.add_provider(ProxyProvider(_client_factory(_schema_backend())))
        proxy.add_transform(VersionFilter(version_gte="2.0", include_unversioned=False))

        tools = await proxy.list_tools()
        assert [(t.name, t.version) for t in tools] == [("greet", "2.0")]
        assert tools[0].parameters["required"] == ["count"]

        result = await proxy.call_tool("greet", {"count": 2})
        content = result.content[0]
        assert isinstance(content, mcp_types.TextContent)
        assert content.text == "xx"

    async def test_explicit_older_version_routes_through_proxy(self):
        backend = FastMCP("backend")

        @backend.tool(name="pick", version="1.0")
        def pick_v1() -> str:
            return "one"

        @backend.tool(name="pick", version="2.0")
        def pick_v2() -> str:
            return "two"

        proxy = _proxy_of(backend)
        tools = await proxy.list_tools()
        assert [(t.name, t.version) for t in tools] == [("pick", "2.0")]
        assert tools[0].meta is not None
        assert tools[0].meta["fastmcp"]["versions"] == ["2.0", "1.0"]

        async with Client(proxy) as client:
            result = await client.call_tool("pick", {}, version="1.0")
        content = result.content[0]
        assert isinstance(content, mcp_types.TextContent)
        assert content.text == "one"

    async def test_in_process_older_version_call_pins_backend_version(self):
        backend = FastMCP("backend")

        @backend.tool(name="pick", version="1.0")
        def pick_v1() -> str:
            return "one"

        @backend.tool(name="pick", version="2.0")
        def pick_v2() -> str:
            return "two"

        proxy = _proxy_of(backend)
        result = await proxy.call_tool("pick", version=VersionSpec(eq="1.0"))
        content = result.content[0]
        assert isinstance(content, mcp_types.TextContent)
        assert content.text == "one"


def _proxy_of(upstream: FastMCP, *, name: str = "proxy") -> FastMCP:
    proxy = FastMCP(name)
    proxy.add_provider(ProxyProvider(_client_factory(upstream)))
    return proxy


class TestUnversionedComponentsUnchanged:
    async def test_unversioned_components_stay_unversioned_through_chain(self):
        backend = FastMCP("backend")

        @backend.tool(name="plain")
        def plain_tool() -> str:
            return "plain"

        @backend.resource("resource://plain")
        def plain_resource() -> str:
            return "plain-resource"

        @backend.resource("resource://plain/{id}")
        def plain_template(id: str) -> str:
            return f"plain-template-{id}"

        @backend.prompt(name="plain")
        def plain_prompt() -> str:
            return "plain-prompt"

        proxy = _proxy_of(backend)
        chained = _proxy_of(proxy, name="chained")

        for server in (proxy, chained):
            tools = await server.list_tools()
            assert [(t.name, t.version) for t in tools] == [("plain", None)]

            resources = await server.list_resources()
            assert [(str(r.uri), r.version) for r in resources] == [
                ("resource://plain", None)
            ]

            templates = await server.list_resource_templates()
            assert [(t.uri_template, t.version) for t in templates] == [
                ("resource://plain/{id}", None)
            ]

            prompts = await server.list_prompts()
            assert [(p.name, p.version) for p in prompts] == [("plain", None)]

            async with Client(server) as client:
                wire_tools = await client.list_tools()
                fastmcp_meta = (wire_tools[0].meta or {}).get("fastmcp", {})
                assert "version" not in fastmcp_meta
                assert "versions" not in fastmcp_meta

                assert (await client.call_tool("plain")).data == "plain"
                read = await client.read_resource("resource://plain")
                assert read[0].text == "plain-resource"
                templated = await client.read_resource("resource://plain/9")
                assert templated[0].text == "plain-template-9"
                prompt = await client.get_prompt("plain")
                assert prompt.messages[0].content.text == "plain-prompt"

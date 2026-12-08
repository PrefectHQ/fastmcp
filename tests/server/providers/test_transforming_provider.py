"""Tests for Namespace and ToolTransform."""

import mcp_types
import pytest

from fastmcp import FastMCP
from fastmcp.client import Client
from fastmcp.prompts import Message, PromptResult
from fastmcp.server import create_proxy
from fastmcp.server.providers import FastMCPProvider
from fastmcp.server.transforms import Namespace, ToolTransform
from fastmcp.tools.base import RawStructuredToolResult, ToolResult
from fastmcp.tools.tool_transform import ToolTransformConfig


class TestNamespaceTransform:
    """Test Namespace transform transformations."""

    async def test_namespace_prefixes_tool_names(self):
        """Test that namespace is applied as prefix to tool names."""
        server = FastMCP("Test")

        @server.tool
        def my_tool() -> str:
            return "result"

        provider = FastMCPProvider(server)
        layer = Namespace("ns")

        # Get tools and pass directly to transform
        tools = await provider.list_tools()
        transformed_tools = await layer.list_tools(tools)

        assert len(transformed_tools) == 1
        assert transformed_tools[0].name == "ns_my_tool"

    async def test_namespace_prefixes_prompt_names(self):
        """Test that namespace is applied as prefix to prompt names."""
        server = FastMCP("Test")

        @server.prompt
        def my_prompt() -> str:
            return "prompt content"

        provider = FastMCPProvider(server)
        layer = Namespace("ns")

        prompts = await provider.list_prompts()
        transformed_prompts = await layer.list_prompts(prompts)

        assert len(transformed_prompts) == 1
        assert transformed_prompts[0].name == "ns_my_prompt"

    async def test_namespace_prefixes_resource_uris(self):
        """Test that namespace is inserted into resource URIs."""
        server = FastMCP("Test")

        @server.resource("resource://data")
        def my_resource() -> str:
            return "content"

        provider = FastMCPProvider(server)
        layer = Namespace("ns")

        resources = await provider.list_resources()
        transformed_resources = await layer.list_resources(resources)

        assert len(transformed_resources) == 1
        assert str(transformed_resources[0].uri) == "resource://ns/data"

    async def test_namespace_prefixes_template_uris(self):
        """Test that namespace is inserted into resource template URIs."""
        server = FastMCP("Test")

        @server.resource("resource://{name}/data")
        def my_template(name: str) -> str:
            return f"content for {name}"

        provider = FastMCPProvider(server)
        layer = Namespace("ns")

        templates = await provider.list_resource_templates()
        transformed_templates = await layer.list_resource_templates(templates)

        assert len(transformed_templates) == 1
        assert transformed_templates[0].uri_template == "resource://ns/{name}/data"

    async def test_namespace_rewrites_resource_links_in_tool_results(self):
        """Resource links returned by namespaced tools use the public URI."""
        upstream = FastMCP("Upstream")

        @upstream.resource("resource://data")
        def data() -> str:
            return "resource"

        @upstream.tool
        def get_link() -> ToolResult:
            return ToolResult(
                content=[
                    mcp_types.TextContent(type="text", text="resource"),
                    mcp_types.ResourceLink(
                        name="data",
                        uri="resource://data",
                        mime_type="text/plain",
                    ),
                ],
                structured_content={"source": "upstream"},
                meta={"request_id": "123"},
                is_error=True,
            )

        proxy = create_proxy(upstream)
        proxy.add_transform(Namespace("ns"))

        result = await proxy.call_tool("ns_get_link")
        resources = await proxy.list_resources()

        assert str(resources[0].uri) == "resource://ns/data"
        assert result.content[0] == mcp_types.TextContent(type="text", text="resource")
        resource_link = result.content[1]
        assert resource_link == mcp_types.ResourceLink(
            name="data",
            uri="resource://ns/data",
            mime_type="text/plain",
        )
        assert isinstance(resource_link, mcp_types.ResourceLink)
        assert isinstance(resource_link.uri, str)
        assert result.structured_content == {"source": "upstream"}
        assert result.meta == {"request_id": "123"}
        assert result.is_error

    async def test_namespace_rewrites_resource_links_in_prompt_results(self):
        """Resource links returned by namespaced prompts use the public URI."""
        upstream = FastMCP("Upstream")

        @upstream.resource("resource://data")
        def data() -> str:
            return "resource"

        @upstream.prompt
        def get_link() -> PromptResult:
            return PromptResult(
                [
                    Message("Read this:"),
                    Message(
                        mcp_types.ResourceLink(
                            name="data", uri="resource://data", mime_type="text/plain"
                        ),
                        role="assistant",
                    ),
                ],
                description="links",
                meta={"request_id": "123"},
            )

        main = FastMCP("Main")
        main.mount(upstream, namespace="ns")

        async with Client(main) as client:
            result = await client.get_prompt("ns_get_link")
            link = result.messages[1].content
            assert isinstance(link, mcp_types.ResourceLink)
            assert link == mcp_types.ResourceLink(
                name="data", uri="resource://ns/data", mime_type="text/plain"
            )
            assert result.messages[0].content == mcp_types.TextContent(
                type="text", text="Read this:"
            )
            assert result.messages[1].role == "assistant"
            assert result.description == "links"
            contents = await client.read_resource(link.uri)
            assert contents[0].text == "resource"

    def test_namespace_prompt_result_without_links_is_unchanged(self):
        """A prompt result with no resource links is returned as is."""
        result = PromptResult("hello")

        assert Namespace("ns")._transform_prompt_result(result) is result

    def test_namespace_resource_link_rewrite_keeps_raw_structured_result(self):
        """A proxied non-object structured result keeps its type and value."""
        result = RawStructuredToolResult(
            content=[mcp_types.ResourceLink(name="data", uri="resource://data")],
            structured_content=["a", "b"],
        )

        transformed = Namespace("ns")._transform_tool_result(result)

        assert isinstance(transformed, RawStructuredToolResult)
        assert transformed.structured_content == ["a", "b"]
        assert transformed.content == [
            mcp_types.ResourceLink(name="data", uri="resource://ns/data")
        ]


class TestToolTransformRenames:
    """Test ToolTransform renaming functionality."""

    async def test_tool_rename(self):
        """Test tool renaming with ToolTransform."""
        server = FastMCP("Test")

        @server.tool
        def verbose_tool_name() -> str:
            return "result"

        provider = FastMCPProvider(server)
        layer = ToolTransform({"verbose_tool_name": ToolTransformConfig(name="short")})

        tools = await provider.list_tools()
        transformed_tools = await layer.list_tools(tools)

        assert len(transformed_tools) == 1
        assert transformed_tools[0].name == "short"

    async def test_renamed_tool_is_callable_via_mount(self):
        """Test that renamed tools can be called by new name via mount."""
        sub = FastMCP("Sub")

        @sub.tool
        def original() -> str:
            return "success"

        main = FastMCP("Main")
        # Add provider with transform layer
        provider = FastMCPProvider(sub)
        provider.add_transform(
            ToolTransform({"original": ToolTransformConfig(name="renamed")})
        )
        main.add_provider(provider)

        async with Client(main) as client:
            result = await client.call_tool("renamed", {})
            assert result.data == "success"

    def test_duplicate_rename_targets_raises_error(self):
        """Test that duplicate target names in ToolTransform raises ValueError."""
        with pytest.raises(ValueError, match="duplicate target name"):
            ToolTransform(
                {
                    "tool_a": ToolTransformConfig(name="same"),
                    "tool_b": ToolTransformConfig(name="same"),
                }
            )


class TestTransformReverseLookup:
    """Test reverse lookups for routing."""

    async def test_namespace_get_tool(self):
        """Test that tools can be looked up by transformed name."""
        server = FastMCP("Test")

        @server.tool
        def my_tool() -> str:
            return "result"

        provider = FastMCPProvider(server)
        layer = Namespace("ns")

        # Create call_next that delegates to provider
        async def get_tool(name: str, version=None):
            return await provider._get_tool(name, version)

        tool = await layer.get_tool("ns_my_tool", get_tool)

        assert tool is not None
        assert tool.name == "ns_my_tool"

    async def test_transform_layer_get_tool(self):
        """Test that renamed tools can be looked up by new name."""
        server = FastMCP("Test")

        @server.tool
        def original() -> str:
            return "result"

        provider = FastMCPProvider(server)
        layer = ToolTransform({"original": ToolTransformConfig(name="renamed")})

        async def get_tool(name: str, version=None):
            return await provider._get_tool(name, version)

        tool = await layer.get_tool("renamed", get_tool)

        assert tool is not None
        assert tool.name == "renamed"

    async def test_namespace_get_resource(self):
        """Test that resources can be looked up by transformed URI."""
        server = FastMCP("Test")

        @server.resource("resource://data")
        def my_resource() -> str:
            return "content"

        provider = FastMCPProvider(server)
        layer = Namespace("ns")

        async def get_resource(uri: str, version=None):
            return await provider._get_resource(uri, version)

        resource = await layer.get_resource("resource://ns/data", get_resource)

        assert resource is not None
        assert str(resource.uri) == "resource://ns/data"

    async def test_namespace_get_resource_with_hostless_uri(self):
        """A URI with no protocol://path is listed unprefixed, so it must resolve as-is."""
        server = FastMCP("Test")

        @server.resource("urn:example:config")
        def my_resource() -> str:
            return "content"

        provider = FastMCPProvider(server)
        layer = Namespace("ns")

        resources = await layer.list_resources(await provider.list_resources())
        assert str(resources[0].uri) == "urn:example:config"

        async def get_resource(uri: str, version=None):
            return await provider._get_resource(uri, version)

        resource = await layer.get_resource("urn:example:config", get_resource)

        assert resource is not None
        assert str(resource.uri) == "urn:example:config"

    async def test_namespace_get_resource_template_with_hostless_uri(self):
        """Same for templates, which share the URI reversal."""
        server = FastMCP("Test")

        @server.resource("urn:example:item/{item_id}")
        def my_template(item_id: str) -> str:
            return f"item {item_id}"

        provider = FastMCPProvider(server)
        layer = Namespace("ns")

        templates = await layer.list_resource_templates(
            await provider.list_resource_templates()
        )
        assert templates[0].uri_template == "urn:example:item/{item_id}"

        async def get_template(uri: str, version=None):
            return await provider._get_resource_template(uri, version)

        template = await layer.get_resource_template(
            "urn:example:item/{item_id}", get_template
        )

        assert template is not None
        assert template.uri_template == "urn:example:item/{item_id}"

    async def test_nonmatching_namespace_returns_none(self):
        """Test that lookups with wrong namespace return None."""
        server = FastMCP("Test")

        @server.tool
        def my_tool() -> str:
            return "result"

        provider = FastMCPProvider(server)
        layer = Namespace("ns")

        async def get_tool(name: str, version=None):
            return await provider._get_tool(name, version)

        # Wrong namespace prefix
        assert await layer.get_tool("wrong_my_tool", get_tool) is None
        # No prefix at all
        assert await layer.get_tool("my_tool", get_tool) is None


class TestTransformStacking:
    """Test stacking multiple transforms via provider add_transform."""

    async def test_stacked_namespaces_compose(self):
        """Test that stacked namespaces are applied in order."""
        server = FastMCP("Test")

        @server.tool
        def my_tool() -> str:
            return "result"

        provider = FastMCPProvider(server)
        inner_layer = Namespace("inner")
        outer_layer = Namespace("outer")

        # Apply transforms sequentially: base -> inner -> outer
        tools = await provider.list_tools()
        tools = await inner_layer.list_tools(tools)
        tools = await outer_layer.list_tools(tools)

        assert len(tools) == 1
        assert tools[0].name == "outer_inner_my_tool"

    async def test_stacked_transforms_are_callable(self):
        """Test that stacked transforms still allow tool calls."""
        sub = FastMCP("Sub")

        @sub.tool
        def my_tool() -> mcp_types.ResourceLink:
            return mcp_types.ResourceLink(name="data", uri="resource://data")

        main = FastMCP("Main")
        provider = FastMCPProvider(sub)
        # Add namespace layer then rename layer
        provider.add_transform(Namespace("ns"))
        provider.add_transform(
            ToolTransform({"ns_my_tool": ToolTransformConfig(name="short")})
        )
        main.add_provider(provider)

        async with Client(main) as client:
            result = await client.call_tool("short", {})
            assert result.content[0] == mcp_types.ResourceLink(
                name="data", uri="resource://ns/data"
            )


class TestNoTransformation:
    """Test behavior when no transformations are applied."""

    async def test_transform_passthrough(self):
        """Test that base Transform passes through unchanged."""
        from fastmcp.server.transforms import Transform

        server = FastMCP("Test")

        @server.tool
        def my_tool() -> str:
            return "result"

        provider = FastMCPProvider(server)
        transform = Transform()

        tools = await provider.list_tools()
        transformed_tools = await transform.list_tools(tools)

        assert len(transformed_tools) == 1
        assert transformed_tools[0].name == "my_tool"

    async def test_empty_transform_layer_passthrough(self):
        """Test that empty ToolTransform has no effect."""
        server = FastMCP("Test")

        @server.tool
        def my_tool() -> str:
            return "result"

        provider = FastMCPProvider(server)
        layer = ToolTransform({})

        tools = await provider.list_tools()
        transformed_tools = await layer.list_tools(tools)

        assert len(transformed_tools) == 1
        assert transformed_tools[0].name == "my_tool"


class TestNamespaceToolUiResourceUri:
    """Tests for rewriting tool _meta.ui.resourceUri behind Namespace transforms."""

    async def test_mounted_tool_ui_resource_uri_is_readable(self):
        from fastmcp.apps import AppConfig

        weather = FastMCP("weather")

        @weather.resource("ui://weather/view.html")
        def view() -> str:
            return "<html>forecast</html>"

        @weather.tool(app=AppConfig(resource_uri="ui://weather/view.html"))
        def forecast() -> str:
            return "sunny"

        main_server = FastMCP("main")
        main_server.mount(weather, namespace="wx")

        async with Client(main_server) as client:
            tools = await client.list_tools()
            assert len(tools) == 1
            assert tools[0].meta is not None
            uri = tools[0].meta["ui"]["resourceUri"]
            assert uri == "ui://wx/weather/view.html"

            contents = await client.read_resource(uri)
            assert isinstance(contents[0], mcp_types.TextResourceContents)
            assert contents[0].text == "<html>forecast</html>"

        # Verify get_tool also projects resourceUri without mutating the child tool
        namespaced_tool = await main_server.get_tool("wx_forecast")
        assert namespaced_tool is not None
        assert namespaced_tool.meta is not None
        assert namespaced_tool.meta["ui"]["resourceUri"] == "ui://wx/weather/view.html"

        original_tool = await weather.get_tool("forecast")
        assert original_tool is not None
        assert original_tool.meta is not None
        assert original_tool.meta["ui"]["resourceUri"] == "ui://weather/view.html"

    async def test_nested_mount_tool_ui_resource_uri(self):
        from fastmcp.apps import AppConfig

        weather = FastMCP("weather")

        @weather.resource("ui://weather/view.html")
        def view() -> str:
            return "<html>nested</html>"

        @weather.tool(app=AppConfig(resource_uri="ui://weather/view.html"))
        def forecast() -> str:
            return "sunny"

        mid = FastMCP("mid")
        mid.mount(weather, namespace="wx")

        root = FastMCP("root")
        root.mount(mid, namespace="outer")

        async with Client(root) as client:
            tools = await client.list_tools()
            assert tools[0].meta is not None
            uri = tools[0].meta["ui"]["resourceUri"]
            assert uri == "ui://outer/wx/weather/view.html"

            contents = await client.read_resource(uri)
            assert isinstance(contents[0], mcp_types.TextResourceContents)
            assert contents[0].text == "<html>nested</html>"

    async def test_proxied_mount_tool_ui_resource_uri(self):
        from fastmcp.apps import AppConfig

        weather = FastMCP("weather")

        @weather.resource("ui://weather/view.html")
        def view() -> str:
            return "<html>proxied</html>"

        @weather.tool(app=AppConfig(resource_uri="ui://weather/view.html"))
        def forecast() -> str:
            return "sunny"

        main_server = FastMCP("main")
        main_server.mount(create_proxy(weather), namespace="wx")

        async with Client(main_server) as client:
            tools = await client.list_tools()
            assert tools[0].meta is not None
            uri = tools[0].meta["ui"]["resourceUri"]
            assert uri == "ui://wx/weather/view.html"

            contents = await client.read_resource(uri)
            assert isinstance(contents[0], mcp_types.TextResourceContents)
            assert contents[0].text == "<html>proxied</html>"

    async def test_prefab_renderer_uris_not_namespaced(self):
        from fastmcp.apps import AppConfig

        weather = FastMCP("weather")

        @weather.tool(app=AppConfig(resource_uri="ui://prefab/renderer.html"))
        def placeholder_app() -> str:
            return "ok"

        @weather.tool(
            app=AppConfig(resource_uri="ui://prefab/renderer/abc123/renderer.html")
        )
        def synthesized_app() -> str:
            return "ok"

        placeholder = await weather.get_tool("placeholder_app")
        synthesized = await weather.get_tool("synthesized_app")
        assert placeholder is not None
        assert synthesized is not None

        transform = Namespace("wx")
        transformed = await transform.list_tools([placeholder, synthesized])
        uris = {t.name: t.meta["ui"]["resourceUri"] for t in transformed if t.meta}
        assert uris["wx_placeholder_app"] == "ui://prefab/renderer.html"
        assert uris["wx_synthesized_app"] == "ui://prefab/renderer/abc123/renderer.html"

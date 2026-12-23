"""End-to-end tests for the on-demand Prefab renderer synthesis.

The whole architecture exists to fix #3735 / PR #3754: a user passing a
``PrefabAppConfig(csp=ResourceCSP(frame_domains=[...]))`` should see
their ``frame_domains`` actually arrive on the renderer resource's CSP,
and CSP should NOT leak into the tool's wire metadata. These tests
exercise the synthesis path directly through the public server API.
"""

from __future__ import annotations

from typing import Any

import pytest
from mcp.shared.exceptions import MCPError
from mcp_types import TextResourceContents

from fastmcp import Client, FastMCP, FastMCPApp
from fastmcp.server.auth import AuthContext
from fastmcp.server.providers.addressing import hash_tool

prefab_ui = pytest.importorskip("prefab_ui")
from fastmcp.apps.config import (  # noqa: E402
    PrefabAppConfig,
    ResourceCSP,
    ResourcePermissions,
)


class TestUserCSPReachesResource:
    """The original bug: user CSP must land on the resource, not vanish."""

    async def test_frame_domains_reach_resource(self):
        mcp = FastMCP("test")

        @mcp.tool(
            app=PrefabAppConfig(
                csp=ResourceCSP(frame_domains=["https://example1234.com"])
            )
        )
        def show_widget() -> str:
            return "widget"

        # Find the synthesized prefab resource for this tool.
        resources = list(await mcp.list_resources())
        renderer = next((r for r in resources if "prefab/renderer" in str(r.uri)), None)
        assert renderer is not None, "no prefab resource was synthesized"
        assert renderer.meta is not None

        csp = renderer.meta["ui"]["csp"]
        assert "https://example1234.com" in csp.get("frameDomains", []), (
            f"frame_domains missing from resource CSP: {csp}"
        )

    async def test_all_four_domain_fields_preserved(self):
        """The old singleton silently dropped frame_domains and
        base_uri_domains; the synthesizer covers all four fields."""
        mcp = FastMCP("test")

        @mcp.tool(
            app=PrefabAppConfig(
                csp=ResourceCSP(
                    connect_domains=["https://api.example.com"],
                    resource_domains=["https://cdn.example.com"],
                    frame_domains=["https://embed.example.com"],
                    base_uri_domains=["https://base.example.com"],
                )
            )
        )
        def widget() -> str:
            return "x"

        resources = list(await mcp.list_resources())
        renderer = next(r for r in resources if "prefab/renderer" in str(r.uri))
        assert renderer.meta is not None
        csp = renderer.meta["ui"]["csp"]

        assert "https://api.example.com" in csp.get("connectDomains", [])
        assert "https://cdn.example.com" in csp.get("resourceDomains", [])
        assert "https://embed.example.com" in csp.get("frameDomains", [])
        assert "https://base.example.com" in csp.get("baseUriDomains", [])


class TestCSPStrippedFromToolMeta:
    """CSP belongs on the resource, not the tool. The wire format that
    clients see for tools must not contain it."""

    async def test_csp_not_in_listed_tool_meta(self):
        mcp = FastMCP("test")

        @mcp.tool(
            app=PrefabAppConfig(csp=ResourceCSP(frame_domains=["https://example.com"]))
        )
        def show_widget() -> str:
            return "widget"

        tools = list(await mcp.list_tools())
        tool = next(t for t in tools if t.name == "show_widget")
        assert tool.meta is not None
        ui = tool.meta["ui"]
        assert "csp" not in ui, f"csp leaked into tool meta: {ui}"
        assert "permissions" not in ui


class TestDisplayMetaReachesResource:
    """``domain`` and ``prefers_border`` are resource-level fields in the MCP
    Apps spec, so like CSP and permissions they move from the tool to the
    renderer resource."""

    async def test_domain_and_prefers_border_reach_resource(self):
        mcp = FastMCP("test")

        @mcp.tool(
            app=PrefabAppConfig(
                domain="https://widget.example.com",
                prefers_border=True,
                permissions=ResourcePermissions(camera={}),
            )
        )
        def show_widget() -> str:
            return "widget"

        resources = list(await mcp.list_resources())
        renderer = next(r for r in resources if "prefab/renderer" in str(r.uri))
        assert renderer.meta is not None
        ui = renderer.meta["ui"]
        assert ui["domain"] == "https://widget.example.com"
        assert ui["prefersBorder"] is True
        assert ui["permissions"] == {"camera": {}}

        tool = next(t for t in await mcp.list_tools() if t.name == "show_widget")
        assert tool.meta is not None
        assert set(tool.meta["ui"]) == {"resourceUri"}

    async def test_prefers_border_false_is_preserved(self):
        mcp = FastMCP("test")

        @mcp.tool(app=PrefabAppConfig(prefers_border=False))
        def show_widget() -> str:
            return "widget"

        renderer = next(
            r for r in await mcp.list_resources() if "prefab/renderer" in str(r.uri)
        )
        assert renderer.meta is not None
        assert renderer.meta["ui"]["prefersBorder"] is False

    async def test_unset_fields_stay_off_resource(self):
        mcp = FastMCP("test")

        @mcp.tool(app=True)
        def show_widget() -> str:
            return "widget"

        renderer = next(
            r for r in await mcp.list_resources() if "prefab/renderer" in str(r.uri)
        )
        assert renderer.meta is not None
        assert "domain" not in renderer.meta["ui"]
        assert "prefersBorder" not in renderer.meta["ui"]

    async def test_read_resource_carries_domain_and_prefers_border(self):
        mcp = FastMCP("test")

        @mcp.tool(
            app=PrefabAppConfig(domain="https://w.example.com", prefers_border=True)
        )
        def show_widget() -> str:
            return "widget"

        async with Client(mcp) as client:
            tools = await client.list_tools()
            uri = next(t for t in tools if t.name == "show_widget").meta["ui"][
                "resourceUri"
            ]
            contents = await client.read_resource(uri)

        meta = contents[0].meta
        assert meta is not None
        assert meta["ui"]["domain"] == "https://w.example.com"
        assert meta["ui"]["prefersBorder"] is True


class TestSharedRendererURIs:
    """Equivalent resource configurations share a renderer URI."""

    async def test_two_tools_share_uri(self):
        mcp = FastMCP("test")

        @mcp.tool(app=True)
        def tool_a() -> str:
            return "a"

        @mcp.tool(app=True)
        def tool_b() -> str:
            return "b"

        tools = list(await mcp.list_tools())
        a = next(t for t in tools if t.name == "tool_a")
        b = next(t for t in tools if t.name == "tool_b")
        assert a.meta is not None
        assert b.meta is not None
        uri_a = a.meta["ui"]["resourceUri"]
        uri_b = b.meta["ui"]["resourceUri"]
        assert uri_a == uri_b
        assert uri_a.startswith("ui://prefab/renderer/")
        assert uri_b.startswith("ui://prefab/renderer/")


class TestFastMCPAppMounts:
    """Tools inside FastMCPApps receive shared renderer resources."""

    async def test_app_tool_synthesizes_renderer(self):
        app = FastMCPApp("dashboard")

        @app.ui()
        def show() -> str:
            return "rendered"

        mcp = FastMCP("Platform")
        mcp.add_provider(app)

        resources = list(await mcp.list_resources())
        prefab = [r for r in resources if "prefab/renderer" in str(r.uri)]
        assert len(prefab) == 1

    async def test_namespaced_mount_still_synthesizes_resource(self):
        app = FastMCPApp("crm")

        @app.ui()
        def contact_form() -> str:
            return "form"

        mcp = FastMCP("Platform")
        mcp.add_provider(app, namespace="customers")

        resources = list(await mcp.list_resources())
        prefab = [r for r in resources if "prefab/renderer" in str(r.uri)]
        assert len(prefab) == 1


class TestReadResource:
    """The synthesized resources are actually fetchable via read_resource."""

    async def test_read_resource_returns_renderer_html(self):
        mcp = FastMCP("test")

        @mcp.tool(app=True)
        def my_tool() -> str:
            return "hi"

        async with Client(mcp) as client:
            tools = await client.list_tools()
            uri = next(t for t in tools if t.name == "my_tool").meta["ui"][
                "resourceUri"
            ]
            contents = await client.read_resource(uri)

        assert len(contents) > 0
        text = contents[0].text if hasattr(contents[0], "text") else ""
        assert "<html" in text.lower() or "<!doctype" in text.lower()

    async def test_renderer_html_is_built_on_read_not_list(
        self, monkeypatch: pytest.MonkeyPatch
    ):
        """Listing must not build the renderer page once per tool (#6038)."""
        calls = 0

        def fake_renderer_html(mode: str | None = None) -> str:
            nonlocal calls
            calls += 1
            return "<!doctype html><html>renderer</html>"

        monkeypatch.setattr("prefab_ui.renderer.get_renderer_html", fake_renderer_html)

        mcp = FastMCP("test")
        for i in range(3):
            mcp.tool(name=f"view_{i}", app=True)(lambda: "view")

        async with Client(mcp) as client:
            resources = await client.list_resources()
            assert len(resources) == 1
            assert calls == 0

            contents = await client.read_resource(resources[0].uri)

        assert calls == 1
        assert isinstance(contents[0], TextResourceContents)
        assert contents[0].text == "<!doctype html><html>renderer</html>"


class TestNonPrefabToolsUntouched:
    async def test_plain_tool_has_no_ui_meta(self):
        mcp = FastMCP("test")

        @mcp.tool
        def greet(name: str) -> str:
            return name

        tools = list(await mcp.list_tools())
        tool = next(t for t in tools if t.name == "greet")
        assert not tool.meta or "ui" not in (tool.meta or {})

    async def test_plain_server_has_no_synthesized_resources(self):
        mcp = FastMCP("test")

        @mcp.tool
        def greet(name: str) -> str:
            return name

        resources = list(await mcp.list_resources())
        assert not any("prefab/renderer" in str(r.uri) for r in resources)


@pytest.mark.parametrize(
    "options",
    [
        {"title": "Sales"},
        {"icon": "data:image/png;base64,AAAA"},
        {"display_modes": ["inline", "fullscreen"]},
    ],
    ids=["title", "icon", "display-modes"],
)
async def test_renderer_options(
    monkeypatch: pytest.MonkeyPatch, options: dict[str, Any]
) -> None:
    rendered_with: list[dict[str, Any]] = []

    def renderer_html(
        mode: str | None = None,
        *,
        title: str | None = None,
        icon: str | None = None,
        display_modes: list[str] | None = None,
    ) -> str:
        rendered_with.append(
            {
                key: value
                for key, value in {
                    "title": title,
                    "icon": icon,
                    "display_modes": display_modes,
                }.items()
                if value is not None
            }
        )
        return "<!doctype html><html>renderer</html>"

    # Exercise FastMCP's renderer boundary with the current dependency lock.
    monkeypatch.setattr("prefab_ui.renderer.get_renderer_html", renderer_html)
    config = PrefabAppConfig(**options)
    mcp = FastMCP("test")

    @mcp.tool(app=config)
    def sales() -> str:
        return "sales"

    @mcp.tool(app=PrefabAppConfig(**options))
    def summary() -> str:
        return "summary"

    @mcp.tool(app=True)
    def other() -> str:
        return "other"

    async with Client(mcp) as client:
        ui = {t.name: (t.meta or {})["ui"] for t in await client.list_tools()}
        uri = ui["sales"]["resourceUri"]
        assert ui["sales"] == ui["summary"] == {"resourceUri": uri}
        assert uri != ui["other"]["resourceUri"]
        assert {str(r.uri) for r in await client.list_resources()} == {
            uri,
            ui["other"]["resourceUri"],
        }
        assert rendered_with == []

        content = (await client.read_resource(uri))[0]
        assert isinstance(content, TextResourceContents)
        assert content.text == "<!doctype html><html>renderer</html>"
        assert rendered_with == [options]


def test_renderer_options_require_updated_prefab(monkeypatch: pytest.MonkeyPatch):
    def old_renderer_html(mode: str | None = None) -> str:
        return "<!doctype html><html>renderer</html>"

    monkeypatch.setattr("prefab_ui.renderer.get_renderer_html", old_renderer_html)
    with pytest.raises(ValueError, match="Upgrade prefab-ui"):
        PrefabAppConfig(title="Sales")


def test_renderer_options_require_builtin_resource() -> None:
    with pytest.raises(ValueError, match="require the built-in Prefab renderer"):
        PrefabAppConfig(resource_uri="ui://my-app/custom.html", title="Sales")


async def test_renderer_options_with_installed_prefab() -> None:
    mcp = FastMCP("test")
    icon = "data:image/svg+xml,%3Csvg%2F%3E"
    config = PrefabAppConfig(
        title="Sales & Returns", icon=icon, display_modes=["inline", "fullscreen"]
    )

    @mcp.tool(app=config)
    def sales() -> str:
        return "sales"

    async with Client(mcp) as client:
        (tool,) = await client.list_tools()
        uri = (tool.meta or {})["ui"]["resourceUri"]
        content = (await client.read_resource(uri))[0]
        assert isinstance(content, TextResourceContents)
        assert "<title>Sales &amp; Returns</title>" in content.text
        assert f'<link rel="icon" href="{icon}">' in content.text
        assert 'name="prefab-display-modes" content="inline,fullscreen"' in content.text


class TestRendererFollowsToolAuthorization:
    """A renderer resource is visible to the callers who may see its tool."""

    @pytest.mark.parametrize("mounted", [False, True])
    async def test_hidden_tool_does_not_expose_its_renderer(self, mounted: bool):
        def deny(ctx: AuthContext) -> bool:
            return False

        mcp = FastMCP("parent")
        owner = FastMCP("child") if mounted else mcp

        @owner.tool(
            app=PrefabAppConfig(
                csp=ResourceCSP(connect_domains=["https://hidden.example"])
            ),
            auth=deny,
        )
        def secret() -> str:
            return "x"

        if mounted:
            mcp.mount(owner)

        uri = f"ui://prefab/tool/{hash_tool('', 'secret')}/renderer.html"
        async with Client(mcp) as client:
            assert await client.list_resources() == []
            with pytest.raises(MCPError, match="not found"):
                await client.read_resource(uri)


async def test_serialized_default_config_keeps_apps_discoverable() -> None:
    mcp = FastMCP("test")

    @mcp.tool(app=PrefabAppConfig().model_dump(by_alias=True))
    def sales() -> str:
        return "sales"

    @mcp.tool(app=True)
    def other() -> str:
        return "other"

    async with Client(mcp) as client:
        tools = await client.list_tools()
        uris = {(tool.meta or {})["ui"]["resourceUri"] for tool in tools}
        assert {str(r.uri) for r in await client.list_resources()} == uris

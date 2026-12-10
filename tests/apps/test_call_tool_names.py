"""Regression tests for `CallTool(fn)` on tools registered under a custom name (#7140)."""

from __future__ import annotations

import copy
from typing import Any

import pytest
from prefab_ui.actions.mcp import CallTool
from prefab_ui.components import Button, Column

from fastmcp import Client, FastMCP
from fastmcp.apps.app import FastMCPApp
from fastmcp.decorators import get_fastmcp_meta
from fastmcp.exceptions import ToolError
from fastmcp.server.providers.addressing import hashed_backend_name
from fastmcp.tools import tool
from fastmcp.tools.base import Tool
from fastmcp.tools.tool_transform import TransformedTool


def _ui_calling(ref: Any) -> Column:
    return Column(children=[Button(label="Go", on_click=CallTool(tool=ref))])


def _tool_refs(payload: Any) -> list[str]:
    """Every tool name the rendered UI would call, in document order."""
    refs: list[str] = []

    def walk(node: Any) -> None:
        if isinstance(node, dict):
            if node.get("action") == "toolCall" and isinstance(node.get("tool"), str):
                refs.append(node["tool"])
            for value in node.values():
                walk(value)
        elif isinstance(node, list):
            for item in node:
                walk(item)

    walk(payload)
    return refs


async def _open_ui_refs(server: FastMCP, ui_name: str) -> list[str]:
    async with Client(server) as client:
        result = await client.call_tool_mcp(ui_name, {})
    return _tool_refs(result.structured_content)


class TestCallToolCustomToolName:
    async def test_positional_name(self):
        app = FastMCPApp("Contacts")

        @app.tool("save_contact")
        def save_impl(name: str) -> str:
            return f"saved {name}"

        @app.ui()
        def form() -> Column:
            return _ui_calling(save_impl)

        server = FastMCP("Platform")
        server.add_provider(app)

        assert await _open_ui_refs(server, "form") == ["save_contact"]
        async with Client(server) as client:
            result = await client.call_tool("save_contact", {"name": "alice"})
        assert result.data == "saved alice"

    async def test_keyword_name(self):
        app = FastMCPApp("Contacts")

        @app.tool(name="save_contact")
        def save_impl(name: str) -> str:
            return f"saved {name}"

        @app.ui()
        def form() -> Column:
            return _ui_calling(save_impl)

        server = FastMCP("Platform")
        server.add_provider(app)

        assert await _open_ui_refs(server, "form") == ["save_contact"]

    async def test_namespaced_mount(self):
        app = FastMCPApp("crm")

        @app.tool("save_contact")
        def save_impl(name: str) -> str:
            return f"saved {name}"

        @app.ui()
        def form() -> Column:
            return _ui_calling(save_impl)

        server = FastMCP("Platform")
        server.add_provider(app, namespace="crm")

        assert await _open_ui_refs(server, "crm_form") == ["crm_save_contact"]
        async with Client(server) as client:
            result = await client.call_tool("crm_save_contact", {"name": "bob"})
        assert result.data == "saved bob"

    async def test_shared_function_keeps_each_apps_own_name(self):
        def shared(name: str) -> str:
            return name

        app1 = FastMCPApp("one")
        app2 = FastMCPApp("two")
        app1.tool("first")(shared)
        app2.tool("second")(shared)

        @app1.ui()
        def form1() -> Column:
            return _ui_calling(shared)

        @app2.ui()
        def form2() -> Column:
            return _ui_calling(shared)

        server = FastMCP("Platform")
        server.add_provider(app1)
        server.add_provider(app2)

        assert await _open_ui_refs(server, "form1") == ["first"]
        assert await _open_ui_refs(server, "form2") == ["second"]

    async def test_app_registration_overrides_standalone_name(self):
        @tool("old_name")
        def save_impl(name: str) -> str:
            return name

        app = FastMCPApp("Contacts")
        app.tool("new_name")(save_impl)

        @app.ui()
        def form() -> Column:
            return _ui_calling(save_impl)

        server = FastMCP("Platform")
        server.add_provider(app)

        assert await _open_ui_refs(server, "form") == ["new_name"]
        meta = get_fastmcp_meta(save_impl)
        assert meta is not None
        assert meta.name == "old_name"

    async def test_add_tool_with_custom_name(self):
        def save_impl(name: str) -> str:
            return name

        app = FastMCPApp("Contacts")
        app.add_tool(Tool.from_function(save_impl, name="save_contact"))

        @app.ui()
        def form() -> Column:
            return _ui_calling(save_impl)

        server = FastMCP("Platform")
        server.add_provider(app)

        assert await _open_ui_refs(server, "form") == ["save_contact"]

    @pytest.mark.filterwarnings("ignore:Pydantic serializer warnings")
    async def test_same_function_under_two_names_is_ambiguous(self):
        def save_impl(name: str) -> str:
            return name

        app = FastMCPApp("Contacts")
        app.tool("first")(save_impl)
        app.tool("second")(save_impl)

        @app.ui()
        def form() -> Column:
            return _ui_calling(save_impl)

        server = FastMCP("Platform")
        server.add_provider(app)

        with pytest.raises(ToolError, match="ambiguous"):
            await server.call_tool("form", {})

    async def test_versions_of_one_tool_are_not_ambiguous(self):
        def save_impl(name: str) -> str:
            return name

        app = FastMCPApp("Contacts")
        app.add_tool(Tool.from_function(save_impl, name="save_contact", version="1"))
        app.add_tool(Tool.from_function(save_impl, name="save_contact", version="2"))

        @app.ui()
        def form() -> Column:
            return _ui_calling(save_impl)

        server = FastMCP("Platform")
        server.add_provider(app)

        assert await _open_ui_refs(server, "form") == ["save_contact"]

    async def test_backend_tool_returning_ui(self):
        app = FastMCPApp("Contacts")

        @app.tool("save_contact")
        def save_impl(name: str) -> str:
            return name

        @app.tool("render_form", model=True)
        def render_impl() -> Column:
            return _ui_calling(save_impl)

        server = FastMCP("Platform")
        server.add_provider(app)

        assert await _open_ui_refs(server, "render_form") == ["save_contact"]

    async def test_default_name_unchanged(self):
        app = FastMCPApp("Contacts")

        @app.tool()
        def save_contact(name: str) -> str:
            return name

        @app.ui()
        def form() -> Column:
            return _ui_calling(save_contact)

        server = FastMCP("Platform")
        server.add_provider(app)

        assert await _open_ui_refs(server, "form") == ["save_contact"]

    async def test_standalone_tool_decorator_unchanged(self):
        @tool("custom")
        def save_impl(name: str) -> str:
            return name

        app = FastMCPApp("Contacts")
        app.add_tool(save_impl)

        @app.ui()
        def form() -> Column:
            return _ui_calling(save_impl)

        server = FastMCP("Platform")
        server.add_provider(app)

        assert await _open_ui_refs(server, "form") == ["custom"]

    async def test_unregistered_function_uses_its_own_metadata_name(self):
        @tool("custom")
        def elsewhere(name: str) -> str:
            return name

        app = FastMCPApp("Contacts")

        @app.ui()
        def form() -> Column:
            return _ui_calling(elsewhere)

        server = FastMCP("Platform")
        server.add_provider(app)

        # No tool by that name is registered anywhere, so the reference keeps
        # its identity-addressed form.
        assert await _open_ui_refs(server, "form") == [
            hashed_backend_name("Contacts", "custom")
        ]

    async def test_transformed_tool_keeps_app_name_resolution(self):
        app = FastMCPApp("Contacts")

        @app.tool("save_contact")
        def save_impl(name: str) -> str:
            return name

        parent = app._local._components["tool:save_contact@"]
        assert isinstance(parent, Tool)

        async def transform_fn(name: str) -> Column:
            return _ui_calling(save_impl)

        transformed = TransformedTool.from_tool(parent, transform_fn=transform_fn)
        result = await transformed.run({"name": "alice"})

        assert _tool_refs(result.structured_content) == [
            hashed_backend_name("Contacts", "save_contact")
        ]

    def test_deepcopy_does_not_copy_the_app(self):
        app = FastMCPApp("Contacts")

        @app.tool("save_contact")
        def save_impl(name: str) -> str:
            return name

        original = app._local._components["tool:save_contact@"]
        assert isinstance(original, Tool)
        clone = copy.deepcopy(original)

        assert clone._local_tool_name_resolver is original._local_tool_name_resolver

    def test_rejected_duplicate_is_not_mutated(self):
        app = FastMCPApp("Contacts")
        app.add_tool(Tool.from_function(lambda: "a", name="dup"))

        duplicate = Tool.from_function(lambda: "b", name="dup")
        with pytest.raises(ValueError):
            app.add_tool(duplicate)

        assert duplicate._local_tool_name_resolver is None

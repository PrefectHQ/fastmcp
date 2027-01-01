"""Tests for the standalone @tool decorator.

The @tool decorator attaches metadata to functions without registering them
to a server. Functions can be added explicitly via server.add_tool() or
discovered by FileSystemProvider.
"""

import subprocess
import sys
from typing import cast

import pytest

from fastmcp import FastMCP
from fastmcp.client import Client
from fastmcp.server.auth import AuthContext
from fastmcp.tools import tool
from fastmcp.tools.base import Tool
from fastmcp.tools.function_tool import DecoratedTool, FunctionTool, ToolMeta


@pytest.mark.parametrize(
    "statement",
    [
        "from fastmcp.tools import tool",
        "from fastmcp.resources import Resource, resource",
        "from fastmcp.prompts import Prompt, prompt",
        "import sys; import fastmcp.apps.config; assert 'fastmcp.tools.function_tool' not in sys.modules",
        "from fastmcp.server.auth import AuthCheck",
        "from fastmcp.server import Context, FastMCP, create_proxy",
    ],
)
@pytest.mark.subprocess_heavy
def test_component_import_works_in_fresh_interpreter(statement: str):
    result = subprocess.run(
        [sys.executable, "-c", statement],
        capture_output=True,
        text=True,
    )

    assert result.returncode == 0, result.stderr


class TestToolDecorator:
    """Tests for the @tool decorator."""

    def test_tool_without_parens(self):
        """@tool without parentheses should attach metadata."""

        @tool
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        decorated = cast(DecoratedTool, greet)
        assert callable(greet)
        assert hasattr(greet, "__fastmcp__")
        assert isinstance(decorated.__fastmcp__, ToolMeta)
        assert decorated.__fastmcp__.name is None  # Uses function name by default

    def test_tool_with_empty_parens(self):
        """@tool() with empty parentheses should attach metadata."""

        @tool()
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        decorated = cast(DecoratedTool, greet)
        assert callable(greet)
        assert hasattr(greet, "__fastmcp__")
        assert isinstance(decorated.__fastmcp__, ToolMeta)

    def test_tool_with_name_arg(self):
        """@tool("name") with name as first arg should work."""

        @tool("custom-greet")
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        decorated = cast(DecoratedTool, greet)
        assert callable(greet)
        assert hasattr(greet, "__fastmcp__")
        assert decorated.__fastmcp__.name == "custom-greet"

    def test_tool_with_name_kwarg(self):
        """@tool(name="name") with keyword arg should work."""

        @tool(name="custom-greet")
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        decorated = cast(DecoratedTool, greet)
        assert callable(greet)
        assert hasattr(greet, "__fastmcp__")
        assert decorated.__fastmcp__.name == "custom-greet"

    def test_tool_with_all_metadata(self):
        """@tool with all metadata should store it all."""

        @tool(
            name="custom-greet",
            title="Greeting Tool",
            description="Greets people",
            tags={"greeting", "demo"},
            meta={"custom": "value"},
        )
        def greet(name: str) -> str:
            return f"Hello, {name}!"

        decorated = cast(DecoratedTool, greet)
        assert callable(greet)
        assert hasattr(greet, "__fastmcp__")
        assert decorated.__fastmcp__.name == "custom-greet"
        assert decorated.__fastmcp__.title == "Greeting Tool"
        assert decorated.__fastmcp__.description == "Greets people"
        assert decorated.__fastmcp__.tags == {"greeting", "demo"}
        assert decorated.__fastmcp__.meta == {"custom": "value"}

    @pytest.mark.parametrize(
        "factory", [Tool.from_function, FunctionTool.from_function]
    )
    def test_from_function_preserves_decorator_metadata(self, factory):
        """Direct from_function calls should respect @tool metadata."""

        @tool(
            name="custom-greet",
            version="v1",
            title="Greeting Tool",
            description="Greets people",
            tags={"greeting", "demo"},
            meta={"custom": "value"},
        )
        def greet(name: str) -> str:
            """Fallback description."""
            return f"Hello, {name}!"

        created_tool = factory(greet)

        assert created_tool.name == "custom-greet"
        assert created_tool.version == "v1"
        assert created_tool.title == "Greeting Tool"
        assert created_tool.description == "Greets people"
        assert created_tool.tags == {"greeting", "demo"}
        assert created_tool.meta == {"custom": "value"}

    @pytest.mark.parametrize(
        "factory", [Tool.from_function, FunctionTool.from_function]
    )
    def test_from_function_override_preserves_unspecified_decorator_metadata(
        self, factory
    ) -> None:
        """Individual overrides should preserve unspecified @tool metadata."""

        def require_admin(ctx: AuthContext) -> bool:
            return False

        @tool(
            name="delete_records",
            version="1.0",
            title="Delete Records",
            description="Deletes records",
            tags={"admin"},
            meta={"owner": "ops"},
            task=True,
            timeout=5.0,
            auth=require_admin,
        )
        async def delete_records() -> str:
            return "deleted"

        renamed = factory(delete_records, name="delete_records_v2")

        assert renamed.name == "delete_records_v2"
        assert renamed.version == "1.0"
        assert renamed.title == "Delete Records"
        assert renamed.description == "Deletes records"
        assert renamed.tags == {"admin"}
        assert renamed.meta == {"owner": "ops"}
        assert renamed.task_config.mode == "optional"
        assert renamed.timeout == 5.0
        assert renamed.auth is require_admin

        @tool(auth=require_admin, run_in_thread=False)
        def sync_inline() -> str:
            return "ok"

        renamed_inline = factory(sync_inline, name="sync_inline_v2")

        assert renamed_inline.name == "sync_inline_v2"
        assert renamed_inline.auth is require_admin
        assert renamed_inline.run_in_thread is False

    @pytest.mark.parametrize(
        "factory", [Tool.from_function, FunctionTool.from_function]
    )
    def test_from_function_explicit_overrides_replace_decorator_metadata(
        self, factory
    ) -> None:
        """Explicit overrides replace only the supplied @tool metadata fields."""

        def require_admin(ctx: AuthContext) -> bool:
            return False

        def require_ops(ctx: AuthContext) -> bool:
            return True

        @tool(
            name="orig",
            description="Original description",
            tags={"admin"},
            output_schema={
                "type": "object",
                "properties": {"ok": {"type": "boolean"}},
            },
            auth=require_admin,
            run_in_thread=False,
        )
        def delete_records() -> dict[str, bool]:
            return {"ok": True}

        with_auth = factory(delete_records, auth=require_ops)
        assert with_auth.auth is require_ops
        assert with_auth.tags == {"admin"}
        assert with_auth.name == "orig"

        with_tags = factory(delete_records, tags={"v2"})
        assert with_tags.tags == {"v2"}
        assert with_tags.auth is require_admin

        with_empty_tags = factory(delete_records, tags=set())
        assert with_empty_tags.tags == set()
        assert with_empty_tags.auth is require_admin

        with_empty_description = factory(delete_records, description="")
        assert with_empty_description.description == ""
        assert with_empty_description.auth is require_admin

        with_no_output_schema = factory(delete_records, output_schema=None)
        assert with_no_output_schema.output_schema is None
        assert with_no_output_schema.auth is require_admin

        with_thread = factory(delete_records, run_in_thread=True)
        assert with_thread.run_in_thread is True
        assert with_thread.auth is require_admin

        with_default_none_auth = factory(delete_records, auth=None)
        assert with_default_none_auth.auth is require_admin

    def test_from_function_explicit_metadata_replaces_decorator_metadata(
        self,
    ) -> None:
        """Passing metadata= replaces @tool metadata instead of merging."""

        def require_admin(ctx: AuthContext) -> bool:
            return False

        @tool(auth=require_admin, tags={"admin"})
        def delete_records() -> str:
            return "deleted"

        created_tool = FunctionTool.from_function(
            delete_records, metadata=ToolMeta(name="explicit_only")
        )
        assert created_tool.name == "explicit_only"
        assert created_tool.auth is None
        assert created_tool.tags == set()

        with pytest.raises(
            TypeError, match="Cannot pass both 'metadata' and individual parameters"
        ):
            FunctionTool.from_function(
                delete_records, metadata=ToolMeta(name="explicit_only"), name="x"
            )

    async def test_tool_function_still_callable(self):
        """Decorated function should still be directly callable."""

        @tool
        def greet(name: str) -> str:
            """Greet someone."""
            return f"Hello, {name}!"

        # The function is still callable even though it has metadata
        result = cast(DecoratedTool, greet)("World")
        assert result == "Hello, World!"

    def test_staticmethod_metadata_is_available_on_unwrapped_function(self):
        """@tool should attach metadata where staticmethod access can find it."""

        class MyClass:
            @tool(name="custom-static-tool")
            @staticmethod
            def my_method() -> str:
                return "hello"

        created_tool = FunctionTool.from_function(MyClass.my_method)

        assert created_tool.name == "custom-static-tool"

    def test_tool_rejects_classmethod_decorator(self):
        """@tool should reject classmethod-decorated functions."""
        with pytest.raises(TypeError, match="classmethod"):

            class MyClass:
                @tool
                @classmethod
                def my_method(cls) -> str:
                    return "hello"

    def test_tool_with_both_name_args_raises(self):
        """@tool should raise if both positional and keyword name are given."""
        with pytest.raises(TypeError, match="Cannot specify.*both.*argument.*keyword"):

            @tool("name1", name="name2")  # type: ignore[call-overload]  # ty:ignore[invalid-argument-type]
            def my_tool() -> str:
                return "hello"

    async def test_tool_added_to_server(self):
        """Tool created by @tool should work when added to a server."""

        @tool
        def greet(name: str) -> str:
            """Greet someone."""
            return f"Hello, {name}!"

        mcp = FastMCP("Test")
        mcp.add_tool(greet)

        async with Client(mcp) as client:
            tools = await client.list_tools()
            assert any(t.name == "greet" for t in tools)

            result = await client.call_tool("greet", {"name": "World"})
            assert result.data == "Hello, World!"

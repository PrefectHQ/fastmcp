import httpx2
import pytest

from fastmcp import FastMCP
from fastmcp.client import Client
from fastmcp.exceptions import ToolError
from fastmcp.server.transforms import ToolTransform, VersionFilter
from fastmcp.tools.tool_transform import (
    ArgTransformConfig,
    ToolTransformConfig,
)


async def test_tool_transformation_via_layer():
    """Test that tool transformations work via add_transform(ToolTransform(...))."""
    mcp = FastMCP("Test Server")

    @mcp.tool()
    def echo(message: str) -> str:
        """Echo back the message provided."""
        return message

    mcp.add_transform(
        ToolTransform({"echo": ToolTransformConfig(name="echo_transformed")})
    )

    tools = await mcp.list_tools()
    assert len(tools) == 1
    assert any(t.name == "echo_transformed" for t in tools)
    tool = next(t for t in tools if t.name == "echo_transformed")
    assert tool.name == "echo_transformed"


async def test_transformed_tool_filtering():
    """Test that tool transformations add tags that affect filtering."""
    mcp = FastMCP("Test Server")

    @mcp.tool()
    def echo(message: str) -> str:
        """Echo back the message provided."""
        return message

    # Add transformation that adds tags
    mcp.add_transform(
        ToolTransform(
            {
                "echo": ToolTransformConfig(
                    name="echo_transformed", tags={"enabled_tools"}
                )
            }
        )
    )
    # Enable only tools with the enabled_tools tag
    mcp.enable(tags={"enabled_tools"}, only=True)

    tools = await mcp.list_tools()
    # With transformation applied, the tool now has the enabled_tools tag
    assert len(tools) == 1


async def test_transformed_tool_structured_output_without_annotation():
    """Test that transformed tools generate structured output when original tool has no return annotation.

    Ref: https://github.com/PrefectHQ/fastmcp/issues/1369
    """
    from fastmcp.client import Client

    mcp = FastMCP("Test Server")

    @mcp.tool()
    def tool_without_annotation(message: str):  # No return annotation
        """A tool without return type annotation."""
        return {"result": "processed", "input": message}

    mcp.add_transform(
        ToolTransform(
            {"tool_without_annotation": ToolTransformConfig(name="transformed_tool")}
        )
    )

    # Test with client to verify structured output is populated
    async with Client(mcp) as client:
        result = await client.call_tool("transformed_tool", {"message": "test"})

        # Structured output should be populated even without return annotation
        assert result.data is not None
        assert result.data == {"result": "processed", "input": "test"}


async def test_layer_based_transforms():
    """Test that ToolTransform layer works after tool registration."""
    mcp = FastMCP("Test Server")

    @mcp.tool()
    def my_tool() -> str:
        return "hello"

    # Add transform after tool registration
    mcp.add_transform(
        ToolTransform({"my_tool": ToolTransformConfig(name="renamed_tool")})
    )

    tools = await mcp.list_tools()
    assert len(tools) == 1
    assert tools[0].name == "renamed_tool"


async def test_server_level_transforms_apply_to_mounted_servers():
    """Test that server-level transforms apply to tools from mounted servers."""
    main = FastMCP("Main")
    sub = FastMCP("Sub")

    @sub.tool()
    def sub_tool() -> str:
        return "hello from sub"

    main.mount(sub)

    # Add transform for the mounted tool at server level
    main.add_transform(
        ToolTransform({"sub_tool": ToolTransformConfig(name="renamed_sub_tool")})
    )

    tools = await main.list_tools()
    tool_names = [t.name for t in tools]

    assert "renamed_sub_tool" in tool_names
    assert "sub_tool" not in tool_names


async def test_tool_transform_config_enabled_false_hides_tool():
    """Test that ToolTransformConfig with enabled=False hides the tool from list_tools."""
    mcp = FastMCP("Test Server")

    @mcp.tool()
    def visible_tool() -> str:
        return "visible"

    @mcp.tool()
    def hidden_tool() -> str:
        return "hidden"

    # Disable one tool via transformation
    mcp.add_transform(
        ToolTransform({"hidden_tool": ToolTransformConfig(enabled=False)})
    )

    tools = await mcp.list_tools()
    tool_names = [t.name for t in tools]

    assert "visible_tool" in tool_names
    assert "hidden_tool" not in tool_names


async def test_tool_transform_config_enabled_false_with_rename():
    """Test that enabled=False works together with other transformations like rename."""
    mcp = FastMCP("Test Server")

    @mcp.tool()
    def my_tool() -> str:
        return "result"

    # Rename AND disable
    mcp.add_transform(
        ToolTransform(
            {"my_tool": ToolTransformConfig(name="renamed_and_disabled", enabled=False)}
        )
    )

    tools = await mcp.list_tools()
    tool_names = [t.name for t in tools]

    # Tool should be hidden regardless of rename
    assert "my_tool" not in tool_names
    assert "renamed_and_disabled" not in tool_names


async def test_tool_transform_config_enabled_true_keeps_tool_visible():
    """Test that ToolTransformConfig with enabled=True (explicit) keeps the tool visible."""
    mcp = FastMCP("Test Server")

    @mcp.tool()
    def my_tool() -> str:
        return "result"

    # Explicitly set enabled=True (should be same as default)
    mcp.add_transform(ToolTransform({"my_tool": ToolTransformConfig(enabled=True)}))

    tools = await mcp.list_tools()
    tool_names = [t.name for t in tools]

    assert "my_tool" in tool_names


async def test_tool_transform_config_enabled_true_overrides_earlier_disable():
    """Test that ToolTransformConfig with enabled=True can re-enable a previously disabled tool."""
    mcp = FastMCP("Test Server")

    @mcp.tool()
    def my_tool() -> str:
        return "result"

    # Disable the tool first
    mcp.disable(names={"my_tool"})

    # Verify tool is initially hidden
    tools = await mcp.list_tools()
    assert "my_tool" not in [t.name for t in tools]

    # Re-enable via transformation (later transforms win)
    mcp.add_transform(ToolTransform({"my_tool": ToolTransformConfig(enabled=True)}))

    tools = await mcp.list_tools()
    tool_names = [t.name for t in tools]

    # Tool should now be visible
    assert "my_tool" in tool_names


async def test_tool_transform_config_version_is_callable_by_new_version():
    """A tool re-versioned by a transform is called by the version it is listed under."""
    mcp = FastMCP("Test Server")

    @mcp.tool(version="1.0")
    def calc(x: int) -> int:
        return x

    mcp.add_transform(ToolTransform({"calc": ToolTransformConfig(version="2.0")}))

    async with Client(mcp) as client:
        tools = await client.list_tools()
        assert [t.meta["fastmcp"]["version"] for t in tools] == ["2.0"]

        result = await client.call_tool("calc", {"x": 3}, version="2.0")
        assert result.data == 3

        result = await client.call_tool("calc", {"x": 3})
        assert result.data == 3

        with pytest.raises(ToolError, match="Unknown tool"):
            await client.call_tool("calc", {"x": 3}, version="1.0")


async def test_tool_transform_config_version_satisfies_outer_version_filter():
    """A VersionFilter above the transform sees the transformed version."""
    mcp = FastMCP("Test Server")

    @mcp.tool(version="1.0")
    def calc(x: int) -> int:
        return x

    mcp.add_transform(ToolTransform({"calc": ToolTransformConfig(version="2.0")}))
    mcp.add_transform(VersionFilter(version_gte="2.0"))

    async with Client(mcp) as client:
        tools = await client.list_tools()
        assert [t.name for t in tools] == ["calc"]

        result = await client.call_tool("calc", {"x": 3})
        assert result.data == 3


async def test_tool_transform_config_version_keeps_matching_source():
    """A source whose own version matches the request is still the one called."""
    mcp = FastMCP("Test Server")

    @mcp.tool(version="1.0")
    def calc(x: int) -> int:
        return x

    @mcp.tool(name="calc", version="3.0")
    def calc_v3(x: int) -> int:
        return x * 10

    mcp.add_transform(ToolTransform({"calc": ToolTransformConfig(version="1.0")}))

    async with Client(mcp) as client:
        result = await client.call_tool("calc", {"x": 3}, version="1.0")
        assert result.data == 3


async def test_tool_transform_without_version_keeps_requested_version():
    """A transform that doesn't set a version still resolves the requested version."""
    mcp = FastMCP("Test Server")

    @mcp.tool(version="1.0")
    def calc(x: int) -> int:
        return x

    @mcp.tool(name="calc", version="2.0")
    def calc_v2(x: int) -> int:
        return x * 10

    mcp.add_transform(
        ToolTransform({"calc": ToolTransformConfig(description="Calculate")})
    )

    async with Client(mcp) as client:
        result = await client.call_tool("calc", {"x": 3}, version="1.0")
        assert result.data == 3

        result = await client.call_tool("calc", {"x": 3}, version="2.0")
        assert result.data == 30

        with pytest.raises(ToolError, match="Unknown tool"):
            await client.call_tool("calc", {"x": 3}, version="3.0")


async def test_tool_transform_config_that_cannot_apply_hides_only_its_tool():
    mcp = FastMCP("Test Server")

    @mcp.tool
    def needs_a(a: int) -> int:
        return a

    @mcp.tool
    def other() -> str:
        return "ok"

    # Hiding a required argument with no default cannot apply to `needs_a`.
    mcp.add_transform(
        ToolTransform(
            {
                "needs_a": ToolTransformConfig(
                    arguments={"a": ArgTransformConfig(hide=True)}
                )
            }
        )
    )

    async with Client(mcp) as client:
        tools = await client.list_tools()
        assert [t.name for t in tools] == ["other"]
        result = await client.call_tool("other", {})
        assert result.data == "ok"
        with pytest.raises(ToolError):
            await client.call_tool("needs_a", {})


async def test_tool_transform_that_cannot_apply_frees_its_new_name():
    mcp = FastMCP("Test Server")

    @mcp.tool
    def x(a: int) -> int:
        return a

    @mcp.tool
    def y() -> str:
        return "own y"

    mcp.add_transform(
        ToolTransform(
            {
                "x": ToolTransformConfig(
                    name="y", arguments={"a": ArgTransformConfig(hide=True)}
                )
            }
        )
    )

    async with Client(mcp) as client:
        assert [t.name for t in await client.list_tools()] == ["y"]
        result = await client.call_tool("y", {})
        assert result.data == "own y"


@pytest.mark.parametrize(
    ("source", "expected"),
    [("missing", "real"), ("filtered", "real"), ("present", "legacy")],
)
async def test_rename_resolves_the_listed_tool(source: str, expected: str) -> None:
    mcp = FastMCP()

    @mcp.tool
    def search() -> str:
        return "real"

    def legacy_search() -> str:
        return "legacy"

    if source != "missing":
        mcp.tool(legacy_search, version="1")
    if source == "filtered":
        mcp.add_transform(VersionFilter(version_gte="2"))
    mcp.add_transform(
        ToolTransform({"legacy_search": ToolTransformConfig(name="search")})
    )

    async with Client(mcp) as client:
        assert [t.name for t in await client.list_tools()] == ["search"]
        assert (await client.call_tool("search", {})).data == expected
        with pytest.raises(ToolError, match="Unknown tool"):
            await client.call_tool("legacy_search", {})


@pytest.mark.parametrize(
    ("source_version", "rename"),
    [
        ("1", ToolTransformConfig(name="search")),
        ("2", ToolTransformConfig(name="search", version="1")),
    ],
)
async def test_rename_only_claims_its_public_version(
    source_version: str, rename: ToolTransformConfig
) -> None:
    mcp = FastMCP()

    @mcp.tool(version=source_version)
    def legacy_search() -> str:
        return "legacy"

    @mcp.tool(version="2")
    def search() -> str:
        return "real"

    mcp.add_transform(ToolTransform({"legacy_search": rename}))

    async with Client(mcp) as client:
        assert (await client.call_tool("search", {}, version="1")).data == "legacy"
        assert (await client.call_tool("search", {}, version="2")).data == "real"
        with pytest.raises(ToolError, match="Unknown tool"):
            await client.call_tool("search", {}, version="3")


async def test_rename_fallback_does_not_restore_a_renamed_target() -> None:
    mcp = FastMCP()

    @mcp.tool
    def search() -> str:
        return "real"

    mcp.add_transform(
        ToolTransform(
            {
                "legacy_search": ToolTransformConfig(name="search"),
                "search": ToolTransformConfig(name="published"),
            }
        )
    )

    async with Client(mcp) as client:
        assert [t.name for t in await client.list_tools()] == ["published"]
        assert (await client.call_tool("published", {})).data == "real"
        with pytest.raises(ToolError, match="Unknown tool"):
            await client.call_tool("search", {})


async def test_openapi_path_params_not_duplicated_in_description():
    """Path parameter details should live in inputSchema, not the description.

    Regression test for https://github.com/PrefectHQ/fastmcp/issues/3130 — hiding
    a path param via ToolTransform left stale references in the description
    because the description was generated before transforms ran. The fix is to
    keep parameter docs in inputSchema only, where transforms can control them.
    """
    spec = {
        "openapi": "3.1.0",
        "info": {"title": "Test", "version": "0.1.0"},
        "paths": {
            "/api/{version}/users/{user_id}": {
                "get": {
                    "operationId": "my_endpoint",
                    "summary": "My endpoint",
                    "parameters": [
                        {
                            "name": "version",
                            "in": "path",
                            "required": True,
                            "description": "API version",
                            "schema": {"type": "string"},
                        },
                        {
                            "name": "user_id",
                            "in": "path",
                            "required": True,
                            "description": "The user ID",
                            "schema": {"type": "string"},
                        },
                    ],
                    "responses": {"200": {"description": "OK"}},
                },
            },
        },
    }

    async with httpx2.AsyncClient(base_url="http://localhost") as http_client:
        mcp = FastMCP.from_openapi(openapi_spec=spec, client=http_client)

        # Hide one of the two path params
        mcp.add_transform(
            ToolTransform(
                {
                    "my_endpoint": ToolTransformConfig(
                        arguments={
                            "version": ArgTransformConfig(hide=True, default="v1"),
                        }
                    )
                }
            )
        )

        async with Client(mcp) as client:
            tools = await client.list_tools()
            tool = tools[0]

            # Description should be the summary only — no parameter details
            assert tool.description == "My endpoint"

            # Hidden param gone from schema, visible param still present
            assert "version" not in tool.input_schema.get("properties", {})
            assert "user_id" in tool.input_schema["properties"]
            assert (
                tool.input_schema["properties"]["user_id"]["description"]
                == "The user ID"
            )

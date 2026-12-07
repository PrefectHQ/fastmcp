import sys
from typing import Annotated, Any, Literal

import pytest
from mcp_types import TextContent
from pydantic import Field
from typing_extensions import TypeAliasType

from fastmcp import Client, FastMCP

Binary = TypeAliasType("Binary", bytes)
ChainedBinary = TypeAliasType("ChainedBinary", Binary)
OptionalBinary = TypeAliasType("OptionalBinary", bytes | None)
Label = TypeAliasType("Label", str)


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize(
    "annotation",
    [
        bytes,
        Binary,
        ChainedBinary,
        Annotated[Binary, Field(description="Binary result")],
        OptionalBinary,
        str | Binary,
    ],
    ids=["plain", "alias", "chain", "annotated", "optional", "union-arm"],
)
async def test_bytes_alias_returns_content_without_output_schema(
    annotation: Any, mode: Literal["auto", "legacy"]
) -> None:
    server = FastMCP("binary-alias")

    def download() -> Any:
        return b"hello"

    download.__annotations__["return"] = annotation
    server.add_tool(download)

    async with Client(server, mode=mode) as client:
        (tool,) = await client.list_tools()
        assert tool.output_schema is None
        result = await client.call_tool("download")

    assert result.structured_content is None
    assert result.content == [TextContent(type="text", text="hello")]


async def test_serializable_alias_keeps_output_schema() -> None:
    server = FastMCP("string-alias")

    @server.tool
    def label() -> Label:
        return "hello"

    async with Client(server) as client:
        (tool,) = await client.list_tools()
        assert tool.output_schema is not None
        result = await client.call_tool("label")

    assert result.structured_content == {"result": "hello"}
    assert result.data == "hello"


@pytest.mark.skipif(sys.version_info < (3, 12), reason="`type` statement")
def test_native_type_statement_alias_drops_output_schema():
    from fastmcp.tools import Tool

    namespace: dict[str, Any] = {}
    exec("type NativeBinary = bytes", namespace)
    native_binary = namespace["NativeBinary"]

    def fetch() -> native_binary:  # ty:ignore[invalid-type-form]
        return b"\x00"

    assert Tool.from_function(fetch).output_schema is None

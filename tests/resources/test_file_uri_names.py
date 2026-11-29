import pytest

from fastmcp import Client, FastMCP


@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_client_preserves_file_name_uri_for_templates(mode: str):
    mcp = FastMCP("files")

    @mcp.resource("file://{path*}")
    def read_any(path: str) -> str:
        return f"path={path!r}"

    server = await mcp.read_resource("file://README.md")
    assert server.contents[0].content == "path='README.md'"

    async with Client(mcp, mode=mode) as client:
        result = await client.read_resource("file://README.md")
        assert result[0].text == "path='README.md'"
        result = await client.read_resource("file://notes.txt")
        assert result[0].text == "path='notes.txt'"
        mcp_result = await client.read_resource_mcp("file://README.md")
        assert mcp_result.contents[0].text == "path='README.md'"


@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_static_file_name_uri_is_advertised_as_written(mode: str):
    mcp = FastMCP("files")

    @mcp.resource("file://README.md")
    def read_readme() -> str:
        return "static-readme"

    resources = await mcp.list_resources()
    assert [str(resource.uri) for resource in resources] == ["file://README.md"]

    async with Client(mcp, mode=mode) as client:
        listed = await client.list_resources()
        assert [str(resource.uri) for resource in listed] == ["file://README.md"]
        result = await client.read_resource("file://README.md")
        assert result[0].text == "static-readme"

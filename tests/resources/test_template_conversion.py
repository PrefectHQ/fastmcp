from typing import Any

import pytest
from mcp_types import Annotations, Icon
from mcp_types import ResourceTemplate as MCPResourceTemplate

from fastmcp import Client, FastMCP
from fastmcp.resources import Resource, ResourceTemplate, TextResource


class ReadableTemplate(ResourceTemplate):
    async def create_resource(self, uri: str, params: dict[str, Any]) -> Resource:
        return TextResource(uri=uri, name=self.name, text=self.version or "unversioned")


async def test_sdk_template_conversion_preserves_descriptor_metadata():
    source = MCPResourceTemplate(
        name="document",
        uri_template="data://documents/{name}",
        description="Read a document",
        mime_type="text/markdown",
        title="Documents",
        icons=[Icon(src="https://example.com/document.svg")],
        annotations=Annotations(audience=["assistant"], priority=0.7),
        meta={
            "owner": {"team": "docs"},
            "fastmcp": {"tags": ["docs"], "version": "1.0"},
        },
    )
    original = source.model_dump()
    template = ResourceTemplate.from_mcp_template(source)
    assert template.version == "1.0"
    assert template.key == "template:data://documents/{name}@1.0"
    server = FastMCP("Documents")
    server.add_template(template)

    async with Client(server) as client:
        (listed,) = await client.list_resource_templates()

    assert listed.title == source.title
    assert listed.icons == source.icons
    assert listed.annotations == source.annotations
    assert listed.meta is not None
    assert source.meta is not None
    assert listed.meta["owner"] == source.meta["owner"]
    assert listed.meta["fastmcp"]["tags"] == ["docs"]
    assert listed.meta["fastmcp"]["version"] == "1.0"
    assert listed.description == source.description
    assert listed.mime_type == source.mime_type
    assert source.model_dump() == original


def test_sdk_template_conversion_does_not_share_mutable_metadata():
    source = MCPResourceTemplate(
        name="document",
        uri_template="data://documents/{name}",
        icons=[Icon(src="https://example.com/document.svg")],
        annotations=Annotations(priority=0.7),
        meta={"owner": {"team": "docs"}},
    )
    template = ResourceTemplate.from_mcp_template(source)
    assert template.meta is not None
    assert template.icons is not None
    assert template.annotations is not None
    template.meta["owner"]["team"] = "changed"
    template.icons.clear()
    template.annotations.priority = 0.2
    assert source.meta == {"owner": {"team": "docs"}}
    assert source.icons == [Icon(src="https://example.com/document.svg")]
    assert source.annotations == Annotations(priority=0.7)


@pytest.mark.parametrize("mime_type", [None, "text/plain"])
def test_sdk_template_conversion_preserves_unset_optional_fields(
    mime_type: str | None,
):
    source = MCPResourceTemplate(
        name="document", uri_template="data://documents/{name}", mime_type=mime_type
    )
    template = ResourceTemplate.from_mcp_template(source)
    assert template.title is None
    assert template.icons is None
    assert template.annotations is None
    assert template.meta is None
    assert template.version is None
    assert template.mime_type == "text/plain"


async def test_sdk_template_versions_are_used_for_resource_selection():
    server = FastMCP("Documents")
    for version in ("1", "2"):
        source = MCPResourceTemplate(
            name="document",
            uri_template="data://documents/{name}",
            meta={"fastmcp": {"version": version}},
        )
        server.add_template(ReadableTemplate.from_mcp_template(source))

    async with Client(server) as client:
        (latest,) = await client.read_resource("data://documents/readme")
        (pinned,) = await client.read_resource("data://documents/readme", version="1")

    assert latest.text == "2"
    assert pinned.text == "1"

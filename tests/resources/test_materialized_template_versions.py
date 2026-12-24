from typing import Literal

import pytest

from fastmcp import Client, FastMCP
from fastmcp.exceptions import MCPError
from fastmcp.resources import ResourceTemplate
from fastmcp.server.providers.fastmcp_provider import FastMCPProvider
from fastmcp.utilities.versions import VersionSpec


def make_template(version: str | None) -> ResourceTemplate:
    def read(key: str) -> str:
        return f"{version}:{key}"

    return ResourceTemplate.from_function(read, "data://items/{key}", version=version)


@pytest.mark.parametrize("factory", ["function", "mounted"])
async def test_materialized_versions_can_coexist_and_be_pinned(
    factory: Literal["function", "mounted"],
) -> None:
    templates = [make_template("1"), make_template("2")]
    if factory == "mounted":
        child = FastMCP("child")
        for template in templates:
            child.add_template(template)
        templates = list(await FastMCPProvider(child).list_resource_templates())
    server = FastMCP("materialized", on_duplicate="error")
    for template in templates:
        resource = await template.create_resource("data://items/x", {"key": "x"})
        assert resource.version == template.version
        assert resource.key == f"resource:data://items/x@{template.version}"
        server.add_resource(resource)

    async with Client(server) as client:
        (listed,) = await client.list_resources()
        assert listed.meta is not None
        assert listed.meta["fastmcp"]["version"] == "2"
        for version in ["1", "2"]:
            result = await client.read_resource("data://items/x", version=version)
            assert result[0].text == f"{version}:x"
        with pytest.raises(MCPError, match="not found"):
            await client.read_resource("data://items/x", version="3")


async def test_mounted_factory_keeps_selected_version_when_read_later() -> None:
    child = FastMCP("child")
    for version in ["1", "2"]:
        child.add_template(make_template(version))
    template = await FastMCPProvider(child).get_resource_template(
        "data://items/x", VersionSpec(eq="1")
    )
    assert template is not None
    server = FastMCP("materialized")
    server.add_resource(await template.create_resource("data://items/x", {"key": "x"}))

    async with Client(server) as client:
        result = await client.read_resource("data://items/x", version="1")
    assert result[0].text == "1:x"


@pytest.mark.parametrize("factory", ["function", "mounted"])
async def test_unversioned_factory_stays_unversioned(
    factory: Literal["function", "mounted"],
) -> None:
    template = make_template(None)
    if factory == "mounted":
        child = FastMCP("child")
        child.add_template(template)
        (template,) = await FastMCPProvider(child).list_resource_templates()
    resource = await template.create_resource("data://items/x", {"key": "x"})
    assert resource.version is None
    assert resource.key == "resource:data://items/x@"
    server = FastMCP("unversioned")
    server.add_resource(resource)
    async with Client(server) as client:
        result = await client.read_resource("data://items/x", version="anything")
    assert result[0].text == "None:x"

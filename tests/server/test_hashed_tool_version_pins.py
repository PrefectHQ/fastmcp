from collections.abc import Sequence

import pytest

from fastmcp import Client, FastMCP, FastMCPApp
from fastmcp.exceptions import ToolError
from fastmcp.server.providers.addressing import hashed_backend_name
from fastmcp.server.transforms import GetToolNext, Namespace, Transform, VersionFilter
from fastmcp.server.transforms.tool_transform import ToolTransform
from fastmcp.tools import Tool
from fastmcp.tools.tool_transform import ToolTransformConfig
from fastmcp.utilities.versions import VersionSpec

ADDRESS = hashed_backend_name("versions", "value")


def versioned_app(versions: tuple[str | None, ...] = ("1", "2")) -> FastMCPApp:
    app = FastMCPApp("versions")

    def add(version: str | None) -> None:
        def value() -> str:
            return version or "unversioned"

        app.add_tool(Tool.from_function(value, version=version))

    for version in versions:
        add(version)
    return app


def compose(layout: str, app: FastMCPApp) -> tuple[FastMCP, str]:
    server = FastMCP("server")
    if layout == "mounted":
        server.mount(FastMCP("child", providers=[app]), namespace="ns")
        return server, "ns_value"
    if layout == "namespace":
        server.add_provider(app, namespace="ns")
        return server, "ns_value"
    if layout == "wrapped":
        server.add_provider(app.wrap_transform(Namespace("ns")))
        return server, "ns_value"
    server.add_provider(app)
    if layout == "renamed":
        server.add_transform(
            ToolTransform({"value": ToolTransformConfig(name="renamed")})
        )
        return server, "renamed"
    return server, "value"


@pytest.mark.parametrize(
    "layout", ["direct", "namespace", "mounted", "wrapped", "renamed"]
)
@pytest.mark.parametrize("version", [None, "1", "2", "3"])
async def test_named_and_hashed_version_pins_agree(
    layout: str, version: str | None
) -> None:
    server, name = compose(layout, versioned_app())
    async with Client(server) as client:
        if version == "3":
            for target in [name, ADDRESS]:
                with pytest.raises(ToolError, match="Unknown tool"):
                    await client.call_tool(target, {}, version=version)
        else:
            named = await client.call_tool(name, {}, version=version)
            hashed = await client.call_tool(ADDRESS, {}, version=version)
            assert named.data == hashed.data == (version or "2")


@pytest.mark.parametrize("version", [None, "1", "2", "3"])
async def test_hashed_pins_still_respect_version_filter(version: str | None) -> None:
    server, name = compose("direct", versioned_app())
    server.add_transform(VersionFilter(version_lt="2"))
    async with Client(server) as client:
        if version in ("2", "3"):
            with pytest.raises(ToolError, match="Unknown tool"):
                await client.call_tool(ADDRESS, {}, version=version)
        else:
            assert (await client.call_tool(ADDRESS, {}, version=version)).data == "1"
            assert (await client.call_tool(name, {}, version=version)).data == "1"


@pytest.mark.parametrize("version", [None, "anything"])
async def test_unversioned_hashed_tool_keeps_matching_any_pin(
    version: str | None,
) -> None:
    server, _ = compose("direct", versioned_app((None,)))
    async with Client(server) as client:
        assert (
            await client.call_tool(ADDRESS, {}, version=version)
        ).data == "unversioned"


async def test_exposed_version_transform_stays_authoritative() -> None:
    server, _ = compose("direct", versioned_app())
    server.add_transform(ToolTransform({"value": ToolTransformConfig(version="3")}))
    async with Client(server) as client:
        assert (await client.call_tool(ADDRESS, {}, version="3")).data == "2"
        with pytest.raises(ToolError, match="Unknown tool"):
            await client.call_tool(ADDRESS, {}, version="1")


@pytest.mark.parametrize("version", [None, "1", "3"])
async def test_legacy_two_argument_public_lookup_is_called_once(
    version: str | None, monkeypatch: pytest.MonkeyPatch
) -> None:
    server, _ = compose("direct", versioned_app(("1",)))
    original = server.get_tool_by_hash
    calls: list[tuple[str, str]] = []

    async def legacy(tool_hash: str, tool_name: str) -> Tool | None:
        calls.append((tool_hash, tool_name))
        return await original(tool_hash, tool_name)

    monkeypatch.setattr(server, "get_tool_by_hash", legacy)
    async with Client(server) as client:
        if version == "3":
            with pytest.raises(ToolError, match="Unknown tool"):
                await client.call_tool(ADDRESS, {}, version=version)
        else:
            assert (await client.call_tool(ADDRESS, {}, version=version)).data == "1"
    assert len(calls) == 1


async def test_provider_type_error_is_not_retried(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    server, _ = compose("direct", versioned_app(("1",)))
    calls: list[VersionSpec | None] = []

    async def broken(
        tool_hash: str, tool_name: str, *, version: VersionSpec | None = None
    ) -> Tool | None:
        calls.append(version)
        raise TypeError("provider bug")

    monkeypatch.setattr(server, "get_tool_by_hash", broken)
    with pytest.raises(TypeError, match="provider bug"):
        await server.call_tool(ADDRESS, {}, version=VersionSpec(eq="1"))
    assert len(calls) == 1


class VersionedName(Transform):
    async def list_tools(self, tools: Sequence[Tool]) -> Sequence[Tool]:
        return [t.model_copy(update={"name": f"v{t.version}_{t.name}"}) for t in tools]

    async def get_tool(
        self, name: str, call_next: GetToolNext, *, version: VersionSpec | None = None
    ) -> Tool | None:
        prefix, _, original_name = name.partition("_")
        if prefix not in {"v1", "v2"}:
            return None
        tool = await call_next(original_name, version=version)
        if tool is not None and prefix == f"v{tool.version}":
            return tool.model_copy(update={"name": name})
        return None


@pytest.mark.parametrize("location", ["server", "app", "mounted"])
@pytest.mark.parametrize("version", ["1", "2"])
async def test_version_specific_names_are_resolved_for_the_requested_version(
    location: str, version: str
) -> None:
    app = versioned_app()
    name = f"v{version}_value"
    if location == "app":
        app.add_transform(VersionedName())
    server = FastMCP("server", providers=[app])
    if location in {"server", "mounted"}:
        server.add_transform(VersionedName())
    if location == "mounted":
        child = server
        server = FastMCP("parent")
        server.mount(child, namespace="ns")
        name = f"ns_{name}"
    async with Client(server) as client:
        named = await client.call_tool(name, {}, version=version)
        hashed = await client.call_tool(ADDRESS, {}, version=version)
    assert hashed.data == named.data == version


async def test_pin_does_not_make_model_only_version_hash_addressable() -> None:
    app = FastMCPApp("versions")

    def model_version() -> str:
        return "model-only"

    def app_version() -> str:
        return "app-visible"

    app.add_tool(
        Tool.from_function(
            model_version,
            name="value",
            version="1",
            meta={"ui": {"visibility": ["model"]}},
        )
    )
    app.add_tool(Tool.from_function(app_version, name="value", version="2"))
    server = FastMCP("server", providers=[app])
    async with Client(server) as client:
        assert (await client.call_tool("value", {}, version="1")).data == "model-only"
        assert (await client.call_tool(ADDRESS, {}, version="2")).data == "app-visible"
        assert (await client.call_tool(ADDRESS, {})).data == "app-visible"
        with pytest.raises(ToolError, match="Unknown tool"):
            await client.call_tool(ADDRESS, {}, version="1")

"""Cached responses follow the selected component across mounted servers."""

from collections import Counter
from typing import Literal

import pytest
from key_value.aio.stores.memory import MemoryStore
from mcp_types import TextContent, TextResourceContents

from fastmcp import Client, FastMCP
from fastmcp.server.middleware.caching import ResponseCachingMiddleware
from fastmcp.server.transforms import ToolTransform
from fastmcp.tools.tool_transform import ToolTransformConfig

ComponentKind = Literal["tool", "resource", "template", "prompt"]


def _register_components(
    server: FastMCP, label: str, version: str | None, calls: Counter[str]
) -> None:
    def answer(kind: str) -> str:
        calls[f"{label} {kind}"] += 1
        return f"{label} {kind}"

    @server.tool(name="answer", tags={label}, version=version)
    def tool() -> str:
        return answer("tool")

    @server.resource("data://config", tags={label}, version=version)
    def resource() -> str:
        return answer("resource")

    @server.resource("data://items/{item}", tags={label}, version=version)
    def template(item: str) -> str:
        return answer("template")

    @server.prompt(name="answer", tags={label}, version=version)
    def prompt() -> str:
        return answer("prompt")


async def _read_component(client: Client, kind: ComponentKind) -> str:
    if kind == "tool":
        tool_result = await client.call_tool("answer", {})
        assert isinstance(tool_result.data, str)
        return tool_result.data
    if kind == "prompt":
        prompt_result = await client.get_prompt("answer")
        content = prompt_result.messages[0].content
        assert isinstance(content, TextContent)
        return content.text
    uri = "data://config" if kind == "resource" else "data://items/one"
    contents = await client.read_resource(uri)
    assert isinstance(contents[0], TextResourceContents)
    return contents[0].text


@pytest.mark.parametrize(
    ("kind", "transformed"),
    [
        ("tool", False),
        ("tool", True),
        ("resource", False),
        ("template", False),
        ("prompt", False),
    ],
)
@pytest.mark.parametrize("version", [None, "1.0"])
@pytest.mark.parametrize("mount_depth", [0, 1, 2])
async def test_cache_follows_same_key_component_after_disable(
    kind: ComponentKind, transformed: bool, version: str | None, mount_depth: int
) -> None:
    calls: Counter[str] = Counter()
    parent = FastMCP("Parent")
    child = FastMCP("Child")
    _register_components(parent, "parent", version, calls)
    _register_components(child, "child", version, calls)
    parent.mount(child)

    root = parent
    for depth in range(mount_depth):
        outer = FastMCP(f"Outer {depth}")
        outer.mount(root)
        root = outer
    if transformed:
        transformed_root = FastMCP("Transformed")
        transformed_root.mount(root)
        transformed_root.add_transform(
            ToolTransform({"answer": ToolTransformConfig(description="An answer")})
        )
        root = transformed_root
    root.add_middleware(ResponseCachingMiddleware())

    async with Client(root) as client:
        for _ in range(2):
            assert await _read_component(client, kind) == f"parent {kind}"
        assert calls[f"parent {kind}"] == 1

        parent.disable(tags={"parent"})
        for _ in range(2):
            assert await _read_component(client, kind) == f"child {kind}"
        assert calls[f"child {kind}"] == 1

        parent.enable(tags={"parent"})
        for _ in range(2):
            assert await _read_component(client, kind) == f"parent {kind}"
        assert calls[f"parent {kind}"] == 2


@pytest.mark.parametrize("kind", ["tool", "resource", "template", "prompt"])
async def test_equivalent_provider_trees_share_cached_results(
    kind: ComponentKind,
) -> None:
    storage = MemoryStore()
    calls: Counter[str] = Counter()
    for _ in range(2):
        root = FastMCP("Root")
        child = FastMCP("Child")
        _register_components(child, "child", None, calls)
        root.mount(child)
        root.add_middleware(ResponseCachingMiddleware(cache_storage=storage))
        async with Client(root) as client:
            assert await _read_component(client, kind) == f"child {kind}"

    assert calls[f"child {kind}"] == 1

"""Dropped servers must be collectable when a component closes over them.

Process-wide caches keyed on the user's callable used to pin that callable,
and the callable's closure pinned the server, for the life of the process.
"""

from __future__ import annotations

import gc
import weakref
from typing import Annotated, Any, Literal

import pytest

from fastmcp import Client, FastMCP
from fastmcp.prompts import function_prompt
from fastmcp.prompts.function_prompt import FunctionPrompt
from fastmcp.server.transforms import Namespace
from fastmcp.tools import function_tool
from fastmcp.tools.function_tool import FunctionTool
from fastmcp.utilities.types import get_cached_typeadapter


class _ClosedOver:
    """A plain instance supports weak references; ``object()`` does not."""


def _collect() -> None:
    gc.collect()
    gc.collect()
    gc.collect()


def _registered_tool() -> weakref.ref[FastMCP]:
    mcp = FastMCP("server")

    @mcp.tool
    def name() -> str:
        return mcp.name

    return weakref.ref(mcp)


async def _called_tool() -> weakref.ref[FastMCP]:
    mcp = FastMCP("server")

    @mcp.tool
    def name() -> str:
        return mcp.name

    async with Client(mcp) as client:
        await client.call_tool("name", {})
    return weakref.ref(mcp)


async def _listed_tool() -> weakref.ref[FastMCP]:
    mcp = FastMCP("server")

    @mcp.tool
    def name() -> str:
        return mcp.name

    async with Client(mcp) as client:
        await client.list_tools()
    return weakref.ref(mcp)


async def _closed_over_object() -> weakref.ref[_ClosedOver]:
    mcp = FastMCP("server")
    payload = _ClosedOver()

    @mcp.tool
    def name() -> int:
        return id(payload)

    async with Client(mcp) as client:
        await client.call_tool("name", {})
    return weakref.ref(payload)


async def _rendered_prompt() -> weakref.ref[FastMCP]:
    mcp = FastMCP("server")

    @mcp.prompt
    def name() -> str:
        return mcp.name

    async with Client(mcp) as client:
        await client.get_prompt("name")
    return weakref.ref(mcp)


def test_server_freed_after_registration_only():
    """Registering a tool that closes over the server does not pin the server."""
    ref = _registered_tool()
    _collect()
    assert ref() is None


async def test_server_freed_after_call_tool():
    """Calling the tool does not pin the server after the server is dropped."""
    ref = await _called_tool()
    _collect()
    assert ref() is None


async def test_server_freed_after_list_tools():
    """Listing tools does not pin the server after the server is dropped."""
    ref = await _listed_tool()
    _collect()
    assert ref() is None


async def test_object_closed_over_by_tool_is_freed():
    """A value the tool closes over is collected with the tool, not process-wide."""
    ref = await _closed_over_object()
    _collect()
    assert ref() is None


async def test_prompt_closing_over_server_is_freed():
    """A prompt that closes over its server does not keep the server alive."""
    ref = await _rendered_prompt()
    _collect()
    assert ref() is None


async def test_namespaced_copies_reuse_the_prepared_call(
    monkeypatch: pytest.MonkeyPatch,
):
    """A Namespace copies the tool on every lookup; the copies share one wrapper."""
    builds = 0
    original = function_tool.get_cached_typeadapter

    def counting(cls: Any) -> Any:
        nonlocal builds
        builds += 1
        return original(cls)

    monkeypatch.setattr(function_tool, "get_cached_typeadapter", counting)

    mcp = FastMCP("server")

    @mcp.tool
    def add(a: int, b: int) -> int:
        return a + b

    @mcp.tool
    def mul(a: int, b: int) -> int:
        return a * b

    mcp.add_transform(Namespace("math"))
    async with Client(mcp) as client:
        for _ in range(3):
            assert (await client.call_tool("math_add", {"a": 1, "b": 2})).data == 3
        assert builds == 1
        assert (await client.call_tool("math_mul", {"a": 2, "b": 3})).data == 6
        assert builds == 2


async def test_copy_with_a_different_fn_builds_its_own_call():
    def first() -> str:
        return "first"

    def second() -> str:
        return "second"

    tool = FunctionTool.from_function(first)
    assert (await tool.run({})).structured_content == {"result": "first"}
    other = tool.model_copy(update={"fn": second})
    assert (await other.run({})).structured_content == {"result": "second"}
    assert (await tool.run({})).structured_content == {"result": "first"}


def _first_prompt(x: str) -> str:
    return f"first {x}"


def _second_prompt(x: str) -> str:
    return f"second {x}"


async def _render(prompt: FunctionPrompt) -> str:
    mcp = FastMCP("server")
    mcp.add_prompt(prompt)
    async with Client(mcp) as client:
        result = await client.get_prompt(prompt.name, {"x": "a"})
    content = result.messages[0].content
    assert content.type == "text"
    return content.text


async def test_prompt_copy_with_a_different_fn_renders_the_new_fn():
    prompt = FunctionPrompt.from_function(_first_prompt, name="greet")
    other = prompt.model_copy(update={"fn": _second_prompt})
    assert await _render(other) == "second a"
    assert await _render(prompt) == "first a"


async def test_prompt_with_an_assigned_fn_renders_the_new_fn():
    prompt = FunctionPrompt.from_function(_first_prompt, name="greet")
    assert await _render(prompt) == "first a"
    prompt.fn = _second_prompt
    assert await _render(prompt) == "second a"


async def test_namespaced_prompt_copies_reuse_the_adapter(
    monkeypatch: pytest.MonkeyPatch,
):
    mcp = FastMCP("server")
    mcp.prompt(_first_prompt, name="greet")
    mcp.add_transform(Namespace("ns"))

    original = function_prompt.get_cached_typeadapter

    def no_function_adapters(cls: Any) -> Any:
        if callable(cls) and not isinstance(cls, type):
            raise AssertionError("prompt adapter rebuilt for a metadata-only copy")
        return original(cls)

    monkeypatch.setattr(function_prompt, "get_cached_typeadapter", no_function_adapters)
    async with Client(mcp) as client:
        for _ in range(2):
            result = await client.get_prompt("ns_greet", {"x": "a"})
            assert result.messages[0].content.text == "first a"


def test_type_hint_adapters_stay_cached():
    def fn(x: int) -> int:
        return x

    for hint in (list[int], dict[str, int], Literal["a", "b"], Annotated[int, "x"]):
        assert get_cached_typeadapter(hint) is get_cached_typeadapter(hint)
    assert get_cached_typeadapter(fn) is not get_cached_typeadapter(fn)

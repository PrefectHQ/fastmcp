"""`CallTool(fn)` must reach the tool a FastMCPApp registered `fn` as."""

import functools
from collections.abc import Callable
from typing import Any

import pytest
from prefab_ui.actions.mcp import CallTool
from prefab_ui.components import Button, Column

from fastmcp import Client, FastMCP, FastMCPApp
from fastmcp.tools import tool
from fastmcp.tools.base import Tool


def _add_form(app: FastMCPApp, fn: Any) -> None:
    @app.ui()
    def form() -> Column:
        return Column(children=[Button(label="Go", on_click=CallTool(tool=fn))])


async def _called_name(server: FastMCP, form: str = "form") -> str:
    """The tool name the rendered button calls."""
    async with Client(server) as client:
        result = await client.call_tool_mcp(form, {})
    assert result.structured_content is not None
    button = result.structured_content["view"]["children"][0]
    while "onClick" not in button:
        button = button["children"][0]
    return button["onClick"]["tool"]


@pytest.fixture
def save() -> Callable[[str], str]:
    def save(name: str) -> str:
        return f"saved {name}"

    return save


async def test_custom_name_is_called_under_a_namespace(save: Callable[[str], str]):
    app = FastMCPApp("contacts")
    app.tool("save_contact")(save)
    _add_form(app, save)
    server = FastMCP("platform")
    server.add_provider(app, namespace="crm")

    called = await _called_name(server, "crm_form")
    assert called == "crm_save_contact"
    async with Client(server) as client:
        result = await client.call_tool(called, {"name": "bob"})
    assert result.data == "saved bob"


async def test_add_tool_with_custom_name(save: Callable[[str], str]):
    app = FastMCPApp("contacts")
    app.add_tool(Tool.from_function(save, name="save_contact"))
    _add_form(app, save)

    assert await _called_name(FastMCP("platform", providers=[app])) == "save_contact"


async def test_app_name_wins_over_standalone_decorator_name():
    @tool("standalone")
    def save_impl() -> None: ...

    app = FastMCPApp("contacts")
    app.tool("save_contact")(save_impl)
    _add_form(app, save_impl)

    assert await _called_name(FastMCP("platform", providers=[app])) == "save_contact"


async def test_apps_sharing_a_function_keep_their_own_names(save: Callable[[str], str]):
    server = FastMCP("platform")
    for app_name in ("one", "two"):
        app = FastMCPApp(app_name)
        app.tool(f"save_{app_name}")(save)
        _add_form(app, save)
        server.add_provider(app, namespace=app_name)

    assert await _called_name(server, "one_form") == "one_save_one"
    assert await _called_name(server, "two_form") == "two_save_two"


async def test_alias_does_not_replace_the_functions_own_name(
    save: Callable[[str], str],
):
    app = FastMCPApp("contacts")
    app.tool()(save)
    app.tool("alias")(save)
    _add_form(app, save)

    assert await _called_name(FastMCP("platform", providers=[app])) == "save"


async def test_function_with_only_aliases_reaches_one_of_them(
    save: Callable[[str], str],
):
    app = FastMCPApp("contacts")
    app.tool("first")(save)
    app.tool("second")(save)
    _add_form(app, save)

    assert await _called_name(FastMCP("platform", providers=[app])) == "second"


async def test_wrapper_is_not_confused_with_the_function_it_wraps(
    save: Callable[[str], str],
):
    @functools.wraps(save)
    def audited(name: str) -> str:
        return save(name)

    app = FastMCPApp("contacts")
    app.tool("plain")(save)
    app.tool("audited")(audited)
    _add_form(app, audited)

    assert await _called_name(FastMCP("platform", providers=[app])) == "audited"

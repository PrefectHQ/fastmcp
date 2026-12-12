"""Properties that sanitize to the same Python parameter name (``a-b`` /
``a_b``, ``user.name`` / ``user_name``, and the three-way ``a-b`` / ``a_b`` /
``a_b_2``) must be disambiguated like colliding CLI flags are, not abort the
whole script.

JSON Schema allows such property pairs and OpenAPI routes commonly produce
them; they cannot come from Python signatures, so the regressions use
synthetic ``mcp_types.Tool`` schemas. See #6629.

The executable cases run the generated command through cyclopts with the
flags ``_resolve_tool_param_flags`` assigns, and assert the ``_call_tool``
invocation carries the original schema names — the triage-bot scenario where
a naive suffix used to produce a flag spelling SKILL.md never mentioned.
"""

import ast
import json
import re
from typing import Any

import mcp_types
import pytest

from fastmcp import Client, FastMCP
from fastmcp.cli.generate import (
    _param_to_cli_flag,
    _resolve_tool_param_flags,
    generate_cli_script,
    generate_skill_content,
)


def _tool(*props: tuple[str, dict[str, Any]]) -> mcp_types.Tool:
    return mcp_types.Tool(
        name="do",
        input_schema={
            "type": "object",
            "properties": dict(props),
        },
    )


def _generate(tools: list[mcp_types.Tool]) -> tuple[str, dict[str, Any]]:
    script = generate_cli_script(
        server_name="desktop",
        server_spec="desktop",
        transport_code=repr("http://unused/mcp"),
        extra_imports=set(),
        tools=tools,
    )
    namespace: dict[str, Any] = {"__name__": "generated_cli"}
    exec(compile(script, "<generated>", "exec"), namespace)
    return script, namespace


def _effective_flags(props: dict[str, Any]) -> dict[str, str]:
    return {
        prop: explicit or default
        for prop, (default, explicit) in _resolve_tool_param_flags(props).items()
    }


def test_hyphen_underscore_pair_is_disambiguated() -> None:
    props = {"a-b": {"type": "string"}, "a_b": {"type": "string"}}
    script, _ = _generate([_tool(*props.items())])

    assert "a_b_2" in script
    arguments = script.split("_arguments = {", 1)[1].split("}", 1)[0]
    assert "'a-b':" in arguments
    assert "'a_b':" in arguments


def test_dotted_pair_is_disambiguated() -> None:
    props = {"user.name": {"type": "string"}, "user_name": {"type": "string"}}
    script, _ = _generate([_tool(*props.items())])

    assert "user_name_2" in script
    assert "'user.name':" in script


def test_three_way_collision_keeps_every_property_usable() -> None:
    props = {
        "a-b": {"type": "string"},
        "a_b": {"type": "string"},
        "a_b_2": {"type": "string"},
    }
    script, namespace = _generate([_tool(*props.items())])

    # The real a_b_2 property keeps its natural name; only the colliders get
    # suffixed, and no suffix shadows another property's base name.
    tree = ast.parse(script)
    params: list[str] = []
    for node in ast.walk(tree):
        if isinstance(node, (ast.AsyncFunctionDef, ast.FunctionDef)):
            if node.name.startswith("tool_"):
                params = [a.arg for a in node.args.args + node.args.kwonlyargs]
    assert sorted(params) == ["a_b", "a_b_2", "a_b_3"]


async def test_three_way_collision_round_trips_through_cyclopts() -> None:
    props = {
        "a-b": {"type": "string"},
        "a_b": {"type": "string"},
        "a_b_2": {"type": "string"},
    }
    script, namespace = _generate([_tool(*props.items())])

    flags = _effective_flags(props)
    captured: list[dict[str, Any]] = []

    async def capture(name: str, arguments: dict[str, Any]) -> str:
        captured.append(arguments)
        return "ok"

    namespace["_call_tool"] = capture
    argv = ["call-tool", "do"]
    for prop in ("a-b", "a_b", "a_b_2"):
        argv.extend([flags[prop], f"v-{prop}"])

    await namespace["app"].run_async(argv, result_action="return_value")

    assert len(captured) == 1
    assert captured[0] == {
        "a-b": "v-a-b",
        "a_b": "v-a_b",
        "a_b_2": "v-a_b_2",
    }


def _skill_table_flags(skill_content: str) -> list[str]:
    return re.findall(r"^\| `([^`]+)` \|", skill_content, re.MULTILINE)


@pytest.mark.parametrize("param_name", ["城市", "_", "__", "---"])
async def test_fallback_arg_flag_for_non_ascii_and_underscore_only_param(
    param_name: str,
) -> None:
    """Parameters whose sanitized identifier reduces to empty must register
    ``--arg`` explicitly so cyclopts matches SKILL.md instead of creating ``--``.

    Regression test for #7240.
    """
    props = {param_name: {"type": "string"}}
    assert _param_to_cli_flag(param_name) == "--arg"
    assert _resolve_tool_param_flags(props) == {param_name: ("--arg", "--arg")}

    tool = mcp_types.Tool(
        name="echo",
        input_schema={"type": "object", "properties": props, "required": [param_name]},
    )
    _, namespace = _generate([tool])
    skill = generate_skill_content("weather", "cli.py", [tool])

    assert "call-tool echo --arg <value>" in skill
    assert _skill_table_flags(skill) == ["--arg"]

    captured: list[dict[str, Any]] = []

    async def capture(name: str, arguments: dict[str, Any]) -> None:
        captured.append(arguments)

    namespace["_call_tool"] = capture
    await namespace["app"].run_async(
        ["call-tool", "echo", "--arg", "Paris"],
        exit_on_error=False,
        result_action="return_value",
    )

    assert captured == [{param_name: "Paris"}]


async def test_non_ascii_parameter_end_to_end_through_fastmcp_server(
    capsys: pytest.CaptureFixture[str],
) -> None:
    """End-to-end repro of #7240 against a real FastMCP server."""
    server = FastMCP("Weather")

    @server.tool
    def echo(城市: str) -> str:
        return 城市

    async with Client(server) as client:
        tools = await client.list_tools()

    script = generate_cli_script(
        "Weather", "server.py", repr("http://unused/mcp"), set(), tools
    )
    skill = generate_skill_content("Weather", "cli.py", tools)
    assert "call-tool echo --arg <value>" in skill
    assert _skill_table_flags(skill) == ["--arg"]

    namespace: dict[str, Any] = {"__name__": "generated_cli"}
    exec(compile(script, "<generated>", "exec"), namespace)
    namespace["CLIENT_SPEC"] = server

    await namespace["app"].run_async(
        ["call-tool", "echo", "--arg", "Paris"],
        exit_on_error=False,
        result_action="return_value",
    )

    assert json.loads(capsys.readouterr().out) == {"result": "Paris"}


async def test_non_ascii_parameter_with_defaults_and_non_string_types() -> None:
    """Fallback flags preserve omission, overrides, bool negatives, and JSON decoding."""
    server = FastMCP("UnicodeTypes")
    received: list[dict[str, Any]] = []

    @server.tool
    def configure(
        城市: str = "Tokyo",
        启用: bool = False,
        标签: list[str] = ["a"],
        配置: dict[str, int] | None = None,
    ) -> None:
        received.append({"城市": 城市, "启用": 启用, "标签": 标签, "配置": 配置})

    async with Client(server) as client:
        tools = await client.list_tools()

    script = generate_cli_script(
        "UnicodeTypes", "server.py", repr("http://unused/mcp"), set(), tools
    )
    skill = generate_skill_content("UnicodeTypes", "cli.py", tools)
    assert _skill_table_flags(skill) == ["--arg", "--arg-2", "--arg-3", "--arg-4"]

    namespace: dict[str, Any] = {"__name__": "generated_cli"}
    exec(compile(script, "<generated>", "exec"), namespace)
    namespace["CLIENT_SPEC"] = server

    await namespace["app"].run_async(
        ["call-tool", "configure"],
        exit_on_error=False,
        result_action="return_value",
    )
    await namespace["app"].run_async(
        [
            "call-tool",
            "configure",
            "--arg",
            "Paris",
            "--arg-2",
            "--arg-3",
            "x",
            "--arg-3",
            "y",
            "--arg-4",
            '{"k": 1}',
        ],
        exit_on_error=False,
        result_action="return_value",
    )
    await namespace["app"].run_async(
        [
            "call-tool",
            "configure",
            "--no-arg-2",
            "--empty-arg-3",
            "--arg-4",
            "null",
        ],
        exit_on_error=False,
        result_action="return_value",
    )

    assert received == [
        {"城市": "Tokyo", "启用": False, "标签": ["a"], "配置": None},
        {"城市": "Paris", "启用": True, "标签": ["x", "y"], "配置": {"k": 1}},
        {"城市": "Tokyo", "启用": False, "标签": [], "配置": None},
    ]


@pytest.mark.parametrize(
    ("prop_names", "expected_flags"),
    [
        # Multiple non-ASCII parameters
        (["城市", "国家"], {"城市": "--arg", "国家": "--arg-2"}),
        # Multiple underscore/punctuation-only parameters
        (["_", "__", "---"], {"_": "--arg", "__": "--arg-2", "---": "--arg-3"}),
        # Single non-ASCII alongside an unrelated colliding pair (Pass 1)
        (
            ["城市", "user_id", "userId"],
            {"城市": "--arg", "user_id": "--user-id", "userId": "--userId"},
        ),
        # Literal `arg` keeps `--arg` regardless of declaration order
        (["arg", "城市"], {"arg": "--arg", "城市": "--arg-2"}),
        (["城市", "arg"], {"arg": "--arg", "城市": "--arg-2"}),
        # Avoid colliding with an existing `arg_2` parameter
        (
            ["城市", "arg", "arg_2"],
            {"arg": "--arg", "arg_2": "--arg-2", "城市": "--arg-3"},
        ),
        (
            ["城市", "国家", "arg_2"],
            {"城市": "--arg", "arg_2": "--arg-2", "国家": "--arg-3"},
        ),
        # Reserved/keyword parameters whose Python identifier gets suffixed
        (["json_", "json"], {"json": "--json", "json_": "--json-2"}),
        (["from_", "from"], {"from": "--from", "from_": "--from-2"}),
        # Mixed snake_PascalCase matches cyclopts default_name_transform
        (["foo_Bar", "foo_bar"], {"foo_bar": "--foo-bar", "foo_Bar": "--foo_Bar"}),
    ],
)
async def test_fallback_and_collision_flags_match_skill_and_round_trip(
    prop_names: list[str],
    expected_flags: dict[str, str],
) -> None:
    props = {name: {"type": "string"} for name in prop_names}
    resolved = _resolve_tool_param_flags(props)
    assert {name: flag for name, (flag, _) in resolved.items()} == expected_flags

    tool = mcp_types.Tool(
        name="do",
        input_schema={"type": "object", "properties": props, "required": prop_names},
    )
    _, namespace = _generate([tool])
    skill = generate_skill_content("desktop", "cli.py", [tool])

    assert _skill_table_flags(skill) == [expected_flags[name] for name in prop_names]

    captured: list[dict[str, Any]] = []

    async def capture(name: str, arguments: dict[str, Any]) -> None:
        captured.append(arguments)

    namespace["_call_tool"] = capture
    argv = ["call-tool", "do"]
    expected_args: dict[str, str] = {}
    for index, name in enumerate(prop_names):
        value = f"v-{index}"
        argv.extend([expected_flags[name], value])
        expected_args[name] = value

    await namespace["app"].run_async(
        argv, exit_on_error=False, result_action="return_value"
    )

    assert captured == [expected_args]

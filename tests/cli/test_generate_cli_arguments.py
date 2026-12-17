"""Behavioral tests for arguments passed by generated CLI commands."""

from datetime import date, datetime
from typing import Any
from unittest.mock import AsyncMock

import cyclopts
import mcp_types
import pytest
from packaging.version import Version
from pydantic import Field

from fastmcp import Client, FastMCP
from fastmcp.cli.generate import (
    _resolve_tool_param_flags,
    _tool_function_source,
    generate_cli_script,
    generate_skill_content,
)


@pytest.fixture
def builtin_parameter_suffix() -> str:
    # Exercise the public spelling for each supported parser generation in CI.
    return "-2" if Version(cyclopts.__version__).major < 5 else ""


async def generated_cli(server: FastMCP) -> dict[str, Any]:
    async with Client(server) as client:
        tools = await client.list_tools()
    source = generate_cli_script(
        "profiles", "profiles", repr("http://unused/mcp"), set(), tools
    )
    namespace: dict[str, Any] = {"__name__": "generated_cli"}
    exec(compile(source, "<generated>", "exec"), namespace)
    namespace["CLIENT_SPEC"] = server
    return namespace


@pytest.mark.parametrize("parameter_name", ["help", "version"])
async def test_builtin_flags_do_not_hide_tool_parameters(
    parameter_name: str, builtin_parameter_suffix: str
) -> None:
    server = FastMCP("Reserved flags")
    received: list[str] = []

    @server.tool
    def echo(value: str = Field(alias=parameter_name)) -> None:
        received.append(value)

    async with Client(server) as client:
        tools = await client.list_tools()
    flag, _ = _resolve_tool_param_flags(tools[0].input_schema["properties"])[
        parameter_name
    ]

    namespace = await generated_cli(server)
    expected_flag = f"--{parameter_name}{builtin_parameter_suffix}"
    await namespace["app"].run_async(
        ["call-tool", "echo", expected_flag, "value"], result_action="return_value"
    )

    assert received == ["value"]
    assert flag == expected_flag
    assert flag in generate_skill_content("reserved", "cli.py", tools)


async def test_reserved_flag_suffix_does_not_hide_another_parameter(
    builtin_parameter_suffix: str,
) -> None:
    server = FastMCP("Reserved flag collision")
    received: list[tuple[str, str]] = []

    @server.tool
    def echo(help: str, help_2: str) -> None:
        received.append((help, help_2))

    async with Client(server) as client:
        tools = await client.list_tools()
    flags = _resolve_tool_param_flags(tools[0].input_schema["properties"])
    namespace = await generated_cli(server)
    await namespace["app"].run_async(
        ["call-tool", "echo", flags["help"][0], "first", flags["help_2"][0], "second"],
        result_action="return_value",
    )
    assert received == [("first", "second")]
    assert flags["help"][0] == ("--help-3" if builtin_parameter_suffix else "--help")


def test_reserved_flag_suffix_preserves_existing_collision_assignments(
    builtin_parameter_suffix: str,
) -> None:
    properties = {"help-2": {"type": "string"}, "help_2": {"type": "string"}}
    existing_flags = _resolve_tool_param_flags(properties)
    flags = _resolve_tool_param_flags({"help": {"type": "string"}, **properties})

    assert {name: flags[name] for name in properties} == existing_flags
    assert flags["help"][0] == ("--help-3" if builtin_parameter_suffix else "--help")


@pytest.mark.parametrize(
    ("arguments", "expected"),
    [([], True), (["--help-2"], True), (["--no-help-2"], False)],
)
async def test_reserved_boolean_flag_preserves_values_and_default(
    arguments: list[str], expected: bool, builtin_parameter_suffix: str
) -> None:
    arguments = [
        argument.replace("-2", builtin_parameter_suffix) for argument in arguments
    ]
    server = FastMCP("Reserved boolean flag")
    received: list[bool] = []

    @server.tool
    def echo(help: bool = True) -> None:
        received.append(help)

    namespace = await generated_cli(server)
    await namespace["app"].run_async(
        ["call-tool", "echo", *arguments], result_action="return_value"
    )
    assert len(received) == 1
    assert received[0] is expected


@pytest.mark.parametrize("flag", ["--help", "-h", "--version"])
async def test_builtin_flags_remain_available(
    flag: str, capsys: pytest.CaptureFixture[str], builtin_parameter_suffix: str
) -> None:
    server = FastMCP("Builtin flags")
    received: list[str] = []

    @server.tool
    def echo(version: str) -> None:
        received.append(version)

    namespace = await generated_cli(server)
    # Cyclopts 5 gives a tool's --version parameter precedence. The root
    # version action remains available without sacrificing that parameter.
    arguments = (
        ["--version"]
        if flag == "--version" and not builtin_parameter_suffix
        else ["call-tool", "echo", flag]
    )
    await namespace["app"].run_async(arguments, result_action="return_value")
    assert received == []
    assert capsys.readouterr().out


@pytest.mark.parametrize("parameter_name", ["城市", "___", "☀"])
async def test_parameter_without_ascii_letters_or_digits_uses_fallback(
    parameter_name: str,
) -> None:
    server = FastMCP("Fallback names")
    received: list[str] = []

    @server.tool
    def echo(value: str = Field(alias=parameter_name)) -> None:
        received.append(value)

    async with Client(server) as client:
        tools = await client.list_tools()
    assert "--arg" in generate_skill_content("fallback", "cli.py", tools)

    namespace = await generated_cli(server)
    await namespace["app"].run_async(
        ["call-tool", "echo", "--arg", "Paris"], result_action="return_value"
    )

    assert received == ["Paris"]


async def test_fallback_parameter_flags_do_not_collide() -> None:
    server = FastMCP("Fallback names")
    received: list[tuple[str, str, str]] = []

    @server.tool
    def echo(城市: str, 温度: str, arg: str) -> None:
        received.append((城市, 温度, arg))

    namespace = await generated_cli(server)
    await namespace["app"].run_async(
        [
            "call-tool",
            "echo",
            "--arg",
            "Paris",
            "--arg-2",
            "warm",
            "--arg-3",
            "original",
        ],
        result_action="return_value",
    )

    assert received == [("Paris", "warm", "original")]


@pytest.mark.parametrize(
    ("value", "expected"),
    [("null", None), ("{}", {}), ('{"name":"Alice"}', {"name": "Alice"})],
)
async def test_required_json_parameter_preserves_null(
    value: str, expected: dict[str, str] | None
) -> None:
    server = FastMCP("Profiles")
    received: list[dict[str, str] | None] = []

    @server.tool
    def set_profile(profile: dict[str, str] | None) -> None:
        received.append(profile)

    namespace = await generated_cli(server)
    await namespace["app"].run_async(
        ["call-tool", "set_profile", "--profile", value],
        result_action="return_value",
    )

    assert received == [expected]


@pytest.mark.parametrize("use_default_factory", [False, True])
@pytest.mark.parametrize(
    ("arguments", "expected"),
    [
        ([], {"name": "default"}),
        (["--profile", "null"], None),
        (["--profile", "{}"], {}),
        (["--profile", '{"name":"Alice"}'], {"name": "Alice"}),
    ],
)
async def test_optional_json_parameter_distinguishes_null_from_omission(
    use_default_factory: bool,
    arguments: list[str],
    expected: dict[str, str] | None,
) -> None:
    server = FastMCP("Profiles")
    received: list[dict[str, str] | None] = []
    default = (
        Field(default_factory=lambda: {"name": "default"})
        if use_default_factory
        else {"name": "default"}
    )

    @server.tool
    def set_profile(profile: dict[str, str] | None = default) -> None:
        received.append(profile)

    namespace = await generated_cli(server)
    await namespace["app"].run_async(
        ["call-tool", "set_profile", *arguments], result_action="return_value"
    )

    assert received == [expected]


async def test_json_parameters_do_not_collide_with_argument_dictionary() -> None:
    server = FastMCP("Profiles")
    received: list[tuple[dict[str, str] | None, str]] = []

    @server.tool
    def set_profile(_arguments: dict[str, str] | None, _arguments_: str) -> None:
        received.append((_arguments, _arguments_))

    namespace = await generated_cli(server)
    await namespace["tool_set_profile"](_arguments="null", _arguments_="keep")

    assert received == [(None, "keep")]


@pytest.mark.parametrize("parsed_type", ["string", "object"])
@pytest.mark.parametrize("use_default", [False, True])
async def test_complex_parameter_preserves_parsed_suffix_parameter(
    parsed_type: str, use_default: bool
) -> None:
    metadata_schema: dict[str, Any] = {"type": "object"}
    required = ["metadata_parsed"]
    if use_default:
        metadata_schema["default"] = {"role": "admin"}
    else:
        required.append("metadata")
    tool = mcp_types.Tool(
        name="create_user",
        input_schema={
            "type": "object",
            "properties": {
                "metadata": metadata_schema,
                "metadata_parsed": {"type": parsed_type},
            },
            "required": required,
        },
    )
    script = generate_cli_script(
        server_name="test",
        server_spec="test",
        transport_code="'http://localhost:8000/mcp'",
        extra_imports=set(),
        tools=[tool],
    )
    namespace: dict[str, Any] = {"__name__": "generated_cli"}
    exec(compile(script, "<generated>", "exec"), namespace)
    call_tool = AsyncMock()
    namespace["_call_tool"] = call_tool

    parsed_value = "keep" if parsed_type == "string" else '{"dept": "engineering"}'
    arguments = {"metadata_parsed": parsed_value}
    if not use_default:
        arguments["metadata"] = '{"role": "admin"}'
    await namespace["tool_create_user"](**arguments)

    expected_arguments = {
        "metadata_parsed": (
            "keep" if parsed_type == "string" else {"dept": "engineering"}
        ),
    }
    if not use_default:
        expected_arguments["metadata"] = {"role": "admin"}
    call_tool.assert_awaited_once_with("create_user", expected_arguments)


async def test_parameter_named_json_does_not_break_json_arguments() -> None:
    server = FastMCP("Requests")
    received: list[tuple[dict[str, int], dict[str, str]]] = []

    @server.tool
    def post(json: dict[str, int], headers: dict[str, str]) -> None:
        received.append((json, headers))

    async with Client(server) as client:
        tools = await client.list_tools()
    script = generate_cli_script(
        server_name="requests",
        server_spec="requests",
        transport_code=repr("http://unused/mcp"),
        extra_imports=set(),
        tools=tools,
    )
    namespace: dict[str, Any] = {"__name__": "generated_cli"}
    exec(compile(script, "<generated>", "exec"), namespace)
    namespace["CLIENT_SPEC"] = server

    await namespace["app"].run_async(
        ["call-tool", "post", "--json", '{"a": 1}', "--headers", '{"b": "2"}'],
        result_action="return_value",
    )

    assert received == [({"a": 1}, {"b": "2"})]


@pytest.mark.parametrize(
    ("value", "expected"),
    [
        ("Howdy", "Howdy"),
        ('"Howdy"', "Howdy"),
        ("null", None),
        ('"null"', "null"),
        ("NULL", "NULL"),
        ("123", "123"),
        ("true", "true"),
        ('{"a": 1}', '{"a": 1}'),
        ("", ""),
    ],
)
async def test_optional_string_parameter_takes_plain_text(
    value: str, expected: str | None
) -> None:
    server = FastMCP("Greeter")
    received: list[str | None] = []

    @server.tool
    def greet(greeting: str | None = None) -> None:
        received.append(greeting)

    namespace = await generated_cli(server)
    await namespace["app"].run_async(
        ["call-tool", "greet", "--greeting", value], result_action="return_value"
    )

    assert received == [expected]
    assert type(received[0]) is type(expected)


@pytest.mark.parametrize(
    ("arguments", "expected"),
    [
        ([], ("Hello", "null", "Pal")),
        (
            ["--greeting", "null", "--fallback", "null", "--nickname", "null"],
            (None, None, None),
        ),
        (
            ["--greeting", "Howdy", "--fallback", '"null"', "--nickname", "Bob"],
            ("Howdy", "null", "Bob"),
        ),
    ],
)
async def test_optional_string_parameter_distinguishes_null_from_omission(
    arguments: list[str], expected: tuple[str | None, str | None, str | None]
) -> None:
    server = FastMCP("Greeter")
    received: list[tuple[str | None, str | None, str | None]] = []

    @server.tool
    def greet(
        greeting: str | None = "Hello",
        fallback: str | None = "null",
        nickname: str | None = Field(default_factory=lambda: "Pal"),
    ) -> None:
        received.append((greeting, fallback, nickname))

    namespace = await generated_cli(server)
    await namespace["app"].run_async(
        ["call-tool", "greet", *arguments], result_action="return_value"
    )

    assert received == [expected]
    assert [type(value) for value in received[0]] == [type(value) for value in expected]


@pytest.mark.parametrize(
    ("tool_name", "value", "expected"),
    [
        ("str_or_int", "3", 3),
        ("str_or_int", '"3"', "3"),
        ("int_or_bool", "3", 3),
        ("int_or_bool", "true", True),
        ("int_or_none", "7", 7),
        ("int_or_none", "null", None),
        ("bool_or_none", "false", False),
        ("bool_or_none", "null", None),
    ],
)
async def test_other_unions_take_json_values(
    tool_name: str, value: str, expected: str | int | bool | None
) -> None:
    server = FastMCP("Unions")
    received: list[str | int | bool | None] = []

    @server.tool
    def str_or_int(value: str | int) -> None:
        received.append(value)

    @server.tool
    def int_or_bool(value: int | bool) -> None:
        received.append(value)

    @server.tool
    def int_or_none(value: int | None = 1) -> None:
        received.append(value)

    @server.tool
    def bool_or_none(value: bool | None = True) -> None:
        received.append(value)

    namespace = await generated_cli(server)
    await namespace["app"].run_async(
        ["call-tool", tool_name, "--value", value], result_action="return_value"
    )

    assert received == [expected]
    assert type(received[0]) is type(expected)


@pytest.mark.parametrize(
    "value_schema",
    [
        {"anyOf": [{"type": "string"}, {"type": "null"}]},
        {"anyOf": [{"type": "null"}, {"type": "string", "maxLength": 10}]},
    ],
)
def test_optional_string_any_of_parameter_is_a_plain_flag(
    value_schema: dict[str, Any],
) -> None:
    tool = mcp_types.Tool(
        name="set",
        input_schema={"properties": {"value": {**value_schema, "default": None}}},
    )
    source = _tool_function_source(tool)

    assert "value: Annotated[str | None, cyclopts.Parameter(help='')] = None" in source
    assert "_arguments['value'] = _json_text(_arguments['value'])" in source
    assert "json.loads" not in source
    compile(source, "<test>", "exec")


@pytest.mark.parametrize(
    "value_schema",
    [
        {"anyOf": [{"type": "integer"}, {"type": "null"}]},
        {"anyOf": [{"type": "number"}, {"type": "null"}]},
        {"anyOf": [{"type": "boolean"}, {"type": "null"}]},
        {"anyOf": [{"type": "object"}, {"type": "null"}]},
        {"anyOf": [{"type": "string", "enum": ["red", "green"]}, {"type": "null"}]},
        {"anyOf": [{"type": "string", "const": "red"}, {"type": "null"}]},
        {"anyOf": [{"type": "string"}, {"type": "integer"}]},
        {"anyOf": [{"type": "string"}, {"type": "integer"}, {"type": "null"}]},
        {"anyOf": [True, {"type": "null"}]},
    ],
)
def test_other_any_of_unions_are_parsed_as_json(
    value_schema: dict[str, Any],
) -> None:
    tool = mcp_types.Tool(
        name="set",
        input_schema={"properties": {"value": value_schema}, "required": ["value"]},
    )
    source = _tool_function_source(tool)

    assert "JSON Schema:" in source
    assert "_arguments['value'] = json.loads(_arguments['value'])" in source
    compile(source, "<test>", "exec")


async def test_parameter_named_json_text_does_not_break_optional_strings() -> None:
    server = FastMCP("Notes")
    received: list[tuple[str, str | None]] = []

    @server.tool
    def note(_json_text: str, title: str | None = None) -> None:
        received.append((_json_text, title))

    namespace = await generated_cli(server)
    await namespace["app"].run_async(
        ["call-tool", "note", "--json-text", "body", "--title", '"Hi"'],
        result_action="return_value",
    )

    assert received == [("body", "Hi")]


def test_skill_documents_optional_strings_as_plain_flags() -> None:
    tool = mcp_types.Tool(
        name="greet",
        input_schema={
            "type": "object",
            "properties": {
                "greeting": {
                    "anyOf": [{"type": "string"}, {"type": "null"}],
                    "default": None,
                },
                "count": {
                    "anyOf": [{"type": "integer"}, {"type": "null"}],
                    "default": None,
                },
            },
        },
    )
    content = generate_skill_content("test", "cli.py", [tool])

    assert "| `--greeting` | string \\| null | no |  |" in content
    assert "| `--count` | integer \\| null | no | JSON string |" in content


async def test_skill_and_list_tools_label_unions(
    capsys: pytest.CaptureFixture[str],
) -> None:
    server = FastMCP("Search")

    @server.tool
    def search(
        key: str | int,
        when: date | datetime,
        limit: int | None = None,
        ids: list[int] | None = None,
    ) -> None:
        pass

    async with Client(server) as client:
        content = generate_skill_content("search", "cli.py", await client.list_tools())
    assert "| `--key` | string \\| integer | yes |" in content
    assert "| `--when` | string | yes |" in content
    assert "| `--limit` | integer \\| null | no |" in content
    assert "| `--ids` | array[integer] \\| null | no |" in content

    namespace = await generated_cli(server)
    await namespace["app"].run_async(["list-tools"], result_action="return_value")

    # Rich wraps long lines, so compare with whitespace collapsed.
    listed = " ".join(capsys.readouterr().out.split())
    assert (
        "search(key: string | integer, when: string, "
        "limit: integer | null = ..., ids: array | null = ...)"
    ) in listed

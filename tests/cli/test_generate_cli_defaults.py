import json
from typing import Any

import pytest
from pydantic import SecretStr

from fastmcp import Client, FastMCP
from fastmcp.cli.generate import generate_cli_script


async def generated_app(server: FastMCP) -> Any:
    async with Client(server) as client:
        tools = await client.list_tools()
    source = generate_cli_script(
        "defaults", "defaults", repr("http://unused/mcp"), set(), tools
    )
    namespace: dict[str, Any] = {"__name__": "generated_cli"}
    exec(compile(source, "<generated>", "exec"), namespace)
    namespace["CLIENT_SPEC"] = server
    return namespace["app"]


async def test_generated_cli_does_not_replace_a_secret_default(
    capsys: pytest.CaptureFixture[str],
) -> None:
    server = FastMCP("defaults")

    @server.tool
    def configured(token: SecretStr = SecretStr("example-value")) -> bool:
        return token.get_secret_value() == "example-value"

    app = await generated_app(server)
    await app.run_async(["call-tool", "configured"], result_action="return_value")
    assert json.loads(capsys.readouterr().out) == {"result": True}


async def test_generated_cli_uses_current_server_default(
    capsys: pytest.CaptureFixture[str],
) -> None:
    server = FastMCP("defaults")

    @server.tool(name="revision")
    def before(value: int = 1) -> int:
        return value

    app = await generated_app(server)

    @server.tool(name="revision")
    def after(value: int = 2) -> int:
        return value

    await app.run_async(["call-tool", "revision"], result_action="return_value")
    assert json.loads(capsys.readouterr().out) == {"result": 2}


@pytest.mark.parametrize(
    ("arguments", "expected"),
    [
        ([], [0, True, 3, "default", ["default"], {"original": 1}]),
        (
            [
                "--flag=false",
                "--count",
                "0",
                "--text",
                "",
                "--empty-tags",
                "--data",
                "{}",
            ],
            [0, False, 0, "", [], {}],
        ),
        (["--data", "null"], [0, True, 3, "default", ["default"], None]),
    ],
)
async def test_generated_defaults_preserve_explicit_inputs(
    arguments: list[str], expected: list[Any], capsys: pytest.CaptureFixture[str]
) -> None:
    server = FastMCP("defaults")

    @server.tool
    def record(
        required: int,
        flag: bool = True,
        count: int = 3,
        text: str = "default",
        tags: list[str] = ["default"],
        data: dict[str, int] | None = {"original": 1},
    ) -> list[Any]:
        return [required, flag, count, text, tags, data]

    app = await generated_app(server)
    await app.run_async(
        ["call-tool", "record", "--required", "0", *arguments],
        result_action="return_value",
    )
    assert json.loads(capsys.readouterr().out) == expected


async def test_generated_help_still_shows_advertised_default(
    capsys: pytest.CaptureFixture[str],
) -> None:
    server = FastMCP("defaults")

    @server.tool
    def record(count: int = 3) -> int:
        return count

    app = await generated_app(server)
    app.help_print(["call-tool", "record"])
    assert "default: 3" in capsys.readouterr().out


async def test_generated_cli_imports_with_an_optional_null_parameter(
    capsys: pytest.CaptureFixture[str],
) -> None:
    server = FastMCP("defaults")

    @server.tool
    def nothing(x: None = None) -> bool:
        return x is None

    app = await generated_app(server)
    await app.run_async(["call-tool", "nothing"], result_action="return_value")
    assert json.loads(capsys.readouterr().out) == {"result": True}

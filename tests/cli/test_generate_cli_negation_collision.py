"""A boolean parameter's implicit negation flag must not shadow another
parameter's real name.

JSON Schema allows ``cache: boolean`` next to ``no_cache: string``. Cyclopts
registers ``--cache`` and ``--no-cache`` for the boolean, while the string's own
flag spelling is ``--no-cache`` too, so the two names were resolved
independently and the string was unreachable. See #7522.
"""

from typing import Any

import mcp_types

from fastmcp.cli.generate import _resolve_tool_param_flags, generate_cli_script


def _tool(*props: tuple[str, dict[str, Any]]) -> mcp_types.Tool:
    return mcp_types.Tool(
        name="record",
        input_schema={"type": "object", "properties": dict(props)},
    )


def _generate(tools: list[mcp_types.Tool]) -> tuple[str, dict[str, Any]]:
    script = generate_cli_script(
        server_name="demo",
        server_spec="demo",
        transport_code=repr("http://unused/mcp"),
        extra_imports=set(),
        tools=tools,
    )
    namespace: dict[str, Any] = {"__name__": "generated_cli"}
    exec(compile(script, "<generated>", "exec"), namespace)
    return script, namespace


def _flags(props: dict[str, Any]) -> dict[str, str]:
    return {
        prop: explicit or default
        for prop, (default, explicit) in _resolve_tool_param_flags(props).items()
    }


async def _run(namespace: dict[str, Any], argv: list[str]) -> list[dict[str, Any]]:
    captured: list[dict[str, Any]] = []

    async def capture(name: str, arguments: dict[str, Any]) -> str:
        captured.append(arguments)
        return "ok"

    namespace["_call_tool"] = capture
    await namespace["app"].run_async(
        ["call-tool", "record", *argv],
        result_action="return_value",
        exit_on_error=False,
    )
    return captured


async def test_no_prefixed_parameter_keeps_a_usable_flag() -> None:
    props = {"cache": {"type": "boolean"}, "no_cache": {"type": "string"}}
    _, namespace = _generate([_tool(*props.items())])

    flags = _flags(props)
    assert len(set(flags.values())) == 2

    captured = await _run(namespace, [flags["no_cache"], "reason"])
    assert captured == [{"no_cache": "reason"}]


async def test_boolean_negation_and_positive_flag_still_work() -> None:
    props = {"cache": {"type": "boolean"}, "no_cache": {"type": "string"}}
    _, namespace = _generate([_tool(*props.items())])

    assert await _run(namespace, ["--cache"]) == [{"cache": True}]
    assert await _run(namespace, ["--no-cache"]) == [{"cache": False}]

import io
import json
from typing import Any

import pytest
from rich.console import Console

from fastmcp import Client, FastMCP
from fastmcp.cli import client as client_module


@pytest.mark.parametrize(
    "schema",
    [
        {"type": "object", "additionalProperties": {"type": "integer"}},
        {"type": "object", "properties": {}},
        {},
        {"type": "object", "properties": {"allowed": True, "denied": False}},
        {
            "type": "object",
            "description": "[/schema] :rocket:",
            "additionalProperties": {"type": "integer", "description": "[/schema]"},
        },
    ],
)
def test_print_schema_preserves_complete_schema(
    schema: dict[str, Any], monkeypatch: pytest.MonkeyPatch
) -> None:
    output = io.StringIO()
    monkeypatch.setattr(client_module, "console", Console(file=output, width=1000))
    client_module._print_schema("Output", schema)
    assert json.loads(output.getvalue().split("Output: ", 1)[1]) == schema


async def test_list_schema_flags_include_mapping_schema(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    server = FastMCP("schemas")

    @server.tool
    def counts() -> dict[str, int]:
        return {"one": 1}

    @server.tool(output_schema=None)
    def no_schema() -> str:
        return "hello"

    monkeypatch.setattr(client_module, "resolve_server_spec", lambda *a, **k: "unused")
    monkeypatch.setattr(client_module, "_build_client", lambda *a, **k: Client(server))
    output = io.StringIO()
    monkeypatch.setattr(client_module, "console", Console(file=output, width=1000))
    await client_module.list_command("unused", input_schema=True, output_schema=True)
    text = output.getvalue()
    inputs = [
        json.loads(line.split("Input: ", 1)[1])
        for line in text.splitlines()
        if "Input: " in line
    ]
    outputs = [
        json.loads(line.split("Output: ", 1)[1])
        for line in text.splitlines()
        if "Output: " in line
    ]
    assert len(inputs) == 2
    assert all(schema["properties"] == {} for schema in inputs)
    assert outputs == [{"type": "object", "additionalProperties": {"type": "integer"}}]

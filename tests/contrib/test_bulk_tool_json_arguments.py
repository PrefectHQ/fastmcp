import json
from typing import Any, Literal

import pytest

from fastmcp import Client, FastMCP
from fastmcp.contrib.bulk_tool_caller import BulkToolCaller


def make_server() -> FastMCP:
    server = FastMCP("bulk-json")

    @server.tool
    def echo(value: Any) -> dict[str, Any]:
        if isinstance(value, dict) and value.get("error"):
            raise ValueError("requested failure")
        return {"seen": value}

    BulkToolCaller().register_tools(server)
    return server


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize(
    "value",
    [
        [1, {"flag": False, "count": 0, "missing": None}],
        {"items": [1, 2]},
        False,
        0,
        None,
    ],
    ids=["list", "object", "false", "zero", "null"],
)
async def test_single_bulk_accepts_target_json_arguments(
    mode: Literal["auto", "legacy"], value: Any
) -> None:
    async with Client(make_server(), mode=mode) as client:
        direct = await client.call_tool("echo", {"value": value})
        bulk = await client.call_tool(
            "call_tool_bulk", {"tool": "echo", "tool_arguments": [{"value": value}]}
        )
        mixed = await client.call_tool(
            "call_tools_bulk",
            {"tool_calls": [{"tool": "echo", "arguments": {"value": value}}]},
        )

    assert bulk.structured_content is not None
    assert mixed.structured_content is not None
    (entry,) = bulk.structured_content["result"]
    (mixed_entry,) = mixed.structured_content["result"]
    assert json.dumps(entry["structured_content"], sort_keys=True) == json.dumps(
        direct.structured_content, sort_keys=True
    )
    assert entry["structured_content"] == mixed_entry["structured_content"]
    assert type(entry["arguments"]["value"]) is type(value)
    assert json.dumps(entry["arguments"]["value"], sort_keys=True) == json.dumps(
        value, sort_keys=True
    )
    assert entry["is_error"] is False


@pytest.mark.parametrize("continue_on_error", [True, False])
async def test_nested_arguments_preserve_error_policy_and_order(
    continue_on_error: bool,
) -> None:
    arguments = [{"value": {"error": True}}, {"value": {"items": [1, 2]}}]
    async with Client(make_server()) as client:
        bulk = await client.call_tool(
            "call_tool_bulk",
            {
                "tool": "echo",
                "tool_arguments": arguments,
                "continue_on_error": continue_on_error,
            },
        )
    assert bulk.structured_content is not None
    entries = bulk.structured_content["result"]
    assert len(entries) == (2 if continue_on_error else 1)
    assert entries[0]["is_error"] is True
    assert entries[0]["arguments"] == arguments[0]
    if continue_on_error:
        assert entries[1]["is_error"] is False
        assert entries[1]["arguments"] == arguments[1]
        assert entries[1]["structured_content"] == {"seen": {"items": [1, 2]}}

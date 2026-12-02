from typing import Literal

import pytest

from fastmcp import Client, FastMCP
from fastmcp.tools import Tool
from fastmcp.tools.tool_transform import (
    ArgTransform,
    ArgTransformConfig,
    ToolTransformConfig,
)


@pytest.mark.parametrize("factory", ["direct", "config"])
@pytest.mark.parametrize("count", [2, 3])
async def test_none_argument_names_keep_original_names(
    factory: Literal["direct", "config"], count: int
) -> None:
    def total(first: int, second: int, third: int = 0) -> int:
        return first + second + third

    parent = Tool.from_function(total)
    names = ["first", "second", "third"][:count]
    if factory == "direct":
        transformed = Tool.from_tool(
            parent,
            transform_args={
                name: ArgTransform(name=None, description=f"The {name} value")
                for name in names
            },
        )
    else:
        transformed = ToolTransformConfig(
            arguments={
                name: ArgTransformConfig(name=None, description=f"The {name} value")
                for name in names
            }
        ).apply(parent)
    server = FastMCP("none-names")
    server.add_tool(transformed)

    async with Client(server) as client:
        (listed,) = await client.list_tools()
        assert set(listed.input_schema["properties"]) == {"first", "second", "third"}
        for name in names:
            assert (
                listed.input_schema["properties"][name]["description"]
                == f"The {name} value"
            )
        result = await client.call_tool("total", {"first": 2, "second": 3})

    assert result.data == 5


def test_none_name_still_rejects_effective_name_collision() -> None:
    def total(first: int, second: int) -> int:
        return first + second

    with pytest.raises(ValueError, match="same names: first"):
        Tool.from_tool(
            Tool.from_function(total),
            transform_args={
                "first": ArgTransform(name=None),
                "second": ArgTransform(name="first"),
            },
        )

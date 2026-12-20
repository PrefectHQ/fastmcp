"""Writes what python FastMCP answers for the changed tools in `mount_tests.zig`:

uv run --with fastmcp python src/testdata/tool_changes.py > src/testdata/tool_changes.txt
"""

import asyncio, json, logging

logging.disable(logging.CRITICAL)
from fastmcp import FastMCP, Client
from fastmcp.server.transforms import ToolTransform
from fastmcp.tools.tool_transform import ToolTransformConfig, ArgTransformConfig
from typing import Annotated
from pydantic import Field


def cfg():
    return ToolTransform(
        {
            "add": ToolTransformConfig(
                name="sum",
                description="Sums.",
                title="T",
                tags={"new"},
                arguments={
                    "a": ArgTransformConfig(name="left", description="the left"),
                    "b": ArgTransformConfig(default=5),
                    "c": ArgTransformConfig(hide=True, default=100),
                    "d": ArgTransformConfig(hide=True),
                },
            ),
            "need": ToolTransformConfig(arguments={"x": ArgTransformConfig(hide=True)}),
            "opt": ToolTransformConfig(
                arguments={"n": ArgTransformConfig(required=True, examples=[1, 2])},
                version="3",
            ),
            "ghost": ToolTransformConfig(
                arguments={"zz": ArgTransformConfig(name="y")}
            ),
            "gone": ToolTransformConfig(name="other"),
            "off": ToolTransformConfig(enabled=False),
        }
    )


def build():
    m = FastMCP("t")

    @m.tool
    def add(
        a: Annotated[int, Field(description="first", ge=0)],
        b: int,
        c: int = 0,
        d: int = 1,
    ) -> int:
        return a * 1000 + b * 10 + c + d

    @m.tool
    def need(x: int) -> int:
        return x

    @m.tool(version="1", tags={"old"})
    def opt(n: int = 7) -> str:
        return f"n={n}"

    @m.tool
    def ghost(y: int) -> int:
        return y

    @m.tool
    def off() -> int:
        return 1

    @m.tool
    def plain(s: str) -> str:
        return s

    m.add_transform(cfg())
    return m


async def main():
    async with Client(build()) as c:
        for t in await c.list_tools():
            print(
                "tool",
                json.dumps(
                    {
                        k: v
                        for k, v in t.model_dump(
                            by_alias=True, exclude_none=True, mode="json"
                        ).items()
                        if k != "outputSchema"
                    },
                    sort_keys=True,
                    separators=(",", ":"),
                ),
            )
        for name, args, v in [
            ("sum", {"left": 1}, None),
            ("sum", {"left": 1, "b": 2}, None),
            ("sum", {"left": "3"}, None),
            ("sum", {"a": 1}, None),
            ("sum", {"left": 1, "c": 1}, None),
            ("sum", {}, None),
            ("add", {"a": 1, "b": 1}, None),
            ("need", {"x": 1}, None),
            ("opt", {}, None),
            ("opt", {"n": 2}, None),
            ("opt", {"n": 2}, "3"),
            ("opt", {"n": 2}, "1"),
            ("ghost", {"y": 1}, None),
            ("off", {}, None),
            ("plain", {"s": "x"}, None),
        ]:
            try:
                r = await c.call_tool_mcp(
                    name, args, meta={"fastmcp": {"version": v}} if v else None
                )
                print("call", name, json.dumps(args), v, r.content[0].text)
            except Exception as e:
                print("call", name, json.dumps(args), v, e)


asyncio.run(main())

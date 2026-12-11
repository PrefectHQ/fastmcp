# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Write Python FastMCP's tool result shapes for Go's interop test."""

import asyncio
import json

from fastmcp.tools import Tool


async def text() -> str:
    return "hello"


async def boolean() -> bool:
    return True


async def number() -> int:
    return 42


async def array() -> list[str]:
    return ["a", "b"]


async def nullable() -> int | None:
    return None


async def object_result() -> dict[str, int]:
    return {"count": 2}


async def main() -> None:
    results = {}
    for fn in (text, boolean, number, array, nullable, object_result):
        tool = Tool.from_function(fn)
        result = await tool.run({})
        results[fn.__name__] = {
            "content": [item.model_dump(mode="json", exclude_none=True) for item in result.content],
            "structuredContent": result.structured_content,
            "meta": result.meta,
            "wrap": bool(tool.output_schema and tool.output_schema.get("x-fastmcp-wrap-result")),
        }
    print(json.dumps(results, sort_keys=True, separators=(",", ":")))


asyncio.run(main())

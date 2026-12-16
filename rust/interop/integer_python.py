# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Report which JSON numbers Python FastMCP accepts for an integer argument."""

import asyncio
import json

from fastmcp import Client, FastMCP


async def main() -> None:
    server = FastMCP("integers")

    @server.tool
    async def echo(count: int) -> int:
        return count

    results = {}
    async with Client(server) as client:
        for number in (
            "3",
            "3.0",
            "-3.0",
            "-0.0",
            "1e2",
            "3.5",
            "1e30",
            "-9223372036854775808.0",
            "9223372036854775808.0",
        ):
            result = await client.call_tool(
                "echo", {"count": json.loads(number)}, raise_on_error=False
            )
            if result.is_error:
                results[number] = None
            else:
                value = result.structured_content["result"]
                assert type(value) is int
                results[number] = value
    print(json.dumps(results))


asyncio.run(main())

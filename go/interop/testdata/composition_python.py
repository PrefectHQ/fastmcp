# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP client for the Go composition interop test.

interop/composition_python_test.go runs this script with `uv run --script`:

    composition_python.py <command> [args...]

It starts the Go gateway with the command, lists its tools, resources,
templates, and prompts, calls the mounted components by their public
names, and prints what it saw as JSON.
"""

import asyncio
import json
import sys

from fastmcp import Client
from fastmcp.client.transports import StdioTransport


async def run(command: str, args: list[str]) -> None:
    transport = StdioTransport(command=command, args=args, env={"FASTMCP_INTEROP_SERVE_COMPOSITION": "1"})
    async with Client(transport) as client:
        seen = {
            "tools": sorted(t.name for t in await client.list_tools()),
            "resources": sorted(str(r.uri) for r in await client.list_resources()),
            "templates": sorted(t.uriTemplate for t in await client.list_resource_templates()),
            "prompts": sorted(p.name for p in await client.list_prompts()),
        }
        seen["weather_forecast"] = (await client.call_tool("weather_forecast", {"city": "Oslo"})).content[0].text
        seen["outlook"] = (await client.call_tool("outlook", {"city": "Lima"})).content[0].text
        seen["weather_link"] = str((await client.call_tool("weather_link")).content[0].uri)
        for uri in ["data://weather/cities", "data://weather/cities/Rome"]:
            seen[uri] = (await client.read_resource(uri))[0].text
        prompt = await client.get_prompt("weather_brief", {"city": "Kyiv"})
        seen["weather_brief"] = prompt.messages[0].content.text
    print(json.dumps(seen), flush=True)


if __name__ == "__main__":
    asyncio.run(run(sys.argv[1], sys.argv[2:]))

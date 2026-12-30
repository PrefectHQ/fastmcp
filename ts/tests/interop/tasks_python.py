"""Run a TypeScript server's task tools from the Python client and print the results as JSON."""

import asyncio
import json
import sys

from fastmcp_tasks.client import call_tool_task

from fastmcp import Client


async def main(url: str) -> None:
    async def answer(message, response_type, params, context):
        return {"name": message.removeprefix("Name for ")}

    async with Client(url, elicitation_handler=answer) as client:
        built = await client.call_tool("build", {"target": "docs"})
        asked = await client.call_tool("ask")
        waiting = await call_tool_task(client, "wait")
        await waiting.cancel()
        cancelled = await waiting.status()
        print(json.dumps([built.data, asked.data, cancelled.status]))


asyncio.run(main(sys.argv[1]))

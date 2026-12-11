# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8", "fastmcp-tasks==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP client for the Go tasks extension's interop test.

interop/tasks_python_test.go runs this script with `uv run --script`:

    tasks_python_client.py stdio <command> [args...]
    tasks_python_client.py http <url>

It connects to the Go server, drives its tools' background tasks the
way FastMCP's tasks client does, and prints what each returned as JSON.
"""

import asyncio
import json
import sys

from fastmcp import Client
from fastmcp.client.transports import StdioTransport
from fastmcp_tasks import call_tool_task


async def elicit(message, response_type, params, context):
    if message == "Who is there?":
        return {"name": "Ada"}
    return {"value": message.removesuffix("?").lower()}


async def run(target) -> None:
    results = {}
    async with Client(target, elicitation_handler=elicit) as client:
        # call_tool follows a task to its result, answering its input.
        for tool, args in [("sum", {"a": 2, "b": 3}), ("greet", {}), ("pair", {})]:
            result = await client.call_tool(tool, args)
            results[tool] = result.content[0].text

        waiting = await call_tool_task(client, "wait")
        results["wait started"] = (await waiting.status()).status
        await waiting.cancel()
        results["wait cancelled"] = (await waiting.wait()).status

        refused = await call_tool_task(client, "refuse", raise_on_error=False)
        final = await refused.wait()
        results["refuse"] = f"{final.status} {final.error['code']} {final.error['message']}"

        parked = await call_tool_task(client, "greet")
        asked = await parked.wait(state="input_required")
        (request,) = asked.input_requests.values()
        results["greet asks"] = request["params"]["message"]
        results["greet answered"] = (await parked.result()).content[0].text
    print(json.dumps(results), flush=True)


if __name__ == "__main__":
    if sys.argv[1] == "stdio":
        transport = StdioTransport(command=sys.argv[2], args=sys.argv[3:], env={"FASTMCP_INTEROP_SERVE_TASKS": "1"})
        asyncio.run(run(transport))
    else:
        asyncio.run(run(sys.argv[2]))

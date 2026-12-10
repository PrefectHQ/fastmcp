# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP client for the Go input request interop test.

interop/input_python_test.go runs this script with `uv run --script`:

    input_python.py <command> [args...]

It starts the Go server with the command, answers every input request the
server makes the way a person would, calls each tool, the prompt, and the
resource the Go server serves, and prints what they returned as JSON, with
the requests the client was asked for each one, in order.
"""

import asyncio
import json
import sys

from fastmcp import Client
from fastmcp.client.elicitation import ElicitResult
from fastmcp.client.transports import StdioTransport

ASKED = []


async def elicit(message, response_type, params, context):
    ASKED.append({"mode": params.mode, "message": message})
    if params.mode == "url":
        return ElicitResult(action="accept")
    if message == "Skip this one":
        return ElicitResult(action="decline")
    properties = params.requested_schema["properties"]
    if "value" in properties:
        field = properties["value"]
        if field.get("type") == "array":
            return {"value": [option["const"] for option in field["items"]["anyOf"][:2]]}
        if "oneOf" in field:
            return {"value": field["oneOf"][-1]["const"]}
        return {"value": {"boolean": True, "integer": 7, "string": "Ada"}[field["type"]]}
    return {
        "title": "Login fails",
        "contact": "ada@example.com",
        "priority": properties["priority"]["oneOf"][1]["const"],
        "areas": ["api", "docs"],
        "severity": 4,
    }


async def sample(messages, params, context):
    return "echo " + messages[0].content.text


async def run(command: str, args: list[str]) -> None:
    transport = StdioTransport(command=command, args=args, env={"FASTMCP_INTEROP_SERVE_INPUT": "1"})
    results = {}
    async with Client(
        transport,
        elicitation_handler=elicit,
        sampling_handler=sample,
        roots=["file:///work", "file:///home"],
    ) as client:
        for tool in ["form", "confirm", "choice", "choices", "declined", "url", "sample", "roots", "everything"]:
            result = await client.call_tool(tool)
            results["tool " + tool] = result.content[0].text
        prompt = await client.get_prompt("review")
        results["prompt review"] = prompt.messages[0].content.text
        resource = await client.read_resource("notes://today")
        results["resource notes"] = resource[0].text
    print(json.dumps({"results": results, "asked": ASKED}), flush=True)


if __name__ == "__main__":
    asyncio.run(run(sys.argv[1], sys.argv[2:]))

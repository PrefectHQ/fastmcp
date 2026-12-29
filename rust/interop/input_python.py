# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP client for the Rust input interop test.

crates/fastmcp-sdk/tests/interop_input_python.rs runs this script with
`uv run --script` against a fastmcp-sdk server it serves over HTTP:

    input_python.py <url>
        Connects with a client that answers every kind of input request:
        forms (titled choices, multi-select, limits), URL elicitation,
        sampling, and roots.  It calls the server's tools, a prompt, and a
        resource that ask, and prints a JSON object with each call's text
        and what the client was asked.

The client's own form validation checks each accepted answer against the
schema that fastmcp-sdk sent.
"""

import asyncio
import json
import sys

from fastmcp import Client
from fastmcp.client.elicitation import ElicitResult
from mcp_types import ElicitRequestFormParams, ElicitRequestURLParams

asked = []

TICKET = {
    "title": "Login fails",
    "contact": "ada@example.com",
    "priority": "High",
    "areas": ["Low"],
    "severity": 2,
}


async def elicitation(message, response_type, params, context):
    if isinstance(params, ElicitRequestURLParams):
        asked.append({"message": message, "url": params.url})
        return {"action": "accept"}
    assert isinstance(params, ElicitRequestFormParams)
    asked.append({"message": message, "properties": sorted(params.requested_schema["properties"])})
    answers = {
        "Describe it": TICKET,
        "Where?": {"value": "stg"},
        "Which?": {"value": ["ui", "api"]},
        "Sure?": {"value": True},
        "Who?": {"name": "Ada"},
        "What is your name?": {"name": "Ada"},
    }
    return ElicitResult(action="accept", content=answers[message])


async def sampling(messages, params, context):
    asked.append({"sampling": messages[0].content.text})
    return "Paris"


def text(result):
    return result.content[0].text


async def run(url: str) -> None:
    roots = ["file:///work/a", "file:///work/b"]
    async with Client(url, elicitation_handler=elicitation, sampling_handler=sampling, roots=roots) as client:
        out = {}
        for tool in ("form", "choice", "choices", "confirm", "url", "sample", "roots", "multiple"):
            out[tool] = text(await client.call_tool(tool, {}))
        prompt = await client.get_prompt("greet")
        out["prompt"] = prompt.messages[0].content.text
        resource = await client.read_resource("note://7")
        out["resource"] = resource[0].text
    out["asked"] = sorted(asked, key=json.dumps)
    print(json.dumps(out), flush=True)


if __name__ == "__main__":
    asyncio.run(run(sys.argv[1]))

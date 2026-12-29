# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8", "fastmcp-tasks==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Drive the Rust conformance server's background tasks over stdio."""

import asyncio
import json
import sys

from fastmcp import Client
from fastmcp.client.transports import StdioTransport
from fastmcp_tasks import call_tool_task


async def elicit(message, response_type, params, context):
    assert message == "Confirm deletion of notes.txt?"
    return {"confirmation": "yes"}


async def main():
    transport = StdioTransport(
        command=sys.argv[1], args=[], env={"FASTMCP_TRANSPORT": "stdio"}
    )
    async with Client(transport, elicitation_handler=elicit) as client:
        quick = await call_tool_task(client, "slow_compute", {"seconds": 0, "label": "sum"})
        result = await quick.result()
        question = await call_tool_task(client, "confirm_delete", {"filename": "notes.txt"})
        await question.wait(state="input_required")
        answer = await question.result()
        waiting = await call_tool_task(client, "slow_compute", {"seconds": 120})
        await waiting.cancel()
        cancelled = await waiting.wait()
        refused = await call_tool_task(client, "protocol_error_job", raise_on_error=False)
        failed = await refused.wait()

    print(json.dumps({
        "result": result.content[0].text,
        "answer": answer.content[0].text,
        "cancel": cancelled.status,
        "failure": [failed.error["code"], failed.error["message"]],
    }))


if __name__ == "__main__":
    asyncio.run(main())

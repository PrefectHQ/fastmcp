# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP on either side of a proxy, for interop/proxy_python_test.go.

    proxy_python.py serve
        Serves a backend over Streamable HTTP on a port the operating system
        picks, and prints the port on its first line of standard output, for
        the Go proxy to forward to. Its tools:
            work     reports progress, logs, and returns "Sunny in <city>".
            ask      asks the client for a string, by returning an
                     InputRequiredResult, and returns it.
            tenant   returns the X-Tenant header of its request.
        It also serves data://cities, data://cities/{city}, and the prompt
        brief.

    proxy_python.py stdio
        Serves the same backend on standard input and output.

    proxy_python.py proxy <command> [args...]
        Starts the Go backend with the command, fronts it with Python
        FastMCP's create_proxy, calls it through the proxy with an in-memory
        client, and prints what it saw as JSON.
"""

import asyncio
import json
import sys

import uvicorn
from fastmcp import Client, Context, FastMCP
from fastmcp.client.transports import StdioTransport
from fastmcp.server import create_proxy
from mcp.types import ElicitRequest, ElicitRequestFormParams, InputRequiredResult


def backend() -> FastMCP:
    mcp = FastMCP("Python Backend", instructions="Served by Python behind a proxy.")

    @mcp.tool
    async def work(ctx: Context, city: str) -> str:
        await ctx.report_progress(1, 2, "half")
        await ctx.info(f"working on {city}")
        return f"Sunny in {city}"

    @mcp.tool
    async def ask(ctx: Context, question: str) -> str | InputRequiredResult:
        responses = ctx.input_responses
        if responses is None:
            return InputRequiredResult(
                result_type="input_required",
                input_requests={
                    "value": ElicitRequest(
                        method="elicitation/create",
                        params=ElicitRequestFormParams(
                            message=question,
                            requested_schema={
                                "type": "object",
                                "properties": {"value": {"type": "string"}},
                                "required": ["value"],
                            },
                        ),
                    )
                },
            )
        answer = responses["value"]
        return f"{answer.action}: {(answer.content or {}).get('value')}"

    @mcp.tool
    async def tenant() -> str:
        from fastmcp.server.dependencies import get_http_headers

        return get_http_headers().get("x-tenant", "")

    @mcp.resource("data://cities")
    def cities() -> str:
        return "London, Paris"

    @mcp.resource("data://cities/{city}")
    def city(city: str) -> str:
        return f"About {city}"

    @mcp.prompt
    def brief(city: str) -> str:
        return f"Brief for {city}"

    return mcp


async def serve() -> None:
    config = uvicorn.Config(backend().http_app(), host="127.0.0.1", port=0, log_level="warning")
    server = uvicorn.Server(config)
    serving = asyncio.create_task(server.serve())
    while not server.started:
        await asyncio.sleep(0.05)
    print(server.servers[0].sockets[0].getsockname()[1], flush=True)
    await serving


async def proxy(command: str, args: list[str]) -> None:
    transport = StdioTransport(command=command, args=args, env={"FASTMCP_INTEROP_SERVE_PROXY_BACKEND": "1"})
    front = create_proxy(transport, name="Python Proxy")
    progress: list[str] = []
    logs: list[str] = []

    async def on_progress(value: float, total: float | None, message: str | None) -> None:
        progress.append(message or "")

    async def on_log(message) -> None:
        data = message.data
        logs.append(data.get("msg") if isinstance(data, dict) else str(data))

    async with Client(front, progress_handler=on_progress, log_handler=on_log) as client:
        seen = {
            "tools": sorted(t.name for t in await client.list_tools()),
            "resources": sorted(str(r.uri) for r in await client.list_resources()),
            "templates": sorted(t.uri_template for t in await client.list_resource_templates()),
            "prompts": sorted(p.name for p in await client.list_prompts()),
        }
        seen["work"] = (await client.call_tool("work", {"city": "Oslo"})).content[0].text
        seen["data://cities"] = (await client.read_resource("data://cities"))[0].text
        seen["data://cities/Rome"] = (await client.read_resource("data://cities/Rome"))[0].text
        seen["brief"] = (await client.get_prompt("brief", {"city": "Kyiv"})).messages[0].content.text
        failed = await client.call_tool("fail", {}, raise_on_error=False)
        seen["fail"] = failed.is_error
    seen["progress"] = progress
    seen["logs"] = logs
    print(json.dumps(seen), flush=True)


if __name__ == "__main__":
    try:
        if sys.argv[1] == "serve":
            asyncio.run(serve())
        elif sys.argv[1] == "stdio":
            backend().run(show_banner=False)
        else:
            asyncio.run(proxy(sys.argv[2], sys.argv[3:]))
    except (KeyboardInterrupt, asyncio.CancelledError):
        # The test stops the server with an interrupt.
        pass

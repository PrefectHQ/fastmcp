# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8", "opentelemetry-sdk"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP peer for the Rust telemetry interop tests.

crates/fastmcp-sdk-otel/tests/interop_python.rs runs this script with
`uv run --script`:

    otel_python.py serve-and-call <spans>
        Serves the test components over HTTP on a free local port, sends
        them the test requests with Python's client over HTTP, and appends
        each span the client and the server record to the file spans, one
        JSON object per line.

    otel_python.py call <url> <spans>
        Sends the test requests to the server at url with Python's client,
        and appends each span the client records to the file spans.

The components and the requests must stay equal to those in
interop_python.rs.
"""

import asyncio
import json
import socket
import sys

from opentelemetry import trace
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import (
    SimpleSpanProcessor,
    SpanExporter,
    SpanExportResult,
)


class JSONLinesExporter(SpanExporter):
    """Appends each span to a file as one JSON object per line."""

    def __init__(self, path: str) -> None:
        self.path = path

    def export(self, spans) -> SpanExportResult:
        with open(self.path, "a") as f:
            for span in spans:
                f.write(json.dumps(describe(span)) + "\n")
        return SpanExportResult.SUCCESS


def describe(span) -> dict:
    parent = span.parent
    return {
        "name": span.name,
        "kind": span.kind.name.lower(),
        "scope": span.instrumentation_scope.name if span.instrumentation_scope else "",
        "attributes": dict(span.attributes or {}),
        "status": span.status.status_code.name.lower(),
        "description": span.status.description or "",
        "events": [
            {"name": e.name, "attributes": dict(e.attributes or {})}
            for e in span.events
        ],
        "links": [dict(link.attributes or {}) for link in span.links],
        "trace_id": format(span.context.trace_id, "032x"),
        "span_id": format(span.context.span_id, "016x"),
        "parent_span_id": format(parent.span_id, "016x") if parent else "",
    }


def install(path: str) -> None:
    provider = TracerProvider()
    provider.add_span_processor(SimpleSpanProcessor(JSONLinesExporter(path)))
    trace.set_tracer_provider(provider)


def server():
    from fastmcp import FastMCP
    from fastmcp.exceptions import ToolError

    mcp = FastMCP("test-server", mask_error_details=True)

    @mcp.tool()
    def greet(name: str) -> str:
        return f"Hello, {name}!"

    @mcp.tool()
    def failing_tool() -> str:
        raise ValueError("password=hunter2")

    @mcp.tool()
    def refusing_tool() -> str:
        raise ToolError("Something went wrong")

    @mcp.resource("config://app")
    def config() -> str:
        return "app_config_data"

    @mcp.resource("users://{user_id}/profile")
    def profile(user_id: str) -> str:
        return f"profile for {user_id}"

    @mcp.prompt()
    def greeting(name: str) -> str:
        return f"Hello, {name}!"

    child = FastMCP("child-server")

    @child.tool()
    def child_tool() -> str:
        return "child result"

    @child.resource("items://{item_id}")
    def item(item_id: str) -> str:
        return f"item {item_id}"

    mcp.mount(child, namespace="child")

    vault = FastMCP("vault", mask_error_details=True)

    @vault.tool()
    def unlock() -> str:
        raise ValueError("password=hunter2")

    mcp.mount(vault, namespace="vault")

    return mcp


async def send_requests(url: str) -> None:
    from fastmcp import Client

    async with Client(url) as c:
        await c.call_tool("greet", {"name": "World"})
        await c.read_resource("config://app")
        await c.read_resource("users://123/profile")
        await c.get_prompt("greeting", {"name": "World"})
        await c.list_tools()
        await c.call_tool("child_child_tool", {})
        await c.read_resource("items://child/7")
        try:
            await c.call_tool("vault_unlock", {})
        except Exception:
            pass
        try:
            await c.call_tool("failing_tool", {})
        except Exception:
            pass
        try:
            await c.call_tool("refusing_tool", {})
        except Exception:
            pass
        try:
            await c.read_resource("missing://x")
        except Exception:
            pass


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


async def serve_and_call(path: str) -> None:
    install(path)
    port = free_port()
    serving = asyncio.create_task(
        server().run_http_async(host="127.0.0.1", port=port, show_banner=False)
    )
    for _ in range(200):
        try:
            _, writer = await asyncio.open_connection("127.0.0.1", port)
            writer.close()
            break
        except OSError:
            await asyncio.sleep(0.05)
    await send_requests(f"http://127.0.0.1:{port}/mcp")
    serving.cancel()


async def call(url: str, path: str) -> None:
    install(path)
    await send_requests(url)


if __name__ == "__main__":
    if sys.argv[1] == "serve-and-call":
        asyncio.run(serve_and_call(sys.argv[2]))
    else:
        asyncio.run(call(sys.argv[2], sys.argv[3]))

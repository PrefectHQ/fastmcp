# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8", "opentelemetry-sdk"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP peer for the Go telemetry interop tests.

otel/interop_python_test.go runs this script with `uv run --script`:

    otel_python.py serve <spans>
        Serves the test components over stdio, and appends each span
        FastMCP records to the file spans, one JSON object per line.

    otel_python.py client <spans> <command> [args...]
        Starts the Go server with the command, sends it the test requests
        with Python's client, and appends each span the client records to
        the file spans. The Go server gets FASTMCP_INTEROP_SERVE_OTEL set
        to the value of FASTMCP_INTEROP_OTEL_SPANS, the file it writes its
        own spans to.

The server mounts a child server in the namespace child, and a server
that masks error details in the namespace vault. Both record
with the OpenTelemetry SDK and a span processor that writes
each span as it ends, so nothing waits for the process to exit. The
components and the requests must stay equal to those in
interop_python_test.go.
"""

import asyncio
import json
import os
import sys

from opentelemetry import trace
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import SimpleSpanProcessor, SpanExporter, SpanExportResult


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
        "events": [{"name": e.name, "attributes": dict(e.attributes or {})} for e in span.events],
        "links": [dict(link.attributes or {}) for link in span.links],
        "trace_id": format(span.context.trace_id, "032x"),
        "span_id": format(span.context.span_id, "016x"),
        "parent_span_id": format(parent.span_id, "016x") if parent else "",
    }


def install(path: str) -> None:
    provider = TracerProvider()
    provider.add_span_processor(SimpleSpanProcessor(JSONLinesExporter(path)))
    trace.set_tracer_provider(provider)


def serve(path: str) -> None:
    install(path)
    from fastmcp import FastMCP

    mcp = FastMCP("test-server")

    @mcp.tool()
    def greet(name: str) -> str:
        return f"Hello, {name}!"

    @mcp.tool()
    def failing_tool() -> str:
        raise ValueError("Something went wrong")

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

    mcp.mount(child, namespace="child")

    vault = FastMCP("vault", mask_error_details=True)

    @vault.tool()
    def unlock() -> str:
        raise ValueError("password=hunter2")

    mcp.mount(vault, namespace="vault")

    mcp.run(transport="stdio", show_banner=False)


async def client(path: str, command: str, args: list[str]) -> None:
    install(path)
    from fastmcp import Client
    from fastmcp.client.transports import StdioTransport

    # The Go server writes its spans to the file the test names.
    go_spans = os.environ["FASTMCP_INTEROP_OTEL_SPANS"]
    transport = StdioTransport(command=command, args=args, env={"FASTMCP_INTEROP_SERVE_OTEL": go_spans})
    async with Client(transport) as c:
        await c.call_tool("greet", {"name": "World"})
        await c.read_resource("config://app")
        await c.read_resource("users://123/profile")
        await c.get_prompt("greeting", {"name": "World"})
        await c.list_tools()
        await c.call_tool("child_child_tool", {})
        try:
            await c.call_tool("vault_unlock", {})
        except Exception:
            pass
        try:
            await c.call_tool("failing_tool", {})
        except Exception:
            pass
        try:
            await c.read_resource("missing://x")
        except Exception:
            pass


if __name__ == "__main__":
    if sys.argv[1] == "serve":
        serve(sys.argv[2])
    else:
        asyncio.run(client(sys.argv[2], sys.argv[3], sys.argv[4:]))

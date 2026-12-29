# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""The Python backend and proxy for the two stdio proxy interop tests."""

import sys

from fastmcp import FastMCP
from fastmcp.client.transports import StdioTransport
from fastmcp.server import create_proxy


def backend() -> FastMCP:
    server = FastMCP("python")

    @server.tool
    def forecast(city: str) -> str:
        return f"sunny in {city}"

    return server


def proxy(program: str) -> FastMCP:
    transport = StdioTransport(command=program, args=[])
    return create_proxy(transport)


if __name__ == "__main__":
    server = proxy(sys.argv[1]) if len(sys.argv) > 1 else backend()
    server.run(transport="stdio", show_banner=False)

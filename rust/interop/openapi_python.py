# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Replay Python FastMCP's OpenAPI listings and calls against the fixtures.

The document and request cases come from fastmcp-go/openapi/testdata.
Run `uv run --script interop/openapi_python.py` to check the recordings
used by fastmcp-sdk-openapi. The transport answers each call in memory.
"""

import asyncio
import json
import re
import logging
from pathlib import Path

import httpx2
from fastmcp import Client, FastMCP
from fastmcp.server.providers.openapi import MCPType, RouteMap

HERE = Path(__file__).resolve().parents[1] / "crates/fastmcp-sdk-openapi/tests/testdata"

CONFIGS = {
    "default": {},
    "components": {
        "route_maps": [
            RouteMap(methods=["DELETE"], mcp_type=MCPType.EXCLUDE),
            RouteMap(
                methods=["GET"],
                pattern=re.compile(r"\{"),
                mcp_type=MCPType.RESOURCE_TEMPLATE,
                mcp_tags={"templated"},
            ),
            RouteMap(methods=["GET"], mcp_type=MCPType.RESOURCE),
        ],
        "tags": {"api"},
    },
}


def dump(items):
    return [item.model_dump(mode="json", by_alias=True, exclude_none=True) for item in items]


async def components(spec, options):
    client = httpx2.AsyncClient(base_url="http://api.test")
    server = FastMCP.from_openapi(spec, client=client, **options)
    async with Client(server) as c:
        return {
            "tools": dump(await c.list_tools()),
            "resources": dump(await c.list_resources()),
            "resourceTemplates": dump(await c.list_resource_templates()),
        }


def case_body(response):
    # A long body is generated, to keep cases.json readable.
    if response["body"] == "LONG":
        return "\u00e9" * 1200
    return response["body"]


def recorded(request):
    headers = {
        k: v
        for k, v in request.headers.items()
        if k.startswith("x-") or k in ("cookie", "content-type")
    }
    body = request.content.decode("latin-1")
    boundary = re.search(r"boundary=([^;]+)", headers.get("content-type", ""))
    if boundary:
        body = body.replace(boundary.group(1), "BOUNDARY")
        headers["content-type"] = headers["content-type"].replace(boundary.group(1), "BOUNDARY")
    return {"method": request.method, "url": str(request.url), "headers": headers, "body": body}


async def call(spec, case):
    sent = []

    def handler(request):
        sent.append(recorded(request))
        r = case["response"]
        headers = {"content-type": r["type"]} if r["type"] else {}
        if r.get("location"):
            headers["location"] = r["location"]
        return httpx2.Response(r["status"], headers=headers, content=case_body(r).encode())

    client = httpx2.AsyncClient(base_url="http://api.test/v1", transport=httpx2.MockTransport(handler))
    server = FastMCP.from_openapi(spec, client=client, **CONFIGS[case.get("config", "default")])
    async with Client(server) as c:
        try:
            if "uri" in case:
                result = await c.session.read_resource(case["uri"])
            else:
                result = await c.session.call_tool(case["tool"], case["arguments"])
            out = result.model_dump(mode="json", by_alias=True, exclude_none=True)
        except Exception as e:
            out = {"error": str(e)}
    return {"requests": sent, "result": out}


async def calls():
    root = HERE / "calls"
    spec = json.loads((root / "store.json").read_text(encoding="utf-8"))
    cases = json.loads((root / "cases.json").read_text(encoding="utf-8"))
    return {case["name"]: await call(spec, case) for case in cases}


def check(name, actual):
    path = HERE / "golden" / name
    if json.loads(path.read_text(encoding="utf-8")) != actual:
        raise AssertionError(f"Python FastMCP disagrees with {path}")


async def main():
    # The recorded failures are expected and would otherwise log tracebacks.
    logging.disable(logging.CRITICAL)
    for path in sorted((HERE / "docs").glob("*.json")):
        spec = json.loads(path.read_text(encoding="utf-8"))
        check(path.name, {name: await components(spec, opts) for name, opts in CONFIGS.items()})
    check("calls.json", await calls())


if __name__ == "__main__":
    asyncio.run(main())

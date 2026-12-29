# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP's components and calls for the test OpenAPI documents.

For each document in testdata/docs, this writes testdata/golden/<name>.json
with the tools, resources, and resource templates that a client lists from
FastMCP.from_openapi, under two configurations: "default", with Python's
defaults, and "components", with the route maps and tags of golden_test.go's
goldenConfigs. golden_test.go checks that the Go provider lists the same
components.

For each case in testdata/calls/cases.json, this calls the tool or reads the
resource of testdata/calls/store.json, answers the request the provider
sends with the case's response, and writes the request and the result to
testdata/golden/calls.json, which calls_test.go checks the Go provider
against. Both sets of fixtures come from the FastMCP release pinned above.
The Go provider also implements upstream changes listed in calls_test.go.

Run it from the openapi directory:

    uv run --script testdata/golden.py
"""

import asyncio
import json
import re
import sys
from pathlib import Path

import httpx2
from fastmcp import Client, FastMCP
from fastmcp.server.providers.openapi import MCPType, RouteMap

HERE = Path(__file__).parent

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
    spec = json.loads((root / "store.json").read_text())
    cases = json.loads((root / "cases.json").read_text())
    return {case["name"]: await call(spec, case) for case in cases}


async def main():
    out = HERE / "golden"
    out.mkdir(exist_ok=True)
    for path in sorted((HERE / "docs").glob("*.json")):
        spec = json.loads(path.read_text())
        golden = {name: await components(spec, opts) for name, opts in CONFIGS.items()}
        (out / path.name).write_text(json.dumps(golden, indent=1, sort_keys=True) + "\n")
    (out / "calls.json").write_text(json.dumps(await calls(), indent=1, sort_keys=True) + "\n")


if __name__ == "__main__":
    if sys.argv[1:] == ["--list"]:
        print(json.dumps(asyncio.run(components(json.load(sys.stdin), {}))))
    else:
        asyncio.run(main())

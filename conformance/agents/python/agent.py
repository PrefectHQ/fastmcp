"""Python FastMCP conformance agent.

`serve --port P` runs the fixture server described in conformance/README.md.
`observe --url U` connects to any fixture server, runs every scenario in
conformance/scenarios.toml, and prints one JSON object of observations.
"""

import argparse
import asyncio
import json
import sys
from typing import Any

from mcp.shared.exceptions import MCPError
from mcp_types.version import MODERN_PROTOCOL_VERSIONS

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError


def build_server() -> FastMCP:
    mcp = FastMCP("conformance-fixture")

    @mcp.tool
    def echo(text: str) -> str:
        """Return the text unchanged."""
        return text

    @mcp.tool
    def add(a: float, b: float) -> float:
        """Add two numbers."""
        return a + b

    @mcp.tool
    def fail() -> str:
        """Always fail."""
        raise ToolError("boom")

    @mcp.resource("fixture://greeting", mime_type="text/plain")
    def greeting() -> str:
        return "hello"

    @mcp.resource("fixture://users/{user_id}/profile", mime_type="application/json")
    def profile(user_id: str) -> dict[str, str]:
        return {"id": user_id, "name": f"user-{user_id}"}

    @mcp.prompt
    def greet(name: str) -> str:
        """Greet someone."""
        return f"Say hello to {name}."

    return mcp


def texts(content: list[Any]) -> list[str]:
    return [block.text for block in content if getattr(block, "type", None) == "text"]


def number_from(result: Any) -> float | None:
    structured = result.structured_content
    if isinstance(structured, dict) and isinstance(
        structured.get("result"), int | float
    ):
        return structured["result"]
    for text in texts(result.content):
        try:
            return float(text)
        except ValueError:
            continue
    return None


async def call(client: Client, name: str, args: dict[str, Any]) -> dict[str, Any]:
    try:
        result = await client.call_tool_mcp(name, args)
    except MCPError as exc:  # the server refused the request with a JSON-RPC error
        return {"outcome": "protocol_error", "code": exc.code}
    return {
        "outcome": "tool_error" if result.is_error else "ok",
        "text": texts(result.content),
        "value": number_from(result),
        "structured": result.structured_content,
    }


async def observe(url: str) -> dict[str, Any]:
    out: dict[str, Any] = {}
    async with Client(url) as client:
        version = client.protocol_version
        out["handshake"] = {
            "era": "modern" if version in MODERN_PROTOCOL_VERSIONS else "legacy",
            "protocol_version": version,
        }
        tools = await client.list_tools()
        out["tools-list"] = {"names": sorted(t.name for t in tools)}
        out["tool-schemas"] = {t.name: schema_shape(t.inputSchema) for t in tools}
        resources = await client.list_resources()
        out["resources-list"] = {"uris": sorted(str(r.uri) for r in resources)}
        templates = await client.list_resource_templates()
        out["templates-list"] = {
            "uri_templates": sorted(t.uriTemplate for t in templates)
        }
        prompts = await client.list_prompts()
        out["prompts-list"] = {
            "names": sorted(p.name for p in prompts),
            "arguments": {
                p.name: [
                    {"name": a.name, "required": bool(a.required)}
                    for a in p.arguments or []
                ]
                for p in prompts
            },
        }
        out["tool-echo"] = await call(client, "echo", {"text": "hi"})
        out["tool-add-integers"] = await call(client, "add", {"a": 2, "b": 3})
        out["tool-add-floats"] = await call(client, "add", {"a": 0.1, "b": 0.2})
        out["tool-error"] = await call(client, "fail", {})
        out["tool-unknown"] = await call(client, "no_such_tool", {})
        out["tool-bad-arguments"] = await call(client, "add", {"a": "two"})

        contents = await client.read_resource_mcp("fixture://greeting")
        first = contents.contents[0]
        out["resource-read"] = {
            "mime_type": first.mime_type,
            "text": getattr(first, "text", None),
        }
        contents = await client.read_resource_mcp("fixture://users/42/profile")
        first = contents.contents[0]
        out["resource-template"] = {
            "mime_type": first.mime_type,
            "json": json.loads(getattr(first, "text", "null")),
        }
        try:
            await client.read_resource_mcp("fixture://missing")
            out["resource-missing"] = {"outcome": "ok"}
        except MCPError as exc:
            out["resource-missing"] = {"outcome": "protocol_error", "code": exc.code}

        prompt = await client.get_prompt_mcp("greet", {"name": "Ada"})
        out["prompt-get"] = {
            "messages": [
                {"role": m.role, "text": getattr(m.content, "text", None)}
                for m in prompt.messages
            ]
        }
        out["prompt-unknown"] = await get_prompt(client, "no_such_prompt", {})
        out["prompt-missing-argument"] = await get_prompt(client, "greet", {})
    return out


async def get_prompt(client: Client, name: str, args: dict[str, Any]) -> dict[str, Any]:
    try:
        await client.get_prompt_mcp(name, args)
    except MCPError as exc:
        return {"outcome": "protocol_error", "code": exc.code}
    return {"outcome": "ok"}


def schema_shape(schema: dict[str, Any]) -> dict[str, Any]:
    """The parts of an input schema every SDK should agree on."""
    return {
        "type": schema.get("type"),
        "properties": {
            name: prop.get("type")
            for name, prop in schema.get("properties", {}).items()
        },
        "required": sorted(schema.get("required", [])),
    }


def main() -> None:
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="command", required=True)
    serve = sub.add_parser("serve")
    serve.add_argument("--port", type=int, required=True)
    obs = sub.add_parser("observe")
    obs.add_argument("--url", required=True)
    args = parser.parse_args()

    if args.command == "serve":
        build_server().run(
            transport="http",
            host="127.0.0.1",
            port=args.port,
            path="/mcp",
            show_banner=False,
            log_level="warning",
        )
    else:
        json.dump(asyncio.run(observe(args.url)), sys.stdout, default=str)
        sys.stdout.write("\n")


if __name__ == "__main__":
    main()

# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP side of the Rust composition interop test.

crates/fastmcp-sdk/tests/interop_composition_python.rs runs this script with
`uv run --script`:

    composition_python.py <url>

It builds in Python FastMCP the same gateway the Rust test serves at url,
runs the same client against both, and prints what the client saw of each
as JSON, under "rust" and "python", for the Rust test to compare.
"""

import asyncio
import json
import sys

import mcp_types
from fastmcp import Client, FastMCP


def python_gateway() -> FastMCP:
    """The gateway the Rust test builds, written with Python FastMCP."""
    weather = FastMCP("weather")

    @weather.tool
    def forecast(city: str) -> str:
        return f"sunny in {city}"

    @weather.tool
    def link() -> mcp_types.ResourceLink:
        return mcp_types.ResourceLink(type="resource_link", uri="data://cities", name="cities")

    @weather.resource("data://cities")
    def cities() -> str:
        return "Oslo, Rome"

    @weather.resource("data://cities/{name}")
    def city(name: str) -> str:
        return f"about {name}"

    @weather.resource("file:///etc/motd")
    def motd() -> str:
        return "motd"

    @weather.resource("urn:example:config")
    def config() -> str:
        return "config"

    @weather.prompt
    def brief(city: str) -> str:
        return f"brief for {city}"

    almanac = FastMCP("almanac")

    @almanac.tool
    def outlook(city: str) -> str:
        return f"mild in {city}"

    gateway = FastMCP("gateway", mask_error_details=True)

    @gateway.tool
    def boom() -> str:
        raise RuntimeError("disk on fire")

    gateway.mount(weather, namespace="weather")
    gateway.mount(almanac, tool_names={"outlook": "long_range"})
    return gateway


async def seen_by_client(target) -> dict:
    """What one client sees of a gateway: its lists, a call of each mounted
    tool, the URI and text of each read's contents, a rendered prompt, and
    a masked failure."""
    async with Client(target) as client:
        tools = await client.list_tools()
        forecast_tool = next(t for t in tools if t.name == "weather_forecast")
        seen = {
            "tools": sorted(t.name for t in tools),
            "forecast_output_schema": forecast_tool.output_schema,
            "resources": sorted(str(r.uri) for r in await client.list_resources()),
            "templates": sorted(t.uri_template for t in await client.list_resource_templates()),
            "prompts": sorted(p.name for p in await client.list_prompts()),
        }
        forecast = await client.call_tool("weather_forecast", {"city": "Oslo"})
        seen["weather_forecast"] = forecast.content[0].text
        seen["weather_forecast_result"] = {
            "structured_content": forecast.structured_content,
            "wrap_result": (forecast.meta or {}).get("fastmcp", {}).get("wrap_result"),
            "data": forecast.data,
        }
        seen["long_range"] = (await client.call_tool("long_range", {"city": "Lima"})).content[0].text
        seen["weather_link"] = str((await client.call_tool("weather_link", {})).content[0].uri)
        boom = await client.call_tool("boom", {}, raise_on_error=False)
        seen["boom"] = [boom.is_error, boom.content[0].text]
        for uri in [
            "data://weather/cities",
            "data://weather/cities/Rome",
            "file://weather//etc/motd",
            "urn:example:config",
        ]:
            seen[uri] = [[str(c.uri), c.text] for c in await client.read_resource(uri)]
        prompt = await client.get_prompt("weather_brief", {"city": "Kyiv"})
        seen["weather_brief"] = prompt.messages[0].content.text
    return seen


async def run(url: str) -> None:
    seen = {
        "rust": await seen_by_client(url),
        "python": await seen_by_client(python_gateway()),
    }
    print(json.dumps(seen), flush=True)


if __name__ == "__main__":
    asyncio.run(run(sys.argv[1]))

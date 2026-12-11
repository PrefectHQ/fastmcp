# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP's manifest for the Go manifest interop test.

interop/manifest_python_test.go runs this script with `uv run --script`.
It builds the server that goServer builds in that test, prints the output
of `fastmcp inspect --format fastmcp` for it as JSON, and exits. The two
servers must stay equal: same names, descriptions, tags, icons, metadata,
and schemas.
"""

import asyncio
import tempfile
from pathlib import Path

from fastmcp import FastMCP
from fastmcp.server.auth import require_scopes
from fastmcp.skills import Skill
from fastmcp.skills.provider import SkillCatalogProvider
from fastmcp.utilities.inspect import format_fastmcp_info, inspect_fastmcp
from mcp.types import Annotations, Icon, ToolAnnotations
from pydantic import BaseModel, ConfigDict


class Sum(BaseModel):
    # Go's output schemas refuse unknown properties, so the model does too.
    model_config = ConfigDict(extra="forbid")

    total: int


class Pong(BaseModel):
    model_config = ConfigDict(extra="forbid")

    reply: str


def build() -> FastMCP:
    mcp = FastMCP(
        "Manifest Server",
        instructions="Check the forecast before you plan.",
        version="2.0.1",
        website_url="https://example.test/docs",
        icons=[Icon(src="https://example.test/server.png", mimeType="image/png", sizes=["48x48"])],
    )

    @mcp.tool(
        name="add",
        description="Add two numbers.",
        title="Add",
        tags={"math"},
        annotations=ToolAnnotations(readOnlyHint=True, idempotentHint=False, openWorldHint=False),
        meta={"cost": 1},
        icons=[Icon(src="https://example.test/add.png")],
    )
    def add(a: int, b: int = 2) -> Sum:
        return Sum(total=a + b)

    @mcp.tool(name="noop")
    def noop() -> Pong:
        return Pong(reply="")

    @mcp.tool(name="purge", description="Delete everything.", auth=require_scopes("admin"))
    def purge() -> Pong:
        return Pong(reply="gone")

    @mcp.tool(name="ping")
    def ping(message: str) -> Pong:
        return Pong(reply=message)

    @mcp.resource(
        "data://config",
        name="config",
        description="The configuration.",
        mime_type="application/json",
        title="Config",
        tags={"settings"},
        annotations=Annotations(audience=["user"], priority=0.5),
        meta={"owner": "ops"},
        icons=[Icon(src="https://example.test/config.png")],
    )
    def config() -> str:
        return "{}"

    @mcp.resource("data://cities/{city}", name="city", description="One city.", mime_type="text/plain")
    def city(city: str) -> str:
        return city

    @mcp.resource("data://least", name="least", annotations=Annotations(priority=0.0))
    def least() -> str:
        return ""

    @mcp.prompt(name="brief", description="Brief a city.", title="Brief", tags={"writing"}, meta={"tone": "dry"})
    def brief(city: str, days: str = "3") -> str:
        return city

    weather = FastMCP("weather")

    @weather.tool(name="forecast", tags={"sky"})
    def forecast(city: str) -> Pong:
        return Pong(reply=city)

    @weather.resource("data://cities", name="cities")
    def cities() -> str:
        return "London"

    @weather.resource("data://cities/{city}", name="weather_city")
    def weather_city(city: str) -> str:
        return city

    @weather.prompt(name="outlook")
    def outlook(city: str) -> str:
        return city

    mcp.mount(weather, namespace="weather")

    skills = Path(tempfile.mkdtemp()) / "review"
    (skills / "ref").mkdir(parents=True)
    (skills / "SKILL.md").write_text("---\nname: review\ndescription: Review code.\n---\nRead it.\n")
    (skills / "ref" / "guide.md").write_text("Use tests.\n")
    mcp.add_provider(SkillCatalogProvider([Skill.from_directory(skills)]))
    return mcp


if __name__ == "__main__":
    print(format_fastmcp_info(asyncio.run(inspect_fastmcp(build()))).decode())

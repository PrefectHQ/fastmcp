"""The Python side of the cross-language conformance suite.

`serve` runs the fixture server and `drive` runs FastMCP's client. The contract
both follow is in conformance/docs/agent.md.
"""

import argparse
import asyncio
import base64
import json
import sys
from dataclasses import dataclass
from datetime import UTC, datetime
from typing import Annotated, Any, Literal

import mcp_types
from mcp.shared.exceptions import MCPError
from pydantic import BaseModel, Field

from fastmcp import Client, ClientGroup, Context, FastMCP, Skill
from fastmcp.apps import AppConfig
from fastmcp.client.elicitation import ElicitResult
from fastmcp.exceptions import ToolError
from fastmcp.prompts import Message
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
from fastmcp.skills import SkillsClientExtension
from fastmcp.skills.provider import SkillCatalogProvider
from fastmcp.tools import ToolResult
from fastmcp.utilities.types import Image
from fastmcp_events import Event, EventBatch, EventPoll, EventsExtension
from fastmcp_tasks import TasksExtension

PIXEL = base64.b64decode(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4"
    "nGP4z8BQDwAEgAF/pooBPQAAAABJRU5ErkJggg=="
)
LANGUAGES = ["python", "pytorch", "typescript"]


@dataclass
class Report:
    city: str
    celsius: float
    conditions: list[str]


class Filter(BaseModel):
    field: str
    value: str


class AlertFired(BaseModel):
    """An alert fired."""

    project: str


ALERTS = [
    Event(
        event_id=f"alert-{number}",
        timestamp=datetime(2026, 1, number, tzinfo=UTC),
        data={"project": project},
    )
    for number, project in enumerate(["api", "web", "api"], start=1)
]


def build_server(auth: bool = False) -> FastMCP:
    verifier = StaticTokenVerifier({"good": {"client_id": "conformance", "scopes": []}})
    mcp = FastMCP(
        "conformance-fixture",
        instructions="Call echo first.",
        auth=verifier if auth else None,
        list_page_size=50,
    )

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
        """Fail with a message meant for the caller."""
        raise ToolError("boom")

    @mcp.tool
    def crash() -> str:
        """Fail with an exception nobody planned for."""
        raise RuntimeError("kaboom")

    @mcp.tool
    def typed(
        count: int,
        flag: bool,
        tags: list[str],
        ratio: float = 0.5,
        note: str | None = None,
    ) -> dict[str, Any]:
        """Return the arguments as the tool received them."""
        return {
            "count": count,
            "flag": flag,
            "tags": tags,
            "ratio": ratio,
            "note": note,
        }

    @mcp.tool
    def search(
        query: Annotated[str, Field(description="Text to look for.")],
        state: Literal["open", "closed", "all"] = "open",
        labels: list[str] = [],
        filters: list[Filter] = [],
        limit: Annotated[int, Field(ge=1, le=100)] = 20,
    ) -> dict[str, Any]:
        """Take the kinds of arguments that published servers take."""
        return {
            "query": query,
            "state": state,
            "labels": labels,
            "filters": [item.model_dump() for item in filters],
            "limit": limit,
        }

    @mcp.tool
    def links() -> ToolResult:
        """Return text, a link to a resource, and a resource."""
        return ToolResult(
            content=[
                mcp_types.TextContent(type="text", text="two files"),
                mcp_types.ResourceLink(
                    type="resource_link", uri="fixture://greeting", name="greeting"
                ),
                mcp_types.EmbeddedResource(
                    type="resource",
                    resource=mcp_types.TextResourceContents(
                        uri="fixture://files/a.txt",
                        mime_type="text/plain",
                        text="a.txt",
                    ),
                ),
            ]
        )

    @mcp.tool(app=AppConfig(resource_uri="ui://fixture/chart.html"))
    def chart() -> str:
        """Show a chart to a host that renders apps."""
        return "chart"

    @mcp.resource("ui://fixture/chart.html")
    def chart_page() -> str:
        return "<h1>chart</h1>"

    @mcp.tool(task=True)
    async def build(target: str) -> str:
        """Run as a background task for a client that supports them."""
        return f"built {target}"

    mcp.add_extension(TasksExtension())
    events = EventsExtension(poll_interval_ms=1000)
    mcp.add_extension(events)
    events.event("alert.fired")(AlertFired)

    @events.reader(AlertFired)
    def read_alerts(poll: EventPoll) -> EventBatch:
        """Serve a fixed history, where the cursor is a position in it."""
        start = len(ALERTS) if poll.cursor is None else int(poll.cursor)
        end = min(len(ALERTS), start + (poll.max_events or len(ALERTS)))
        return EventBatch(
            events=ALERTS[start:end], cursor=str(end), has_more=end < len(ALERTS)
        )

    mcp.add_provider(
        SkillCatalogProvider(
            [
                Skill(
                    name="release-notes",
                    description="Write release notes.",
                    instructions="List what changed.",
                    files={"template.md": "# Release"},
                )
            ]
        )
    )

    @mcp.tool(title="City report", annotations={"readOnlyHint": True})
    def report(city: str) -> Report:
        """Return an object with a declared output schema."""
        return Report(city=city, celsius=21.5, conditions=["clear", "dry"])

    @mcp.tool
    def numbers() -> list[int]:
        """Return a list."""
        return [1, 2, 3]

    @mcp.tool
    def nothing() -> None:
        """Return nothing."""

    @mcp.tool
    def picture() -> Image:
        """Return an image."""
        return Image(data=PIXEL, format="png")

    @mcp.tool
    async def progress(steps: int, ctx: Context) -> str:
        """Report progress once per step."""
        for step in range(1, steps + 1):
            await ctx.report_progress(step, steps, f"step {step}")
        return "done"

    @mcp.tool
    async def logs(ctx: Context) -> str:
        """Send one info and one warning message."""
        await ctx.info("one")
        await ctx.warning("two")
        return "logged"

    @mcp.tool
    def ask(ctx: Context) -> str | mcp_types.InputRequiredResult:
        """Ask the client for a name, then greet it."""
        answer = (ctx.input_responses or {}).get("name")
        if not isinstance(answer, mcp_types.ElicitResult):
            return mcp_types.InputRequiredResult(
                result_type="input_required",
                input_requests={
                    "name": mcp_types.ElicitRequest(
                        method="elicitation/create",
                        params=mcp_types.ElicitRequestFormParams(
                            message="What is your name?",
                            requested_schema={
                                "type": "object",
                                "properties": {"name": {"type": "string"}},
                                "required": ["name"],
                            },
                        ),
                    )
                },
            )
        if answer.action != "accept":
            return "No name given."
        return f"Hello, {(answer.content or {}).get('name')}!"

    @mcp.tool(timeout=0.05)
    async def slow() -> str:
        """Run past its own timeout."""
        await asyncio.sleep(2)
        return "too late"

    @mcp.tool
    def hidden() -> str:
        """Never listed, because it is disabled."""
        return "you should not see this"

    mcp.disable(names={"hidden"}, components={"tool"})

    @mcp.resource("fixture://greeting", mime_type="text/plain")
    def greeting() -> str:
        return "hello"

    @mcp.resource("fixture://pixel", mime_type="image/png")
    def pixel() -> bytes:
        return PIXEL

    @mcp.resource("fixture://users/{user_id}/profile", mime_type="application/json")
    def profile(user_id: str) -> dict[str, str]:
        return {"id": user_id, "name": f"user-{user_id}"}

    @mcp.resource("fixture://files/{path*}", mime_type="text/plain")
    def files(path: str) -> str:
        return path

    @mcp.prompt
    def greet(name: str) -> str:
        """Greet someone."""
        return f"Say hello to {name}."

    @mcp.prompt
    def review(code: str, language: str = "python") -> list[Message]:
        """Ask for a code review."""
        return [
            Message(f"Review this {language}: {code}"),
            Message("On it.", role="assistant"),
        ]

    @mcp.completion
    def complete(
        ref: mcp_types.PromptReference | mcp_types.ResourceTemplateReference,
        argument: mcp_types.CompletionArgument,
        context: mcp_types.CompletionContext | None,
    ) -> list[str]:
        if isinstance(ref, mcp_types.PromptReference) and (ref.name, argument.name) == (
            "review",
            "language",
        ):
            return [name for name in LANGUAGES if name.startswith(argument.value)]
        return []

    kit = FastMCP("kit")

    @kit.tool
    def ping() -> str:
        """Answer from the mounted server."""
        return "pong"

    @kit.prompt
    def hello() -> str:
        """Prompt from the mounted server."""
        return "Hello from the kit."

    mcp.mount(kit, "kit")
    return mcp


async def elicit(message: str, response_type: Any, params: Any, context: Any) -> Any:
    return ElicitResult(action="accept", content={"name": "Ada"})


def wire(model: Any) -> Any:
    return model.model_dump(mode="json", by_alias=True, exclude_none=True)


async def send(
    client: Client | ClientGroup, method: str, params: dict[str, Any]
) -> Any:
    """Make the client call that a user would write for this MCP method."""
    match method:
        case "tools/list":
            return {"tools": [wire(t) for t in await client.list_tools()]}
        case "tools/call":
            updates: list[dict[str, Any]] = []

            async def on_progress(
                progress: float, total: float | None, message: str | None
            ) -> None:
                updates.append(
                    {"progress": progress, "total": total, "message": message}
                )

            result = await client.call_tool_mcp(
                params["name"],
                params.get("arguments", {}),
                progress_handler=on_progress,
            )
            return {**wire(result), **({"progress": updates} if updates else {})}
        case "skills/list":
            listed = await client.list_skills()
            return {
                "skills": {name: [wire(s) for s in own] for name, own in listed.items()}
            }
        case "resources/list":
            return {"resources": [wire(r) for r in await client.list_resources()]}
        case "resources/templates/list":
            templates = await client.list_resource_templates()
            return {"resourceTemplates": [wire(t) for t in templates]}
        case "resources/read":
            return wire(await client.read_resource_mcp(params["uri"]))
        case "prompts/list":
            return {"prompts": [wire(p) for p in await client.list_prompts()]}
        case "prompts/get":
            return wire(
                await client.get_prompt_mcp(params["name"], params.get("arguments"))
            )
        case "completion/complete":
            ref = params["ref"]
            kind = (
                mcp_types.PromptReference
                if ref["type"] == "ref/prompt"
                else mcp_types.ResourceTemplateReference
            )
            return wire(
                await client.complete_mcp(kind.model_validate(ref), params["argument"])
            )
    raise ValueError(f"no client call for {method}")


def era(version: str | None) -> str:
    return "modern" if version == "2026-07-28" else "legacy"


def shown(exc: Exception) -> str:
    """The error's message and notes, which is what Python prints for it."""
    return "\n".join([str(exc), *getattr(exc, "__notes__", [])])


async def drive() -> None:
    client: Client | ClientGroup | None = None
    opened: list[Client | ClientGroup] = []
    while line := await asyncio.to_thread(sys.stdin.readline):
        command = json.loads(line)
        try:
            if command["do"] == "connect":
                client = None
                while opened:
                    await opened.pop().__aexit__(None, None, None)
                if "servers" in command:
                    members = {
                        name: Client(
                            url,
                            elicitation_handler=elicit,
                            cache=True,
                            extensions=[SkillsClientExtension()],
                        )
                        for name, url in command["servers"].items()
                    }
                    for name in command["hold"]:
                        opened.append(await members[name].__aenter__())
                    client = await ClientGroup(members).__aenter__()
                    versions = client.protocol_versions
                    eras: Any = {name: era(v) for name, v in versions.items()}
                else:
                    single = Client(command["url"], elicitation_handler=elicit)
                    client = await single.__aenter__()
                    eras = era(client.protocol_version)
                opened.append(client)
                reply: dict[str, Any] = {"result": {"era": eras}}
            elif command["do"] == "close":
                await opened.pop().__aexit__(None, None, None)
                reply = {"result": {}}
            else:
                assert client is not None, "connect first"
                reply = {
                    "result": await send(client, command["method"], command["params"])
                }
        except MCPError as exc:
            reply = {"error": {"code": exc.code, "message": shown(exc)}}
        except Exception as exc:
            reply = {"raised": f"{type(exc).__name__}: {shown(exc)}"}
        print(json.dumps(reply), flush=True)


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("command", choices=["serve", "drive"])
    parser.add_argument("--port", type=int, help="serve HTTP here; stdio without it")
    parser.add_argument("--auth", action="store_true")
    args = parser.parse_args()
    if args.command == "drive":
        asyncio.run(drive())
    elif args.port is None:
        build_server().run(show_banner=False, log_level="warning")
    else:
        build_server(args.auth).run(
            transport="http",
            host="127.0.0.1",
            port=args.port,
            show_banner=False,
            log_level="warning",
        )


if __name__ == "__main__":
    main()

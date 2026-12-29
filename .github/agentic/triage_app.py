"""Walk a maintainer through changes to FastMCP, out loud first and on a map when it helps.

`overview` and `explain` answer in sentences meant to be read aloud, so a conversation
needs no screen. `show_map` draws the library as a floor plan, with each change in the
part it touches. Nothing here writes anything.

Environment:
    TRIAGE_APP_CHANGES   path to the JSON file of changes (see `Changes`)

Run locally with `uv run fastmcp run triage_app.py --transport http`.
"""

from __future__ import annotations

import os
from pathlib import Path
from typing import Annotated, Literal

from fastmcp import FastMCP
from fastmcp.apps import AppConfig, ResourceCSP
from fastmcp.exceptions import ToolError
from fastmcp.tools import ToolResult
from pydantic import BaseModel, ConfigDict, Field

VIEW = "ui://triage/map.html"
SDK = "https://unpkg.com"

Place = Literal[
    "cli",
    "client",
    "transport",
    "auth",
    "server",
    "components",
    "search",
    "openapi",
    "proxy",
    "apps",
    "events",
    "docs",
    "ci",
]

# The parts of the library in the order a request meets them: name, and what it does.
PLACES: dict[Place, tuple[str, str]] = {
    "cli": ("Command line", "The fastmcp command people type in a terminal."),
    "client": ("Client", "The code that calls someone else's MCP server."),
    "transport": ("Connection", "How messages travel, over HTTP or a local process."),
    "auth": ("Sign-in", "Checks who is calling and what they may do."),
    "server": ("Server core", "Takes each request and sends it to the right place."),
    "components": (
        "Tools, resources, prompts",
        "Turns a person's functions into things a model can use.",
    ),
    "search": ("Tool search", "Lets a model look through a server with many tools."),
    "openapi": ("Web APIs", "Turns an existing web API into tools and resources."),
    "proxy": ("Proxies and mounts", "Puts one server in front of, or inside, another."),
    "apps": ("Apps", "Screens a tool can show inside a chat."),
    "events": (
        "Tasks and events",
        "Work that takes a while, and news of what happened.",
    ),
    "docs": ("Docs", "What people read to learn it."),
    "ci": (
        "Our own checks",
        "The tests that run on every change. Nobody installs these.",
    ),
}

LIBRARIES = {"python": "Python", "typescript": "TypeScript"}


class Change(BaseModel):
    """One change, in sentences that work read aloud."""

    model_config = ConfigDict(extra="forbid")
    number: int = Field(gt=0)
    place: Place
    library: Literal["python", "typescript"]
    # unfinished: keep it, but more has to happen. side effect: keep it, and know this.
    state: Literal["unfinished", "side effect", "fine"]
    title: str
    today: str
    after: str
    before_example: str = ""
    after_example: str = ""
    who: str
    risk: str
    next: str = ""
    checked: str


class Changes(BaseModel):
    model_config = ConfigDict(extra="forbid")
    title: str
    changes: list[Change]


mcp = FastMCP(
    "fastmcp-triage-app",
    instructions=(
        "Helps a FastMCP maintainer understand changes to the library. They are usually "
        "talking, not reading. Take one change at a time: say where it is, what happened "
        "before, what happens after it and what they might regret, in your own words and at "
        "most four sentences, then stop and let them answer. Name changes by what they "
        "do, never by number. Call show_map only when they ask to see something, or when "
        "where a change sits is the point."
    ),
)


def load() -> Changes:
    path = Path(os.environ["TRIAGE_APP_CHANGES"])
    return Changes.model_validate_json(path.read_text())


def find(changes: Changes, number: int) -> Change:
    for change in changes.changes:
        if change.number == number:
            return change
    raise ToolError(f"{number} isn't one of these changes. Call overview for the list.")


def spoken(change: Change) -> str:
    name, does = PLACES[change.place]
    parts = [
        f"{change.title}. This is in {LIBRARIES[change.library]}, in the part called "
        f"{name}: {does}",
        f"Before: {change.today}",
        f"After: {change.after}",
        f"Who it affects: {change.who}",
        f"What you might regret: {change.risk}",
    ]
    if change.next:
        parts.append(f"Still to do: {change.next}")
    return "\n".join(parts)


Number = Annotated[
    int, Field(description="The change's number, from overview. Don't say it aloud.")
]


@mcp.tool(annotations={"readOnlyHint": True})
def overview() -> str:
    """What changed, grouped by how much of the maintainer's attention it needs. Start here."""
    changes = load()
    headings = {
        "unfinished": "Keep, but the job is unfinished",
        "side effect": "Keep, with a side effect to know about",
        "fine": "Nothing to add",
    }
    lines = [f"{changes.title}."]
    for state, heading in headings.items():
        group = [c for c in changes.changes if c.state == state]
        if group:
            lines.append(f"\n{heading} ({len(group)}):")
            lines += [
                f"- {c.title}, in {PLACES[c.place][0]}, {LIBRARIES[c.library]} "
                f"[number {c.number}]"
                for c in group
            ]
    return "\n".join(lines)


@mcp.tool(annotations={"readOnlyHint": True})
def explain(number: Number, evidence: bool = False) -> str:
    """One change in plain sentences: before, after, who it affects and what to regret.

    Set evidence to add the example and what was run to check it.
    """
    change = find(load(), number)
    text = spoken(change)
    if evidence:
        text += (
            f"\nExample before: {change.before_example}"
            f"\nExample after: {change.after_example}"
            f"\nHow it was checked: {change.checked}"
        )
    return text


@mcp.tool(
    annotations={"readOnlyHint": True}, app=AppConfig(resource_uri=VIEW), title="Map"
)
def show_map(number: Number | None = None) -> ToolResult:
    """Show the library as a floor plan with every change where it happened.

    Pass a number to open on that change.
    """
    changes = load()
    focus = find(changes, number) if number is not None else None
    return ToolResult(
        content=spoken(focus) if focus else overview(),
        structured_content={
            "title": changes.title,
            "focus": number,
            "places": [
                {"id": place, "name": name, "does": does}
                for place, (name, does) in PLACES.items()
            ],
            "changes": [change.model_dump() for change in changes.changes],
        },
    )


@mcp.resource(VIEW, app=AppConfig(csp=ResourceCSP(resource_domains=[SDK])))
def map_view() -> str:
    """The floor plan."""
    return Path(__file__).with_name("triage_app.html").read_text()


if __name__ == "__main__":
    mcp.run(transport="http", host="0.0.0.0", port=int(os.environ.get("PORT", 8000)))

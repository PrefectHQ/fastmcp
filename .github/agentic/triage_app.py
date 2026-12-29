"""One waiting FastMCP decision at a time, for a maintainer who hasn't read the change.

`waiting` and `explain` answer in sentences meant to be read aloud, so a conversation
needs no screen. `show_decision` draws one decision: where it sits in the library, what
happens today and with the change, and what each check found. Nothing here writes anything.

Environment:
    TRIAGE_APP_DECISIONS   path to the JSON file of decisions (see `Decisions`)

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

VIEW = "ui://triage/decision.html"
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
PICKS = {"merge": "merge it", "fix": "send it back to be fixed", "close": "close it"}


class Strict(BaseModel):
    model_config = ConfigDict(extra="forbid")


class Step(Strict):
    """One box in the picture: who acts, and what they do or get."""

    who: str
    text: str
    end: Literal["breaks", "works", "partly"] | None = None


class Check(Strict):
    """What was found. `say` names what was run, or what nobody has tried."""

    holds: Literal["yes", "part", "no"]
    say: str


class Checks(Strict):
    """The same questions for every decision, so the count means the same thing."""

    real: Check
    works: Check
    safe: Check
    wanted: Check
    size: Check


class Decision(Strict):
    """One decision, in sentences that work read aloud."""

    number: int = Field(gt=0)
    library: Literal["python", "typescript"]
    place: Place
    ask: str
    start: Step
    today: tuple[Step, Step]
    after: tuple[Step, Step]
    checks: Checks
    pick: Literal["merge", "fix", "close"]
    because: str
    answered: Literal["merge", "fix", "close"] | None = None


class Decisions(Strict):
    title: str
    decisions: list[Decision]


mcp = FastMCP(
    "fastmcp-triage-app",
    instructions=(
        "Helps a FastMCP maintainer decide on changes they haven't read. They are usually "
        "talking, not reading, and don't want a list. Take one decision at a time: what "
        "goes wrong today, what the change does, how many checks hold up and which one "
        "doesn't, and what you'd pick. At most four sentences, then stop and let them "
        "answer. Name a change by what it does, never by number. Show the picture when "
        "they ask to see it or say they don't follow."
    ),
)


def load() -> Decisions:
    path = Path(os.environ["TRIAGE_APP_DECISIONS"])
    return Decisions.model_validate_json(path.read_text())


def find(decisions: Decisions, number: int | None) -> Decision:
    """The decision asked for, or the first one still waiting."""
    for decision in decisions.decisions:
        if decision.number == number or (number is None and not decision.answered):
            return decision
    if number is None:
        raise ToolError("Nothing is waiting.")
    raise ToolError(f"{number} isn't one of these decisions. Call waiting to see them.")


def spoken(decision: Decision) -> str:
    name, does = PLACES[decision.place]
    checks = [check for _, check in decision.checks]
    held = sum(check.holds == "yes" for check in checks)

    def path(steps: tuple[Step, Step]) -> str:
        return "; ".join(f"{s.who}: {s.text}" for s in (decision.start, *steps))

    parts = [
        decision.ask,
        f"Where: {LIBRARIES[decision.library]}, {name}. {does}",
        f"Today: {path(decision.today)}",
        f"With the change: {path(decision.after)}",
        f"{held} of {len(checks)} checks hold up.",
        *(f"Doubt: {check.say}" for check in checks if check.holds != "yes"),
        f"I'd {PICKS[decision.pick]}. {decision.because}",
    ]
    if decision.answered:
        parts.append(f"Already answered: {PICKS[decision.answered]}.")
    return "\n".join(parts)


Number = Annotated[
    int | None,
    Field(description="From waiting. Leave out for the next one. Don't say it aloud."),
]


@mcp.tool(annotations={"readOnlyHint": True})
def waiting() -> str:
    """How many decisions are waiting, and which. Say the count, then take the first."""
    left = [d for d in load().decisions if not d.answered]
    lines = [f"{len(left)} waiting."]
    lines += [f"- {d.ask} [number {d.number}]" for d in left]
    return "\n".join(lines)


@mcp.tool(annotations={"readOnlyHint": True})
def explain(number: Number = None, evidence: bool = False) -> str:
    """One decision in plain sentences, with any doubts and a recommendation.

    Set evidence to add what every check found.
    """
    decision = find(load(), number)
    text = spoken(decision)
    if evidence:
        text += "\nEvidence:\n"
        text += "\n".join(f"- {check.say}" for _, check in decision.checks)
    return text


@mcp.tool(
    annotations={"readOnlyHint": True},
    app=AppConfig(resource_uri=VIEW),
    title="Decision",
)
def show_decision(number: Number = None) -> ToolResult:
    """Show one decision as a picture, on the map of the library."""
    decisions = load()
    focus = find(decisions, number)
    return ToolResult(
        content=spoken(focus),
        structured_content={
            "title": decisions.title,
            "focus": focus.number,
            "places": [
                {"id": place, "name": name, "does": does}
                for place, (name, does) in PLACES.items()
            ],
            "decisions": [d.model_dump() for d in decisions.decisions],
        },
    )


@mcp.resource(VIEW, app=AppConfig(csp=ResourceCSP(resource_domains=[SDK])))
def decision_view() -> str:
    """The picture of one decision."""
    return Path(__file__).with_name("triage_app.html").read_text()


if __name__ == "__main__":
    mcp.run(transport="http", host="0.0.0.0", port=int(os.environ.get("PORT", 8000)))

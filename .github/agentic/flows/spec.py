"""What changed in upcoming MCP specs since the last morning digest.

`read` runs in the digest's gather node and `keep` in its deliver node.
"""

from __future__ import annotations

import logging
from datetime import UTC, date, datetime
from typing import Any

# The MCP project tracks its spec proposals (SEPs), votes and releases at
# https://voting.modelcontextprotocol.io, which is also an MCP server that anyone can
# read without signing in. Its other tools vote, comment and edit the agenda: nothing
# here calls them.
#
# Each morning `read` takes a snapshot of the next release, the proposals and the open
# votes, and compares it with the one kept by the last digest. Code writes the message,
# and the digest posts it word for word. The snapshot is kept only after that post, so a
# digest that fails says it all again the next morning. The first snapshot has nothing
# to compare with and says nothing.
#
# Anyone on GitHub can title a proposal, so titles are escaped for Slack.

SERVER = "https://voting.modelcontextprotocol.io/mcp"
SNAPSHOT_KEY = "fastmcp-mcp-spec"
STATUS = {"in_review": "in review"}
# New proposals named in one line; the rest are counted.
SHOWN = 5

logger = logging.getLogger(__name__)


async def fetch(server: Any, known: dict[str, dict]) -> dict:
    """Read the tracker. `known` is the last snapshot's proposals."""
    from fastmcp import Client
    from fastmcp.exceptions import ToolError

    async with Client(server, timeout=60) as client:

        async def call(tool: str, **arguments: object) -> dict:
            result = await client.call_tool(tool, arguments)
            if result.structured_content is None:
                raise ValueError(f"{tool} returned no data")
            return result.structured_content

        release = await call("get_release", version="current")
        listed = (await call("list_seps"))["seps"]
        votes = (await call("list_decisions", state="open"))["decisions"]
        # The list leaves out proposals that shipped, so ask what became of those.
        for name in sorted(known.keys() - {sep["sep"] for sep in listed}):
            try:
                listed.append(await call("get_sep", number=int(name.split("-")[1])))
            except ToolError:
                logger.info("%s is no longer tracked", name)
    return {
        "release": {
            "version": release["version"],
            "phase": release["phase"],
            "url": release["url"],
            "dates": {m["name"]: m["date"] for m in release["milestones"]},
            "seps": sorted(sep["sep"] for sep in release["seps"]),
        },
        "seps": {
            sep["sep"]: {key: sep[key] for key in ("title", "status", "url")}
            for sep in listed
        },
        "votes": {
            vote["id"]: {key: vote[key] for key in ("title", "ends_at", "url")}
            for vote in votes
        },
    }


def escape(text: str) -> str:
    return text.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")


def day(value: str) -> str:
    return f"{date.fromisoformat(value[:10]):%b %-d}"


def changes(old: dict, new: dict) -> list[str]:
    """One line of Slack text per change."""

    def named(name: str) -> str:
        sep = new["seps"].get(name) or old["seps"].get(name)
        if sep is None:
            return name
        return f"<{sep['url']}|{name}> ({escape(sep['title'])})"

    lines = []
    before, after = old["release"], new["release"]
    release = f"<{after['url']}|{after['version']}>"
    if before["version"] != after["version"]:
        lines.append(
            f"The next spec release is now {release}. It was {before['version']}."
        )
    else:
        if before["phase"] != after["phase"]:
            lines.append(f"{release} moved to {escape(after['phase'])}.")
        for name, at in after["dates"].items():
            was = before["dates"].get(name)
            if was and was != at:
                lines.append(
                    f"{release}: {escape(name)} moved from {day(was)} to {day(at)}."
                )
        for name in after["seps"]:
            if name not in before["seps"]:
                lines.append(f"{named(name)} is now planned for {release}.")
        for name in before["seps"]:
            if name not in after["seps"]:
                lines.append(f"{named(name)} is no longer planned for {release}.")
    proposed = []
    for name, sep in new["seps"].items():
        was = old["seps"].get(name)
        status = STATUS.get(sep["status"], sep["status"])
        if was is None and sep["status"] == "proposed":
            proposed.append(named(name))
        elif was is None or was["status"] != sep["status"]:
            lines.append(f"{named(name)} is now {escape(status)}.")
    for key, vote in new["votes"].items():
        if key not in old["votes"]:
            lines.append(
                f"Vote open until {day(vote['ends_at'])}: "
                f"<{vote['url']}|{escape(vote['title'])}>."
            )
    if proposed:
        more = len(proposed) - SHOWN
        lines.append(
            f"Newly proposed: {', '.join(proposed[:SHOWN])}"
            + (f" and {more} more." if more > 0 else ".")
        )
    return lines


def message(lines: list[str]) -> str:
    if not lines:
        return ""
    return "\n".join(["*Upcoming MCP spec changes*", *(f"• {line}" for line in lines)])


def read(server: Any = SERVER) -> dict:
    """The digest's `spec` context: the text to post and the snapshot to keep."""
    from prefect.utilities.asyncutils import run_coro_as_sync

    from flows.digest import artifacts

    kept = artifacts(SNAPSHOT_KEY, 1)
    old = kept[0] if kept else None
    try:
        new = run_coro_as_sync(fetch(server, old["seps"] if old else {}))
        return {"text": message(changes(old, new)) if old else "", "snapshot": new}
    except Exception as error:
        # The tracker is someone else's server, and whatever goes wrong with it must not
        # cost the maintainer his digest. He is told instead.
        logger.warning("Could not read %s", SERVER, exc_info=True)
        return {
            "text": f"Couldn't read the MCP spec tracker today ({type(error).__name__}).",
            "snapshot": None,
        }


def keep(spec: dict) -> None:
    """Keep the snapshot the next morning is compared with."""
    from prefect.client.orchestration import get_client
    from prefect.client.schemas.actions import ArtifactCreate

    if spec["snapshot"] is None:
        return
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key=SNAPSHOT_KEY,
                type="fastmcp-mcp-spec",
                data={**spec["snapshot"], "at": datetime.now(UTC).isoformat()},
            )
        )

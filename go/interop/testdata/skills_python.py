# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP peer for the Go skills interop test.

interop/skills_python_test.go runs this script with `uv run --script`:

    skills_python.py serve
        Serves two skills over stdio, one skill per skills/list page.

    skills_python.py list <command> [args...]
        Starts the Go server with the command, lists its skills with
        Python's client, which follows every page, and prints their URIs
        in JSON.

    skills_python.py read <uri> <extension|manifest> <command> [args...]
        Starts the Go server with the command, reads the skill at uri with
        Python's client, and prints each file's bytes as base64 in JSON.
        With "manifest", the client does not negotiate the Skills extension,
        so it reads the skill's _manifest resource instead of skills/get.

FILES must stay equal to the files in skills_python_test.go.
"""

import asyncio
import base64
import json
import sys

from fastmcp import Client, FastMCP
from fastmcp.client.transports import StdioTransport
from fastmcp.skills import Skill, SkillsClientExtension
from fastmcp.skills.provider import SkillCatalogProvider

FILES = {
    "SKILL.md": b"\xef\xbb\xbf---\r\nname: review\r\ndescription: Review code.\r\n---\r\n\r\nRead guide one.md.\r\n",
    "guide one.md": b"Use tests.\r\n",
    "a+b.md": b"A plus sign in the file name.\n",
    "data.bin": bytes([0, 255, 13, 10]),
}


def serve() -> None:
    checkout = Skill(name="checkout", description="Check out a cart.", instructions="Confirm the cart.")
    mcp = FastMCP(
        "Python Skills",
        providers=[SkillCatalogProvider([Skill.from_files(FILES), checkout])],
        list_page_size=1,
    )
    mcp.run(show_banner=False)


def go_server(command: str, args: list[str]) -> StdioTransport:
    # The Go test binary serves its skills when this variable is set.
    return StdioTransport(command=command, args=args, env={"FASTMCP_INTEROP_SERVE": "1"})


async def list_uris(command: str, args: list[str]) -> None:
    async with Client(go_server(command, args), extensions=[SkillsClientExtension()]) as client:
        entries = await client.list_skills()
    print(json.dumps([entry.uri for entry in entries]), flush=True)


async def read(uri: str, mode: str, command: str, args: list[str]) -> None:
    extensions = [SkillsClientExtension()] if mode == "extension" else []
    async with Client(go_server(command, args), extensions=extensions) as client:
        skill = await client.read_skill(uri)
    print(json.dumps({path: base64.b64encode(data).decode() for path, data in skill.files.items()}), flush=True)


if __name__ == "__main__":
    if sys.argv[1] == "serve":
        serve()
    elif sys.argv[1] == "list":
        asyncio.run(list_uris(sys.argv[2], sys.argv[3:]))
    else:
        asyncio.run(read(sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5:]))

# /// script
# requires-python = ">=3.10"
# dependencies = [
#     "fastmcp==4.2.8",
#     "py-key-value-aio[filetree]==0.4.6",
# ]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP peer for the Go sessions interop test.

interop/sessions_python_test.go runs this script with `uv run --script`.
Both sides keep session state in one file tree, through py-key-value's
FileTreeStore on this side and store/file on the Go side, and act as the
same caller: client "app", issuer "https://a.example", subject "alice".

    sessions_python.py write <dir>
        Creates a session, puts "apple" in its cart, remembers "tea" in the
        caller's own session, and unlocks the premium tool for the caller.
        Prints {"session_id": ...}.

    sessions_python.py read <dir> <session_id>
        Prints {"cart": ..., "facts": ..., "premium": ..., "listed": ...}
        as this caller sees them: the session's cart, the caller's facts,
        the premium tool's answer, and whether tools/list shows it.
"""

import asyncio
import json
import sys
from pathlib import Path

from key_value.aio.stores.filetree import (
    FileTreeStore,
    FileTreeV1CollectionSanitizationStrategy,
    FileTreeV1KeySanitizationStrategy,
)
from mcp.server.auth.middleware.auth_context import auth_context_var
from mcp.server.auth.middleware.bearer_auth import AuthenticatedUser
from mcp.server.auth.provider import AccessToken

from fastmcp import Client, FastMCP
from fastmcp.server.context import Context
from fastmcp.server.dependencies import get_session
from fastmcp.server.sessions import SessionId, SessionProvider, UserSession


def server(directory: Path) -> FastMCP:
    store = FileTreeStore(
        data_directory=directory,
        key_sanitization_strategy=FileTreeV1KeySanitizationStrategy(directory),
        collection_sanitization_strategy=FileTreeV1CollectionSanitizationStrategy(directory),
    )
    mcp = FastMCP("shop", session_state_store=store)
    mcp.add_provider(SessionProvider())

    @mcp.tool
    async def add_to_cart(item: str, session_id: SessionId) -> int:
        session = await get_session(session_id)
        cart = await session.get("cart", default=[])
        cart.append(item)
        await session.set("cart", cart)
        return len(cart)

    @mcp.tool
    async def view_cart(session_id: SessionId) -> list[str]:
        return await (await get_session(session_id)).get("cart", default=[])

    @mcp.tool
    async def remember(fact: str, session: UserSession) -> int:
        facts = await session.get("facts", default=[])
        facts.append(fact)
        await session.set("facts", facts)
        return len(facts)

    @mcp.tool
    async def facts(session: UserSession) -> list[str]:
        return await session.get("facts", default=[])

    @mcp.tool
    async def unlock(ctx: Context) -> str:
        await ctx.enable_components(tags={"premium"})
        return "unlocked"

    @mcp.tool(tags={"premium"})
    def premium() -> str:
        return "premium"

    mcp.disable(tags={"premium"})
    return mcp


ALICE = AccessToken(
    token="alice-token",
    client_id="app",
    scopes=[],
    subject="alice",
    claims={"iss": "https://a.example"},
)


async def write(directory: Path) -> dict:
    async with Client(server(directory)) as client:
        session_id = (await client.call_tool("create_session", {})).data
        await client.call_tool("add_to_cart", {"item": "apple", "session_id": session_id})
        await client.call_tool("remember", {"fact": "tea"})
        await client.call_tool("unlock", {})
    return {"session_id": session_id}


async def read(directory: Path, session_id: str) -> dict:
    async with Client(server(directory)) as client:
        cart = (await client.call_tool("view_cart", {"session_id": session_id})).data
        facts = (await client.call_tool("facts", {})).data
        premium = await client.call_tool("premium", {}, raise_on_error=False)
        listed = "premium" in {tool.name for tool in await client.list_tools()}
    return {"cart": cart, "facts": facts, "premium": premium.content[0].text, "listed": listed}


async def main() -> None:
    command, directory, *rest = sys.argv[1:]
    # The in-memory server runs in tasks this context starts, so they see
    # the caller this sets, as Python FastMCP's own tests set one.
    auth_context_var.set(AuthenticatedUser(ALICE))
    if command == "write":
        result = await write(Path(directory))
    else:
        result = await read(Path(directory), rest[0])
    print(json.dumps(result))


asyncio.run(main())

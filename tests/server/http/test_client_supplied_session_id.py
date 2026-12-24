"""Session-scoped data under a session id that the client chose.

A stateless server issues no session ids, so the only id a handshake-era request
carries is whatever its `Mcp-Session-Id` header says. That value must not reach
data belonging to another user, or to a session the server issued.
"""

import hashlib
import json
from collections.abc import Iterator

import pytest
from starlette.testclient import TestClient

from fastmcp import Context, FastMCP
from fastmcp.apps.file_upload import FileUpload
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier

LEGACY = "2025-06-18"
MODERN = "2026-07-28"
ALICE_KEY = (
    "user:"
    + hashlib.sha256(
        json.dumps(["app", None, "alice"], separators=(",", ":")).encode()
    ).hexdigest()
)


def _server(*, auth: bool = True) -> FastMCP:
    verifier = StaticTokenVerifier(
        tokens={
            name: {"client_id": "app", "scopes": [], "sub": name}
            for name in ("alice", "bob")
        }
    )
    mcp = FastMCP("server", auth=verifier if auth else None)
    uploads = FileUpload()

    @mcp.tool
    def store(ctx: Context) -> str:
        uploads.on_store(
            [{"name": "a.txt", "size": 1, "type": "text/plain", "data": "YQ=="}], ctx
        )
        return "stored"

    @mcp.tool
    def files(ctx: Context) -> str:
        return ",".join(f["name"] for f in uploads.on_list(ctx)) or "none"

    @mcp.tool
    async def remember(value: str, ctx: Context) -> str:
        await ctx.set_state("value", value)
        return "ok"

    @mcp.tool
    async def recall(ctx: Context) -> str:
        return str(await ctx.get_state("value"))

    @mcp.tool
    async def unlock(ctx: Context) -> str:
        await ctx.enable_components(tags={"admin"})
        return "ok"

    @mcp.tool(tags={"admin"})
    def admin() -> str:
        return "admin"

    mcp.disable(tags={"admin"})
    return mcp


def _call(
    client: TestClient,
    tool: str,
    arguments: dict[str, str] | None = None,
    *,
    user: str | None,
    session_id: str | None = None,
    version: str = LEGACY,
) -> str:
    headers = {
        "accept": "application/json, text/event-stream",
        "mcp-protocol-version": version,
    }
    if user is not None:
        headers["authorization"] = f"Bearer {user}"
    if session_id is not None:
        headers["mcp-session-id"] = session_id
    params: dict[str, object] = {"name": tool, "arguments": arguments or {}}
    if version == MODERN:
        headers |= {"mcp-method": "tools/call", "mcp-name": tool}
        params["_meta"] = {
            "io.modelcontextprotocol/protocolVersion": MODERN,
            "io.modelcontextprotocol/clientInfo": {"name": "c", "version": "1"},
            "io.modelcontextprotocol/clientCapabilities": {},
        }
    response = client.post(
        "/mcp",
        headers=headers,
        json={"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params},
    )
    body = response.json()
    if "error" in body:
        return body["error"]["message"]
    return body["result"]["content"][0]["text"]


@pytest.fixture
def stateless() -> Iterator[TestClient]:
    app = _server().http_app(stateless_http=True, json_response=True)
    with TestClient(app, base_url="http://127.0.0.1") as client:
        yield client


def test_header_cannot_name_another_users_scope(stateless: TestClient):
    assert _call(stateless, "store", user="alice", version=MODERN) == "stored"
    assert _call(stateless, "unlock", user="alice", version=MODERN) == "ok"
    assert _call(stateless, "files", user="alice", version=MODERN) == "a.txt"
    assert _call(stateless, "admin", user="alice", version=MODERN) == "admin"

    assert _call(stateless, "files", user="bob", session_id=ALICE_KEY) == "none"
    assert "Unknown tool" in _call(stateless, "admin", user="bob", session_id=ALICE_KEY)


def test_same_header_is_separate_for_each_user(stateless: TestClient):
    _call(stateless, "store", user="alice", session_id="shared")
    _call(stateless, "remember", {"value": "a"}, user="alice", session_id="shared")

    assert _call(stateless, "files", user="alice", session_id="shared") == "a.txt"
    assert _call(stateless, "recall", user="alice", session_id="shared") == "a"
    assert _call(stateless, "files", user="bob", session_id="shared") == "none"
    assert _call(stateless, "recall", user="bob", session_id="shared") == "None"


def test_unauthenticated_header_still_carries_state():
    app = _server(auth=False).http_app(stateless_http=True, json_response=True)
    with TestClient(app, base_url="http://127.0.0.1") as client:
        _call(client, "remember", {"value": "a"}, user=None, session_id="one")
        assert _call(client, "recall", user=None, session_id="one") == "a"
        assert _call(client, "recall", user=None, session_id="two") == "None"


def test_sessionless_request_cannot_name_an_issued_session():
    """A 2026-07-28 request has no session, so its header reaches none."""
    app = _server().http_app(json_response=True)
    with TestClient(app, base_url="http://127.0.0.1") as client:
        opened = client.post(
            "/mcp",
            headers={
                "accept": "application/json, text/event-stream",
                "authorization": "Bearer alice",
            },
            json={
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {
                    "protocolVersion": LEGACY,
                    "capabilities": {},
                    "clientInfo": {"name": "c", "version": "1"},
                },
            },
        )
        issued = opened.headers["mcp-session-id"]
        _call(client, "remember", {"value": "a"}, user="alice", session_id=issued)
        assert _call(client, "recall", user="alice", session_id=issued) == "a"

        seen = _call(client, "recall", user="bob", session_id=issued, version=MODERN)
        assert seen == "None"
        _call(
            client,
            "remember",
            {"value": "b"},
            user="bob",
            session_id=issued,
            version=MODERN,
        )
        assert _call(client, "recall", user="alice", session_id=issued) == "a"

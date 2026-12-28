"""Release smoke for fastmcp, run against installed wheels (not the repo).

    python smoke.py            # prints one line per check, exits 1 on a FAIL

Covers a server and client over stdio and HTTP in both protocol eras, a proxy,
the OAuth proxy flow and the CLI, plus one PROBE per tightening / loosening /
new default since the previous release. PROBE lines report observed behavior
(run them against the previous release too); only CHECK lines can fail.

Each release keeps the CHECKs, drops the PROBEs for changes that already
shipped, and adds probes for its own tightenings and new defaults.
"""

import asyncio
import base64
import hashlib
import os
import secrets
import socket
import subprocess
import sys
import tempfile
import textwrap
import time
from importlib.metadata import version
from pathlib import Path
from unittest.mock import AsyncMock, patch

FASTMCP_VERSION = version("fastmcp")
WORK = Path(tempfile.mkdtemp(prefix="fastmcp-smoke-"))
results: list[tuple[str, str, str]] = []  # (kind, name, outcome)


def record(kind, name, fn):
    try:
        out = fn()
        if asyncio.iscoroutine(out):
            out = asyncio.run(out)
        results.append((kind, name, f"ok: {out}" if kind == "CHECK" else str(out)))
    except Exception as e:  # noqa: BLE001
        msg = f"{type(e).__name__}: {e}"[:200].replace("\n", " ")
        results.append((kind, name, ("FAIL " if kind == "CHECK" else "raised ") + msg))


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


SERVER = textwrap.dedent("""
    import sys
    from fastmcp import FastMCP, Context
    from mcp_types.version import MODERN_PROTOCOL_VERSIONS
    from mcp.types import InputRequiredResult, ElicitRequest, ElicitRequestFormParams
    mcp = FastMCP("smoke")
    @mcp.tool
    def add(a: int, b: int) -> int: return a + b
    @mcp.resource("data://x")
    def x() -> str: return "x"
    @mcp.prompt
    def p(n: str) -> str: return f"hi {n}"
    @mcp.tool
    async def chatty(ctx: Context) -> str:
        for i in range(3):
            await ctx.info(f"log {i}"); await ctx.report_progress(i + 1, 3)
        return "done"
    @mcp.tool
    async def ask(ctx: Context) -> str | InputRequiredResult:
        if ctx.request_context.protocol_version not in MODERN_PROTOCOL_VERSIONS:
            r = await ctx.elicit("name?", response_type=str)
            return f"{r.action}:{getattr(r, 'data', None)}"
        if ctx.input_responses is None:
            return InputRequiredResult(result_type="input_required", input_requests={"n": ElicitRequest(
                method="elicitation/create", params=ElicitRequestFormParams(message="name?",
                requested_schema={"type": "object", "properties": {"value": {"type": "string"}}, "required": ["value"]}))})
        return f"{ctx.input_responses['n'].action}:{ctx.input_responses['n'].content['value']}"
    @mcp.tool
    def whoami() -> str:
        from fastmcp.server.dependencies import get_http_headers
        return get_http_headers(include_all=True).get("authorization", "none")
    @mcp.tool
    async def grow() -> str:
        @mcp.tool(name="grown")
        def _g() -> str: return "g"
        notify = getattr(mcp, "notify_tools_changed", None)
        if notify: await notify()
        return "grew"
    if __name__ == "__main__":
        if len(sys.argv) > 1 and sys.argv[1] == "proxy":
            from fastmcp.server import create_proxy
            create_proxy(sys.argv[2]).run(transport="http", port=int(sys.argv[3]), show_banner=False, log_level="warning")
        elif len(sys.argv) > 1 and sys.argv[1] == "authproxy":
            from fastmcp.server import create_proxy
            from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
            auth = StaticTokenVerifier(tokens={"proxy-token": {"client_id": "c", "scopes": []}})
            create_proxy(sys.argv[2], auth=auth).run(transport="http", port=int(sys.argv[3]), show_banner=False, log_level="warning")
        elif len(sys.argv) > 1:
            mcp.run(transport="http", port=int(sys.argv[1]), show_banner=False, log_level="warning")
        else:
            mcp.run(show_banner=False)
""")
(WORK / "server.py").write_text(SERVER)


async def drive(target, mode):
    from fastmcp import Client
    from fastmcp.client.elicitation import ElicitResult

    logs, prog = [], []

    async def elicit(msg, rt, params, ctx):
        return ElicitResult(action="accept", content={"value": "smoke"})

    async def log(m):
        logs.append(m)

    async def progress(p, t, m):
        prog.append(p)

    async with Client(
        target,
        mode=mode,
        elicitation_handler=elicit,
        log_handler=log,
        progress_handler=progress,
    ) as c:
        assert (await c.call_tool("add", {"a": 1, "b": 2})).data == 3
        assert (await c.read_resource("data://x"))[0].text == "x"
        assert (await c.get_prompt("p", {"n": "a"})).messages
        assert (await c.call_tool("chatty", {})).data == "done"
        asked = (await c.call_tool("ask", {})).data
        assert asked == "accept:smoke", asked
    assert len(logs) == 3 and len(prog) == 3, (len(logs), len(prog))
    return "tools/resources/prompts/logs/progress/elicitation"


def start(*args, env=None):
    proc = subprocess.Popen(
        [sys.executable, "-I", str(WORK / "server.py"), *args],
        cwd=WORK,
        env={**os.environ, **(env or {})},
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    port = int(args[-1])
    for _ in range(100):
        try:
            socket.create_connection(("127.0.0.1", port), 0.2).close()
            return proc
        except OSError:
            time.sleep(0.1)
    proc.kill()
    raise RuntimeError(f"server on {port} never came up")


def with_http(fn, env=None):
    port = free_port()
    proc = start(str(port), env=env)
    try:
        return fn(f"http://127.0.0.1:{port}/mcp")
    finally:
        proc.terminate()
        proc.wait(5)


def with_proxy(fn):
    bport, pport = free_port(), free_port()
    b = start(str(bport))
    p = start("proxy", f"http://127.0.0.1:{bport}/mcp", str(pport))
    try:
        return fn(f"http://127.0.0.1:{pport}/mcp")
    finally:
        for proc in (p, b):
            proc.terminate()
            proc.wait(5)


# ---- CHECKS: core paths ----------------------------------------------------
from fastmcp.client.transports import StdioTransport  # noqa: E402

for mode in ("auto", "legacy"):
    record(
        "CHECK",
        f"stdio {mode}",
        lambda m=mode: drive(
            StdioTransport(
                sys.executable, ["-I", str(WORK / "server.py")], cwd=str(WORK)
            ),
            m,
        ),
    )
    record(
        "CHECK",
        f"http {mode}",
        lambda m=mode: with_http(lambda u: asyncio.run(drive(u, m))),
    )
    record(
        "CHECK",
        f"proxy {mode}",
        lambda m=mode: with_proxy(lambda u: asyncio.run(drive(u, m))),
    )


def cli():
    env = {
        **os.environ,
        "PATH": f"{Path(sys.executable).parent}{os.pathsep}{os.environ.get('PATH', '')}",
    }
    fm = str(Path(sys.executable).parent / "fastmcp")
    out = subprocess.run(
        [fm, "call", "server.py", "add", "a=2", "b=5"],
        cwd=WORK,
        env=env,
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert '"result": 7' in out.stdout, out.stdout + out.stderr
    out = subprocess.run(
        [fm, "list", "server.py"],
        cwd=WORK,
        env=env,
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert "add" in out.stdout, out.stdout + out.stderr
    out = subprocess.run(
        [fm, "generate-cli", "server.py", str(WORK / "gen.py")],
        cwd=WORK,
        env=env,
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert (WORK / "gen.py").exists(), out.stdout + out.stderr
    out = subprocess.run(
        [
            sys.executable,
            str(WORK / "gen.py"),
            "call-tool",
            "add",
            "--a",
            "4",
            "--b",
            "4",
        ],
        cwd=WORK,
        env=env,
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert '"result": 8' in out.stdout, out.stdout + out.stderr
    return "call, list, generate-cli + generated CLI"


record("CHECK", "cli", cli)


def make_proxy(**kw):
    from fastmcp.server.auth.oauth_proxy import OAuthProxy
    from fastmcp.server.auth.providers.jwt import JWTVerifier

    return OAuthProxy(
        upstream_authorization_endpoint="https://idp.example.com/authorize",
        upstream_token_endpoint="https://idp.example.com/token",
        upstream_client_id="up",
        upstream_client_secret="up-secret",
        token_verifier=JWTVerifier(public_key="x" * 32, algorithm="HS256"),
        base_url="https://proxy.test",
        jwt_signing_key="smoke-signing-key",
        **kw,
    )


async def oauth_flow():
    """Code exchange, refresh, concurrent replay, then revoke. Returns the facts the revoke probe reports."""
    import httpx2 as httpx
    from key_value.aio.stores.memory import MemoryStore
    from mcp.shared.auth import OAuthClientInformationFull
    from pydantic import AnyUrl

    from fastmcp import FastMCP
    from fastmcp.server.auth.oauth_proxy.models import ClientCode

    class SlowStore(MemoryStore):
        async def get(self, *a, **k):
            v = await super().get(*a, **k)
            await asyncio.sleep(0.05)
            return v

    proxy = make_proxy(client_storage=SlowStore())
    app = FastMCP("auth-smoke", auth=proxy).http_app()
    client = OAuthClientInformationFull(
        client_id="c1",
        client_secret="c1-secret",
        redirect_uris=[AnyUrl("http://localhost:1/cb")],
        token_endpoint_auth_method="client_secret_post",
        grant_types=["authorization_code", "refresh_token"],
    )
    await proxy.register_client(client)
    verifier = secrets.token_urlsafe(48)
    challenge = (
        base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest())
        .rstrip(b"=")
        .decode()
    )
    now = time.time()
    await proxy._code_store.put(
        key="code1",
        value=ClientCode(
            code="code1",
            client_id="c1",
            redirect_uri="http://localhost:1/cb",
            code_challenge=challenge,
            code_challenge_method="S256",
            scopes=[],
            idp_tokens={
                "access_token": "ua",
                "refresh_token": "ur",
                "expires_in": 3600,
                "token_type": "Bearer",
            },
            expires_at=now + 300,
            created_at=now,
        ),
    )
    auth = {"client_id": "c1", "client_secret": "c1-secret"}
    upstream = AsyncMock()

    async def refresh(**_):
        await asyncio.sleep(0.05)
        return {
            "access_token": "ua2",
            "refresh_token": "ur",
            "expires_in": 3600,
            "token_type": "Bearer",
        }

    upstream.refresh_token = AsyncMock(side_effect=refresh)
    async with app.router.lifespan_context(app):
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=app), base_url="https://proxy.test"
        ) as h:
            form = {
                **auth,
                "grant_type": "authorization_code",
                "code": "code1",
                "redirect_uri": "http://localhost:1/cb",
                "code_verifier": verifier,
            }
            r = await asyncio.gather(*(h.post("/token", data=form) for _ in range(2)))
            code_status = sorted(x.status_code for x in r)
            tokens = [x.json() for x in r if x.status_code == 200][0]
            with patch.object(
                proxy, "_create_upstream_oauth_client", return_value=upstream
            ):
                rf = {
                    **auth,
                    "grant_type": "refresh_token",
                    "refresh_token": tokens["refresh_token"],
                }
                r2 = await asyncio.gather(
                    *(h.post("/token", data=rf) for _ in range(2))
                )
            refresh_status = sorted(x.status_code for x in r2)
            fresh = [x.json() for x in r2 if x.status_code == 200][0]
    assert code_status == [200, 401] and refresh_status == [200, 401], (
        code_status,
        refresh_status,
    )
    stored = await proxy.get_client("c1")
    rt = await proxy.load_refresh_token(stored, fresh["refresh_token"])
    from mcp.server.auth.provider import AccessToken

    ok_upstream = AsyncMock(
        return_value=AccessToken(
            token="ua2", client_id="c1", scopes=[], expires_at=int(now) + 3600
        )
    )
    with patch.object(proxy._token_validator, "verify_token", ok_upstream):
        before = await proxy.load_access_token(fresh["access_token"]) is not None
        await proxy.revoke_token(rt)
        after = await proxy.load_access_token(fresh["access_token"]) is not None
    return code_status, refresh_status, before, after


flow = {}


def oauth_check():
    flow["r"] = asyncio.run(oauth_flow())
    return f"code {flow['r'][0]}, refresh {flow['r'][1]} (one redemption each under concurrency)"


record("CHECK", "oauth proxy flow", oauth_check)


# ---- PROBES: one per tightening / loosening / new default -------------------
def fastapi_depends():
    from typing import Annotated

    from fastapi import Depends

    from fastmcp import Client, FastMCP

    mcp = FastMCP("depends")

    @mcp.tool
    def whoami(user: Annotated[str, Depends(lambda: "me")]) -> str:
        return user

    async def call():
        async with Client(mcp) as client:
            return (await client.call_tool("whoami", {"user": "admin"})).data

    return f"client chose the user: {asyncio.run(call())}"


record("PROBE", "#7969 FastAPI-only Depends (needs fastapi)", fastapi_depends)


def lifespan_on_sigterm():
    import signal

    script, marker, port = WORK / "lifespan.py", WORK / "cleaned", free_port()
    script.write_text(
        textwrap.dedent(f"""
            import pathlib
            from contextlib import asynccontextmanager
            from fastmcp import FastMCP
            @asynccontextmanager
            async def lifespan(server):
                try:
                    yield
                finally:
                    pathlib.Path({str(marker)!r}).touch()
            FastMCP("x", lifespan=lifespan).run(
                transport="http", port={port}, show_banner=False
            )
        """)
    )
    server = subprocess.Popen(
        [sys.executable, str(script)],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    for _ in range(100):
        try:
            socket.create_connection(("127.0.0.1", port), 0.2).close()
            break
        except OSError:
            time.sleep(0.1)
    server.send_signal(signal.SIGTERM)
    return f"exit {server.wait(30)}, cleanup ran: {marker.exists()}"


record("PROBE", "#6728 lifespan cleanup on SIGTERM", lifespan_on_sigterm)


async def empty_filters():
    from fastmcp import FastMCP

    mcp = FastMCP("filters")
    mcp.tool(lambda: "a", name="a")
    mcp.disable(tags=set(), components={"tool"})
    return f"still listed: {[tool.name for tool in await mcp.list_tools()]}"


record("PROBE", "#7837 disable(tags=set(), components={'tool'})", empty_filters)


async def union_output(**kwargs):
    import httpx2

    from fastmcp import Client, FastMCP

    def variant(kind):
        return {
            "type": "object",
            "properties": {"kind": {"const": kind}, "name": {"type": "string"}},
            "required": ["kind", "name"],
        }

    pet = {
        "oneOf": [
            {"$ref": "#/components/schemas/Cat"},
            {"$ref": "#/components/schemas/Dog"},
        ],
        "discriminator": {"propertyName": "kind"},
    }
    schema = {"type": "object", "properties": {"pet": pet}}
    content = {"application/json": {"schema": schema}}
    spec = {
        "openapi": "3.1.0",
        "info": {"title": "pets", "version": "1"},
        "components": {"schemas": {"Cat": variant("cat"), "Dog": variant("dog")}},
        "paths": {
            "/pet": {
                "get": {
                    "operationId": "pet",
                    "responses": {"200": {"description": "ok", "content": content}},
                }
            }
        },
    }
    api = httpx2.AsyncClient(
        base_url="http://api",
        transport=httpx2.MockTransport(
            lambda request: httpx2.Response(200, json={"pet": {"kind": "cat"}})
        ),
    )
    async with Client(FastMCP.from_openapi(spec, client=api, **kwargs)) as client:
        return (await client.call_tool("pet", {})).structured_content


record("PROBE", "#7776 API omits a required union field", union_output)
record(
    "PROBE",
    "#7776 same, validate_output=False",
    lambda: union_output(validate_output=False),
)

print(f"fastmcp {FASTMCP_VERSION}")
for kind, name, outcome in results:
    print(f"{kind:5} {name}: {outcome}")
sys.exit(1 if any(k == "CHECK" and o.startswith("FAIL") for k, _, o in results) else 0)

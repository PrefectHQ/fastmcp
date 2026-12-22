"""OAuth endpoints that read a request body enforce a 4 MiB size limit."""

import json
from dataclasses import dataclass, field
from functools import partial
from urllib.parse import urlencode

import anyio
import pytest
from key_value.aio.stores.memory import MemoryStore
from mcp.server.auth.settings import ClientRegistrationOptions, RevocationOptions
from starlette.types import ASGIApp, Message

from fastmcp import FastMCP
from fastmcp.server.auth.oauth_proxy import OAuthProxy
from fastmcp.server.auth.providers.in_memory import InMemoryOAuthProvider
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier

MAX_BODY_SIZE = 4 * 1024 * 1024
CHUNK_SIZE = 64 * 1024
OVERSIZED_BODY_SIZE = MAX_BODY_SIZE + 2 * 1024 * 1024

JSON = "application/json"
FORM = "application/x-www-form-urlencoded"


@dataclass
class ASGIResult:
    status: int
    headers: dict[str, str]
    body: bytes
    bytes_consumed: int
    body_complete: bool = field(default=False)


async def asgi_request(
    app: ASGIApp,
    method: str,
    path: str,
    body: bytes,
    content_type: str,
    *,
    send_content_length: bool,
    extra_headers: list[tuple[bytes, bytes]] | None = None,
) -> ASGIResult:
    """Send a request in chunks, recording how much of the body the app read."""
    headers = [
        (b"host", b"127.0.0.1:8000"),
        (b"content-type", content_type.encode()),
        *(extra_headers or []),
    ]
    if send_content_length:
        headers.append((b"content-length", str(len(body)).encode()))
    scope = {
        "type": "http",
        "asgi": {"version": "3.0"},
        "http_version": "1.1",
        "method": method,
        "scheme": "http",
        "path": path,
        "raw_path": path.encode(),
        "root_path": "",
        "query_string": b"",
        "headers": headers,
        "client": ("127.0.0.1", 12345),
        "server": ("127.0.0.1", 8000),
    }

    chunks = [body[i : i + CHUNK_SIZE] for i in range(0, len(body), CHUNK_SIZE)]
    chunks = chunks or [b""]
    consumed = 0
    next_chunk = 0
    response_done = anyio.Event()
    status = 0
    response_headers: dict[str, str] = {}
    response_body = bytearray()

    async def receive() -> Message:
        nonlocal consumed, next_chunk
        if next_chunk < len(chunks):
            chunk = chunks[next_chunk]
            next_chunk += 1
            consumed += len(chunk)
            return {
                "type": "http.request",
                "body": chunk,
                "more_body": next_chunk < len(chunks),
            }
        await response_done.wait()
        return {"type": "http.disconnect"}

    async def send(message: Message) -> None:
        nonlocal status
        if message["type"] == "http.response.start":
            status = message["status"]
            response_headers.update(
                (k.decode().lower(), v.decode()) for k, v in message["headers"]
            )
        elif message["type"] == "http.response.body":
            response_body.extend(message.get("body", b""))
            if not message.get("more_body", False):
                response_done.set()

    await app(scope, receive, send)
    return ASGIResult(
        status=status,
        headers=response_headers,
        body=bytes(response_body),
        bytes_consumed=consumed,
        body_complete=next_chunk == len(chunks),
    )


def oauth_proxy_app(*, enable_cimd: bool = True) -> ASGIApp:
    auth = OAuthProxy(
        upstream_authorization_endpoint="https://idp.example.com/authorize",
        upstream_token_endpoint="https://idp.example.com/token",
        upstream_revocation_endpoint="https://idp.example.com/revoke",
        upstream_client_id="id",
        upstream_client_secret="s",
        token_verifier=StaticTokenVerifier(tokens={}),
        base_url="http://127.0.0.1:8000",
        jwt_signing_key="k" * 32,
        client_storage=MemoryStore(),
        enable_cimd=enable_cimd,
    )
    return FastMCP("s", auth=auth).http_app()


def oauth_provider_app() -> ASGIApp:
    auth = InMemoryOAuthProvider(
        base_url="http://127.0.0.1:8000",
        client_registration_options=ClientRegistrationOptions(enabled=True),
        revocation_options=RevocationOptions(enabled=True),
    )
    return FastMCP("s", auth=auth).http_app()


APPS = {
    "oauth_proxy": oauth_proxy_app,
    "oauth_proxy_without_cimd": partial(oauth_proxy_app, enable_cimd=False),
    "oauth_provider": oauth_provider_app,
}

REGISTRATION = json.dumps(
    {"redirect_uris": ["http://localhost:9999/callback"], "client_name": "c"}
).encode()

# (app, path, content type, small body, status the endpoint itself returns)
ROUTES = [
    pytest.param("oauth_proxy", "/revoke", FORM, b"token=t", 401, id="proxy-revoke"),
    pytest.param("oauth_proxy_without_cimd", "/token", FORM, b"grant_type=authorization_code", 401, id="proxy-token-no-cimd"),
    pytest.param("oauth_proxy", "/register", JSON, REGISTRATION, 201, id="proxy-register"),
    pytest.param("oauth_proxy", "/token", FORM, b"grant_type=authorization_code", 401, id="proxy-token"),
    pytest.param("oauth_proxy", "/authorize", FORM, b"client_id=missing", 400, id="proxy-authorize"),
    pytest.param("oauth_proxy", "/consent", FORM, b"action=approve", 400, id="proxy-consent"),
    pytest.param("oauth_provider", "/register", JSON, REGISTRATION, 201, id="provider-register"),
    pytest.param("oauth_provider", "/token", FORM, b"grant_type=authorization_code", 401, id="provider-token"),
    pytest.param("oauth_provider", "/authorize", FORM, b"client_id=missing", 400, id="provider-authorize"),
    pytest.param("oauth_provider", "/revoke", FORM, b"token=t", 401, id="provider-revoke"),
]  # fmt: skip


def oversized_body(content_type: str) -> bytes:
    if content_type == JSON:
        padding = "x" * OVERSIZED_BODY_SIZE
        return json.dumps({"redirect_uris": [], "client_name": padding}).encode()
    # Many fields, so the form parser's own per-field size cap doesn't apply.
    fields = {f"field{i}": "x" * CHUNK_SIZE for i in range(96)}
    return urlencode(fields).encode()


@pytest.mark.parametrize("send_content_length", [True, False], ids=["sized", "chunked"])
@pytest.mark.parametrize(
    ("app_name", "path", "content_type", "small_body", "ok_status"), ROUTES
)
async def test_oversized_body_is_rejected_unread(
    app_name: str,
    path: str,
    content_type: str,
    small_body: bytes,
    ok_status: int,
    send_content_length: bool,
):
    app = APPS[app_name]()
    body = oversized_body(content_type)
    assert len(body) > MAX_BODY_SIZE

    result = await asgi_request(
        app, "POST", path, body, content_type, send_content_length=send_content_length
    )

    assert result.status == 413
    assert not result.body_complete
    assert result.bytes_consumed <= MAX_BODY_SIZE + CHUNK_SIZE


@pytest.mark.parametrize("send_content_length", [True, False], ids=["sized", "chunked"])
@pytest.mark.parametrize(
    ("app_name", "path", "content_type", "small_body", "ok_status"), ROUTES
)
async def test_small_body_reaches_endpoint(
    app_name: str,
    path: str,
    content_type: str,
    small_body: bytes,
    ok_status: int,
    send_content_length: bool,
):
    app = APPS[app_name]()

    result = await asgi_request(
        app,
        "POST",
        path,
        small_body,
        content_type,
        send_content_length=send_content_length,
    )

    assert result.status == ok_status, result.body
    assert result.body_complete


async def test_body_at_limit_is_accepted():
    metadata = json.loads(REGISTRATION)
    metadata["client_name"] = ""
    metadata["client_name"] = "x" * (MAX_BODY_SIZE - len(json.dumps(metadata)))
    body = json.dumps(metadata).encode()
    assert len(body) == MAX_BODY_SIZE

    result = await asgi_request(
        oauth_provider_app(), "POST", "/register", body, JSON, send_content_length=True
    )

    assert result.status == 201
    assert result.body_complete


@pytest.mark.parametrize("path", ["/register", "/token", "/revoke"])
async def test_rejection_keeps_cors_headers(path: str):
    app = oauth_proxy_app()

    result = await asgi_request(
        app,
        "POST",
        path,
        oversized_body(JSON if path == "/register" else FORM),
        JSON if path == "/register" else FORM,
        send_content_length=False,
        extra_headers=[(b"origin", b"http://example.com")],
    )

    assert result.status == 413
    assert result.headers["access-control-allow-origin"] == "*"

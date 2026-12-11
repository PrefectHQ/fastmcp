# /// script
# requires-python = ">=3.10"
# dependencies = [
#     "fastmcp==4.2.8",
#     "py-key-value-aio[filetree,memory,redis]==0.4.6",
#     "cryptography==50.0.0",
#     "joserfc==1.7.7",
#     "redis==8.0.1",
# ]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Python FastMCP's OAuthProxy, sharing a Redis store with a Go proxy.

The versions above are the ones FastMCP 4.2.8's lock file pins, the same
as interop/testdata/store_python.py's.

oauth/proxy_python_interop_test.go runs this with a JSON spec on stdin:

    {"command": "register" | "verify" | "refresh",
     "redis_url": "<url>",
     "authorize_url": "<url>", "token_url": "<url>", "revocation_url": "<url>",
     "issuer": "<url>", "public_key": "<PEM>",
     "client_id": "<id>", "token": "<token>"}

Each run builds an OAuthProxy configured as the Go test's proxy: the fake
identity provider's endpoints, base URL http://localhost:8000, an MCP
endpoint at /mcp, JWT signing key "test-signing-key", no consent page, and
py-key-value's RedisStore without encryption as its storage. It keeps no
state of its own, so everything it reads came through Redis.

    register  registers a client that redirects to
              http://localhost:3000/callback and prints {"client_id": ...}.
    verify    passes token to load_access_token and prints the subject,
              client ID, and scopes of the verified upstream token, or null
              when the proxy refuses it.
    refresh   redeems token, a refresh token the proxy issued to client_id,
              and prints the token response.
"""

import asyncio
import json
import logging
import sys
import uuid

from key_value.aio.stores.redis import RedisStore
from mcp.shared.auth import OAuthClientInformationFull

from fastmcp.server.auth.oauth_proxy import OAuthProxy
from fastmcp.server.auth.providers.jwt import JWTVerifier


def build_proxy(spec: dict) -> OAuthProxy:
    proxy = OAuthProxy(
        upstream_authorization_endpoint=spec["authorize_url"],
        upstream_token_endpoint=spec["token_url"],
        upstream_revocation_endpoint=spec["revocation_url"],
        upstream_client_id="upstream-client",
        upstream_client_secret="upstream-secret",
        token_verifier=JWTVerifier(public_key=spec["public_key"], issuer=spec["issuer"]),
        base_url="http://localhost:8000",
        jwt_signing_key="test-signing-key",
        require_authorization_consent=False,
        client_storage=RedisStore(url=spec["redis_url"]),
    )
    # The proxy creates its token issuer, bound to the MCP endpoint's URL,
    # when its routes are built.
    proxy.get_routes(mcp_path="/mcp")
    return proxy


async def register(proxy: OAuthProxy, spec: dict) -> dict:
    # The SDK's registration handler makes the client ID this way before it
    # calls register_client.
    client_id = str(uuid.uuid4())
    await proxy.register_client(
        OAuthClientInformationFull(client_id=client_id, redirect_uris=["http://localhost:3000/callback"])
    )
    return {"client_id": client_id}


async def verify(proxy: OAuthProxy, spec: dict) -> dict | None:
    verified = await proxy.load_access_token(spec["token"])
    if verified is None:
        return None
    return {"subject": verified.subject, "client_id": verified.client_id, "scopes": verified.scopes}


async def refresh(proxy: OAuthProxy, spec: dict) -> dict:
    client = await proxy.get_client(spec["client_id"])
    if client is None:
        sys.exit(f"Python cannot find client {spec['client_id']!r}")
    token = await proxy.load_refresh_token(client, spec["token"])
    if token is None:
        sys.exit("Python cannot find the refresh token's record")
    tokens = await proxy.exchange_refresh_token(client, token, token.scopes)
    return tokens.model_dump(exclude_none=True)


COMMANDS = {"register": register, "verify": verify, "refresh": refresh}


async def main() -> None:
    spec = json.load(sys.stdin)
    proxy = build_proxy(spec)
    print(json.dumps(await COMMANDS[spec["command"]](proxy, spec)))


if __name__ == "__main__":
    # load_access_token logs why it refuses a token at debug level and
    # returns None, so the reason reaches the Go test's output only this way.
    logging.getLogger("fastmcp").setLevel(logging.DEBUG)
    asyncio.run(main())

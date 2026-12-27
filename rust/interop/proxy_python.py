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
"""Python FastMCP's OAuthProxy, sharing a file tree store with a Rust proxy.

The versions above are the ones FastMCP 4.2.8's lock file pins, the same
as interop/store_python.py's.

crates/fastmcp-sdk-oauth/tests/proxy_interop/main.rs runs this with a JSON
spec on stdin:

    {"command": "register" | "verify" | "refresh" | "csrf_record",
     "directory": "<path>",
     "authorize_url": "<url>", "token_url": "<url>", "revocation_url": "<url>",
     "client_id": "<id>", "token": "<token>"}

Each run builds an OAuthProxy configured as the Rust test's proxy: the
fake upstream provider's endpoints, base URL http://localhost:8000, an MCP
endpoint at /mcp, JWT signing key "test-signing-key", no consent page, and
py-key-value's FileTreeStore without encryption in the directory as its
storage. It keeps no state of its own, so everything it reads came
through the files.

    register  registers a client that redirects to
              http://localhost:3000/callback and prints {"client_id": ...}.
    verify    passes token to load_access_token and prints the upstream
              token and client ID it verified, or null when the proxy
              refuses it.
    refresh   redeems token, a refresh token the proxy issued to client_id,
              and prints the token response.
    csrf_record reads the consent CSRF record under the token's hash.
"""

import asyncio
import json
import logging
import sys
import uuid
from pathlib import Path

from key_value.aio.stores.filetree import (
    FileTreeStore,
    FileTreeV1CollectionSanitizationStrategy,
    FileTreeV1KeySanitizationStrategy,
)
from mcp.shared.auth import OAuthClientInformationFull

from fastmcp.server.auth import AccessToken, TokenVerifier
from fastmcp.server.auth.oauth_proxy import OAuthProxy


class UpstreamVerifier(TokenVerifier):
    """Accepts the fake upstream provider's access tokens, which are not
    JWTs, as the Rust test's verifier does."""

    async def verify_token(self, token: str) -> AccessToken | None:
        if not token.startswith("upstream-access-"):
            return None
        return AccessToken(token=token, client_id="upstream-client", scopes=["read"])


def build_proxy(spec: dict) -> OAuthProxy:
    directory = Path(spec["directory"])
    store = FileTreeStore(
        data_directory=directory,
        key_sanitization_strategy=FileTreeV1KeySanitizationStrategy(directory),
        collection_sanitization_strategy=FileTreeV1CollectionSanitizationStrategy(directory),
    )
    proxy = OAuthProxy(
        upstream_authorization_endpoint=spec["authorize_url"],
        upstream_token_endpoint=spec["token_url"],
        upstream_revocation_endpoint=spec["revocation_url"],
        upstream_client_id="upstream-client",
        upstream_client_secret="upstream-secret",
        token_verifier=UpstreamVerifier(),
        base_url="http://localhost:8000",
        jwt_signing_key="test-signing-key",
        require_authorization_consent=False,
        allowed_client_redirect_uris=["http://localhost:*"],
        client_storage=store,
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
    return {"token": verified.token, "client_id": verified.client_id}


async def refresh(proxy: OAuthProxy, spec: dict) -> dict:
    client = await proxy.get_client(spec["client_id"])
    if client is None:
        sys.exit(f"Python cannot find client {spec['client_id']!r}")
    token = await proxy.load_refresh_token(client, spec["token"])
    if token is None:
        sys.exit("Python cannot find the refresh token's record")
    tokens = await proxy.exchange_refresh_token(client, token, token.scopes)
    return tokens.model_dump(exclude_none=True)


async def csrf_record(proxy: OAuthProxy, spec: dict) -> dict | None:
    from fastmcp.server.auth.oauth_proxy.models import _hash_token

    record = await proxy._consent_csrf_store.get(key=_hash_token(spec["token"]))
    return record.model_dump() if record is not None else None


COMMANDS = {"register": register, "verify": verify, "refresh": refresh, "csrf_record": csrf_record}


async def main() -> None:
    spec = json.load(sys.stdin)
    proxy = build_proxy(spec)
    print(json.dumps(await COMMANDS[spec["command"]](proxy, spec)))


if __name__ == "__main__":
    # load_access_token logs why it refuses a token at debug level and
    # returns None, so the reason reaches the Rust test's output only this
    # way.
    logging.basicConfig(stream=sys.stderr)
    logging.getLogger("fastmcp").setLevel(logging.DEBUG)
    asyncio.run(main())

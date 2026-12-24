"""Storage failures at the OAuth proxy's token endpoint."""

import hashlib
import time
from base64 import urlsafe_b64encode
from collections.abc import AsyncIterator, Mapping
from typing import Any, SupportsFloat
from unittest.mock import AsyncMock, patch

import httpx2
import pytest
from key_value.aio.stores.memory import MemoryStore
from mcp.shared.auth import OAuthClientInformationFull, OAuthToken
from pydantic import AnyUrl
from starlette.applications import Starlette

from fastmcp.server.auth.auth import TokenVerifier
from fastmcp.server.auth.oauth_proxy import OAuthProxy
from fastmcp.server.auth.oauth_proxy import proxy as proxy_module
from fastmcp.server.auth.oauth_proxy.models import ClientCode

from .test_single_use import non_rotating_upstream

TokenEndpoint = tuple[OAuthProxy, MemoryStore, httpx2.AsyncClient, dict[str, str]]


@pytest.fixture
async def token_endpoint(
    jwt_verifier: TokenVerifier, request: pytest.FixtureRequest
) -> AsyncIterator[TokenEndpoint]:
    storage = MemoryStore(max_entries_per_collection=getattr(request, "param", None))
    proxy = OAuthProxy(
        upstream_authorization_endpoint="https://idp.example.com/authorize",
        upstream_token_endpoint="https://idp.example.com/token",
        upstream_client_id="upstream-client",
        token_verifier=jwt_verifier,
        base_url="https://proxy.example.com",
        jwt_signing_key="test-signing-key",
        client_storage=storage,
        client_registration_ttl_seconds=3600,
    )
    redirect_uri = "http://localhost/callback"
    await proxy.register_client(
        OAuthClientInformationFull(
            client_id="test-client", redirect_uris=[AnyUrl(redirect_uri)]
        )
    )

    # The mock IdP's callback has already obtained these upstream tokens.
    verifier = "test-code-verifier" * 3
    challenge = urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest())
    now = time.time()
    code = "test-code"
    await proxy._code_store.put(
        key=code,
        value=ClientCode(
            code=code,
            client_id="test-client",
            redirect_uri=redirect_uri,
            code_challenge=challenge.decode().rstrip("="),
            code_challenge_method="S256",
            scopes=["read"],
            idp_tokens={
                "access_token": "upstream-access",
                "refresh_token": "upstream-refresh",
                "expires_in": 3600,
            },
            expires_at=now + 300,
            created_at=now,
        ),
        ttl=300,
    )
    form = {
        "grant_type": "authorization_code",
        "code": code,
        "client_id": "test-client",
        "redirect_uri": redirect_uri,
        "code_verifier": verifier,
    }
    app = Starlette(routes=proxy.get_routes("/mcp"))
    async with httpx2.AsyncClient(
        transport=httpx2.ASGITransport(app=app, raise_app_exceptions=False),
        base_url="https://proxy.example.com",
    ) as http:
        yield proxy, storage, http, form


async def _refresh_form(
    http: httpx2.AsyncClient, code_form: dict[str, str]
) -> dict[str, str]:
    initial = await http.post("/token", data=code_form)
    assert initial.status_code == 200, initial.text
    previous = OAuthToken.model_validate(initial.json()).refresh_token
    assert previous is not None
    return {
        "grant_type": "refresh_token",
        "client_id": code_form["client_id"],
        "refresh_token": previous,
    }


@pytest.mark.parametrize(
    ("grant_type", "failed_collection", "write_number"),
    [
        ("authorization_code", "mcp-jti-mappings", 1),
        ("authorization_code", "mcp-jti-mappings", 2),
        ("authorization_code", "mcp-refresh-tokens", 1),
        ("authorization_code", "mcp-oauth-proxy-clients", 1),
        ("refresh_token", "mcp-jti-mappings", 1),
        ("refresh_token", "mcp-jti-mappings", 2),
        ("refresh_token", "mcp-oauth-proxy-clients", 1),
    ],
)
async def test_exchange_retries_after_storage_write_fails(
    token_endpoint: TokenEndpoint,
    grant_type: str,
    failed_collection: str,
    write_number: int,
) -> None:
    proxy, storage, http, form = token_endpoint
    if grant_type == "refresh_token":
        form = await _refresh_form(http, form)

    mappings = set(await storage.keys(collection="mcp-jti-mappings"))
    grants = set(await storage.keys(collection="mcp-upstream-tokens"))
    refresh_tokens = set(await storage.keys(collection="mcp-refresh-tokens"))
    real_put = storage.put
    writes = 0

    async def fail_write(
        key: str,
        value: Mapping[str, Any],
        *,
        collection: str | None = None,
        ttl: SupportsFloat | None = None,
    ) -> None:
        nonlocal writes
        if collection == failed_collection:
            writes += 1
            if writes == write_number:
                if write_number == 2:
                    # A failed write reply can leave the mapping in storage.
                    await real_put(key, value, collection=collection, ttl=ttl)
                raise ConnectionError("store unavailable")
        await real_put(key, value, collection=collection, ttl=ttl)

    with patch.object(
        proxy, "_create_upstream_oauth_client", return_value=non_rotating_upstream()
    ):
        with patch.object(storage, "put", side_effect=fail_write):
            first = await http.post("/token", data=form)
        assert first.status_code == 500, first.text
        assert set(await storage.keys(collection="mcp-jti-mappings")) == mappings
        assert set(await storage.keys(collection="mcp-upstream-tokens")) == grants
        assert (
            set(await storage.keys(collection="mcp-refresh-tokens")) == refresh_tokens
        )

        retry = await http.post("/token", data=form)
        assert retry.status_code == 200, retry.text
        tokens = OAuthToken.model_validate(retry.json())
        assert tokens.refresh_token is not None
        assert tokens.refresh_token != form.get("refresh_token")

        replay = await http.post("/token", data=form)
        assert replay.status_code == 401, replay.text
        assert replay.json()["error"] == "invalid_grant"


@pytest.mark.parametrize("grant_type", ["authorization_code", "refresh_token"])
@pytest.mark.parametrize("delete_committed", [False, True])
async def test_exchange_does_not_restore_credential_on_uncertain_delete(
    token_endpoint: TokenEndpoint, grant_type: str, delete_committed: bool
) -> None:
    proxy, _, http, form = token_endpoint
    if grant_type == "refresh_token":
        form = await _refresh_form(http, form)
        credential_store = proxy._refresh_token_store
    else:
        credential_store = proxy._code_store

    real_delete = credential_store.delete

    async def lose_delete_response(key: str) -> bool:
        if delete_committed:
            assert await real_delete(key=key)
        raise ConnectionError("store response lost")

    with patch.object(
        proxy, "_create_upstream_oauth_client", return_value=non_rotating_upstream()
    ):
        with patch.object(credential_store, "delete", side_effect=lose_delete_response):
            first = await http.post("/token", data=form)
        assert first.status_code == 500, first.text

        retry = await http.post("/token", data=form)
        assert retry.status_code == (401 if delete_committed else 200), retry.text
        if delete_committed:
            assert retry.json()["error"] == "invalid_grant"


@pytest.mark.parametrize("grant_type", ["authorization_code", "refresh_token"])
async def test_exchange_rejects_credential_that_expires_during_preparation(
    token_endpoint: TokenEndpoint, grant_type: str
) -> None:
    proxy, _, http, form = token_endpoint
    if grant_type == "refresh_token":
        form = await _refresh_form(http, form)
        expires_at = proxy.jwt_issuer.verify_token(
            form["refresh_token"], expected_token_use="refresh"
        )["exp"]
    else:
        code = await proxy._code_store.get(key=form["code"])
        assert code is not None
        expires_at = code.expires_at

    now = time.time()
    real_put = proxy._client_store.put

    async def slow_registration_write(*args: Any, **kwargs: Any) -> None:
        nonlocal now
        await real_put(*args, **kwargs)
        now = expires_at + 1

    with (
        patch.object(
            proxy, "_create_upstream_oauth_client", return_value=non_rotating_upstream()
        ),
        patch.object(proxy_module.time, "time", side_effect=lambda: now),
        patch.object(proxy._client_store, "put", side_effect=slow_registration_write),
    ):
        response = await http.post("/token", data=form)

    assert response.status_code == 401, response.text
    assert response.json()["error"] == "invalid_grant"


async def test_refresh_retries_with_persisted_upstream_rotation(
    token_endpoint: TokenEndpoint,
) -> None:
    proxy, _, http, code_form = token_endpoint
    form = await _refresh_form(http, code_form)
    upstream = AsyncMock()
    upstream.refresh_token.side_effect = [
        {
            "access_token": "first-upstream-access",
            "refresh_token": "rotated-upstream-refresh",
            "expires_in": 3600,
        },
        {"access_token": "second-upstream-access", "expires_in": 3600},
    ]
    with patch.object(proxy, "_create_upstream_oauth_client", return_value=upstream):
        with patch.object(
            proxy._jti_mapping_store,
            "put",
            side_effect=ConnectionError("store unavailable"),
        ):
            first = await http.post("/token", data=form)
        assert first.status_code == 500, first.text

        retry = await http.post("/token", data=form)
        assert retry.status_code == 200, retry.text
    assert [
        call.kwargs["refresh_token"] for call in upstream.refresh_token.await_args_list
    ] == [
        "upstream-refresh",
        "rotated-upstream-refresh",
    ]


@pytest.mark.parametrize("failed_record", ["rotation", "replacement"])
@pytest.mark.parametrize("store_recovers", [True, False])
async def test_refresh_retries_rotation_writes_after_consumption(
    token_endpoint: TokenEndpoint, failed_record: str, store_recovers: bool
) -> None:
    proxy, _, http, code_form = token_endpoint
    form = await _refresh_form(http, code_form)
    store = (
        proxy._rotated_refresh_store
        if failed_record == "rotation"
        else proxy._refresh_token_store
    )
    real_put = store.put
    put_attempts = 0

    async def fail_rotation_write(*args: Any, **kwargs: Any) -> None:
        nonlocal put_attempts
        put_attempts += 1
        if not store_recovers:
            raise ConnectionError("store unavailable")
        await real_put(*args, **kwargs)
        if put_attempts == 1:
            raise ConnectionError("store response lost")

    with (
        patch.object(
            proxy, "_create_upstream_oauth_client", return_value=non_rotating_upstream()
        ),
        patch.object(store, "put", side_effect=fail_rotation_write),
    ):
        first = await http.post("/token", data=form)
    assert put_attempts == 2
    assert first.status_code == (200 if store_recovers else 500), first.text

    grant = proxy.jwt_issuer.verify_token(
        form["refresh_token"], expected_token_use="refresh"
    )["grant"]
    later = time.time() + proxy_module._REFRESH_REUSE_GRACE_SECONDS + 1
    with patch.object(proxy_module.time, "time", return_value=later):
        replay = await http.post("/token", data=form)
    assert replay.status_code == 401, replay.text
    assert replay.json()["error"] == "invalid_grant"
    marker_written = store_recovers or failed_record == "replacement"
    assert (await proxy._ended_grant_store.get(key=grant) is not None) == marker_written


@pytest.mark.parametrize("token_endpoint", [1], indirect=True)
async def test_rotation_reuses_the_old_metadata_slot_in_bounded_storage(
    token_endpoint: TokenEndpoint,
) -> None:
    proxy, _, http, code_form = token_endpoint
    form = await _refresh_form(http, code_form)
    with patch.object(
        proxy, "_create_upstream_oauth_client", return_value=non_rotating_upstream()
    ):
        response = await http.post("/token", data=form)

    assert response.status_code == 200, response.text
    replacement = OAuthToken.model_validate(response.json()).refresh_token
    assert replacement is not None and replacement != form["refresh_token"]

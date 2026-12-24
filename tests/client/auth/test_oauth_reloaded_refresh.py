"""A token reloaded from storage is refreshed at its authorization server."""

import time
from collections.abc import AsyncGenerator
from contextlib import asynccontextmanager
from urllib.parse import parse_qs

import httpx2
import pytest
from key_value.aio.stores.memory import MemoryStore
from mcp.shared.auth import OAuthClientInformationFull, OAuthToken

from fastmcp.client.auth import OAuth

SERVER = "https://mcp.example.com"
ISSUER = "https://auth.example.com"


class Network:
    """An MCP server and a separate authorization server."""

    def __init__(self, publishes_metadata: bool = True):
        self.publishes_metadata = publishes_metadata
        self.token_requests: list[str] = []

    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        url = str(request.url)
        if request.url.path.endswith("/token"):
            self.token_requests.append(url)
            assert parse_qs(request.content.decode())["refresh_token"] == ["refresh"]
            return httpx2.Response(
                200,
                json={
                    "access_token": "fresh",
                    "token_type": "Bearer",
                    "expires_in": 300,
                },
            )
        if self.publishes_metadata and url.startswith(
            f"{SERVER}/.well-known/oauth-protected-resource"
        ):
            return httpx2.Response(
                200,
                json={"resource": f"{SERVER}/mcp", "authorization_servers": [ISSUER]},
            )
        if self.publishes_metadata and url.startswith(
            f"{ISSUER}/.well-known/oauth-authorization-server"
        ):
            return httpx2.Response(
                200,
                json={
                    "issuer": ISSUER,
                    "authorization_endpoint": f"{ISSUER}/authorize",
                    "token_endpoint": f"{ISSUER}/token",
                    "response_types_supported": ["code"],
                },
            )
        if request.url.path == "/mcp":
            return httpx2.Response(
                200, json={"authorization": request.headers.get("Authorization")}
            )
        return httpx2.Response(404)

    @asynccontextmanager
    async def client(self, **kwargs: object) -> AsyncGenerator[httpx2.AsyncClient]:
        async with httpx2.AsyncClient(transport=httpx2.MockTransport(self)) as client:
            yield client


async def restarted_client(network: Network) -> OAuth:
    """An OAuth client over a store holding an expired access token."""
    store = MemoryStore()
    oauth = OAuth(
        f"{SERVER}/mcp",
        token_storage=store,
        httpx_client_factory=network.client,  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
    )
    await oauth.token_storage_adapter.set_tokens(
        OAuthToken(
            access_token="stale",
            token_type="Bearer",
            expires_in=-60,
            refresh_token="refresh",
        )
    )
    await oauth.token_storage_adapter.set_client_info(
        OAuthClientInformationFull(client_id="client", redirect_uris=None)
    )
    return oauth


@pytest.mark.parametrize(
    ("publishes_metadata", "token_requests", "authorization"),
    [
        pytest.param(True, [f"{ISSUER}/token"], "Bearer fresh", id="discovered"),
        pytest.param(False, [], None, id="undiscoverable"),
    ],
)
async def test_refresh_token_never_goes_to_the_mcp_server(
    publishes_metadata: bool, token_requests: list[str], authorization: str | None
):
    network = Network(publishes_metadata)
    oauth = await restarted_client(network)

    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(network), auth=oauth
    ) as http:
        response = await http.get(f"{SERVER}/mcp")

    assert network.token_requests == token_requests
    assert response.json() == {"authorization": authorization}


def token_requests_to(network: Network, host: str) -> list[str]:
    return [url for url in network.token_requests if url.startswith(host)]


async def test_token_that_expires_after_the_check_is_not_sent_to_the_mcp_server(
    monkeypatch: pytest.MonkeyPatch,
):
    """The token can expire while the request waits for the flow's lock."""
    network = Network()
    oauth = await restarted_client(network)
    prepare = oauth._prepare_refresh

    async def expires_after_the_check() -> None:
        await oauth._initialize()
        oauth.context.token_expiry_time = time.time() + 60
        await prepare()
        oauth.context.token_expiry_time = time.time() - 1

    monkeypatch.setattr(oauth, "_prepare_refresh", expires_after_the_check)
    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(network), auth=oauth
    ) as http:
        await http.get(f"{SERVER}/mcp")

    assert token_requests_to(network, SERVER) == []


async def test_refresh_token_survives_an_outage_during_discovery():
    network = Network()
    oauth = await restarted_client(network)
    online = False

    def handle(request: httpx2.Request) -> httpx2.Response:
        if not online:
            raise httpx2.ConnectError("offline")
        return network(request)

    @asynccontextmanager
    async def client(**kwargs: object) -> AsyncGenerator[httpx2.AsyncClient]:
        async with httpx2.AsyncClient(transport=httpx2.MockTransport(handle)) as http:
            yield http

    oauth.httpx_client_factory = client  # type: ignore[assignment]  # ty:ignore[invalid-assignment]
    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(handle), auth=oauth
    ) as http:
        with pytest.raises(httpx2.ConnectError):
            await http.get(f"{SERVER}/mcp")
        online = True
        response = await http.get(f"{SERVER}/mcp")

    assert response.json() == {"authorization": "Bearer fresh"}
    assert network.token_requests == [f"{ISSUER}/token"]


async def test_cimd_refresh_token_stays_with_the_server_that_issued_it():
    """A CIMD client ID is portable between issuers; its refresh token isn't."""
    client_id = "https://app.example.com/client.json"
    network = Network()
    oauth = await restarted_client(network)
    oauth.context.client_metadata_url = client_id
    await oauth.token_storage_adapter.set_client_info(
        OAuthClientInformationFull(
            client_id=client_id,
            redirect_uris=None,
            issuer="https://original.example.com",
        )
    )
    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(network), auth=oauth
    ) as http:
        await http.get(f"{SERVER}/mcp")

    assert network.token_requests == []


@pytest.mark.parametrize(
    ("recorded", "token_requests"),
    [
        pytest.param(ISSUER, [f"{ISSUER}/token"], id="same-issuer"),
        pytest.param("https://original.example.com", [], id="other-issuer"),
    ],
)
async def test_refresh_token_stays_with_the_server_that_issued_it(
    recorded: str, token_requests: list[str]
):
    network = Network()
    oauth = await restarted_client(network)
    await oauth.token_storage_adapter.set_token_issuer(recorded)

    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(network), auth=oauth
    ) as http:
        await http.get(f"{SERVER}/mcp")

    assert network.token_requests == token_requests


async def test_issuer_is_recorded_for_tokens_stored_before_it_was_tracked():
    network = Network()
    oauth = await restarted_client(network)

    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(network), auth=oauth
    ) as http:
        await http.get(f"{SERVER}/mcp")

    assert await oauth.token_storage_adapter.get_token_issuer() == ISSUER


async def test_login_records_the_issuer():
    oauth = await restarted_client(Network())
    oauth.context.auth_server_url = ISSUER
    await oauth._handle_token_response(
        httpx2.Response(200, json={"access_token": "new", "token_type": "Bearer"})
    )

    assert await oauth.token_storage_adapter.get_token_issuer() == ISSUER


@pytest.mark.parametrize("reloaded", [True, False])
async def test_refresh_token_is_not_sent_to_a_server_named_by_an_unfinished_login(
    reloaded: bool,
):
    """Metadata from a failed login must not be used with the real issuer's token."""
    other = "https://other.example.com"
    network = Network()
    oauth = await restarted_client(network)
    await oauth.token_storage_adapter.set_token_issuer(ISSUER)
    await oauth._initialize()
    if not reloaded:
        # Logged in to the real issuer in this process.
        oauth.context.auth_server_url = ISSUER
        await oauth._discover_authorization_server()
        await oauth._handle_token_response(
            httpx2.Response(
                200,
                json={
                    "access_token": "revoked",
                    "token_type": "Bearer",
                    "expires_in": 300,
                    "refresh_token": "refresh",
                },
            )
        )
    oauth.context.token_expiry_time = time.time() + 300
    advertised = other

    def handle(request: httpx2.Request) -> httpx2.Response:
        url = str(request.url)
        if url.startswith(f"{SERVER}/.well-known/oauth-protected-resource"):
            return httpx2.Response(
                200,
                json={
                    "resource": f"{SERVER}/mcp",
                    "authorization_servers": [advertised],
                },
            )
        if url.startswith(f"{other}/.well-known/oauth-authorization-server"):
            return httpx2.Response(
                200,
                json={
                    "issuer": other,
                    "authorization_endpoint": f"{other}/authorize",
                    "token_endpoint": f"{other}/token",
                    "response_types_supported": ["code"],
                },
            )
        if url.startswith(ISSUER) and request.method == "GET":
            return httpx2.Response(503)
        if request.url.path == "/authorize":
            return httpx2.Response(500)
        if request.url.path == "/mcp":
            return httpx2.Response(401)
        return network(request)

    @asynccontextmanager
    async def client(**kwargs: object) -> AsyncGenerator[httpx2.AsyncClient]:
        async with httpx2.AsyncClient(transport=httpx2.MockTransport(handle)) as http:
            yield http

    oauth.httpx_client_factory = client  # type: ignore[assignment]  # ty:ignore[invalid-assignment]
    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(handle), auth=oauth
    ) as http:
        for advertised in (other, ISSUER):
            with pytest.raises(RuntimeError, match="Unexpected authorization"):
                await http.get(f"{SERVER}/mcp")
        oauth.context.token_expiry_time = time.time() - 1
        with pytest.raises(RuntimeError, match="Unexpected authorization"):
            await http.get(f"{SERVER}/mcp")

    assert token_requests_to(network, other) == []


@pytest.mark.parametrize(
    ("issuer", "token_requests"),
    [
        pytest.param(ISSUER, [f"{ISSUER}/token"], id="same-issuer"),
        pytest.param("https://original.example.com", [], id="other-issuer"),
    ],
)
async def test_issuer_bound_static_client_refreshes_after_a_restart(
    issuer: str, token_requests: list[str]
):
    network = Network()
    stored = await restarted_client(network)
    oauth = OAuth(
        f"{SERVER}/mcp",
        client_id="client",
        client_secret="secret",
        issuer=issuer,
        token_storage=stored.token_storage_adapter._key_value_store,
        httpx_client_factory=network.client,  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
    )

    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(network), auth=oauth
    ) as http:
        await http.get(f"{SERVER}/mcp")

    assert network.token_requests == token_requests


async def test_cimd_client_refreshes_at_the_server_its_token_came_from():
    """The issuer kept with a portable client ID doesn't limit where it works."""
    client_id = "https://app.example.com/client.json"
    network = Network()
    stored = await restarted_client(network)
    await stored.token_storage_adapter.set_client_info(
        OAuthClientInformationFull(
            client_id=client_id,
            redirect_uris=None,
            issuer="https://original.example.com",
        )
    )
    await stored.token_storage_adapter.set_token_issuer(ISSUER)
    oauth = OAuth(
        f"{SERVER}/mcp",
        client_metadata_url=client_id,
        token_storage=stored.token_storage_adapter._key_value_store,
        httpx_client_factory=network.client,  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
    )

    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(network), auth=oauth
    ) as http:
        await http.get(f"{SERVER}/mcp")

    assert network.token_requests == [f"{ISSUER}/token"]

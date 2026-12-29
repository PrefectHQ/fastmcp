"""A token reloaded from storage is refreshed at its authorization server."""

import time
from collections.abc import AsyncGenerator
from contextlib import asynccontextmanager
from urllib.parse import parse_qs

import httpx2
import pytest
from key_value.aio.stores.memory import MemoryStore
from mcp.client.auth import OAuthTokenError
from mcp.shared.auth import OAuthClientInformationFull, OAuthToken

from fastmcp.client.auth import OAuth

SERVER = "https://mcp.example.com"
ISSUER = "https://auth.example.com"
OTHER_ISSUER = "https://other-auth.example.com"


class Network:
    """An MCP server and a separate authorization server."""

    def __init__(self, publishes_metadata: bool = True):
        self.publishes_metadata = publishes_metadata
        self.advertised = ISSUER
        self.token_path = "/token"
        self.expires_in = 300
        self.token_requests: list[str] = []
        self.requests: list[str] = []
        self.overrides: dict[str, httpx2.Response] = {}

    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        url = str(request.url)
        self.requests.append(url)
        if override := self.overrides.get(url):
            return override
        if request.url.path.endswith("/token"):
            self.token_requests.append(url)
            assert parse_qs(request.content.decode())["refresh_token"] == ["refresh"]
            return httpx2.Response(
                200,
                json={
                    "access_token": "fresh",
                    "token_type": "Bearer",
                    "expires_in": self.expires_in,
                    "refresh_token": "refresh",
                },
            )
        if self.publishes_metadata and url.startswith(
            f"{SERVER}/.well-known/oauth-protected-resource"
        ):
            return httpx2.Response(
                200,
                json={
                    "resource": f"{SERVER}/mcp",
                    "authorization_servers": [self.advertised],
                },
            )
        issuer = f"{request.url.scheme}://{request.url.host}"
        if (
            self.publishes_metadata
            and issuer in (ISSUER, OTHER_ISSUER)
            and request.url.path == "/.well-known/oauth-authorization-server"
        ):
            return httpx2.Response(
                200,
                json={
                    "issuer": issuer,
                    "authorization_endpoint": f"{issuer}/authorize",
                    "token_endpoint": f"{issuer}{self.token_path}",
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


async def restarted_client(network: Network, issuer: str | None = ISSUER) -> OAuth:
    """An OAuth client over a store holding an expired access token.

    `issuer=None` stores the token as versions before issuers were recorded did.
    """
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
    if issuer is not None:
        await oauth.token_storage_adapter.set_token_issuer(issuer)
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
    oauth = await restarted_client(network, issuer=None)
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


async def test_issuer_is_recorded_for_an_old_token_whose_client_names_it():
    network = Network()
    stored = await restarted_client(network, issuer=None)
    oauth = OAuth(
        f"{SERVER}/mcp",
        client_id="client",
        issuer=f"{ISSUER}/",
        token_storage=stored.token_storage_adapter._key_value_store,
        httpx_client_factory=network.client,  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
    )

    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(network), auth=oauth
    ) as http:
        response = await http.get(f"{SERVER}/mcp")

    assert response.json() == {"authorization": "Bearer fresh"}
    assert await oauth.token_storage_adapter.get_token_issuer() == ISSUER


@pytest.mark.parametrize(
    "client_issuer",
    [
        pytest.param(None, id="unrecorded"),
        pytest.param("https://original.example.com", id="original"),
        # An unfinished login replaces the stored client but not the token.
        pytest.param("https://other.example.com", id="advertised"),
    ],
)
async def test_stored_token_without_an_issuer_is_not_refreshed(
    client_issuer: str | None,
):
    """A token stored before issuers were recorded needs a new login."""
    other = "https://other.example.com"
    network = Network()
    oauth = await restarted_client(network, issuer=None)
    await oauth.token_storage_adapter.set_client_info(
        OAuthClientInformationFull(
            client_id="client",
            client_secret="secret",
            token_endpoint_auth_method="client_secret_post",
            redirect_uris=None,
            issuer=client_issuer,
        )
    )

    def handle(request: httpx2.Request) -> httpx2.Response:
        url = str(request.url)
        if url.startswith(f"{SERVER}/.well-known/oauth-protected-resource"):
            return httpx2.Response(
                200,
                json={"resource": f"{SERVER}/mcp", "authorization_servers": [other]},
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
        return network(request)

    @asynccontextmanager
    async def client(**kwargs: object) -> AsyncGenerator[httpx2.AsyncClient]:
        async with httpx2.AsyncClient(transport=httpx2.MockTransport(handle)) as http:
            yield http

    oauth.httpx_client_factory = client  # type: ignore[assignment]  # ty:ignore[invalid-assignment]
    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(handle), auth=oauth
    ) as http:
        response = await http.get(f"{SERVER}/mcp")

    assert network.token_requests == []
    assert response.json() == {"authorization": None}
    assert await oauth.token_storage_adapter.get_token_issuer() is None


@pytest.mark.parametrize(
    ("publishes_metadata", "issuer"),
    [
        pytest.param(True, ISSUER, id="authorization-server"),
        # The SDK then sends token requests to the MCP server itself.
        pytest.param(False, SERVER, id="no-metadata"),
    ],
)
async def test_login_records_the_issuer(publishes_metadata: bool, issuer: str):
    """Earlier versions sharing the store read this record."""
    oauth = await restarted_client(Network(publishes_metadata))
    await oauth._initialize()
    await oauth._discover_authorization_server()
    oauth.context.auth_server_url = OTHER_ISSUER
    await finish_login(oauth)

    recorded = await oauth.token_storage_adapter.get_token_issuer()
    assert recorded is not None
    assert recorded.rstrip("/") == issuer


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


def restart(oauth: OAuth, network: Network) -> OAuth:
    """A new OAuth client over the same store."""
    return OAuth(
        f"{SERVER}/mcp",
        token_storage=oauth.token_storage_adapter._key_value_store,
        httpx_client_factory=network.client,  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
    )


async def finish_login(oauth: OAuth) -> None:
    await oauth._handle_token_response(
        httpx2.Response(
            200,
            json={
                "access_token": "new",
                "token_type": "Bearer",
                "expires_in": -60,
                "refresh_token": "refresh",
            },
        )
    )


def token_response() -> httpx2.Response:
    return httpx2.Response(
        200,
        json={
            "access_token": "new",
            "token_type": "Bearer",
            "expires_in": 300,
            "refresh_token": "refresh",
        },
    )


async def request_with(oauth: OAuth, network: Network) -> None:
    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(network), auth=oauth
    ) as http:
        await http.get(f"{SERVER}/mcp")


@pytest.mark.parametrize(
    ("advertised", "token_requests"),
    [
        pytest.param(ISSUER, [f"{ISSUER}/token"], id="same-server"),
        pytest.param(OTHER_ISSUER, [], id="other-server"),
    ],
)
async def test_login_is_saved_with_the_server_that_answered_it(
    advertised: str, token_requests: list[str]
):
    network = Network()
    oauth = await restarted_client(network)
    await oauth._initialize()
    await oauth._discover_authorization_server()
    # The MCP server names a server without metadata, so the known one is used.
    oauth.context.auth_server_url = advertised
    await finish_login(oauth)

    network.advertised = advertised
    await request_with(restart(oauth, network), network)

    assert network.token_requests == token_requests


async def test_refresh_is_saved_with_the_server_that_answered_it():
    """Clients sharing a store can hold tokens from different servers."""
    network = Network()
    first = await restarted_client(network)
    await first._initialize()

    second = restart(first, network)
    await second._initialize()
    second.context.auth_server_url = OTHER_ISSUER
    await finish_login(second)

    await request_with(first, network)
    assert network.token_requests == [f"{ISSUER}/token"]

    network.advertised = OTHER_ISSUER
    third = restart(first, network)
    await third._initialize()
    third.context.token_expiry_time = time.time() - 1
    await request_with(third, network)

    assert token_requests_to(network, OTHER_ISSUER) == []


async def test_refresh_token_is_not_sent_to_a_new_token_endpoint():
    network = Network()
    oauth = await restarted_client(network)
    await oauth._initialize()
    await oauth._discover_authorization_server()
    await finish_login(oauth)

    network.token_path = "/moved/token"
    await request_with(restart(oauth, network), network)

    assert network.token_requests == []


async def test_refresh_token_is_not_sent_with_another_client_id():
    network = Network()
    oauth = await restarted_client(network)
    await oauth._initialize()
    await oauth._discover_authorization_server()
    await finish_login(oauth)
    await oauth.token_storage_adapter.set_client_info(
        OAuthClientInformationFull(client_id="another", redirect_uris=None)
    )

    await request_with(restart(oauth, network), network)

    assert network.token_requests == []


@pytest.mark.parametrize(
    ("bound_issuer", "bound_client_id", "token_requests"),
    [
        pytest.param(ISSUER, "client", [f"{ISSUER}/token"], id="same"),
        pytest.param(OTHER_ISSUER, "client", [], id="other-issuer"),
        pytest.param(ISSUER, "another", [], id="other-client"),
    ],
)
@pytest.mark.parametrize("recorded", [None, ISSUER, OTHER_ISSUER])
async def test_issuer_saved_by_the_sdk_decides_where_a_token_is_refreshed(
    recorded: str | None,
    bound_issuer: str,
    bound_client_id: str,
    token_requests: list[str],
):
    """mcp 2.4 saves these fields with the token."""
    network = Network()
    oauth = await restarted_client(network, issuer=recorded)
    adapter = oauth.token_storage_adapter
    await adapter._key_value_store.put(
        key=adapter._get_token_cache_key(),
        collection="mcp-oauth-token",
        value={
            "access_token": "stale",
            "token_type": "Bearer",
            "expires_in": -60,
            "refresh_token": "refresh",
            "bound_issuer": bound_issuer,
            "bound_client_id": bound_client_id,
        },
    )

    await request_with(oauth, network)

    assert network.token_requests == token_requests


@pytest.mark.parametrize(
    ("logged_in", "token_requests"),
    [
        pytest.param(True, [f"{ISSUER}/token"], id="saved-with-its-server"),
        # Earlier versions could record a server that hadn't issued the token.
        pytest.param(False, [], id="conflicting-records"),
    ],
)
async def test_cimd_client_refreshes_at_the_server_its_token_came_from(
    logged_in: bool, token_requests: list[str]
):
    """The issuer kept with a portable client ID doesn't limit where it works."""
    client_id = "https://app.example.com/client.json"
    network = Network()
    stored = await restarted_client(network)
    await stored.token_storage_adapter.set_client_info(
        OAuthClientInformationFull(
            client_id=client_id, redirect_uris=None, issuer=OTHER_ISSUER
        )
    )
    oauth = OAuth(
        f"{SERVER}/mcp",
        client_metadata_url=client_id,
        token_storage=stored.token_storage_adapter._key_value_store,
        httpx_client_factory=network.client,  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
    )
    if logged_in:
        await oauth._initialize()
        await oauth._discover_authorization_server()
        await finish_login(oauth)
        oauth._initialized = False

    await request_with(oauth, network)

    assert network.token_requests == token_requests


async def test_token_keeps_its_server_when_another_client_logs_in():
    """The issuer kept in a separate record can change after a token is loaded."""
    network = Network()
    first = await restarted_client(network)
    await first._initialize()

    network.advertised = OTHER_ISSUER
    second = restart(first, network)
    await second._initialize()
    second.context.auth_server_url = OTHER_ISSUER
    await finish_login(second)
    await request_with(first, network)

    assert network.token_requests == []


async def test_failed_login_does_not_change_where_the_old_token_is_sent():
    network = Network()
    network.expires_in = -60
    oauth = await restarted_client(network)
    await request_with(oauth, network)
    assert network.token_requests == [f"{ISSUER}/token"]

    network.advertised = OTHER_ISSUER
    await oauth._discover_authorization_server()
    with pytest.raises(OAuthTokenError):
        await oauth._handle_token_response(
            httpx2.Response(400, json={"error": "invalid_grant"})
        )
    await request_with(oauth, network)

    assert token_requests_to(network, OTHER_ISSUER) == []


def metadata(issuer: str, endpoints: str) -> httpx2.Response:
    return httpx2.Response(
        200,
        json={
            "issuer": issuer,
            "authorization_endpoint": f"{endpoints}/authorize",
            "token_endpoint": f"{endpoints}/token",
            "response_types_supported": ["code"],
        },
    )


async def test_reloading_forgets_the_server_of_a_failed_login():
    network = Network()
    first = await restarted_client(network)
    await first._initialize()
    network.advertised = OTHER_ISSUER
    await first._discover_authorization_server()
    with pytest.raises(OAuthTokenError):
        await first._handle_token_response(
            httpx2.Response(400, json={"error": "invalid_grant"})
        )

    network.advertised = ISSUER
    second = restart(first, network)
    await second._initialize()
    await second._discover_authorization_server()
    await second._handle_token_response(
        httpx2.Response(
            200,
            json={"access_token": "new", "token_type": "Bearer", "expires_in": 300},
        )
    )

    # As after a refresh that failed.
    first._initialized = False
    # The SDK answers this with a login that skips discovery.
    network.overrides[f"{SERVER}/mcp"] = httpx2.Response(
        403,
        headers={"WWW-Authenticate": 'Bearer error="insufficient_scope", scope="x"'},
    )
    with pytest.raises(Exception):
        await request_with(first, network)

    assert not [
        url for url in network.requests if url.startswith(f"{OTHER_ISSUER}/authorize")
    ]


async def test_interrupted_reload_starts_over(monkeypatch: pytest.MonkeyPatch):
    network = Network()
    network.advertised = OTHER_ISSUER
    first = await restarted_client(network)
    await first._initialize()
    await first._discover_authorization_server()
    await finish_login(first)
    await first._initialize()

    network.advertised = ISSUER
    second = restart(first, network)
    await second._initialize()
    await second._discover_authorization_server()
    await finish_login(second)

    async def interrupted() -> str | None:
        raise TimeoutError

    first._initialized = False
    with monkeypatch.context() as patch:
        patch.setattr(first.token_storage_adapter, "get_token_issuer", interrupted)
        with pytest.raises(TimeoutError):
            await request_with(first, network)

    network.advertised = OTHER_ISSUER
    await request_with(first, network)

    assert network.token_requests == []


@pytest.mark.parametrize(
    ("endpoints", "token_requests"),
    [
        pytest.param(SERVER, [f"{SERVER}/token"], id="own-endpoint"),
        pytest.param(OTHER_ISSUER, [], id="endpoint-elsewhere"),
    ],
)
async def test_old_token_from_a_server_that_is_its_own_issuer(
    endpoints: str, token_requests: list[str]
):
    """The issuer doesn't identify the endpoint when the MCP server names both."""
    network = Network(publishes_metadata=False)
    network.overrides[f"{SERVER}/.well-known/oauth-authorization-server"] = metadata(
        SERVER, endpoints
    )
    oauth = await restarted_client(network, issuer=SERVER)

    await request_with(oauth, network)

    assert network.token_requests == token_requests


async def test_failed_step_up_does_not_forget_the_server():
    network = Network()
    oauth = await restarted_client(network)
    await oauth._initialize()
    await oauth._discover_authorization_server()
    await oauth._handle_token_response(token_response())
    with pytest.raises(OAuthTokenError):
        await oauth._handle_token_response(httpx2.Response(503))

    network.overrides[f"{SERVER}/mcp"] = httpx2.Response(
        403,
        headers={"WWW-Authenticate": 'Bearer error="insufficient_scope", scope="x"'},
    )
    with pytest.raises(Exception):
        await request_with(oauth, network)

    logins = [url for url in network.requests if "/authorize" in url]
    assert logins
    assert all(url.startswith(f"{ISSUER}/authorize") for url in logins)


async def test_login_works_when_its_token_cannot_be_saved(
    monkeypatch: pytest.MonkeyPatch,
):
    network = Network()
    oauth = await restarted_client(network)
    await oauth._initialize()
    await oauth._discover_authorization_server()

    async def fail(tokens: OAuthToken) -> None:
        raise OSError

    with monkeypatch.context() as patch:
        patch.setattr(oauth.token_storage_adapter, "set_tokens", fail)
        with pytest.raises(OSError):
            await oauth._handle_token_response(token_response())

    async with httpx2.AsyncClient(
        transport=httpx2.MockTransport(network), auth=oauth
    ) as http:
        response = await http.get(f"{SERVER}/mcp")
        assert response.json() == {"authorization": "Bearer new"}
        assert network.token_requests == []

        oauth.context.token_expiry_time = time.time() - 1
        await http.get(f"{SERVER}/mcp")
        assert network.token_requests == [f"{ISSUER}/token"]


async def test_static_client_works_when_it_cannot_be_saved(
    monkeypatch: pytest.MonkeyPatch,
):
    network = Network()
    stored = await restarted_client(network)
    oauth = OAuth(
        f"{SERVER}/mcp",
        client_id="client",
        token_storage=stored.token_storage_adapter._key_value_store,
        httpx_client_factory=network.client,  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
    )

    async def fail(client_info: OAuthClientInformationFull) -> None:
        raise OSError

    monkeypatch.setattr(oauth.token_storage_adapter, "set_client_info", fail)
    with pytest.raises(OSError):
        await request_with(oauth, network)
    await request_with(oauth, network)

    assert network.token_requests == [f"{ISSUER}/token"]

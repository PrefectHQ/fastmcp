from __future__ import annotations

import functools
import gzip
import time
from datetime import UTC, datetime, timedelta

import anyio
import httpx2
import pytest
from fastmcp_events._constants import (
    CALLBACK_ENDPOINT_ERROR,
    FORBIDDEN,
    NOT_FOUND,
    RESOURCE_EXHAUSTED,
    UNSUPPORTED,
)
from fastmcp_events.webhook_delivery import _Progress, _Subscription
from fastmcp_events.webhooks import secret_bytes, sign
from mcp.shared.exceptions import MCPError
from mcp_types import INVALID_PARAMS
from pydantic import BaseModel

from fastmcp import Client, FastMCP
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
from fastmcp.server.dependencies import get_access_token
from fastmcp.utilities.tests import asgi_client
from fastmcp_events import (
    Event,
    EventBatch,
    EventPoll,
    EventsClientExtension,
    EventsExtension,
    WebhookDelivery,
    WebhookVerificationError,
    list_events,
    new_webhook_secret,
    subscribe_webhook,
    unsubscribe_webhook,
    verify_webhook,
)

HOOK = "https://localhost/hooks/a"


class AlertFired(BaseModel):
    """An alert fired"""

    key: str
    severity: str

    def for_subscription(self, severity: str | None = None) -> AlertFired | None:
        return self if severity is None or self.severity == severity else None


class Receiver:
    """A webhook endpoint behind `httpx2.MockTransport` that checks every POST."""

    def __init__(self) -> None:
        self.secrets: list[str] = []
        self.messages: list[tuple[httpx2.Request, dict]] = []
        self.statuses: list[int] = []
        self.echo = True

    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        message = verify_webhook(self.secrets, request.headers, request.content)
        self.messages.append((request, message))
        if message.get("type") == "verification":
            challenge = message["challenge"] if self.echo else "nope"
            return httpx2.Response(200, json={"challenge": challenge})
        return httpx2.Response(self.statuses.pop(0) if self.statuses else 204)

    @property
    def events(self) -> list[dict]:
        return [m for _, m in self.messages if "type" not in m]


class MockedDelivery(WebhookDelivery):
    def __init__(self, receiver: Receiver, **kwargs) -> None:
        kwargs.setdefault("allow_private_addresses", True)
        super().__init__(sender=False, **kwargs)
        self.receiver = receiver

    def _client(self) -> httpx2.AsyncClient:
        return httpx2.AsyncClient(transport=httpx2.MockTransport(self.receiver))


def tokens() -> StaticTokenVerifier:
    return StaticTokenVerifier(
        tokens={
            "alice": {"client_id": "alice", "scopes": [], "sub": "alice"},
            "bob": {"client_id": "bob", "scopes": [], "sub": "bob"},
        }
    )


def make_server(webhooks: WebhookDelivery | None) -> tuple[FastMCP, EventsExtension]:
    server = FastMCP("alerts", auth=tokens())
    events = EventsExtension(webhooks=webhooks)
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    return server, events


@pytest.fixture
def receiver() -> Receiver:
    receiver = Receiver()
    receiver.secrets.append(new_webhook_secret())
    return receiver


def connect(server: FastMCP, token: str = "alice"):
    return asgi_client(server, auth=token, extensions=[EventsClientExtension()])


class TestSigning:
    def test_round_trip(self):
        secret = new_webhook_secret()
        body = b'{"eventId":"e1"}'
        stamp = int(time.time())
        headers = {
            "webhook-id": "msg_1",
            "webhook-timestamp": str(stamp),
            "webhook-signature": sign(secret, "msg_1", stamp, body),
        }
        assert verify_webhook(secret, headers, body) == {"eventId": "e1"}
        # Any of several signatures verifies, as during secret rotation.
        rotated = {
            **headers,
            "webhook-signature": "v1,AAAA " + headers["webhook-signature"],
        }
        assert verify_webhook([new_webhook_secret(), secret], rotated, body)

    @pytest.mark.parametrize(
        "change",
        [
            {"body": b'{"eventId":"e2"}'},
            {"webhook-id": "msg_2"},
            {"webhook-timestamp": str(int(time.time()) - 600)},
            {"webhook-timestamp": "9" * 400},
        ],
    )
    def test_rejects_tampered_or_stale(self, change):
        secret = new_webhook_secret()
        stamp = int(time.time())
        body = b'{"eventId":"e1"}'
        headers = {
            "webhook-id": "msg_1",
            "webhook-timestamp": str(stamp),
            "webhook-signature": sign(secret, "msg_1", stamp, body),
        }
        body = change.pop("body", body)
        with pytest.raises(WebhookVerificationError):
            verify_webhook(secret, {**headers, **change}, body)

    @pytest.mark.parametrize(
        "secret", ["abc", "whsec_!!", "whsec_" + "QUJD" * 2, "whsec_" + "QUJD" * 40]
    )
    def test_secret_must_be_whsec_of_24_to_64_bytes(self, secret):
        with pytest.raises(ValueError):
            secret_bytes(secret)


async def test_listing_offers_webhook_only_when_configured(receiver):
    for webhooks, expected in [
        (None, ["poll", "push"]),
        (MockedDelivery(receiver), ["poll", "push", "webhook"]),
    ]:
        server, _ = make_server(webhooks)
        async with connect(server) as client:
            [event_type] = await list_events(client)
            assert event_type.delivery == expected


async def test_subscribe_requires_an_authenticated_client(receiver):
    server = FastMCP("alerts")
    events = EventsExtension(webhooks=MockedDelivery(receiver))
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    async with Client(server, extensions=[EventsClientExtension()]) as client:
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )
    assert caught.value.error.code == FORBIDDEN


@pytest.mark.parametrize(
    "url, secret",
    [
        ("http://localhost/hooks", None),
        ("https://localhost:99999/hooks", None),
        ("https://localhost:abc/hooks", None),
        ("https://localhost:0/hooks", None),
        ("https://[invalid/hooks", None),
        (HOOK, "whsec_c2hvcnQ="),
    ],
    ids=[
        "not-https",
        "port-out-of-range",
        "port-non-numeric",
        "port-zero",
        "malformed-ipv6",
        "short-secret",
    ],
)
async def test_subscribe_rejects_bad_targets(receiver, url, secret):
    server, _ = make_server(MockedDelivery(receiver))
    async with connect(server) as client:
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=url, secret=secret or receiver.secrets[0]
            )
    assert caught.value.error.code == INVALID_PARAMS
    assert receiver.messages == []


async def test_subscribe_clamps_huge_ttl_without_overflow(receiver):
    max_ttl = timedelta(minutes=30)
    server, _ = make_server(MockedDelivery(receiver, max_ttl=max_ttl))
    before = datetime.now(UTC)
    async with connect(server) as client:
        result = await subscribe_webhook(
            client,
            "alert.fired",
            url=HOOK,
            secret=receiver.secrets[0],
            ttl_ms=10**20,
        )
    after = datetime.now(UTC)
    assert result.refresh_before is not None
    refresh_before = datetime.fromisoformat(result.refresh_before)
    assert (
        before + max_ttl - timedelta(seconds=2)
        <= refresh_before
        <= after + max_ttl + timedelta(seconds=2)
    )


async def test_private_addresses_are_refused_by_default(receiver):
    server, _ = make_server(MockedDelivery(receiver, allow_private_addresses=False))
    async with connect(server) as client:
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )
    assert caught.value.error.code == CALLBACK_ENDPOINT_ERROR
    assert caught.value.error.data == {"reason": "connection_refused"}
    assert receiver.messages == []


class LimitedDelivery(MockedDelivery):
    allowed = frozenset({HOOK})

    async def check_url(self, url: str) -> None:
        if url not in self.allowed:
            raise ValueError("use an approved receiver")


async def test_a_refused_url_tells_the_client_why(receiver):
    server, _ = make_server(LimitedDelivery(receiver))
    async with connect(server) as client:
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK + "/b", secret=receiver.secrets[0]
            )
        assert caught.value.error.code == INVALID_PARAMS
        assert caught.value.error.message == "delivery.url: use an approved receiver"
        assert receiver.messages == []
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    assert len(receiver.messages) == 1


async def test_an_allowed_url_must_still_be_a_public_address(receiver):
    server, _ = make_server(LimitedDelivery(receiver, allow_private_addresses=False))
    async with connect(server) as client:
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )
    assert caught.value.error.code == CALLBACK_ENDPOINT_ERROR
    assert receiver.messages == []


async def test_a_saved_subscription_is_not_sent_to_once_its_url_is_refused(receiver):
    delivery = LimitedDelivery(receiver)
    server, events = make_server(delivery)
    async with connect(server) as client:

        async def subscribe():
            return await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )

        await subscribe()
        delivery.allowed = frozenset()
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.deliver_webhooks()
        assert receiver.events == []
        with pytest.raises(MCPError) as caught:
            await subscribe()  # a refresh is checked too
        assert caught.value.error.code == INVALID_PARAMS

        # The refused event was given up, not kept for a retry.
        delivery.allowed = frozenset({HOOK})
        refreshed = await subscribe()
        assert refreshed.delivery_status is not None
        assert refreshed.delivery_status.last_error == "connection_refused"
        await events.emit(AlertFired(key="b", severity="P1"), event_id="b")
        await events.deliver_webhooks()
    assert [e["eventId"] for e in receiver.events] == ["b"]


async def test_endpoint_must_echo_the_challenge(receiver):
    receiver.echo = False
    server, _ = make_server(MockedDelivery(receiver))
    async with connect(server) as client:
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )
    assert caught.value.error.data == {"reason": "challenge_failed"}


async def test_subscriptions_per_client_are_limited(receiver):
    delivery = MockedDelivery(
        receiver, max_subscriptions_per_client=2, min_ttl=timedelta(milliseconds=200)
    )
    server, _ = make_server(delivery)

    async def subscribe(client, severity: str, **kwargs):
        return await subscribe_webhook(
            client,
            "alert.fired",
            {"severity": severity},
            url=HOOK,
            secret=receiver.secrets[0],
            **kwargs,
        )

    async with connect(server) as alice, connect(server, "bob") as bob:
        await subscribe(alice, "P1")
        await subscribe(alice, "P2")
        await subscribe(alice, "P1")  # a refresh takes no new place
        with pytest.raises(MCPError) as caught:
            await subscribe(alice, "P3")
        assert caught.value.error.code == RESOURCE_EXHAUSTED
        assert caught.value.error.data == {"limit": "subscriptions", "max": 2}
        await subscribe(bob, "P3")  # the limit is per client

        await unsubscribe_webhook(alice, "alert.fired", {"severity": "P1"}, url=HOOK)
        await subscribe(alice, "P3", ttl_ms=1)
        await anyio.sleep(0.3)  # P3's short lease lapses and frees its place
        await subscribe(alice, "P4")


async def test_verification_challenges_per_host_are_limited(receiver):
    receiver.echo = False
    server, _ = make_server(MockedDelivery(receiver, max_verifications_per_host=2))
    async with connect(server) as alice, connect(server, "bob") as bob:
        for client, url in [(alice, HOOK), (bob, HOOK), (alice, HOOK + "/b")]:
            with pytest.raises(MCPError) as caught:
                await subscribe_webhook(
                    client, "alert.fired", url=url, secret=receiver.secrets[0]
                )
    assert caught.value.error.code == RESOURCE_EXHAUSTED
    assert caught.value.error.data == {"limit": "verifications", "max": 2}
    assert len(receiver.messages) == 2


async def test_delivers_signed_events_to_the_pinned_address(receiver):
    server, events = make_server(MockedDelivery(receiver))
    async with connect(server) as client:
        sub = await subscribe_webhook(
            client,
            "alert.fired",
            {"severity": "P1"},
            url=HOOK,
            secret=receiver.secrets[0],
        )
        [(challenge, verification)] = receiver.messages
        assert verification["type"] == "verification"
        assert challenge.headers["x-mcp-subscription-id"] == sub.id

        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.emit(AlertFired(key="b", severity="P3"), event_id="b")
        await events.emit(AlertFired(key="c", severity="P1"), event_id="c")
        await events.deliver_webhooks()

        assert [e["eventId"] for e in receiver.events] == ["a", "c"]
        request = receiver.messages[1][0]
        assert request.url.host in ("127.0.0.1", "::1")
        assert request.headers["host"] == "localhost"
        assert request.extensions["sni_hostname"] == "localhost"
        assert request.headers["x-mcp-subscription-id"] == sub.id

        refreshed = await subscribe_webhook(
            client,
            "alert.fired",
            {"severity": "P1"},
            url=HOOK,
            secret=receiver.secrets[0],
        )
    assert refreshed.id == sub.id
    assert refreshed.cursor == receiver.events[-1]["cursor"]
    assert refreshed.delivery_status is not None
    assert refreshed.delivery_status.last_error is None
    # A verified (principal, url) is not challenged again on refresh.
    assert sum("type" in m for _, m in receiver.messages) == 1


async def test_failed_delivery_is_retried_with_the_same_webhook_id(receiver):
    delivery = MockedDelivery(receiver, interval=0)
    server, events = make_server(delivery)
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        receiver.statuses = [503]
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.deliver_webhooks()
        assert receiver.events == [receiver.messages[-1][1]]
        refreshed = await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        assert refreshed.delivery_status is not None
        assert refreshed.delivery_status.last_error == "http_5xx"
        await events.deliver_webhooks()
    first, second = (r for r, m in receiver.messages if "type" not in m)
    assert first.headers["webhook-id"] == second.headers["webhook-id"]


async def test_a_resent_gap_keeps_its_webhook_id(receiver):
    server = FastMCP("alerts", auth=tokens())
    events = EventsExtension(
        emit_buffer=1, webhooks=MockedDelivery(receiver, interval=0)
    )
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.emit(AlertFired(key="b", severity="P1"), event_id="b")
        # The gap goes through; the event after it fails and is retried.
        receiver.statuses = [204, 503]
        await events.deliver_webhooks()
        await events.deliver_webhooks()
    gaps = [r for r, m in receiver.messages if m.get("type") == "gap"]
    assert len(gaps) == 2
    assert gaps[0].headers["webhook-id"] == gaps[1].headers["webhook-id"]
    assert [e["eventId"] for e in receiver.events] == ["b", "b"]


async def test_two_replicas_send_each_event_once(receiver):
    from key_value.aio.stores.memory import MemoryStore

    store = MemoryStore()
    log: list[dict] = []

    def replica() -> tuple[FastMCP, EventsExtension]:
        server = FastMCP("alerts", auth=tokens())
        delivery = MockedDelivery(receiver, store=store, interval=0)
        events = EventsExtension(webhooks=delivery)
        server.add_extension(events)
        events.event("alert.fired")(AlertFired)

        @events.reader(AlertFired)
        async def read(poll: EventPoll) -> EventBatch:
            if poll.cursor is None:
                return EventBatch(cursor=str(len(log)))
            await anyio.sleep(0.001)  # let the two senders interleave
            start = int(poll.cursor)
            fired = [Event(data=e, event_id=e["key"]) for e in log[start : start + 1]]
            return EventBatch(
                events=fired,
                cursor=str(start + len(fired)),
                has_more=start + len(fired) < len(log),
            )

        return server, events

    (server_a, events_a), (_, events_b) = replica(), replica()
    async with connect(server_a) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    log.extend({"key": f"e{i}", "severity": "P1"} for i in range(10))
    async with anyio.create_task_group() as tg:
        tg.start_soon(events_a.deliver_webhooks)
        tg.start_soon(events_b.deliver_webhooks)
    assert [e["eventId"] for e in receiver.events] == [f"e{i}" for i in range(10)]


async def test_concurrent_subscribes_both_stay_in_the_index(receiver):
    from key_value.aio.stores.memory import MemoryStore

    reads = 0
    later_reads = anyio.Event()

    class HoldingIndexStore(MemoryStore):
        """Hold the first read of the event index until two more have happened.

        That is the losing order for an unlocked read-modify-write: the other
        subscribe reads, writes and checks its entry while this read waits,
        then this one writes back what it read, without the other's entry.
        A process that serializes its own index updates never makes the two
        later reads while the first is held, so the hold gives up instead.
        """

        async def get(self, key, *, collection=None):
            nonlocal reads
            value = await super().get(key, collection=collection)
            if key == "index-alert.fired":
                reads += 1
                if reads == 1:
                    with anyio.move_on_after(0.1):
                        await later_reads.wait()
                elif reads == 3:
                    later_reads.set()
            return value

    server = FastMCP("alerts", auth=tokens())
    events = EventsExtension(
        emit_buffer=1, webhooks=MockedDelivery(receiver, store=HoldingIndexStore())
    )
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)

    async def subscribe(token: str) -> None:
        async with connect(server, token) as client:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )

    async with anyio.create_task_group() as tg:
        tg.start_soon(subscribe, "alice")
        tg.start_soon(subscribe, "bob")
    await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
    # Retention moves past "a" before either subscription refreshes.
    await events.emit(AlertFired(key="b", severity="P1"), event_id="b")
    await events.deliver_webhooks()
    assert sorted(e["eventId"] for e in receiver.events) == ["b", "b"]


async def test_an_evicted_event_does_not_lend_its_id_to_the_next(receiver):
    server = FastMCP("alerts", auth=tokens())
    delivery = MockedDelivery(receiver, interval=0)
    events = EventsExtension(emit_buffer=1, webhooks=delivery)
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        await events.emit(AlertFired(key="a", severity="P1"))
        receiver.statuses = [503]
        await events.deliver_webhooks()
        # "a" falls out of the log before its retry.
        await events.emit(AlertFired(key="b", severity="P1"))
        await events.deliver_webhooks()
    first, second = (r for r, m in receiver.messages if "type" not in m)
    assert first.headers["webhook-id"] != second.headers["webhook-id"]


async def test_gone_gives_the_event_up_and_moves_on(receiver):
    server, events = make_server(MockedDelivery(receiver))
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        receiver.statuses = [410]
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.emit(AlertFired(key="b", severity="P1"), event_id="b")
        await events.deliver_webhooks()
    assert [e["eventId"] for e in receiver.events] == ["a", "b"]


async def test_unsubscribe_is_scoped_to_the_principal(receiver):
    server, events = make_server(MockedDelivery(receiver))
    async with connect(server) as alice, connect(server, "bob") as bob:
        await subscribe_webhook(
            alice, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        with pytest.raises(MCPError) as caught:
            await unsubscribe_webhook(bob, "alert.fired", url=HOOK)
        assert caught.value.error.code == NOT_FOUND
        await unsubscribe_webhook(alice, "alert.fired", url=HOOK)
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.deliver_webhooks()
    assert receiver.events == []


async def test_lapsed_subscription_resumes_from_its_cursor(receiver):
    delivery = MockedDelivery(receiver, min_ttl=timedelta(milliseconds=200))
    server, events = make_server(delivery)
    async with connect(server) as client:
        sub = await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0], ttl_ms=1
        )
        await anyio.sleep(0.3)
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.deliver_webhooks()
        assert receiver.events == []
        resumed = await subscribe_webhook(
            client,
            "alert.fired",
            url=HOOK,
            secret=receiver.secrets[0],
            cursor=sub.cursor,
        )
        assert resumed.id == sub.id and not resumed.truncated
        await events.deliver_webhooks()
    assert [e["eventId"] for e in receiver.events] == ["a"]


async def test_reader_that_forbids_terminates_the_subscription(receiver):
    server = FastMCP("alerts", auth=tokens())
    events = EventsExtension(webhooks=MockedDelivery(receiver))
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    allowed = True

    @events.reader(AlertFired)
    def read(poll: EventPoll) -> EventBatch:
        if not allowed:
            raise MCPError(FORBIDDEN, "Access revoked")
        return EventBatch(cursor="0")

    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        allowed = False
        await events.deliver_webhooks()
        [(_, terminated)] = [
            (r, m) for r, m in receiver.messages if m.get("type") == "terminated"
        ]
        assert terminated["error"]["code"] == FORBIDDEN
        with pytest.raises(MCPError) as caught:
            await unsubscribe_webhook(client, "alert.fired", url=HOOK)
    assert caught.value.error.code == NOT_FOUND


def server_with_authorizing_reader(
    receiver: Receiver, allowed: set[str], log: list[dict]
) -> tuple[FastMCP, EventsExtension, list[str]]:
    """A server whose reader serves `log` only to the subjects in `allowed`."""
    server = FastMCP("alerts", auth=tokens())
    events = EventsExtension(webhooks=MockedDelivery(receiver))
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    seen: list[str] = []

    @events.reader(AlertFired)
    def read(poll: EventPoll) -> EventBatch:
        token = get_access_token()
        if token is None or token.claims.get("sub") not in allowed:
            raise MCPError(FORBIDDEN, "Not allowed")
        seen.append(token.token)
        start = int(poll.cursor or len(log))
        fired = [Event(data=e, event_id=e["key"]) for e in log[start:]]
        return EventBatch(events=fired, cursor=str(start + len(fired)))

    return server, events, seen


async def test_reader_sees_the_subscriber_during_delivery(receiver):
    log: list[dict] = []
    server, events, seen = server_with_authorizing_reader(receiver, {"alice"}, log)

    @server.tool
    async def send() -> None:
        await events.deliver_webhooks()

    async with connect(server) as alice, connect(server, "bob") as bob:
        await subscribe_webhook(
            alice, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        log.append({"key": "a", "severity": "P1"})
        # Sent from bob's request, the reader still sees alice.
        await bob.call_tool("send")
    assert [e["eventId"] for e in receiver.events] == ["a"]
    # The bearer token itself is not kept for delivery.
    assert seen[-1] == ""


async def test_refresh_after_access_is_revoked_is_refused(receiver):
    log: list[dict] = []
    allowed = {"alice"}
    server, events, _ = server_with_authorizing_reader(receiver, allowed, log)
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        allowed.clear()
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )
        assert caught.value.error.code == FORBIDDEN
        log.append({"key": "a", "severity": "P1"})
        allowed.add("alice")  # nothing is delivered even if access returns
        await events.deliver_webhooks()
        assert receiver.events == []
        with pytest.raises(MCPError) as caught:
            await unsubscribe_webhook(client, "alert.fired", url=HOOK)
    assert caught.value.error.code == NOT_FOUND


async def test_event_type_without_a_cursor_is_refused(receiver):
    server = FastMCP("alerts", auth=tokens())
    events = EventsExtension(webhooks=MockedDelivery(receiver))
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)

    @events.reader(AlertFired)
    def read(poll: EventPoll) -> EventBatch:
        return EventBatch()

    async with connect(server) as client:
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )
    assert caught.value.error.code == UNSUPPORTED
    # Refused before the endpoint is challenged.
    assert receiver.messages == []


async def test_unsubscribe_stops_a_backlog_mid_pass(receiver):
    delivery = MockedDelivery(receiver)
    server, events = make_server(delivery)
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        for key in "abc":
            await events.emit(AlertFired(key=key, severity="P1"), event_id=key)
        post = delivery._post

        async def post_then_cancel(*args, **kwargs):
            await post(*args, **kwargs)
            delivery._post = post
            await unsubscribe_webhook(client, "alert.fired", url=HOOK)

        delivery._post = post_then_cancel
        await events.deliver_webhooks()
    assert [e["eventId"] for e in receiver.events] == ["a"]


async def test_progress_outlives_a_stale_lease_save(receiver):
    delivery = MockedDelivery(receiver, min_ttl=timedelta(milliseconds=200))
    server, events = make_server(delivery)
    async with connect(server) as client:
        sub = await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0], ttl_ms=1
        )
        stale = await delivery._load(_Subscription, f"sub-{sub.id}")
        progress = await delivery._load(_Progress, f"progress-{sub.id}")
        assert stale is not None and progress is not None
        # A refresh extends the lease; then a sender holding the old lease saves.
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0], ttl_ms=60_000
        )
        await delivery._save_progress(stale, progress)
        await anyio.sleep(0.3)
        assert await delivery._load(_Progress, f"progress-{sub.id}") is not None


class NonAsciiEcho(Receiver):
    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        return httpx2.Response(200, json={"challenge": "é"})


async def test_a_non_ascii_echo_fails_verification():
    receiver = NonAsciiEcho()
    receiver.secrets.append(new_webhook_secret())
    server, _ = make_server(MockedDelivery(receiver))
    async with connect(server) as client:
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )
    assert caught.value.error.code == CALLBACK_ENDPOINT_ERROR


@functools.cache
def gzip_bomb() -> bytes:
    return gzip.compress(b'{"challenge": "' + b" " * (16 * 1024 * 1024))


class GzipBomb(Receiver):
    """Answers with 16 MiB that gzip squeezes into about 16 KB."""

    def __init__(self, *, deliveries_only: bool = False) -> None:
        super().__init__()
        self.deliveries_only = deliveries_only
        self.sent = 0
        bomb = gzip_bomb()
        self.chunks = [bomb[i : i + 256] for i in range(0, len(bomb), 256)]

    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        response = super().__call__(request)
        if self.deliveries_only and "type" in self.messages[-1][1]:
            return response

        async def stream():
            for chunk in self.chunks:
                self.sent += 1
                yield chunk

        return httpx2.Response(
            200, content=stream(), headers={"content-encoding": "gzip"}
        )


async def test_a_compressed_answer_is_read_only_up_to_the_cap():
    receiver = GzipBomb()
    receiver.secrets.append(new_webhook_secret())
    server, _ = make_server(MockedDelivery(receiver))
    async with connect(server) as client:
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )
    assert caught.value.error.data == {"reason": "challenge_failed"}
    assert receiver.sent < len(receiver.chunks) // 10


async def test_a_large_answer_to_a_delivery_still_accepts_it():
    receiver = GzipBomb(deliveries_only=True)
    receiver.secrets.append(new_webhook_secret())
    server, events = make_server(MockedDelivery(receiver))
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.deliver_webhooks()
        await events.deliver_webhooks()
        refreshed = await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    assert [e["eventId"] for e in receiver.events] == ["a"]
    assert refreshed.delivery_status is not None
    assert refreshed.delivery_status.last_error is None
    assert receiver.sent < len(receiver.chunks) // 10


async def test_server_with_a_sender_starts_and_stops():
    server, _ = make_server(WebhookDelivery(interval=0.01))
    async with connect(server) as client:
        await list_events(client)
        await anyio.sleep(0.05)


class PoolTracking(MockedDelivery):
    """Records the Host of every request each HTTP client sends."""

    def __init__(self, receiver: Receiver, **kwargs) -> None:
        super().__init__(receiver, **kwargs)
        self.pools: list[set[str]] = []

    def _client(self) -> httpx2.AsyncClient:
        hosts: set[str] = set()
        self.pools.append(hosts)

        def handle(request: httpx2.Request) -> httpx2.Response:
            hosts.add(request.headers["host"])
            return self.receiver(request)

        return httpx2.AsyncClient(transport=httpx2.MockTransport(handle))

    async def _pinned_address(self, host: str, port: int) -> str:
        return "127.0.0.1"  # every callback host shares one address


async def test_hosts_sharing_an_address_do_not_share_connections(receiver):
    delivery = PoolTracking(receiver)
    server, events = make_server(delivery)
    async with connect(server) as client:
        for host in ("a.example", "b.example"):
            await subscribe_webhook(
                client,
                "alert.fired",
                url=f"https://{host}/hooks",
                secret=receiver.secrets[0],
            )
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.deliver_webhooks()
    assert len(receiver.events) == 2
    assert all(len(hosts) <= 1 for hosts in delivery.pools)


class FailsEventB(Receiver):
    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        response = super().__call__(request)
        if self.messages[-1][1].get("eventId") == "b":
            return httpx2.Response(503)
        return response


async def test_replaying_a_delivered_event_keeps_the_next_ones_retry_budget():
    receiver = FailsEventB()
    receiver.secrets.append(new_webhook_secret())
    server = FastMCP("alerts", auth=tokens())
    delivery = MockedDelivery(
        receiver, interval=0, retry_window=timedelta(milliseconds=50)
    )
    events = EventsExtension(webhooks=delivery)
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    log: list[dict] = []

    @events.reader(AlertFired)
    def read(poll: EventPoll) -> EventBatch:
        start = int(poll.cursor or len(log))
        fired = [Event(data=e, event_id=e["key"]) for e in log[start : start + 2]]
        return EventBatch(
            events=fired,
            cursor=str(start + len(fired)),
            has_more=start + len(fired) < len(log),
        )

    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    log.extend({"key": key, "severity": "P1"} for key in "abc")
    for _ in range(3):
        # "a" is accepted and "b" fails, in one batch, on every pass.
        await events.deliver_webhooks()
        await anyio.sleep(0.03)
    assert [e["eventId"] for e in receiver.events][-1] == "c"


async def test_an_appended_event_keeps_the_retry_identity(receiver):
    delivery = MockedDelivery(receiver, interval=0)
    server = FastMCP("alerts", auth=tokens())
    events = EventsExtension(webhooks=delivery)
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    log: list[dict] = []

    @events.reader(AlertFired)
    def read(poll: EventPoll) -> EventBatch:
        # Every event after the cursor, none with an ID of its own.
        start = int(poll.cursor or len(log))
        return EventBatch(
            events=[Event(data=e) for e in log[start:]], cursor=str(len(log))
        )

    async with connect(server) as client:
        sub = await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    log.append({"key": "a", "severity": "P1"})
    receiver.statuses = [503, 503]
    await events.deliver_webhooks()
    first = await delivery._load(_Progress, f"progress-{sub.id}")
    log.append({"key": "b", "severity": "P1"})
    await events.deliver_webhooks()
    second = await delivery._load(_Progress, f"progress-{sub.id}")
    assert first is not None and second is not None
    assert second.failed_since == first.failed_since
    assert second.attempts == 2
    tried, retried = (r for r, m in receiver.messages if "type" not in m)
    assert tried.headers["webhook-id"] == retried.headers["webhook-id"]


async def test_a_refresh_does_not_rewind_the_senders_progress(receiver):
    delivery = MockedDelivery(receiver)
    server, events = make_server(delivery)
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        verify = delivery._verify_endpoint

        async def send_then_verify(*args, **kwargs):
            # The sender delivers "a" while the refresh is in flight.
            await events.deliver_webhooks()
            await verify(*args, **kwargs)

        delivery._verify_endpoint = send_then_verify
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        await events.deliver_webhooks()
    assert [e["eventId"] for e in receiver.events] == ["a"]


async def test_a_refresh_keeps_progress_for_its_lease(receiver):
    delivery = MockedDelivery(
        receiver,
        max_ttl=timedelta(milliseconds=300),
        min_ttl=timedelta(milliseconds=300),
    )
    server, events = make_server(delivery)
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await anyio.sleep(0.2)
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    # Past the first lease, within the refreshed one; no sender ran yet.
    await anyio.sleep(0.2)
    await events.deliver_webhooks()
    assert [e["eventId"] for e in receiver.events] == ["a"]


async def test_same_subject_from_two_auth_sources_is_two_principals(receiver):
    from fastmcp.server.auth import MultiAuth

    def source(token: str) -> StaticTokenVerifier:
        claims = {"client_id": "app", "scopes": [], "sub": "same"}
        return StaticTokenVerifier(tokens={token: claims})

    auth = MultiAuth(verifiers={"a": source("t"), "b": source("u")})
    server = FastMCP("alerts", auth=auth)
    events = EventsExtension(webhooks=MockedDelivery(receiver))
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    async with connect(server, "t") as a, connect(server, "u") as b:
        await subscribe_webhook(a, "alert.fired", url=HOOK, secret=receiver.secrets[0])
        with pytest.raises(MCPError) as caught:
            await unsubscribe_webhook(b, "alert.fired", url=HOOK)
    assert caught.value.error.code == NOT_FOUND


async def test_unsubscribe_stops_a_multi_event_batch(receiver):
    delivery = MockedDelivery(receiver)
    server = FastMCP("alerts", auth=tokens())
    events = EventsExtension(webhooks=delivery)
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    log: list[dict] = []

    @events.reader(AlertFired)
    def read(poll: EventPoll) -> EventBatch:
        start = int(poll.cursor or len(log))
        fired = [Event(data=e, event_id=e["key"]) for e in log[start:]]
        return EventBatch(events=fired, cursor=str(len(log)))

    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        log.extend({"key": key, "severity": "P1"} for key in "abc")
        post = delivery._post

        async def post_then_cancel(*args, **kwargs):
            await post(*args, **kwargs)
            delivery._post = post
            await unsubscribe_webhook(client, "alert.fired", url=HOOK)

        delivery._post = post_then_cancel
        await events.deliver_webhooks()
    assert [e["eventId"] for e in receiver.events] == ["a"]


async def test_a_failed_gap_is_retried_before_later_events(receiver):
    server = FastMCP("alerts", auth=tokens())
    events = EventsExtension(
        emit_buffer=1, webhooks=MockedDelivery(receiver, interval=0)
    )
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.emit(AlertFired(key="b", severity="P1"), event_id="b")
        receiver.statuses = [503]  # the gap fails; "b" would go through
        await events.deliver_webhooks()
        await events.deliver_webhooks()
        refreshed = await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    sent = [
        (r.headers["webhook-id"], m.get("type", m.get("eventId")))
        for r, m in receiver.messages[1:]
    ]
    (first_id, _), (second_id, _), _ = sent
    assert [kind for _, kind in sent] == ["gap", "gap", "b"]
    assert first_id == second_id
    assert refreshed.truncated


async def test_replay_age_limit_holds_until_the_backlog_is_drained(receiver):
    delivery = MockedDelivery(receiver, min_ttl=timedelta(milliseconds=200))
    server, events = make_server(delivery)
    async with connect(server) as client:
        sub = await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0], ttl_ms=1
        )
        await anyio.sleep(0.3)
        await events.emit(AlertFired(key="new", severity="P1"), event_id="new")
        day_old = datetime.now(UTC) - timedelta(days=1)
        await events.emit(
            AlertFired(key="old", severity="P1"), event_id="old", timestamp=day_old
        )
        await subscribe_webhook(
            client,
            "alert.fired",
            url=HOOK,
            secret=receiver.secrets[0],
            cursor=sub.cursor,
            max_age_ms=300_000,
        )
        await events.deliver_webhooks()
    assert [e["eventId"] for e in receiver.events] == ["new"]


async def test_concurrent_subscribes_respect_the_per_client_limit(receiver):
    from key_value.aio.stores.memory import MemoryStore

    class SlowIndexStore(MemoryStore):
        async def get(self, key, *, collection=None):
            value = await super().get(key, collection=collection)
            if key.startswith("client-"):
                await anyio.sleep(0.001)  # let the subscribes interleave
            return value

    delivery = MockedDelivery(
        receiver, store=SlowIndexStore(), max_subscriptions_per_client=1
    )
    server, _ = make_server(delivery)
    results: list[str] = []

    async def subscribe(client, severity: str) -> None:
        try:
            await subscribe_webhook(
                client,
                "alert.fired",
                {"severity": severity},
                url=HOOK,
                secret=receiver.secrets[0],
            )
            results.append("ok")
        except MCPError as error:
            assert error.error.code == RESOURCE_EXHAUSTED
            results.append("refused")

    async with connect(server) as client:
        async with anyio.create_task_group() as tg:
            for severity in ("P1", "P2", "P3"):
                tg.start_soon(subscribe, client, severity)
    assert results.count("ok") <= 1


async def test_a_failed_verification_frees_its_place(receiver):
    delivery = MockedDelivery(receiver, max_subscriptions_per_client=1)
    server, _ = make_server(delivery)
    async with connect(server) as client:
        receiver.echo = False
        with pytest.raises(MCPError) as caught:
            await subscribe_webhook(
                client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
            )
        assert caught.value.error.code == CALLBACK_ENDPOINT_ERROR
        receiver.echo = True
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )


class Trickle(Receiver):
    """Answers events with a body it never finishes, one byte at a time."""

    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        response = super().__call__(request)
        if "type" in self.messages[-1][1]:
            return response

        async def body():
            while True:
                yield b" "
                await anyio.sleep(0.05)

        return httpx2.Response(200, content=body())


async def test_a_trickling_receiver_cannot_hold_the_sender():
    receiver = Trickle()
    receiver.secrets.append(new_webhook_secret())
    delivery = MockedDelivery(receiver, timeout=0.3)
    server, events = make_server(delivery)
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        with anyio.fail_after(3):
            await events.deliver_webhooks()
        refreshed = await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    assert refreshed.delivery_status is not None
    assert refreshed.delivery_status.last_error == "timeout"


async def test_unsubscribe_during_a_read_sends_nothing(receiver):
    delivery = MockedDelivery(receiver)
    server = FastMCP("alerts", auth=tokens())
    events = EventsExtension(webhooks=delivery)
    server.add_extension(events)
    events.event("alert.fired")(AlertFired)
    log: list[dict] = []
    unsubscribe_on_read = False

    async with connect(server) as client:

        @events.reader(AlertFired)
        async def read(poll: EventPoll) -> EventBatch:
            if unsubscribe_on_read:
                await unsubscribe_webhook(client, "alert.fired", url=HOOK)
            start = int(poll.cursor or len(log))
            fired = [Event(data=e, event_id=e["key"]) for e in log[start:]]
            return EventBatch(events=fired, cursor=str(len(log)))

        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        log.append({"key": "a", "severity": "P1"})
        unsubscribe_on_read = True
        await events.deliver_webhooks()
    assert receiver.events == []


class FailsHookA(Receiver):
    """Accepts every POST except events sent to `HOOK`."""

    def __call__(self, request: httpx2.Request) -> httpx2.Response:
        response = super().__call__(request)
        if request.url.path == "/hooks/a" and "type" not in self.messages[-1][1]:
            return httpx2.Response(503)
        return response


async def test_a_long_failing_endpoint_backs_off_without_stopping_others():
    receiver = FailsHookA()
    receiver.secrets.append(new_webhook_secret())
    delivery = MockedDelivery(receiver, retry_window=timedelta(days=1))
    server, events = make_server(delivery)
    async with connect(server) as client:
        failing = await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    async with connect(server, token="bob") as client:
        await subscribe_webhook(
            client,
            "alert.fired",
            url="https://localhost/hooks/b",
            secret=receiver.secrets[0],
        )
    await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
    await events.deliver_webhooks()
    assert [e["eventId"] for e in receiver.events] == ["a", "a"]

    # The endpoint has been failing for over an hour: by now the event has
    # been tried dozens of times, each retry waiting at most the backoff cap.
    progress = await delivery._load(_Progress, f"progress-{failing.id}")
    assert progress is not None and progress.attempts == 1
    progress.attempts = 60
    progress.failed_since = datetime.now(UTC) - timedelta(hours=2)
    progress.next_attempt_at = None
    sub = await delivery._load(_Subscription, f"sub-{failing.id}")
    assert sub is not None
    await delivery._save_progress(sub, progress)

    await events.emit(AlertFired(key="b", severity="P1"), event_id="b")
    await events.deliver_webhooks()

    # The other subscriber still gets its event in the same pass.
    assert ("/hooks/b", "b") in [
        (r.url.path, e.get("eventId")) for r, e in receiver.messages
    ]
    progress = await delivery._load(_Progress, f"progress-{failing.id}")
    assert progress is not None
    assert progress.attempts == 61
    assert progress.next_attempt_at is not None
    assert progress.next_attempt_at - datetime.now(UTC) <= timedelta(minutes=2)


class BreaksOneSubscription(MockedDelivery):
    """Raises an unexpected error while delivering to `broken`."""

    broken: str | None = None

    async def _deliver_one(self, client_for, registration, subscription_id):
        if subscription_id == self.broken:
            raise RuntimeError("corrupt record")
        await super()._deliver_one(client_for, registration, subscription_id)


async def test_an_unexpected_error_in_one_subscription_spares_the_others(receiver):
    delivery = BreaksOneSubscription(receiver)
    server, events = make_server(delivery)
    async with connect(server) as client:
        broken = await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    async with connect(server, token="bob") as client:
        await subscribe_webhook(
            client,
            "alert.fired",
            url="https://localhost/hooks/b",
            secret=receiver.secrets[0],
        )
    delivery.broken = broken.id
    await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
    await events.deliver_webhooks()

    assert [
        (r.url.path, e["eventId"]) for r, e in receiver.messages if "type" not in e
    ] == [("/hooks/b", "a")]
    # The broken subscription's sending turn is still handed back.
    assert await delivery._get(f"sending-{broken.id}") is None

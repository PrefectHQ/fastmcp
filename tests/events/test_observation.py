"""What a server sees of its subscriptions, and of what it sent them."""

from __future__ import annotations

from contextlib import aclosing
from datetime import UTC, datetime, timedelta

import anyio
import pytest
from mcp.shared.exceptions import MCPError
from mcp_types import Implementation
from pydantic import BaseModel

from fastmcp import Client, FastMCP
from fastmcp_events import (
    EventOccurrence,
    EventsClientExtension,
    EventsExtension,
    SubscriptionInfo,
    observation,
    poll_events_mcp,
    subscribe_events,
    subscribe_webhook,
    unsubscribe_webhook,
)
from tests.events.test_webhooks import (
    HOOK,
    AlertFired,
    MockedDelivery,
    Receiver,
    connect,
    make_server,
    receiver,  # noqa: F401
)

Sent = list[tuple[SubscriptionInfo, EventOccurrence]]


class Built(BaseModel):
    """A build finished"""

    repo: str
    tags: list[str] = []

    def for_subscription(self, repo: str | None = None) -> Built | None:
        return self if repo in (None, self.repo) else None


def build_server(**kwargs) -> tuple[FastMCP, EventsExtension]:
    server = FastMCP("ci")
    events = EventsExtension(**kwargs)
    server.add_extension(events)
    events.event("built")(Built)
    return server, events


def events_client(server: FastMCP, name: str = "watcher") -> Client:
    return Client(
        server,
        extensions=[EventsClientExtension()],
        client_info=Implementation(name=name, version="1.0"),
    )


def record(events: EventsExtension) -> Sent:
    sent: Sent = []

    @events.on_sent
    async def keep(subscription: SubscriptionInfo, event: EventOccurrence) -> None:
        sent.append((subscription, event))

    return sent


async def until(condition) -> None:
    with anyio.fail_after(3):
        while not condition():
            await anyio.sleep(0.001)


async def test_push_subscription_is_live_while_its_stream_is_open() -> None:
    server, events = build_server()
    sent = record(events)

    async def read_one() -> None:
        async with aclosing(aiter(subscription)) as stream:
            received.append((await anext(stream)).event_id)
            await closing.wait()

    received: list[str] = []
    seen: list[SubscriptionInfo] = []
    closing = anyio.Event()
    async with events_client(server) as client, anyio.create_task_group() as tasks:
        subscription = subscribe_events(
            client, "built", {"repo": "api"}, delivery="push"
        )
        tasks.start_soon(read_one)
        with anyio.fail_after(3):
            while not (live := await events.subscriptions()):
                await anyio.sleep(0.001)
        seen += live
        await events.emit(Built(repo="web"), event_id="skipped")
        await events.emit(Built(repo="api"), event_id="a")
        await until(lambda: received and sent)
        seen += await events.subscriptions()
        closing.set()
        with anyio.fail_after(3):
            while await events.subscriptions():
                await anyio.sleep(0.001)

    assert received == ["a"]
    [before, after] = seen
    assert before.delivery == "push"
    assert (before.event, before.arguments) == ("built", {"repo": "api"})
    assert before.client == "watcher 1.0"
    assert before.started_at is not None
    assert before.last_delivery_at is None and before.expires_at is None
    assert after.id == before.id and after.last_delivery_at is not None
    [(sent_to, event)] = sent
    assert sent_to.id == before.id
    assert (event.event_id, event.name) == ("a", "built")
    assert event.data == {"repo": "api", "tags": []}


async def test_polls_with_the_same_arguments_are_one_subscription() -> None:
    server, events = build_server()
    sent = record(events)

    async with events_client(server) as client, events_client(server, "other") as other:
        start = await poll_events_mcp(client, "built", {"repo": "api"})
        await poll_events_mcp(client, "built", {"repo": "web"})
        await poll_events_mcp(other, "built", {"repo": "api"})
        await events.emit(Built(repo="api"), event_id="a")
        await poll_events_mcp(client, "built", {"repo": "api"}, cursor=start.cursor)
        await until(lambda: sent)
        live = await events.subscriptions()

    assert [(s.client, s.arguments["repo"], s.delivery) for s in live] == [
        ("watcher 1.0", "web", "poll"),
        ("other 1.0", "api", "poll"),
        ("watcher 1.0", "api", "poll"),
    ]
    [(subscription, event)] = sent
    assert event.event_id == "a"
    assert subscription.id == live[-1].id
    assert live[-1].last_polled_at is not None and live[-1].started_at is not None
    assert live[-1].last_polled_at > live[-1].started_at


@pytest.mark.parametrize(
    ("interval_ms", "lease"),
    [
        (0, timedelta(minutes=1)),
        (60_000, timedelta(minutes=3)),
        (10**20, timedelta(days=1)),
    ],
)
async def test_a_poller_lapses_after_missing_three_polls(
    monkeypatch: pytest.MonkeyPatch, interval_ms: int, lease: timedelta
) -> None:
    server, events = build_server(poll_interval_ms=interval_ms)
    async with events_client(server) as client:
        await poll_events_mcp(client, "built")
        [live] = await events.subscriptions()
        assert live.last_polled_at is not None and live.expires_at is not None
        assert live.expires_at - live.last_polled_at == lease

        class Later(datetime):
            @classmethod
            def now(cls, tz=None):
                return datetime.now(tz) + lease

        monkeypatch.setattr(observation, "datetime", Later)
        assert await events.subscriptions() == []


async def test_what_polling_clients_make_the_server_remember_is_bounded(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setattr(observation, "_MAX_POLLERS", 2)
    server, events = build_server()
    async with events_client(server) as client:
        for repo in ("a", "b", "a", "c", "x" * 20_000):
            await poll_events_mcp(client, "built", {"repo": repo})
        live = await events.subscriptions()
    assert [s.arguments["repo"] for s in live] == ["a", "c"]


async def test_a_refused_request_is_not_a_subscription() -> None:
    server, events = build_server()
    async with events_client(server) as client:
        with pytest.raises(MCPError):
            await poll_events_mcp(client, "built", {"repo": 3})
        with pytest.raises(MCPError):
            async with aclosing(
                aiter(subscribe_events(client, "built", {"repo": 3}, delivery="push"))
            ) as stream:
                await anext(stream)
        assert await events.subscriptions() == []


async def test_webhook_reports_accepted_deliveries_and_failures(
    receiver: Receiver,  # noqa: F811
) -> None:
    server, events = make_server(MockedDelivery(receiver, interval=0))
    sent = record(events)
    secret = receiver.secrets[0]
    async with connect(server) as client:
        granted = await subscribe_webhook(
            client, "alert.fired", {"severity": "P1"}, url=HOOK, secret=secret
        )
        [new] = await events.subscriptions()
        receiver.statuses = [503]
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.deliver_webhooks()
        [failing] = await events.subscriptions()
        assert sent == []

        await events.deliver_webhooks()
        await until(lambda: sent)
        [healthy] = await events.subscriptions()
        await subscribe_webhook(
            client, "alert.fired", {"severity": "P1"}, url=HOOK, secret=secret
        )
        [renewed] = await events.subscriptions()
        await unsubscribe_webhook(client, "alert.fired", {"severity": "P1"}, url=HOOK)
        assert await events.subscriptions() == []

    assert new.id == granted.id
    assert (new.delivery, new.event, new.url) == ("webhook", "alert.fired", HOOK)
    assert new.arguments == {"severity": "P1"}
    assert new.client is not None
    assert new.expires_at is not None and new.expires_at > datetime.now(UTC)
    assert (failing.last_error, failing.last_delivery_at) == ("http_5xx", None)
    assert failing.failed_since is not None
    assert healthy.last_error is None and healthy.last_delivery_at is not None
    assert renewed.started_at == new.started_at
    [(subscription, event)] = sent
    assert (subscription.id, event.event_id) == (granted.id, "a")


async def test_no_secret_or_identity_is_exposed(
    receiver: Receiver,  # noqa: F811
) -> None:
    server, events = make_server(MockedDelivery(receiver))
    sent = record(events)
    url = f"{HOOK}?key=hunter2"
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=url, secret=receiver.secrets[0]
        )
        await poll_events_mcp(client, "alert.fired")
        await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
        await events.deliver_webhooks()
        await until(lambda: sent)
        seen = [*await events.subscriptions(), sent[0][0]]

    assert {s.delivery for s in seen} == {"poll", "webhook"}
    for subscription in seen:
        values = str(vars(subscription))
        assert receiver.secrets[0] not in values
        assert "alice" not in values
        assert "hunter2" not in repr(subscription)


async def test_webhook_events_are_reported_without_a_running_server(
    receiver: Receiver,  # noqa: F811
) -> None:
    server, events = make_server(MockedDelivery(receiver))
    sent = record(events)
    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
    await events.emit(AlertFired(key="a", severity="P1"), event_id="a")
    await events.deliver_webhooks()
    assert [event.event_id for _, event in sent] == ["a"]


async def test_a_stuck_hook_does_not_delay_delivery(
    monkeypatch: pytest.MonkeyPatch,
    receiver: Receiver,  # noqa: F811
) -> None:
    monkeypatch.setattr(observation, "_GRACE", 0.01)
    server, events = make_server(MockedDelivery(receiver))
    started = anyio.Event()

    @events.on_sent
    async def stuck(subscription: SubscriptionInfo, event: EventOccurrence) -> None:
        started.set()
        await anyio.sleep_forever()

    async with connect(server) as client:
        await subscribe_webhook(
            client, "alert.fired", url=HOOK, secret=receiver.secrets[0]
        )
        start = await poll_events_mcp(client, "alert.fired")
        with anyio.fail_after(3):
            async with aclosing(
                aiter(
                    subscribe_events(
                        client, "alert.fired", cursor=start.cursor, delivery="push"
                    )
                )
            ) as stream:
                for key in ("a", "b"):
                    await events.emit(AlertFired(key=key, severity="P1"), event_id=key)
                    assert (await anext(stream)).event_id == key
                    await started.wait()
            polled = await poll_events_mcp(client, "alert.fired", cursor=start.cursor)
            await events.deliver_webhooks()
    assert [event.event_id for event in polled.events] == ["a", "b"]
    assert [event["eventId"] for event in receiver.events] == ["a", "b"]


async def test_a_failing_hook_stops_neither_delivery_nor_other_hooks() -> None:
    server, events = build_server()

    @events.on_sent
    async def broken(subscription: SubscriptionInfo, event: EventOccurrence) -> None:
        raise RuntimeError("boom")

    sent = record(events)
    async with events_client(server) as client:
        start = await poll_events_mcp(client, "built")
        for key in ("a", "b"):
            await events.emit(Built(repo="api"), event_id=key)
        polled = await poll_events_mcp(client, "built", cursor=start.cursor)
        await until(lambda: len(sent) == 2)
    assert [event.event_id for event in polled.events] == ["a", "b"]
    assert [event.event_id for _, event in sent] == ["a", "b"]


async def test_a_hook_cannot_change_what_is_delivered() -> None:
    server, events = build_server()
    seen = 0

    @events.on_sent
    async def meddle(subscription: SubscriptionInfo, event: EventOccurrence) -> None:
        nonlocal seen
        seen += 1
        event.data["tags"].append("changed")
        subscription.arguments["repo"] = "changed"

    async with events_client(server) as client:
        start = await poll_events_mcp(client, "built", {"repo": "api"})
        await events.emit(Built(repo="api", tags=["x"]), event_id="a")
        for expected in (1, 2):
            result = await poll_events_mcp(
                client, "built", {"repo": "api"}, cursor=start.cursor
            )
            assert result.events[0].data == {"repo": "api", "tags": ["x"]}
            await until(lambda expected=expected: seen == expected)
        [live] = await events.subscriptions()
        assert live.arguments == {"repo": "api"}


async def test_events_are_skipped_once_hooks_fall_too_far_behind(
    monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    monkeypatch.setattr(observation, "_MAX_WAITING", 2)
    server, events = build_server()
    sent = record(events)
    async with events_client(server) as client:
        start = await poll_events_mcp(client, "built")
        for key in ("a", "b", "c", "d"):
            await events.emit(Built(repo="api"), event_id=key)
        polled = await poll_events_mcp(client, "built", cursor=start.cursor)
        await until(lambda: len(sent) == 2)
    assert len(polled.events) == 4
    assert [event.event_id for _, event in sent] == ["a", "b"]


async def test_events_waiting_at_shutdown_still_reach_the_hook() -> None:
    server, events = build_server()
    done: list[str] = []

    @events.on_sent
    async def slow(subscription: SubscriptionInfo, event: EventOccurrence) -> None:
        await anyio.sleep(0.02)
        done.append(event.event_id)

    async with events_client(server) as client:
        start = await poll_events_mcp(client, "built")
        for key in ("a", "b", "c"):
            await events.emit(Built(repo="api"), event_id=key)
        await poll_events_mcp(client, "built", cursor=start.cursor)
    assert done == ["a", "b", "c"]


def test_on_sent_needs_an_async_function() -> None:
    def hook(subscription: SubscriptionInfo, event: EventOccurrence) -> None: ...

    with pytest.raises(TypeError, match="async function"):
        EventsExtension().on_sent(hook)  # ty: ignore[invalid-argument-type]

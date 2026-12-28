"""What a server can see of its own subscriptions, and of what it sent them.

Experimental: this API may change in any release without a deprecation period.
"""

from __future__ import annotations

import copy
import hashlib
import hmac
import json
import secrets
from collections import deque
from collections.abc import Awaitable, Callable, Generator
from contextlib import contextmanager
from dataclasses import dataclass, field, replace
from datetime import UTC, datetime, timedelta
from typing import Any, Literal, TypeAlias

import anyio
import anyio.lowlevel

from fastmcp.utilities.logging import get_logger
from fastmcp_events.models import EventOccurrence

logger = get_logger(__name__)

# Sent events waiting for the hooks. More than this are dropped, so a hook that
# cannot keep up costs a bounded amount of memory.
_MAX_WAITING = 10_000
# How long hooks get to finish what is waiting when the server stops.
_GRACE = 5.0
# A client that polls has no connection to watch, so it counts as subscribed
# until it has missed this many polls in a row.
_MISSED_POLLS = 3
_MIN_POLL_LEASE_MS = 60_000
_MAX_POLL_LEASE_MS = 86_400_000
# Bounds on what polling clients can make the server remember.
_MAX_POLLERS = 1_000
_MAX_POLLER_CHARS = 16_384


@dataclass(frozen=True)
class SubscriptionInfo:
    """One live subscription, as the server sees it.

    It never holds a webhook's signing secret or the subscriber's identity.
    """

    id: str
    delivery: Literal["poll", "push", "webhook"]
    event: str
    """The name of the event type."""
    arguments: dict[str, Any]
    """The subscription's arguments, as the client sent them."""
    client: str | None = None
    """The name and version the client gave for itself, which nothing verifies."""
    started_at: datetime | None = None
    last_polled_at: datetime | None = None
    last_delivery_at: datetime | None = None
    """When an event last went out to it."""
    expires_at: datetime | None = None
    """When it lapses unless the client polls or renews; `None` for push."""
    url: str | None = field(default=None, repr=False)
    """A webhook's callback URL. Some URLs hold a credential, so the repr omits it."""
    last_error: str | None = None
    """Why the latest webhook delivery failed, until one succeeds."""
    failed_since: datetime | None = None


SentHook: TypeAlias = Callable[[SubscriptionInfo, EventOccurrence], Awaitable[None]]


def client_name(session: Any) -> str | None:
    """The name and version a client gave for itself, if it gave any."""
    params = session.client_params
    if params is None:
        return None
    return f"{params.client_info.name} {params.client_info.version}".strip()


class Observer:
    """Tracks this process's push and poll subscriptions and runs the sent hooks.

    Delivery only ever appends to a queue here. The hooks run from that queue,
    one call at a time, so a slow or failing hook cannot hold delivery up.
    """

    def __init__(self) -> None:
        self.hooks: list[SentHook] = []
        self._streams: dict[str, SubscriptionInfo] = {}
        self._pollers: dict[str, SubscriptionInfo] = {}
        # Keys poll subscription IDs, so an ID cannot be matched to a principal.
        self._salt = secrets.token_bytes(16)
        self._waiting: deque[tuple[SubscriptionInfo, EventOccurrence]] = deque()
        self._dropping = False
        self._wake = anyio.Event()
        self._lock = anyio.Lock()
        self._running = False

    # Subscriptions ---------------------------------------------------------

    def subscriptions(self) -> list[SubscriptionInfo]:
        """This process's live push and poll subscriptions."""
        self._drop_lapsed()
        # Copied, so that a caller cannot change what is tracked.
        return copy.deepcopy([*self._streams.values(), *self._pollers.values()])

    @contextmanager
    def stream(
        self, event: str, arguments: dict[str, Any], client: str | None
    ) -> Generator[str]:
        """Track a push subscription while its stream is open; yields its ID."""
        subscription_id = f"push_{secrets.token_hex(12)}"
        self._streams[subscription_id] = SubscriptionInfo(
            id=subscription_id,
            delivery="push",
            event=event,
            arguments=copy.deepcopy(arguments),
            client=client,
            started_at=datetime.now(UTC),
        )
        try:
            yield subscription_id
        finally:
            del self._streams[subscription_id]

    def stream_sent(self, subscription_id: str, occurrence: EventOccurrence) -> None:
        subscription = replace(
            self._streams[subscription_id], last_delivery_at=datetime.now(UTC)
        )
        self._streams[subscription_id] = subscription
        self.sent(subscription, occurrence)

    def polled(
        self,
        event: str,
        arguments: dict[str, Any],
        client: str | None,
        principal: str | None,
        *,
        next_poll_ms: int,
        occurrences: list[EventOccurrence],
    ) -> None:
        """Track a poll that was answered, and what the answer holds.

        A poll does not say which subscription it belongs to, so polls by the
        same client, for the same principal, with the same arguments, are one.
        """
        identity = json.dumps([principal, client, event, arguments], sort_keys=True)
        digest = hmac.new(self._salt, identity.encode(), hashlib.sha256).hexdigest()
        subscription_id = f"poll_{digest[:24]}"
        self._drop_lapsed()
        known = self._pollers.pop(subscription_id, None)
        now = datetime.now(UTC)
        lease_ms = min(
            max(_MISSED_POLLS * next_poll_ms, _MIN_POLL_LEASE_MS), _MAX_POLL_LEASE_MS
        )
        subscription = SubscriptionInfo(
            id=subscription_id,
            delivery="poll",
            event=event,
            arguments=known.arguments if known else copy.deepcopy(arguments),
            client=client,
            started_at=known.started_at if known else now,
            last_polled_at=now,
            last_delivery_at=now
            if occurrences
            else (known.last_delivery_at if known else None),
            expires_at=now + timedelta(milliseconds=lease_ms),
        )
        if len(identity) <= _MAX_POLLER_CHARS:
            self._pollers[subscription_id] = subscription
            if len(self._pollers) > _MAX_POLLERS:
                # Re-added on every poll, so the first is the longest silent.
                del self._pollers[next(iter(self._pollers))]
        for occurrence in occurrences:
            self.sent(subscription, occurrence)

    def _drop_lapsed(self) -> None:
        now = datetime.now(UTC)
        self._pollers = {
            key: poller
            for key, poller in self._pollers.items()
            if poller.expires_at is not None and poller.expires_at > now
        }

    # Hooks -----------------------------------------------------------------

    def sent(self, subscription: SubscriptionInfo, occurrence: EventOccurrence) -> None:
        """Queue one sent event for the hooks, without waiting for them."""
        if not self.hooks:
            return
        if len(self._waiting) >= _MAX_WAITING:
            if not self._dropping:
                logger.warning(
                    "on_sent hooks are %d events behind; skipping events "
                    "until they catch up",
                    _MAX_WAITING,
                )
            self._dropping = True
            return
        # Copied, because an event's data may be the event log's own, and a
        # poll's answer has yet to be serialized.
        self._waiting.append(copy.deepcopy((subscription, occurrence)))
        self._wake.set()

    async def run(self) -> None:
        """Call the hooks as events are sent, until cancelled."""
        self._running = True
        try:
            while True:
                await self._wake.wait()
                self._wake = anyio.Event()
                await self._call_waiting()
        finally:
            self._running = False

    async def finish(self) -> None:
        """Give the hooks a little time for what is still waiting."""
        with anyio.move_on_after(_GRACE) as deadline:
            await self._call_waiting()
        if deadline.cancelled_caught:
            logger.warning("on_sent hooks did not finish within %s seconds", _GRACE)

    async def finish_unless_running(self) -> None:
        """`finish()`, for a process where nothing else calls the hooks."""
        if not self._running:
            await self.finish()

    async def _call_waiting(self) -> None:
        async with self._lock:
            while self._waiting:
                subscription, occurrence = self._waiting.popleft()
                for hook in self.hooks:
                    try:
                        await hook(subscription, occurrence)
                    except Exception:
                        logger.exception("An on_sent hook failed")
                # Hooks that never wait must still let other work in.
                await anyio.lowlevel.checkpoint()
            self._dropping = False

"""Webhook delivery for the MCP Events extension (SEP-3415).

Experimental: this API may change in any release without a deprecation period.

A client calls `events/subscribe` with an `https` callback URL and a signing
secret, and keeps calling it before the granted lease runs out. The server
keeps each subscription in a key-value store under that lease, and a sender
reads each subscription's events from its cursor and POSTs them, signed, one
at a time in order. Subscriptions, cursors and delivery status all live in the
store, so any replica can answer a refresh and any replica can send.
"""

from __future__ import annotations

import hashlib
import hmac
import ipaddress
import json
import random
import secrets
import socket
import ssl
import time
from collections.abc import Callable, Generator, Iterable, Mapping
from contextlib import contextmanager
from datetime import UTC, datetime, timedelta
from typing import TYPE_CHECKING, Any, TypeVar
from urllib.parse import urlsplit, urlunsplit

import anyio
import httpx2
from mcp.server.auth.middleware.auth_context import auth_context_var
from mcp.server.auth.middleware.bearer_auth import AuthenticatedUser
from mcp.shared.exceptions import MCPError
from mcp_types import INVALID_PARAMS
from pydantic import BaseModel

from fastmcp.server.auth import AccessToken
from fastmcp.server.dependencies import fastmcp_request_ctx, get_access_token
from fastmcp.server.http import _current_http_request
from fastmcp.utilities.logging import get_logger
from fastmcp_events._constants import (
    CALLBACK_ENDPOINT_ERROR,
    FORBIDDEN,
    NOT_FOUND,
    RESOURCE_EXHAUSTED,
    UNSUPPORTED,
)
from fastmcp_events.extension import EventPoll
from fastmcp_events.models import (
    DeliveryStatus,
    EventOccurrence,
    SubscribeEventsParams,
    SubscribeEventsResult,
)
from fastmcp_events.observation import SubscriptionInfo
from fastmcp_events.webhooks import secret_bytes, signed_headers

if TYPE_CHECKING:
    from key_value.aio.protocols import AsyncKeyValue

    from fastmcp_events.observation import Observer
    from fastmcp_events.registration import EventRegistration

logger = get_logger(__name__)

_COLLECTION = "fastmcp-events-webhooks"
_ModelT = TypeVar("_ModelT", bound=BaseModel)
_INDEX_ATTEMPTS = 5
_INDEX_JITTER = 0.01
_INDEX_LOCKS = 64
_TERMINAL_CODES = frozenset({NOT_FOUND, FORBIDDEN, UNSUPPORTED})
# One pass delivers at most this many events per subscription, so one busy
# subscription cannot hold a pass open forever.
_EVENTS_PER_PASS = 100
_MAX_BACKOFF = timedelta(minutes=2)
# Any practical interval reaches `_MAX_BACKOFF` long before this many doublings.
_MAX_BACKOFF_DOUBLINGS = 32
# How much of a receiver's answer is read, after decompression. A challenge
# echo is tiny and a delivery's answer is unused.
_MAX_RESPONSE_BYTES = 64 * 1024


class _Subscription(BaseModel):
    """What the client asked for: written only by `events/subscribe`."""

    id: str
    principal: str
    # The subscriber's access token as of its latest subscribe, without the
    # bearer token itself: readers see it during delivery.
    identity: dict[str, Any]
    url: str
    name: str
    arguments: dict[str, Any]
    secret: str
    refresh_before: datetime
    # Only for `subscriptions()`; absent from records of earlier versions.
    client: str | None = None
    created_at: datetime | None = None


class _Progress(BaseModel):
    """How far delivery got: written by the sender."""

    cursor: str | None = None
    max_age_ms: int | None = None
    last_delivery_at: datetime | None = None
    last_error: str | None = None
    failed_since: datetime | None = None
    attempts: int = 0
    next_attempt_at: datetime | None = None
    # The event that `failed_since` and `attempts` count, so replaying an
    # earlier event of its batch does not restart its retry window.
    failing: str | None = None
    # A gap was met since the last refresh, which reports it as `truncated`.
    truncated: bool = False

    def clear_failure(self) -> None:
        self.failing = None
        self.failed_since = None
        self.attempts = 0
        self.next_attempt_at = None


class _Failure(Exception):
    """A delivery attempt failed, in one of the categories SEP-3415 names."""

    def __init__(self, category: str, *, retry: bool = True) -> None:
        super().__init__(category)
        self.category = category
        self.retry = retry


def _now() -> datetime:
    return datetime.now(UTC)


def _iso(moment: datetime | None) -> str | None:
    return moment.isoformat().replace("+00:00", "Z") if moment else None


def _digest(*parts: Any) -> str:
    canonical = json.dumps(parts, sort_keys=True, separators=(",", ":"))
    return hashlib.sha256(canonical.encode()).hexdigest()


def _client_index(principal: str) -> str:
    return "client-" + _digest(principal)[:32]


def _control_id(kind: str, sub: _Subscription, at: str | None) -> str:
    """A control envelope's webhook-id: the same for every resend at one position."""
    return f"msg_{kind}_" + _digest(sub.id, at or "")[:24]


def _info(sub: _Subscription, progress: _Progress) -> SubscriptionInfo:
    """What the server's own code may see: no secret, principal or identity."""
    return SubscriptionInfo(
        id=sub.id,
        delivery="webhook",
        event=sub.name,
        arguments=sub.arguments,
        client=sub.client,
        started_at=sub.created_at,
        last_delivery_at=progress.last_delivery_at,
        expires_at=sub.refresh_before,
        url=sub.url,
        last_error=progress.last_error,
        failed_since=progress.failed_since,
    )


@contextmanager
def _as_subscriber(sub: _Subscription) -> Generator[None]:
    """Run a reader as the subscriber: `get_access_token()` returns its identity.

    The token string is empty, since bearer tokens are not kept at rest. Any
    request this runs inside is hidden, so its caller's identity never stands
    in for the subscriber's.
    """
    token = AccessToken.model_validate({**sub.identity, "token": ""})
    user = auth_context_var.set(AuthenticatedUser(token))
    request = _current_http_request.set(None)
    context = fastmcp_request_ctx.set(None)
    try:
        yield
    finally:
        fastmcp_request_ctx.reset(context)
        _current_http_request.reset(request)
        auth_context_var.reset(user)


class WebhookDelivery:
    """Offer webhook delivery: `events/subscribe` and signed POSTs.

    Experimental: this API may change in any release without a deprecation
    period.

    Pass one to `EventsExtension(webhooks=...)`. Subscriptions require an
    authenticated client, since a subscription is keyed by who asked. Every
    subscribe, refreshes included, reads the event type once as the caller,
    so a reader that refuses them refuses the subscribe. During delivery, a
    reader's `get_access_token()` returns the identity from the latest
    subscribe: its client ID, scopes, claims and expiry, but an empty `token`,
    since the server does not keep bearer tokens.

    Replicas of one server share a `store`. Where no process lives long
    enough to run the sender, set `sender=False` and call
    `EventsExtension.deliver_webhooks()` on a schedule.

    Args:
        store: Where subscriptions and their progress are kept. Defaults to
            memory, which only one process can see.
        max_ttl: The longest lease granted. Clients refresh before it ends.
        min_ttl: The shortest lease granted; shorter requests are raised to it.
        interval: Seconds between sender passes. An emit wakes the sender in
            its own process at once.
        retry_window: How long one event is retried before it is given up.
        sender: Whether this process runs the sender with the server.
        allow_private_addresses: Deliver to loopback and private addresses.
            Off by default, so a client cannot point the server at its own
            network.
        ssl_context: TLS settings for deliveries, for example to trust a
            private certificate authority.
        timeout: Seconds one POST may take in all, from resolving the host to
            reading the whole answer.
        max_subscriptions_per_client: How many live subscriptions one client
            may hold. Refreshing a subscription does not count again, and
            unsubscribing or letting one lapse frees its place. `None` for
            no limit.
        max_verifications_per_host: How many verification challenges the
            server sends to one host per minute, so that subscribing again
            and again cannot make it flood a URL that never agreed. `None`
            for no limit.
    """

    def __init__(
        self,
        *,
        store: AsyncKeyValue | None = None,
        max_ttl: timedelta = timedelta(hours=1),
        min_ttl: timedelta = timedelta(minutes=1),
        interval: float = 5.0,
        retry_window: timedelta = timedelta(minutes=10),
        sender: bool = True,
        allow_private_addresses: bool = False,
        ssl_context: ssl.SSLContext | None = None,
        timeout: float = 5.0,
        max_subscriptions_per_client: int | None = 100,
        max_verifications_per_host: int | None = 30,
    ) -> None:
        if min_ttl > max_ttl:
            raise ValueError("min_ttl must not exceed max_ttl")
        if store is None:
            from key_value.aio.stores.memory import MemoryStore

            store = MemoryStore()
        self.store = store
        self.max_ttl = max_ttl
        self.min_ttl = min_ttl
        self.interval = interval
        self.retry_window = retry_window
        self.sender = sender
        self.allow_private_addresses = allow_private_addresses
        self.ssl_context = ssl_context
        self.timeout = timeout
        self.max_subscriptions_per_client = max_subscriptions_per_client
        self.max_verifications_per_host = max_verifications_per_host
        self._wake = anyio.Event()
        # Set by the `EventsExtension` this is passed to.
        self._observer: Observer | None = None
        self._sender_id = secrets.token_hex(8)
        # Index updates read the whole entry and write it back. Within one
        # process they take a lock per key (sharded, so the set stays small),
        # so concurrent subscribes on the same replica never drop each other.
        self._index_locks = [anyio.Lock() for _ in range(_INDEX_LOCKS)]

    # Storage ---------------------------------------------------------------

    async def _get(self, key: str) -> dict[str, Any] | None:
        return await self.store.get(key, collection=_COLLECTION)

    async def _put(self, key: str, value: BaseModel | Mapping[str, Any], ttl: float):
        data = value.model_dump(mode="json") if isinstance(value, BaseModel) else value
        await self.store.put(key, dict(data), collection=_COLLECTION, ttl=ttl)

    async def _delete(self, key: str) -> None:
        await self.store.delete(key, collection=_COLLECTION)

    async def _load(self, model: type[_ModelT], key: str) -> _ModelT | None:
        record = await self._get(key)
        return model.model_validate(record) if record else None

    async def _save_progress(self, sub: _Subscription, progress: _Progress) -> None:
        # Kept for the longest lease rather than this one: a refresh can extend
        # the lease while a sender holding the old one is still saving.
        # Progress that outlives its subscription is never read.
        await self._put(f"progress-{sub.id}", progress, self.max_ttl.total_seconds())

    async def _keep_progress(self, subscription_id: str) -> bool:
        """Make a refreshed subscription's progress last as long as its lease.

        The sender owns the progress and may have moved it on since a refresh
        read it, so the record is read again and written back as it is, except
        that a gap it recorded is taken, to report to the client once. A
        sender save between those two steps can be undone, and the event it
        recorded is sent again with the same webhook-id. A record that is gone
        is not recreated: the subscription was removed meanwhile.
        """
        key = f"progress-{subscription_id}"
        record = await self._get(key)
        if record is None:
            return False
        truncated = bool(record.get("truncated"))
        await self._put(
            key, {**record, "truncated": False}, self.max_ttl.total_seconds()
        )
        return truncated

    async def _index(self, key: str) -> dict[str, float]:
        """Live subscription IDs, with when each lapses.

        The store has no way to list keys, so each event type and each client
        keeps an index.
        """
        record = await self._get(key) or {}
        now = _now().timestamp()
        return {sub: until for sub, until in record.items() if until > now}

    async def _set_index(self, key: str, entries: dict[str, float]) -> None:
        await self._put(key, entries, self.max_ttl.total_seconds())

    def _index_lock(self, key: str) -> anyio.Lock:
        return self._index_locks[int(_digest(key)[:8], 16) % _INDEX_LOCKS]

    async def _add_to_index(self, key: str, subscription_id: str, until: float) -> None:
        # The store has no compare-and-swap, so another replica's subscribe or
        # unsubscribe racing this one can write the index back without our
        # entry, and the subscription would go unsent until its next refresh,
        # by which time its events may have left retention. Check again after
        # waiting longer than the racing write takes, and add the entry back
        # if it is gone. `took` is measured with `perf_counter`: the loop clock
        # ticks every ~16ms on Windows and would often read it as zero.
        for _ in range(_INDEX_ATTEMPTS):
            started = time.perf_counter()
            async with self._index_lock(key):
                index = await self._index(key)
                index[subscription_id] = until
                await self._set_index(key, index)
            took = time.perf_counter() - started
            await anyio.sleep(2 * took + random.uniform(0, _INDEX_JITTER))
            if subscription_id in await self._index(key):
                return
        logger.warning("Could not add subscription %s to %s", subscription_id, key)

    async def _remove_from_index(self, key: str, subscription_id: str) -> None:
        async with self._index_lock(key):
            index = await self._index(key)
            if index.pop(subscription_id, None) is not None:
                await self._set_index(key, index)

    async def _reserve(self, client_key: str, subscription_id: str) -> None:
        """Take a place among the client's subscriptions before anything slow.

        Written first and counted after, so that concurrent subscribes see
        each other: when they overflow the limit together, each may refuse,
        which errs on the side of the limit.
        """
        limit = self.max_subscriptions_per_client
        assert limit is not None
        until = (_now() + self.max_ttl).timestamp()
        await self._add_to_index(client_key, subscription_id, until)
        if len(await self._index(client_key)) > limit:
            await self._remove_from_index(client_key, subscription_id)
            raise MCPError(
                RESOURCE_EXHAUSTED,
                "Too many webhook subscriptions for this client",
                data={"limit": "subscriptions", "max": limit},
            )

    # Requests --------------------------------------------------------------

    def _check_target(self, url: str, secret: str) -> None:
        try:
            parts = urlsplit(url)
            port = parts.port
        except ValueError:
            raise MCPError(
                INVALID_PARAMS, "delivery.url must be an https URL"
            ) from None
        if parts.scheme != "https" or not parts.hostname or port == 0:
            raise MCPError(INVALID_PARAMS, "delivery.url must be an https URL")
        try:
            secret_bytes(secret)
        except ValueError as error:
            raise MCPError(INVALID_PARAMS, f"delivery.secret: {error}") from None

    def _grant(self, ttl_ms: int | None) -> timedelta:
        # A missing or null suggestion gets the longest lease; no expiry is
        # never granted, which SEP-3415 allows.
        if ttl_ms is None:
            return self.max_ttl
        # Compare in integer microseconds before constructing `timedelta` so a
        # huge client-supplied `ttl_ms` clamps cleanly instead of overflowing.
        max_us = (
            self.max_ttl.days * 86_400 + self.max_ttl.seconds
        ) * 1_000_000 + self.max_ttl.microseconds
        if ttl_ms * 1_000 >= max_us:
            return self.max_ttl
        return max(timedelta(milliseconds=ttl_ms), self.min_ttl)

    async def subscribe(
        self,
        registration: EventRegistration,
        params: SubscribeEventsParams,
        principal: str | None,
        *,
        client: str | None = None,
    ) -> SubscribeEventsResult:
        """Create or refresh one webhook subscription."""
        if principal is None:
            raise MCPError(
                FORBIDDEN, "Webhook delivery requires an authenticated client"
            )
        target = params.delivery
        self._check_target(target.url, target.secret)
        arguments = params.arguments or {}
        registration.arguments(arguments)
        subscription_id = (
            "sub_" + _digest(principal, target.url, registration.name, arguments)[:24]
        )
        existing = await self._load(_Subscription, f"sub-{subscription_id}")
        client_key = _client_index(principal)
        reserved = existing is None and self.max_subscriptions_per_client is not None
        if reserved:
            await self._reserve(client_key, subscription_id)
        try:
            return await self._subscribe(
                registration, params, principal, subscription_id, existing, client
            )
        except BaseException:
            if reserved:
                with anyio.CancelScope(shield=True):
                    await self._remove_from_index(client_key, subscription_id)
            raise

    async def _subscribe(
        self,
        registration: EventRegistration,
        params: SubscribeEventsParams,
        principal: str,
        subscription_id: str,
        existing: _Subscription | None,
        client: str | None,
    ) -> SubscribeEventsResult:
        target = params.delivery
        arguments = params.arguments or {}
        client_key = _client_index(principal)
        progress = (
            await self._load(_Progress, f"progress-{subscription_id}")
            if existing
            else None
        )
        truncated = False
        created = progress is None
        if progress is None:
            # New, or lost to a restart of a memory store: start where the
            # client says, which is how a lapsed subscription recovers.
            progress, truncated = await self._start(registration, arguments, params)
        else:
            await self._recheck(
                registration, arguments, progress, subscription_id, principal
            )
        await self._verify_endpoint(principal, subscription_id, target)
        token = get_access_token()
        assert token is not None

        now = _now()
        grant = self._grant(params.ttl_ms)
        sub = _Subscription(
            id=subscription_id,
            principal=principal,
            identity=token.model_dump(mode="json", exclude={"token"}),
            url=target.url,
            name=registration.name,
            arguments=arguments,
            secret=target.secret,
            refresh_before=now + grant,
            client=client,
            created_at=existing.created_at if existing else now,
        )
        await self._put(f"sub-{subscription_id}", sub, grant.total_seconds())
        if created:
            await self._save_progress(sub, progress)
        else:
            truncated = await self._keep_progress(subscription_id)
        async with anyio.create_task_group() as tg:
            until = sub.refresh_before.timestamp()
            tg.start_soon(
                self._add_to_index, f"index-{registration.name}", sub.id, until
            )
            tg.start_soon(self._add_to_index, client_key, sub.id, until)
        status = None
        if existing is not None:
            status = DeliveryStatus(
                last_delivery_at=_iso(progress.last_delivery_at),
                last_error=progress.last_error,
                failed_since=_iso(progress.failed_since),
            )
        return SubscribeEventsResult(
            id=subscription_id,
            refresh_before=_iso(sub.refresh_before),
            cursor=progress.cursor,
            truncated=truncated,
            delivery_status=status,
        )

    async def _start(
        self,
        registration: EventRegistration,
        arguments: dict[str, Any],
        params: SubscribeEventsParams,
    ) -> tuple[_Progress, bool]:
        """Where a new subscription starts delivering, and whether that skips events."""
        if params.cursor is None:
            batch = await registration.poll(EventPoll(arguments=arguments))
            if batch.cursor is None:
                # The sender resumes from a saved position on every pass, so
                # an event type with no replay has nothing to send from.
                raise MCPError(
                    UNSUPPORTED,
                    f"{registration.name!r} keeps no cursor, so it cannot be "
                    "delivered by webhook; poll or push it instead",
                )
            return _Progress(cursor=batch.cursor), False
        batch = await registration.poll(
            EventPoll(
                arguments=arguments,
                cursor=params.cursor,
                max_age_ms=params.max_age_ms,
                max_events=1,
            )
        )
        if batch.truncated and not batch.events:
            return _Progress(cursor=batch.cursor), True
        # Events are waiting after the cursor: the sender replays them.
        progress = _Progress(cursor=params.cursor, max_age_ms=params.max_age_ms)
        return progress, batch.truncated

    async def _recheck(
        self,
        registration: EventRegistration,
        arguments: dict[str, Any],
        progress: _Progress,
        subscription_id: str,
        principal: str,
    ) -> None:
        """Read once as the caller, so a refresh after access is revoked fails.

        Nothing is sent and the progress is left as it is. A refusal ends the
        subscription, as it would on the sender's next read.
        """
        try:
            await registration.poll(
                EventPoll(
                    arguments=arguments,
                    cursor=progress.cursor,
                    max_age_ms=progress.max_age_ms,
                    max_events=1,
                )
            )
        except MCPError as error:
            if error.error.code in _TERMINAL_CODES:
                await self._forget(registration.name, subscription_id, principal)
            raise

    async def subscriptions(self, names: Iterable[str]) -> list[SubscriptionInfo]:
        """The live webhook subscriptions to these event types."""
        found = []
        for name in names:
            for subscription_id in await self._index(f"index-{name}"):
                sub = await self._load(_Subscription, f"sub-{subscription_id}")
                if sub is None or sub.refresh_before <= _now():
                    continue
                progress = await self._load(_Progress, f"progress-{subscription_id}")
                found.append(_info(sub, progress or _Progress()))
        return found

    async def unsubscribe(
        self,
        registration: EventRegistration,
        url: str,
        arguments: dict[str, Any],
        principal: str | None,
    ) -> None:
        """Remove one webhook subscription now, without waiting for its lease."""
        if principal is None:
            raise MCPError(
                FORBIDDEN, "Webhook delivery requires an authenticated client"
            )
        subscription_id = (
            "sub_" + _digest(principal, url, registration.name, arguments)[:24]
        )
        if await self._load(_Subscription, f"sub-{subscription_id}") is None:
            raise MCPError(
                NOT_FOUND, "No such subscription", data={"kind": "subscription"}
            )
        await self._forget(registration.name, subscription_id, principal)

    async def _forget(
        self, name: str, subscription_id: str, principal: str | None = None
    ) -> None:
        await self._delete(f"sub-{subscription_id}")
        await self._delete(f"progress-{subscription_id}")
        keys = [f"index-{name}"]
        if principal is not None:
            keys.append(_client_index(principal))
        for key in keys:
            await self._remove_from_index(key, subscription_id)

    async def _verify_endpoint(
        self, principal: str, subscription_id: str, target: Any
    ) -> None:
        """Confirm the receiver wants deliveries before the first one.

        The receiver echoes a one-time challenge, signed like a delivery, so
        no one can point a subscription at a URL that did not agree to it.
        A confirmation covers one client's subscriptions to one URL for
        `max_ttl`, renewed by every subscribe.
        """
        key = "verified-" + _digest(principal, target.url)[:32]
        ttl = self.max_ttl.total_seconds()
        if await self._get(key) is not None:
            await self._put(key, {"verified": True}, ttl)
            return
        await self._count_verification(urlsplit(target.url).hostname or "")
        challenge = secrets.token_urlsafe(24)
        body = {"type": "verification", "challenge": challenge}
        message_id = f"msg_verification_{secrets.token_hex(12)}"
        async with self._client() as client:
            try:
                content = await self._post(
                    client, target.url, target.secret, message_id, subscription_id, body
                )
            except _Failure as failure:
                raise MCPError(
                    CALLBACK_ENDPOINT_ERROR,
                    "The callback endpoint could not be verified",
                    data={"reason": failure.category},
                ) from None
        echoed = None
        if content is not None:
            try:
                answer = json.loads(content)
                if isinstance(answer, dict):
                    echoed = answer.get("challenge")
            except ValueError:
                pass
        # Compared as bytes: `compare_digest` raises on a non-ASCII str.
        if not isinstance(echoed, str) or not hmac.compare_digest(
            echoed.encode(), challenge.encode()
        ):
            raise MCPError(
                CALLBACK_ENDPOINT_ERROR,
                "The callback endpoint did not echo the challenge",
                data={"reason": "challenge_failed"},
            )
        await self._put(key, {"verified": True}, ttl)

    async def _count_verification(self, host: str) -> None:
        """Refuse a challenge POST once `host` has had its share this minute.

        A fixed window counted in the store; concurrent subscribes can each
        miss the other's count, so the limit is approximate.
        """
        limit = self.max_verifications_per_host
        if limit is None:
            return
        key = "verifying-" + _digest(host)[:32]
        now = _now().timestamp()
        window = await self._get(key)
        if window is None or window["until"] <= now:
            window = {"count": 0, "until": now + 60}
        if window["count"] >= limit:
            raise MCPError(
                RESOURCE_EXHAUSTED,
                "Too many verification requests to this host; try again later",
                data={"limit": "verifications", "max": limit},
            )
        window["count"] += 1
        await self._put(key, window, window["until"] - now)

    # Sending ---------------------------------------------------------------

    def _client(self) -> httpx2.AsyncClient:
        # No proxies from the environment: the connection must go to the
        # address that was checked, and redirects are never followed.
        return httpx2.AsyncClient(
            verify=self.ssl_context or True,
            trust_env=False,
            follow_redirects=False,
            timeout=self.timeout,
        )

    async def _pinned_address(self, host: str, port: int) -> str:
        """Resolve `host` once and check where it points, against DNS rebinding."""
        try:
            infos = await anyio.getaddrinfo(host, port, type=socket.SOCK_STREAM)
        except OSError:
            raise _Failure("connection_refused") from None
        addresses = [ipaddress.ip_address(info[4][0]) for info in infos]
        if not addresses:
            raise _Failure("connection_refused")
        if not self.allow_private_addresses and not all(
            address.is_global for address in addresses
        ):
            # Reported like an unreachable host, so the error says nothing
            # about the server's own network.
            raise _Failure("connection_refused")
        return str(addresses[0])

    async def _post(
        self,
        client: httpx2.AsyncClient,
        url: str,
        secret: str,
        message_id: str,
        subscription_id: str,
        payload: Mapping[str, Any],
    ) -> bytes | None:
        """POST one signed body to the address `url` resolves to now.

        Returns the decoded answer, or `None` once it runs past
        `_MAX_RESPONSE_BYTES`; the rest is never read or decompressed.

        The whole attempt, from resolving the host to reading the last byte
        of the answer, gets `timeout` seconds: the HTTP client's timeout only
        bounds each wait, so a receiver trickling its answer would otherwise
        hold the sender pass, and every other subscription, indefinitely.
        """
        with anyio.move_on_after(self.timeout) as deadline:
            return await self._post_once(
                client, url, secret, message_id, subscription_id, payload
            )
        assert deadline.cancelled_caught
        raise _Failure("timeout")

    async def _post_once(
        self,
        client: httpx2.AsyncClient,
        url: str,
        secret: str,
        message_id: str,
        subscription_id: str,
        payload: Mapping[str, Any],
    ) -> bytes | None:
        parts = urlsplit(url)
        host = parts.hostname
        assert host is not None
        port = parts.port or 443
        address = await self._pinned_address(host, port)
        literal = f"[{address}]" if ":" in address else address
        pinned = urlunsplit(parts._replace(netloc=f"{literal}:{port}"))
        body = json.dumps(payload, separators=(",", ":")).encode()
        headers = signed_headers(secret, message_id, subscription_id, body)
        headers["host"] = parts.netloc.rpartition("@")[2]
        try:
            async with client.stream(
                "POST",
                pinned,
                content=body,
                headers=headers,
                extensions={"sni_hostname": host},
            ) as response:
                if not response.is_success:
                    # 410 and 413 say "do not send this again"; the event is given up.
                    retry = response.status_code not in (410, 413)
                    if 400 <= response.status_code < 500:
                        raise _Failure("http_4xx", retry=retry)
                    raise _Failure("http_5xx", retry=retry)
                content = bytearray()
                async for chunk in response.aiter_bytes():
                    content += chunk
                    if len(content) > _MAX_RESPONSE_BYTES:
                        return None
                return bytes(content)
        except httpx2.TimeoutException:
            raise _Failure("timeout") from None
        except httpx2.ConnectError as error:
            category = (
                "tls_error"
                if isinstance(error.__cause__, ssl.SSLError)
                else ("connection_refused")
            )
            raise _Failure(category) from None
        except httpx2.HTTPError:
            raise _Failure("connection_refused") from None

    def wake(self) -> None:
        """Start the next sender pass in this process now."""
        self._wake.set()

    async def run(
        self, registrations: Callable[[], Mapping[str, EventRegistration]]
    ) -> None:
        """Send until cancelled: one pass, then wait for an emit or the interval."""
        while True:
            self._wake = anyio.Event()
            try:
                await self.deliver(registrations())
            except Exception:
                logger.exception("Webhook delivery pass failed")
            with anyio.move_on_after(self.interval):
                await self._wake.wait()

    async def deliver(self, registrations: Mapping[str, EventRegistration]) -> None:
        """One pass over every live subscription, sending what each is owed."""
        limiter = anyio.CapacityLimiter(16)
        clients: dict[tuple[str, int], httpx2.AsyncClient] = {}

        def client_for(url: str) -> httpx2.AsyncClient:
            # Requests go to a pinned address, which is what a client pools
            # connections by, so hosts that share an address would share a
            # TLS connection made for one of them. One client per callback
            # origin keeps them apart.
            parts = urlsplit(url)
            origin = (parts.hostname or "", parts.port or 443)
            if origin not in clients:
                clients[origin] = self._client()
            return clients[origin]

        try:
            async with anyio.create_task_group() as tg:
                for name, registration in registrations.items():
                    for subscription_id in await self._index(f"index-{name}"):

                        async def one(
                            registration: EventRegistration = registration,
                            subscription_id: str = subscription_id,
                        ) -> None:
                            async with limiter:
                                if not await self._claim(subscription_id):
                                    return
                                try:
                                    await self._deliver_one(
                                        client_for, registration, subscription_id
                                    )
                                except Exception:
                                    # One subscription's failure must not
                                    # cancel the others in this task group.
                                    logger.exception(
                                        "Webhook delivery for subscription %s failed",
                                        subscription_id,
                                    )
                                finally:
                                    await self._release(subscription_id)

                        tg.start_soon(one)
        finally:
            for client in clients.values():
                await client.aclose()

    async def _claim(self, subscription_id: str) -> bool:
        """Take this subscription's sending turn unless another sender holds it.

        The store has no compare-and-swap, so two senders racing for the same
        turn can both win; their deliveries carry the same webhook-id and the
        receiver drops the copy. Reading the claim back after writing it makes
        that window small.
        """
        held = await self._get(f"sending-{subscription_id}")
        if held and held.get("by") != self._sender_id:
            return False
        await self._hold(subscription_id)
        held = await self._get(f"sending-{subscription_id}")
        return held is not None and held.get("by") == self._sender_id

    async def _hold(self, subscription_id: str) -> None:
        # Outlives one POST and its retry wait, so a sender that dies mid-pass
        # hands the subscription on within seconds.
        ttl = 3 * self.timeout + self.interval
        await self._put(f"sending-{subscription_id}", {"by": self._sender_id}, ttl)

    async def _release(self, subscription_id: str) -> None:
        held = await self._get(f"sending-{subscription_id}")
        if held and held.get("by") == self._sender_id:
            await self._delete(f"sending-{subscription_id}")

    async def _deliver_one(
        self,
        client_for: Callable[[str], httpx2.AsyncClient],
        registration: EventRegistration,
        subscription_id: str,
    ) -> None:
        sub = await self._load(_Subscription, f"sub-{subscription_id}")
        if sub is None:
            await self._forget(registration.name, subscription_id)
            return
        # The URL is part of the subscription's ID, so it never changes.
        client = client_for(sub.url)
        progress = (
            await self._load(_Progress, f"progress-{subscription_id}") or _Progress()
        )
        if progress.next_attempt_at and _now() < progress.next_attempt_at:
            return
        sent = 0
        while sent < _EVENTS_PER_PASS:
            if sent:
                current = await self._still_live(subscription_id)
                if current is None:
                    return
                sub = current
            try:
                with _as_subscriber(sub):
                    batch = await registration.poll(
                        EventPoll(
                            arguments=sub.arguments,
                            cursor=progress.cursor,
                            max_age_ms=progress.max_age_ms,
                            max_events=1,
                        )
                    )
            except MCPError as error:
                if error.error.code in _TERMINAL_CODES:
                    await self._terminate(client, sub, error)
                    return
                logger.warning("Reading %r for a webhook failed: %s", sub.name, error)
                return
            except Exception:
                logger.exception("Reading %r for a webhook failed", sub.name)
                return
            if progress.cursor is None:
                # No position yet (its progress was lost): start from now.
                progress.cursor = batch.cursor
                await self._save_progress(sub, progress)
                return
            start = progress.cursor
            if batch.truncated:
                # Reading can take a while: an unsubscribe or an expired lease
                # meanwhile stops the pass before anything is sent.
                current = await self._still_live(subscription_id)
                if current is None:
                    return
                sub = current
                progress.truncated = True
                # Sent and retried like an event, ahead of the events after it.
                gap = {"type": "gap", "cursor": start if batch.events else batch.cursor}
                try:
                    await self._post(
                        client,
                        sub.url,
                        sub.secret,
                        _control_id("gap", sub, start),
                        sub.id,
                        gap,
                    )
                except _Failure as failure:
                    if self._failed(progress, f"gap-{start}", failure):
                        await self._save_progress(sub, progress)
                        return
                else:
                    if progress.failing == f"gap-{start}":
                        progress.last_error = None
                        progress.clear_failure()
            previous = start
            for position, event in enumerate(batch.events):
                last = position == len(batch.events) - 1
                # Which event this is: its own ID, else a digest of where it
                # was read from and what it says. Events appended after it do
                # not change it, and an event that replaces an evicted one at
                # the same position does not borrow its identity.
                identity = event.event_id or _digest(
                    previous, _iso(event.timestamp), event.data
                )
                previous = identity
                # Checked before every POST, the first included: the read or
                # the gap before it may have outlasted the subscription.
                current = await self._still_live(subscription_id)
                if current is None:
                    return
                sub = current
                occurrence = EventOccurrence(
                    event_id=event.event_id or identity,
                    name=sub.name,
                    timestamp=_iso(event.timestamp or _now()) or "",
                    data=event.data,
                    meta=event.meta,
                )
                payload = occurrence.model_dump(by_alias=True, exclude_none=True)
                payload["cursor"] = batch.cursor if last else start
                # The same message gets the same ID from every replica and
                # every retry, so receivers can drop repeats. Scoped to the
                # subscription, since every subscription sees the same event.
                message_id = "msg_" + _digest(sub.id, identity)[:32]
                try:
                    await self._post(
                        client, sub.url, sub.secret, message_id, sub.id, payload
                    )
                except _Failure as failure:
                    if self._failed(progress, identity, failure):
                        await self._save_progress(sub, progress)
                        return
                else:
                    progress.last_delivery_at = _now()
                    # An earlier event of a batch resent ahead of the failing
                    # one leaves that one's error and retry window as they are.
                    if progress.failing in (None, identity):
                        progress.last_error = None
                        progress.clear_failure()
                    if self._observer is not None:
                        self._observer.sent(_info(sub, progress), occurrence)
                sent += 1
            progress.cursor = batch.cursor
            progress.clear_failure()
            if not batch.has_more:
                # The replay the subscriber asked to age-limit is drained.
                progress.max_age_ms = None
            await self._save_progress(sub, progress)
            if not batch.events and not batch.has_more:
                return

    async def _still_live(self, subscription_id: str) -> _Subscription | None:
        """Keep the sending turn and reload the subscription before another POST.

        `None` once it was unsubscribed or its lease ran out, so a backlog or
        a multi-event batch stops now, not on the next pass.
        """
        await self._hold(subscription_id)
        sub = await self._load(_Subscription, f"sub-{subscription_id}")
        if sub is None or sub.refresh_before <= _now():
            return None
        return sub

    def _failed(self, progress: _Progress, identity: str, failure: _Failure) -> bool:
        """Record a failed POST of `identity`; whether to stop and retry it later."""
        if progress.failing != identity:
            progress.clear_failure()
            progress.failing = identity
        if self._keep_retrying(progress, failure):
            return True
        progress.clear_failure()
        return False

    def _keep_retrying(self, progress: _Progress, failure: _Failure) -> bool:
        """Record a failed attempt; whether the event is retried rather than given up."""
        now = _now()
        progress.last_error = failure.category
        if not failure.retry:
            return False
        progress.failed_since = progress.failed_since or now
        if now - progress.failed_since > self.retry_window:
            logger.warning("Giving up on a webhook delivery after %s", failure)
            return False
        progress.attempts += 1
        # Capped in seconds before it becomes a timedelta: a retry window of
        # more than an hour or so runs enough attempts for the doubling alone
        # to overflow one.
        doublings = min(progress.attempts - 1, _MAX_BACKOFF_DOUBLINGS)
        backoff = min(self.interval * 2.0**doublings, _MAX_BACKOFF.total_seconds())
        progress.next_attempt_at = now + timedelta(seconds=backoff)
        return True

    async def _send_control(
        self,
        client: httpx2.AsyncClient,
        sub: _Subscription,
        kind: str,
        fields: Mapping[str, Any],
        at: str | None = None,
    ) -> None:
        """POST a `terminated` envelope, once."""
        try:
            await self._post(
                client,
                sub.url,
                sub.secret,
                _control_id(kind, sub, at),
                sub.id,
                {"type": kind, **fields},
            )
        except _Failure as failure:
            logger.warning("Sending a %s envelope failed: %s", kind, failure)

    async def _terminate(
        self, client: httpx2.AsyncClient, sub: _Subscription, error: MCPError
    ) -> None:
        await self._send_control(
            client,
            sub,
            "terminated",
            {"error": error.error.model_dump(exclude_none=True)},
        )
        await self._forget(sub.name, sub.id, sub.principal)

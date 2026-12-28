"""FastMCP server implementation of the MCP Events extension.

Experimental: this API may change in any release without a deprecation period.
"""

from __future__ import annotations

import time
import uuid
from collections.abc import AsyncGenerator, Awaitable, Callable, Sequence
from contextlib import AbstractAsyncContextManager, asynccontextmanager
from dataclasses import dataclass, field
from datetime import UTC, datetime
from typing import TYPE_CHECKING, Any, TypeAlias, TypeVar, cast

import anyio
import anyio.abc
import anyio.lowlevel
import mcp_types
from mcp.server.context import ServerRequestContext
from mcp.shared.exceptions import MCPError
from mcp.shared.inbound import (
    MCP_NAME_HEADER,
    decode_header_value,
    validate_mcp_param_headers,
)
from mcp.shared.subscriptions import SUBSCRIPTION_ID_META_KEY
from mcp_types import HEADER_MISMATCH, INTERNAL_ERROR, INVALID_REQUEST
from mcp_types.version import MODERN_PROTOCOL_VERSIONS
from pydantic import BaseModel
from pydantic_settings import BaseSettings, SettingsConfigDict

from fastmcp import _install_hints
from fastmcp.settings import ENV_FILE

try:
    from fastmcp.server.dependencies import get_http_headers
    from fastmcp.server.extensions import MethodBinding, ServerExtension
    from fastmcp.server.sessions import current_principal
except ImportError as exc:  # pragma: no cover - exercised by wheel installs
    raise ImportError(_install_hints.SERVER_SUPPORT) from exc
from fastmcp.utilities.async_utils import is_coroutine_function
from fastmcp.utilities.logging import get_logger
from fastmcp.utilities.pagination import paginate_request
from fastmcp_events._constants import (
    EVENTS_EXTENSION_ID,
    FORBIDDEN,
    NOT_FOUND,
    UNSUPPORTED,
)
from fastmcp_events.models import (
    EventOccurrence,
    ListEventsParams,
    ListEventsResult,
    PollEventsParams,
    PollEventsResult,
    StreamEventsParams,
    StreamEventsResult,
    StreamFrame,
    StreamNotification,
    SubscribeEventsParams,
    SubscribeEventsResult,
    UnsubscribeEventsParams,
    UnsubscribeEventsResult,
)
from fastmcp_events.observation import (
    Observer,
    SentHook,
    SubscriptionInfo,
    client_name,
)

if TYPE_CHECKING:
    from fastmcp_events.log import EventLog
    from fastmcp_events.registration import EventRegistration
    from fastmcp_events.source import Source
    from fastmcp_events.webhook_delivery import WebhookDelivery

logger = get_logger(__name__)

_EVENTS_METHOD_VERSIONS = frozenset(MODERN_PROTOCOL_VERSIONS)
_MIN_HEARTBEAT_MS = 1_000
_MAX_HEARTBEAT_MS = 60_000
# A reader that fails with one of these mid-stream has ended the subscription
# (access revoked, event type gone), so the stream is terminated, not retried.
_TERMINAL_CODES = frozenset({NOT_FOUND, FORBIDDEN, UNSUPPORTED})


class _EventsSettings(BaseSettings):
    model_config = SettingsConfigDict(
        env_prefix="FASTMCP_EVENTS_", env_file=ENV_FILE, extra="ignore"
    )

    remote_url: str | None = None


@dataclass
class Event:
    """One occurrence of an event, as a reader reports it.

    Set `event_id` to the upstream's stable identifier whenever it has one:
    clients deduplicate on it, and a generated ID differs on every poll.
    """

    data: dict[str, Any]
    event_id: str | None = None
    timestamp: datetime | None = None
    meta: dict[str, Any] | None = None


@dataclass
class EventBatch:
    """What a reader returns for one poll.

    `cursor` is the position after `events`, returned to the client and passed
    back on its next poll. Leave it `None` for an event type with no replay.
    """

    events: Sequence[Event] = ()
    cursor: str | None = None
    truncated: bool = False
    has_more: bool = False
    next_poll_ms: int | None = None


@dataclass(frozen=True)
class EventPoll:
    """One `events/poll` request, as a reader receives it.

    A `cursor` of `None` means "start from now": return no events and the
    current position.
    """

    arguments: dict[str, Any] = field(default_factory=dict)
    cursor: str | None = None
    max_age_ms: int | None = None
    max_events: int | None = None


EventReader: TypeAlias = Callable[[EventPoll], EventBatch | Awaitable[EventBatch]]
EventReaderT = TypeVar("EventReaderT", bound=EventReader)
SourceT = TypeVar("SourceT", bound="Source")
SentHookT = TypeVar("SentHookT", bound=SentHook)
ModelT = TypeVar("ModelT", bound=type[BaseModel])


class EventsExtension(ServerExtension):
    """Serve event types over SEP-3415 poll, push and webhook delivery.

    Experimental: this API may change in any release without a deprecation
    period.

    Each event type is a Pydantic model: its fields are the payload, its
    docstring the description, and the keyword parameters of its optional
    `for_subscription` method the subscription arguments. Its events come
    from a reader that reads an upstream's history from a cursor, or are
    logged by a source (a long-lived listener on an outside stream that the
    extension runs) or by `emit()`. Sources and `emit()` append to a log that poll, push and
    webhook delivery read from. `events/poll` answers each request on its
    own, so the server keeps no subscription state; `events/stream` holds the
    request open and sends events as they arrive. Pass `push=False` on a host
    that cannot keep a response stream open, `sources=False` on a host that
    cannot run work between requests, and `webhooks=WebhookDelivery(...)` to
    also POST events to clients that subscribe with a callback URL.

    ```python
    from pydantic import BaseModel

    from fastmcp import FastMCP
    from fastmcp_events import EventFeed, EventsExtension

    mcp = FastMCP("ci")
    events = EventsExtension()
    mcp.add_extension(events)


    @events.event("build.finished")
    class BuildFinished(BaseModel):
        "A CI build finished."

        repo: str
        status: str

        def for_subscription(self, repo: str | None = None) -> "BuildFinished | None":
            return self if repo is None or self.repo == repo else None


    @events.source
    async def builds(feed: EventFeed) -> None:
        async for build in ci_client.watch(after=feed.position):
            finished = BuildFinished(repo=build.repo, status=build.status)
            await events.emit(finished, event_id=build.id)
            await feed.save_position(build.id)
    ```
    """

    identifier = EVENTS_EXTENSION_ID

    def __init__(
        self,
        *,
        poll_interval_ms: int = 30_000,
        push: bool = True,
        emit_buffer: int = 1_000,
        log: EventLog | None = None,
        webhooks: WebhookDelivery | None = None,
        sources: bool = True,
    ) -> None:
        """
        Args:
            poll_interval_ms: How long clients wait between polls, and how
                often a push stream re-runs a reader.
            push: Whether to offer `events/stream`.
            emit_buffer: How many emitted events per type the default
                in-memory log keeps. Ignored when another log is selected.
            log: Where emitted events are kept. An explicit log takes
                precedence over `FASTMCP_EVENTS_REMOTE_URL`, which selects
                a `RemoteEventLog`. Otherwise the log is in memory.
            webhooks: Offer webhook delivery (`events/subscribe`), keeping
                subscriptions in the delivery's store.
            sources: Whether this process runs the sources with the server.
                Set it to `False` where sources run elsewhere, with
                `run_sources()`, against the same shared log.
        """
        from fastmcp_events.log import InMemoryEventLog

        if poll_interval_ms < 0:
            raise ValueError("poll_interval_ms must not be negative")
        self._poll_interval_ms = poll_interval_ms
        self._push = push
        if log is None and (url := _EventsSettings().remote_url):
            from fastmcp_events.remote_log import RemoteEventLog

            log = RemoteEventLog(url)
        self._log = log or InMemoryEventLog(emit_buffer)
        self._observer = Observer()
        self._webhooks = webhooks
        if webhooks is not None:
            webhooks._observer = self._observer
        self._run_sources = sources
        self._sources: dict[str, Source] = {}
        self._registrations: dict[str, EventRegistration] = {}
        self._models: dict[type[BaseModel], EventRegistration] = {}

    def event(
        self,
        name: str,
        *,
        description: str | None = None,
        meta: dict[str, Any] | None = None,
    ) -> Callable[[ModelT], ModelT]:
        """Declare an event type from a Pydantic model.

        The model's fields are the payload schema, its docstring the
        description, and the keyword parameters of its optional
        `for_subscription` method the subscription arguments, validated
        before anything is read. `for_subscription` runs for each event and
        subscription, and returns the event as is, a changed copy, or `None`
        to skip it.

        Register a `reader()` to serve the type from an upstream's history,
        or log its events from a `source()` or with `emit()`.

        Args:
            name: Event type name clients subscribe to.
            description: What the event means and when it fires. Defaults to
                the model's docstring.
            meta: Optional `_meta` for the listing.
        """
        if name in self._registrations:
            raise ValueError(f"An event named {name!r} is already registered.")

        def register(model: ModelT) -> ModelT:
            from fastmcp_events.registration import EventRegistration

            if name in self._registrations:
                raise ValueError(f"An event named {name!r} is already registered.")
            if model in self._models:
                raise ValueError(
                    f"{model.__name__} is already the event "
                    f"{self._models[model].name!r}."
                )
            registration = EventRegistration(
                name, model, self._log, description=description, meta=meta
            )
            self._registrations[name] = self._models[model] = registration
            return model

        return register

    def reader(self, model: type[BaseModel]) -> Callable[[EventReaderT], EventReaderT]:
        """Serve a model's event type from an upstream's history.

        The decorated function receives an `EventPoll` and returns an
        `EventBatch` of the events after the poll's cursor, with each event's
        `data` shaped like the model. A `cursor` of `None` asks for no events,
        only the current position. FastMCP validates the subscription
        arguments first and passes them in `poll.arguments`, so the reader can
        narrow an expensive upstream query; it then checks every event against
        the model and applies `for_subscription`, so the reader only reads.

        A type with a reader is not emitted into: its history is the
        upstream's.
        """
        registration = self._registration_for(model)

        def register(read: EventReaderT) -> EventReaderT:
            if registration.reader is not None:
                raise ValueError(
                    f"The event {registration.name!r} already has a reader."
                )
            registration.reader = read
            return read

        return register

    def source(self, source: SourceT) -> SourceT:
        """Run an async function that listens to an outside stream and logs it.

        For an upstream that pushes and keeps no history you can read from a
        cursor (a firehose, a queue, a websocket); an upstream that does keeps
        no server state with a `reader()` instead. The function receives an
        `EventFeed`. It connects upstream, resuming from `feed.position` when
        it has one, calls `emit()` with an instance of a registered model for
        each event it sees, so one connection can feed several event types,
        and saves its upstream position with `feed.save_position()`. Every subscriber, in every delivery mode, reads what it logs.

        The extension runs each source once, not once per subscriber, for the
        server's lifespan, and restarts it with a backoff whenever it raises
        or returns. Replicas that share a log take turns through it: one runs
        a source at a time, and another takes over if that one goes away.
        """
        name = getattr(source, "__name__", None)
        if not name or name == "<lambda>":
            raise ValueError("events.source() decorates a named async function")
        if name in self._sources:
            raise ValueError(f"A source named {name!r} is already registered.")
        if not is_coroutine_function(source):
            raise TypeError(f"Source {name!r} must be an async function")
        self._sources[name] = source
        return source

    def on_sent(self, hook: SentHookT) -> SentHookT:
        """Call an async function with each event that goes out to a subscription.

        The function receives a `SubscriptionInfo` and an `EventOccurrence`,
        in every delivery mode: after a push stream sends the event, once a
        poll's answer holds it, and once a webhook's receiver accepts it. An
        event that is sent again, for example because a client polls from the
        same cursor twice, is reported again.

        It runs in the background, in the process that sent the event, and
        never holds delivery up. An exception it raises is logged. Calls are
        made one at a time, so a slow function falls behind; once 10,000
        events are waiting, further ones are skipped with a warning. What is
        still waiting when the server stops gets up to five seconds.
        """
        if not is_coroutine_function(hook):
            raise TypeError("events.on_sent() decorates an async function")
        self._observer.hooks.append(hook)
        return hook

    async def subscriptions(self) -> list[SubscriptionInfo]:
        """The live subscriptions to this server's event types.

        Push and poll subscriptions are the ones this process serves. Webhook
        subscriptions come from the `WebhookDelivery` store, so they include
        those that any replica accepted. A client that polls counts as
        subscribed until it has missed three polls, and for at least a minute.
        The 1,000 most recent polling subscriptions are remembered, except
        those with more than about 16 KB of arguments.
        """
        found = self._observer.subscriptions()
        if self._webhooks is not None:
            found += await self._webhooks.subscriptions(self._registrations)
        return found

    async def run_sources(self) -> None:
        """Run every source until cancelled, outside the server's lifespan.

        For a worker process that feeds a shared log while replicas that run
        no work between requests, such as serverless functions, serve clients
        with `sources=False`. Opens the log itself, so do not call it from a
        process that is also serving with this extension.
        """
        async with self._log.lifespan(), anyio.create_task_group() as tg:
            self._start_sources(tg)

    def _start_sources(self, tg: anyio.abc.TaskGroup) -> None:
        from fastmcp_events.log import SourceLog
        from fastmcp_events.source import supervise

        if not self._sources:
            return
        if not isinstance(self._log, SourceLog):
            raise ValueError(
                f"{type(self._log).__name__} cannot run event sources. "
                "Use a log that keeps source positions and leases."
            )
        for name, source in self._sources.items():
            tg.start_soon(supervise, self._log, name, source)

    async def emit(
        self,
        payload: BaseModel,
        *,
        event_id: str | None = None,
        timestamp: datetime | None = None,
        meta: dict[str, Any] | None = None,
    ) -> None:
        """Record that an event happened, for every subscription that wants it.

        Call it from what hears about the event: a `source()` listening to
        an outside stream, or a route that receives an upstream's webhooks.

        `payload` is an instance of a model registered with `event()`. Pass the
        upstream's stable identifier as `event_id` when there is one, so a
        client that sees the same occurrence twice can drop the repeat.
        Open push streams for the event type wake at once; polls see it on
        their next request.
        """
        registration = self._registration_for(type(payload))
        if registration.reader is not None:
            raise ValueError(
                f"The event {registration.name!r} is read from an upstream; "
                "emit() is for event types without a reader."
            )
        await registration.emit(
            payload, event_id=event_id, timestamp=timestamp, meta=meta
        )
        if self._webhooks is not None:
            self._webhooks.wake()

    async def deliver_webhooks(self) -> None:
        """Send every webhook subscription the events it is owed, once.

        The sender runs this in a loop with the server. Call it yourself, on
        a schedule, where no server process lives long enough for that, or
        where `WebhookDelivery(sender=False)` keeps sending elsewhere.
        """
        if self._webhooks is None:
            raise RuntimeError("Webhook delivery is not configured")
        await self._webhooks.deliver(self._registrations)
        await self._observer.finish_unless_running()

    def _registration_for(self, model: type[BaseModel]) -> EventRegistration:
        registration = self._models.get(model)
        if registration is None:
            raise ValueError(
                f"{model.__name__} is not a registered event model; "
                "decorate it with events.event() first."
            )
        return registration

    def lifespan(self) -> AbstractAsyncContextManager[None]:
        return self._lifespan()

    @asynccontextmanager
    async def _lifespan(self) -> AsyncGenerator[None]:
        async with self._log.lifespan(), anyio.create_task_group() as tg:
            tg.start_soon(self._observer.run)
            webhooks = self._webhooks
            if webhooks is not None and webhooks.sender:
                tg.start_soon(webhooks.run, lambda: self._registrations)
            if self._run_sources:
                self._start_sources(tg)
            try:
                yield
            finally:
                await self._observer.finish()
                tg.cancel_scope.cancel()

    def methods(self) -> Sequence[MethodBinding]:
        webhook_methods: tuple[MethodBinding, ...] = ()
        if self._webhooks is not None:
            webhook_methods = (
                MethodBinding(
                    method="events/subscribe",
                    params_type=SubscribeEventsParams,
                    handler=self._handle_subscribe,
                    protocol_versions=_EVENTS_METHOD_VERSIONS,
                ),
                MethodBinding(
                    method="events/unsubscribe",
                    params_type=UnsubscribeEventsParams,
                    handler=self._handle_unsubscribe,
                    protocol_versions=_EVENTS_METHOD_VERSIONS,
                ),
            )
        return webhook_methods + (
            MethodBinding(
                method="events/list",
                params_type=ListEventsParams,
                handler=self._handle_list,
                protocol_versions=_EVENTS_METHOD_VERSIONS,
            ),
            MethodBinding(
                method="events/poll",
                params_type=PollEventsParams,
                handler=self._handle_poll,
                protocol_versions=_EVENTS_METHOD_VERSIONS,
            ),
            MethodBinding(
                method="events/stream",
                params_type=StreamEventsParams,
                handler=self._handle_stream,
                protocol_versions=_EVENTS_METHOD_VERSIONS,
            ),
        )

    async def _handle_list(
        self,
        context: ServerRequestContext[Any, Any],
        params: ListEventsParams,
    ) -> ListEventsResult:
        descriptors = sorted(
            (
                r.descriptor(push=self._push, webhook=self._webhooks is not None)
                for r in self._registrations.values()
            ),
            key=lambda descriptor: descriptor.name,
        )
        page, next_cursor = paginate_request(
            descriptors, params.cursor, self.server._list_page_size
        )
        return ListEventsResult(events=page, next_cursor=next_cursor)

    def _subscription(
        self, name: str, arguments: dict[str, Any] | None
    ) -> tuple[EventRegistration, dict[str, Any]]:
        """The event type and arguments a poll or stream request names."""
        # The SDK checks Mcp-Name only for the core protocol's named methods.
        headers = get_http_headers(include_all=True)
        if headers and decode_header_value(headers.get(MCP_NAME_HEADER)) != name:
            raise MCPError(
                code=HEADER_MISMATCH,
                message=f"{MCP_NAME_HEADER} header does not match the event name",
            )
        registration = self._registrations.get(name)
        if registration is None:
            raise MCPError(
                code=NOT_FOUND,
                message=f"Unknown event: {name}",
                data={"kind": "event"},
            )
        arguments = arguments or {}
        if headers:
            rejection = validate_mcp_param_headers(
                registration.input_schema, arguments, headers
            )
            if rejection is not None:
                raise MCPError(code=HEADER_MISMATCH, message=rejection.message)
        return registration, arguments

    async def _handle_subscribe(
        self,
        context: ServerRequestContext[Any, Any],
        params: SubscribeEventsParams,
    ) -> SubscribeEventsResult:
        assert self._webhooks is not None
        registration, arguments = self._subscription(params.name, params.arguments)
        params = params.model_copy(update={"arguments": arguments})
        return await self._webhooks.subscribe(
            registration,
            params,
            current_principal(),
            client=client_name(context.session),
        )

    async def _handle_unsubscribe(
        self,
        context: ServerRequestContext[Any, Any],
        params: UnsubscribeEventsParams,
    ) -> UnsubscribeEventsResult:
        assert self._webhooks is not None
        registration, arguments = self._subscription(params.name, params.arguments)
        await self._webhooks.unsubscribe(
            registration, params.delivery.url, arguments, current_principal()
        )
        return UnsubscribeEventsResult()

    def _occurrence(self, name: str, event: Event) -> EventOccurrence:
        return EventOccurrence(
            event_id=event.event_id or uuid.uuid4().hex,
            name=name,
            timestamp=(event.timestamp or datetime.now(UTC)).isoformat(),
            data=event.data,
            meta=event.meta,
        )

    async def _handle_poll(
        self,
        context: ServerRequestContext[Any, Any],
        params: PollEventsParams,
    ) -> PollEventsResult:
        registration, arguments = self._subscription(params.name, params.arguments)
        batch = await registration.poll(
            EventPoll(
                arguments=arguments,
                cursor=params.cursor,
                max_age_ms=params.max_age_ms,
                max_events=params.max_events,
            )
        )
        occurrences = [self._occurrence(params.name, event) for event in batch.events]
        next_poll_ms = (
            self._poll_interval_ms if batch.next_poll_ms is None else batch.next_poll_ms
        )
        self._observer.polled(
            params.name,
            arguments,
            client_name(context.session),
            current_principal(),
            next_poll_ms=next_poll_ms,
            occurrences=occurrences,
        )
        return PollEventsResult(
            events=occurrences,
            cursor=batch.cursor,
            truncated=batch.truncated,
            has_more=batch.has_more,
            next_poll_ms=next_poll_ms,
        )

    async def _handle_stream(
        self,
        context: ServerRequestContext[Any, Any],
        params: StreamEventsParams,
    ) -> StreamEventsResult:
        """Serve one push subscription until the client goes away.

        After each batch the stream waits for an emit or the poll interval,
        then reads again. It ends when the client goes away, which cancels
        this handler, or when a read fails with an error that ends the
        subscription (`NotFound`, `Forbidden`, `Unsupported`), which is sent as
        `notifications/events/terminated`. Between reads the stream carries a
        heartbeat whenever the granted interval passes with nothing else sent.
        """
        if not self._push:
            raise MCPError(
                code=UNSUPPORTED,
                message="Push delivery is not offered by this server",
                data={"feature": "deliveryMode", "value": "push"},
            )
        # An HTTP app built with json_response=True answers each request with
        # one JSON body: notifications are dropped and this handler would
        # never return. The SDK exposes that only as an absent stream sink.
        outbound = getattr(context.session, "_request_outbound", None)
        if getattr(outbound, "sink", outbound) is None:
            raise MCPError(
                code=UNSUPPORTED,
                message="This server's HTTP responses cannot carry a stream",
                data={"feature": "deliveryMode", "value": "push"},
            )
        registration, arguments = self._subscription(params.name, params.arguments)
        subscription_id = context.request_id
        if subscription_id is None:
            raise MCPError(INVALID_REQUEST, "events/stream requires a request id")
        meta = {SUBSCRIPTION_ID_META_KEY: subscription_id}
        heartbeat_ms = min(
            max(params.heartbeat_ms or 30_000, _MIN_HEARTBEAT_MS), _MAX_HEARTBEAT_MS
        )
        last_sent = time.monotonic()

        async def send(
            kind: str, *, event_meta: dict[str, Any] | None = None, **fields: Any
        ) -> None:
            nonlocal last_sent
            # An event's own `_meta` rides along, but the subscription ID is
            # what routes the frame, so it wins on a clash.
            frame_meta = {**event_meta, **meta} if event_meta else meta
            notification = StreamNotification(
                method=f"notifications/events/{kind}",
                params=StreamFrame(meta=frame_meta, **fields),
            )
            # The session only needs a model that dumps to a method and params.
            await context.session.send_notification(
                cast("mcp_types.ServerNotification", notification),
                related_request_id=subscription_id,
            )
            last_sent = time.monotonic()

        batch = await registration.poll(
            EventPoll(
                arguments=arguments, cursor=params.cursor, max_age_ms=params.max_age_ms
            )
        )
        # A backlog's cursor is the position after all of it, so a client that
        # stops partway must still hold the position it asked from.
        resumable = batch.events and params.cursor is not None
        cursor = params.cursor if resumable else batch.cursor
        with self._observer.stream(
            params.name, arguments, client_name(context.session)
        ) as observed:
            await send(
                "active",
                cursor=cursor,
                truncated=batch.truncated,
                heartbeat_ms=heartbeat_ms,
            )
            while True:
                # A reader that never awaits must still let cancellation and other
                # requests in, whatever interval it asks for.
                await anyio.lowlevel.checkpoint()
                for position, event in enumerate(batch.events, start=1):
                    occurrence = self._occurrence(params.name, event)
                    # Only the batch's cursor is known, so it rides the last event;
                    # earlier ones keep the position before the batch.
                    after = batch.cursor if position == len(batch.events) else cursor
                    await send(
                        "event",
                        cursor=after,
                        event_meta=occurrence.meta,
                        **occurrence.model_dump(
                            by_alias=True, exclude_none=True, exclude={"meta"}
                        ),
                    )
                    self._observer.stream_sent(observed, occurrence)
                cursor = batch.cursor
                if not batch.has_more:
                    interval_ms = (
                        self._poll_interval_ms
                        if batch.next_poll_ms is None
                        else batch.next_poll_ms
                    )
                    deadline = time.monotonic() + interval_ms / 1000
                    while (remaining := deadline - time.monotonic()) > 0:
                        until_heartbeat = (
                            last_sent + heartbeat_ms / 1000 - time.monotonic()
                        )
                        if until_heartbeat <= 0:
                            await send("heartbeat", cursor=cursor)
                            continue
                        if await registration.wait(
                            cursor, min(remaining, until_heartbeat)
                        ):
                            break
                try:
                    batch = await registration.poll(
                        EventPoll(arguments=arguments, cursor=cursor)
                    )
                except MCPError as error:
                    payload = error.error.model_dump(exclude_none=True)
                    if error.error.code in _TERMINAL_CODES:
                        await send("terminated", error=payload)
                        return StreamEventsResult(meta=meta)
                    await send("error", error=payload)
                    batch = EventBatch(cursor=cursor)
                except Exception:
                    logger.exception("Reading event %r failed", params.name)
                    await send(
                        "error",
                        error={"code": INTERNAL_ERROR, "message": "Internal error"},
                    )
                    batch = EventBatch(cursor=cursor)
                if batch.truncated:
                    # As on the first batch: a gap whose events are still to come
                    # keeps the position before them, so a client that persists
                    # this cursor and stops never skips the batch.
                    await send(
                        "active",
                        cursor=cursor if batch.events else batch.cursor,
                        truncated=True,
                        heartbeat_ms=heartbeat_ms,
                    )

"""Sources: long-lived readers of an outside stream, run by the server.

Experimental: this API may change in any release without a deprecation period.

A source is an async function that connects to something outside the server
that pushes events and keeps no history a reader could serve from a cursor
(a firehose, a message queue, an upstream's websocket), and logs what it sees
with `EventsExtension.emit()`, keeping its place in the `EventFeed` it is given. This is the listener the events
specification has emit-only event types fed by. The extension runs each
source once, not once per subscriber, restarts it when it fails or returns,
and hands it back the last position it saved so it can resume upstream where
it left off. Processes that share a log hold a lease on each source through
it, so one of them at a time runs it.
"""

from __future__ import annotations

import time
import uuid
from collections.abc import Awaitable, Callable
from typing import TYPE_CHECKING, TypeAlias

import anyio

from fastmcp.utilities.logging import get_logger

if TYPE_CHECKING:
    from fastmcp_events.extension import EventsExtension
    from fastmcp_events.log import EventLog

logger = get_logger(__name__)

# A source that ran this long before failing was healthy: start backing off
# from the beginning again.
_HEALTHY_S = 60.0
# How long a lease on a source lasts without renewal. A replica that holds
# one renews it three times per period; the others check for a lapse as often.
_LEASE_S = 30.0
_FIRST_BACKOFF_S = 1.0
_MAX_BACKOFF_S = 60.0


class EventFeed:
    """Where a source keeps its place upstream.

    `position` is the last position the source saved, `None` the first time
    it runs. Pass it upstream to resume from there, log each event with
    `EventsExtension.emit()`, then `save_position()` the upstream's position
    after it. A source that does is at-least-once across restarts and
    deploys, and clients drop the events it repeats by `event_id`.
    """

    def __init__(self, log: EventLog, name: str, position: str | None) -> None:
        self.name = name
        self.position = position
        self._log = log

    async def save_position(self, position: str) -> None:
        """Remember where the source is upstream.

        Save after the events before it are emitted. Save during quiet
        stretches too, if the upstream gives a position without an event, so
        a restart does not resume from one the upstream no longer keeps.
        """
        self.position = position
        await self._log.save_source_position(self.name, position)


Source: TypeAlias = Callable[[EventFeed], Awaitable[None]]


async def supervise(extension: EventsExtension, name: str, source: Source) -> None:
    """Run `source` while this process holds its lease, until cancelled."""
    log = extension._log
    holder = uuid.uuid4().hex
    backoff = _FIRST_BACKOFF_S
    while True:
        asked = time.monotonic()
        if not await _hold(log, name, holder, asked + _LEASE_S):
            await anyio.sleep(_LEASE_S / 3)
            continue
        started = time.monotonic()
        await _run(extension, name, source, holder, asked + _LEASE_S)
        if time.monotonic() - started >= _HEALTHY_S:
            backoff = _FIRST_BACKOFF_S
        await anyio.sleep(backoff)
        backoff = min(backoff * 2, _MAX_BACKOFF_S)


async def _hold(log: EventLog, name: str, holder: str, deadline: float) -> bool:
    """Take or renew the lease on `name`.

    Counts it as not held when the log fails, or cannot answer before
    `deadline`, when a lease held now would lapse anyway.
    """
    with anyio.move_on_after(max(deadline - time.monotonic(), 0)):
        try:
            return await log.hold_source(name, holder, _LEASE_S)
        except Exception:
            logger.exception("Could not hold the lease on event source %r", name)
    return False


async def _run(
    extension: EventsExtension,
    name: str,
    source: Source,
    holder: str,
    expires: float,
) -> None:
    """Run `source` once, renewing its lease, until it stops or the lease is lost.

    `expires` is when the lease lapses unless renewed, counted from just
    before the request that took it. A renewal that cannot finish by then
    stops the source, so it never runs past a lease another replica may
    already have taken.
    """
    log = extension._log
    async with anyio.create_task_group() as tg:

        async def renew() -> None:
            nonlocal expires
            while True:
                # Renew a third of the way into the lease, counted from when
                # it was asked for, however long the answer took to arrive.
                renew_at = expires - _LEASE_S * 2 / 3
                await anyio.sleep(max(renew_at - time.monotonic(), 0))
                asked = time.monotonic()
                if not await _hold(log, name, holder, expires):
                    logger.warning(
                        "Lost the lease on event source %r; stopping it", name
                    )
                    tg.cancel_scope.cancel()
                    return
                expires = asked + _LEASE_S

        async def run() -> None:
            try:
                position = await log.source_position(name)
                await source(EventFeed(log, name, position))
            except Exception:
                logger.exception("Event source %r failed; restarting", name)
            else:
                logger.info("Event source %r returned; restarting", name)
            tg.cancel_scope.cancel()

        tg.start_soon(renew)
        tg.start_soon(run)

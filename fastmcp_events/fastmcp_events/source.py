"""Sources: long-lived readers of an outside stream, run by the server.

Experimental: this API may change in any release without a deprecation period.

A source is an async function that connects to something outside the server
(a firehose, a message queue, a change stream, an upstream's websocket) and
emits what it sees through the `EventFeed` it is given. The extension runs
each source once per process, not once per subscriber, restarts it when it
fails or returns, and hands it back the last position it saved so it can
resume upstream where it left off.
"""

from __future__ import annotations

import time
from collections.abc import Awaitable, Callable
from datetime import datetime
from typing import TYPE_CHECKING, Any, TypeAlias

import anyio
from pydantic import BaseModel

from fastmcp.utilities.logging import get_logger

if TYPE_CHECKING:
    from fastmcp_events.extension import EventsExtension

logger = get_logger(__name__)

# A source that ran this long before failing was healthy: start backing off
# from the beginning again.
_HEALTHY_S = 60.0
_FIRST_BACKOFF_S = 1.0
_MAX_BACKOFF_S = 60.0


class EventFeed:
    """What a source writes to.

    `position` is the last position the source saved, `None` the first time
    it runs. Pass it upstream to resume from there: a source that does is
    at-least-once across restarts and deploys, and clients drop the events
    it repeats by `event_id`.
    """

    def __init__(
        self, extension: EventsExtension, name: str, position: str | None
    ) -> None:
        self.name = name
        self.position = position
        self._extension = extension

    async def emit(
        self,
        payload: BaseModel,
        *,
        event_id: str | None = None,
        timestamp: datetime | None = None,
        meta: dict[str, Any] | None = None,
        position: str | None = None,
    ) -> None:
        """Log one event, then save `position` if given.

        `payload` is an instance of any registered event model, so one
        source can feed several event types. Pass the upstream's own ID as
        `event_id`, and its position after this event as `position`.
        """
        await self._extension.emit(
            payload, event_id=event_id, timestamp=timestamp, meta=meta
        )
        if position is not None:
            await self.save_position(position)

    async def save_position(self, position: str) -> None:
        """Remember where the source is upstream, with no event to log.

        Call it during quiet stretches, so a restart does not resume from a
        position the upstream no longer keeps.
        """
        self.position = position
        await self._extension._log.save_source_position(self.name, position)


Source: TypeAlias = Callable[[EventFeed], Awaitable[None]]


async def supervise(extension: EventsExtension, name: str, source: Source) -> None:
    """Run `source` until cancelled, restarting it whenever it stops."""
    backoff = _FIRST_BACKOFF_S
    while True:
        started = time.monotonic()
        try:
            # Inside the try: a log that cannot be reached is retried like a
            # failing upstream, rather than taking the server down with it.
            position = await extension._log.source_position(name)
            await source(EventFeed(extension, name, position))
        except Exception:
            logger.exception("Event source %r failed; restarting", name)
        else:
            logger.info("Event source %r returned; restarting", name)
        if time.monotonic() - started >= _HEALTHY_S:
            backoff = _FIRST_BACKOFF_S
        await anyio.sleep(backoff)
        backoff = min(backoff * 2, _MAX_BACKOFF_S)

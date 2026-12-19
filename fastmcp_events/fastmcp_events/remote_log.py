"""Share emitted events across server processes through an HTTP service.

Experimental: this API may change in any release without a deprecation period.
"""

from __future__ import annotations

from collections.abc import AsyncGenerator
from contextlib import AbstractAsyncContextManager, asynccontextmanager

import anyio
import httpx2
from pydantic import BaseModel, TypeAdapter

from fastmcp_events.extension import Event
from fastmcp_events.log import EventLog, LogRead

_EVENT = TypeAdapter(Event)


class _Head(BaseModel):
    cursor: str


class _Entry(BaseModel):
    cursor: str
    event: Event


class _Page(BaseModel):
    entries: list[_Entry]
    start: str
    cursor: str
    truncated: bool
    more: bool


class RemoteEventLog(EventLog):
    """Read and append events through an HTTP event log.

    Pass the service base URL, including any path prefix before `/v1/events`.
    The service controls retention. It does not coordinate background sources.

    The log opens a client with the server's lifespan. To authenticate, pass
    an open `httpx2.AsyncClient` instead. The caller owns that client.

    ```python
    from fastmcp_events import EventsExtension
    from fastmcp_events.remote_log import RemoteEventLog

    log = RemoteEventLog("https://events.example.com")
    events = EventsExtension(log=log, push=False)
    ```
    """

    def __init__(self, url: str, *, client: httpx2.AsyncClient | None = None) -> None:
        base = httpx2.URL(url)
        if (
            base.scheme not in ("http", "https")
            or not base.host
            or base.userinfo
            or base.query
            or base.fragment
        ):
            raise ValueError(
                "Expected an HTTP(S) base URL without credentials, query or fragment"
            )
        self._url = f"{url.rstrip('/')}/v1/events"
        self._client = client

    @asynccontextmanager
    async def _open(self) -> AsyncGenerator[None]:
        async with httpx2.AsyncClient() as client:
            self._client = client
            try:
                yield
            finally:
                self._client = None

    def lifespan(self) -> AbstractAsyncContextManager[None]:
        if self._client is not None:
            return super().lifespan()
        return self._open()

    @property
    def client(self) -> httpx2.AsyncClient:
        if self._client is None:
            raise RuntimeError(
                "RemoteEventLog is not open; it opens with the server's lifespan"
            )
        return self._client

    async def head(self, name: str) -> str:
        response = await self.client.get(f"{self._url}/head", params={"name": name})
        response.raise_for_status()
        return _Head.model_validate_json(response.content).cursor

    async def append(self, name: str, event: Event) -> None:
        body = _EVENT.dump_python(event, mode="json", exclude_none=True)
        response = await self.client.post(self._url, json={"name": name, **body})
        response.raise_for_status()

    async def read(self, name: str, cursor: str, *, count: int) -> LogRead:
        params = {"name": name, "cursor": cursor, "count": count}
        response = await self.client.get(self._url, params=params)
        response.raise_for_status()
        page = _Page.model_validate_json(response.content)
        return LogRead(
            entries=[(entry.cursor, entry.event) for entry in page.entries],
            start=page.start,
            cursor=page.cursor,
            truncated=page.truncated,
            more=page.more,
        )

    async def wait(self, name: str, cursor: str | None, timeout: float) -> bool:
        # Like a reader, a remote log has no local notification to wake a stream.
        await anyio.sleep(timeout)
        return False

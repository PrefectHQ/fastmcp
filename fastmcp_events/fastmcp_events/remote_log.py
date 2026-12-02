"""An event log that another service keeps, reached over HTTP.

Experimental: this API may change in any release without a deprecation period.

For a server whose own process cannot keep the log: a host starts it for a
request and may stop it afterwards. The host keeps the log instead, and can
serve poll, push and webhook delivery from it while the server is not running.
"""

from __future__ import annotations

from collections.abc import AsyncGenerator
from contextlib import AbstractAsyncContextManager, asynccontextmanager
from urllib.parse import quote

import anyio
import httpx2
from pydantic import BaseModel, TypeAdapter
from pydantic_settings import BaseSettings, SettingsConfigDict

from fastmcp.server.dependencies import get_http_headers
from fastmcp_events.extension import Event
from fastmcp_events.log import EventLog, LogRead

_EVENT = TypeAdapter(Event)


class _Entry(BaseModel):
    cursor: str
    event: Event


class _Page(BaseModel):
    entries: list[_Entry] = []
    start: str
    cursor: str
    truncated: bool = False
    more: bool = False


class _Settings(BaseSettings):
    model_config = SettingsConfigDict(env_prefix="FASTMCP_EVENTS_LOG_")

    url: str | None = None
    token: str | None = None
    token_header: str | None = None


class RemoteEventLog(EventLog):
    """Keeps emitted events in a log that another service owns.

    Each event type is one resource under `url`. `emit()` sends a `POST` to
    `{url}/{name}` with the event as JSON. A read is a `GET` of the same
    resource with `cursor` and `count`; without a cursor it returns no events
    and the current position.

    The service decides who may write. Pass `token` for a credential that
    belongs to this deployment, or `token_header` to send, as the bearer
    token, the value of that header on the request the server is handling.
    With `token_header` a host can give each request a short-lived credential
    of its own, and the server holds none between requests.

    ```python
    from fastmcp_events import EventsExtension
    from fastmcp_events.remote_log import RemoteEventLog

    log = RemoteEventLog(
        "https://host.example/events", token_header="x-events-token"
    )
    events = EventsExtension(log=log, push=False)
    ```
    """

    def __init__(
        self,
        url: str,
        *,
        token: str | None = None,
        token_header: str | None = None,
        timeout: float = 5.0,
        client: httpx2.AsyncClient | None = None,
    ) -> None:
        if token is not None and token_header is not None:
            raise ValueError("Pass at most one of token or token_header")
        self.url = url.rstrip("/")
        self.token = token
        self.token_header = token_header.lower() if token_header else None
        self.timeout = timeout
        self._client = client
        self._opens_client = client is None

    @classmethod
    def from_env(cls) -> RemoteEventLog | None:
        """The log that `FASTMCP_EVENTS_LOG_URL` names, if it is set.

        `FASTMCP_EVENTS_LOG_TOKEN` and `FASTMCP_EVENTS_LOG_TOKEN_HEADER` set
        `token` and `token_header`. A host sets these so that a server's code
        needs no change to keep its events there.
        """
        settings = _Settings()
        if settings.url is None:
            return None
        return cls(
            settings.url, token=settings.token, token_header=settings.token_header
        )

    @asynccontextmanager
    async def _open(self) -> AsyncGenerator[None]:
        async with httpx2.AsyncClient(timeout=self.timeout) as client:
            self._client = client
            try:
                yield
            finally:
                self._client = None

    def lifespan(self) -> AbstractAsyncContextManager[None]:
        if not self._opens_client:
            return super().lifespan()
        return self._open()

    @property
    def client(self) -> httpx2.AsyncClient:
        if self._client is None:
            raise RuntimeError(
                "RemoteEventLog is not open; it opens with the server's lifespan"
            )
        return self._client

    def _headers(self) -> dict[str, str]:
        token = self.token
        if self.token_header is not None:
            token = get_http_headers(include_all=True).get(self.token_header)
            if token is None:
                raise RuntimeError(
                    f"The current request has no {self.token_header!r} header. "
                    "A RemoteEventLog with token_header works only while the "
                    "server handles a request that carries it."
                )
        return {"Authorization": f"Bearer {token}"} if token else {}

    def _resource(self, name: str) -> str:
        return f"{self.url}/{quote(name, safe='')}"

    async def _page(self, name: str, **params: str | int) -> _Page:
        response = await self.client.get(
            self._resource(name), params=params, headers=self._headers()
        )
        response.raise_for_status()
        return _Page.model_validate_json(response.content)

    async def head(self, name: str) -> str:
        return (await self._page(name)).cursor

    async def append(self, name: str, event: Event) -> None:
        response = await self.client.post(
            self._resource(name),
            json=_EVENT.dump_python(event, mode="json"),
            headers=self._headers(),
        )
        response.raise_for_status()

    async def read(self, name: str, cursor: str, *, count: int) -> LogRead:
        page = await self._page(name, cursor=cursor, count=count)
        return LogRead(
            entries=[(entry.cursor, entry.event) for entry in page.entries],
            start=page.start,
            cursor=page.cursor,
            truncated=page.truncated,
            more=page.more,
        )

    async def wait(self, name: str, cursor: str | None, timeout: float) -> bool:
        # The service has no way to tell this process about a new event, so a
        # push stream reads again after each poll interval, as it does for a
        # reader.
        await anyio.sleep(timeout)
        return False

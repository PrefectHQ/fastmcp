"""Forward a backend server's events through a proxy.

Experimental: this API may change in any release without a deprecation period.

`ProxyProvider(..., events=True)` registers `EventsProxyExtension` on the
server it is added to, which answers `events/list` and `events/poll` by asking
the backend. Each request opens the provider's client, so the proxy keeps no
event state of its own: the backend's log and cursors are the only state.
"""

from __future__ import annotations

import inspect
from collections.abc import Sequence
from typing import TYPE_CHECKING, Any, cast

from mcp.server.context import ServerRequestContext
from mcp.shared.exceptions import MCPError
from mcp_types.version import MODERN_PROTOCOL_VERSIONS

from fastmcp.server.extensions import MethodBinding, ServerExtension
from fastmcp_events._constants import EVENTS_EXTENSION_ID, NOT_FOUND
from fastmcp_events.models import (
    ListEventsParams,
    ListEventsResult,
    PollEventsParams,
    PollEventsResult,
)

if TYPE_CHECKING:
    from fastmcp import Client
    from fastmcp.server.providers.proxy import ClientFactoryT

_EVENTS_METHOD_VERSIONS = frozenset(MODERN_PROTOCOL_VERSIONS)


class EventsProxyExtension(ServerExtension):
    """Serve a backend's event types by forwarding each request to it.

    Clients from the factory opt into Events here, so the factory needs no
    `EventsClientExtension`. Only poll delivery
    is forwarded, so every forwarded event type is listed with `poll` alone.
    A backend that does not offer Events lists no event types.
    """

    identifier = EVENTS_EXTENSION_ID
    auto_register = True

    def __init__(self, client_factory: ClientFactoryT) -> None:
        self._client_factory = client_factory

    def clone(self) -> EventsProxyExtension:
        return EventsProxyExtension(self._client_factory)

    async def _client(self) -> Client:
        client = self._client_factory()
        if inspect.isawaitable(client):
            client = await client
        return _with_events(cast("Client", client))

    def methods(self) -> Sequence[MethodBinding]:
        return (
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
        )

    async def _handle_list(
        self,
        context: ServerRequestContext[Any, Any],
        params: ListEventsParams,
    ) -> ListEventsResult:
        from fastmcp_events.subscription import list_events_mcp

        async with await self._client() as client:
            if not _offers_events(client):
                return ListEventsResult(events=[])
            result = await list_events_mcp(client, cursor=params.cursor)
        for event_type in result.events:
            event_type.delivery = ["poll"]
        return result

    async def _handle_poll(
        self,
        context: ServerRequestContext[Any, Any],
        params: PollEventsParams,
    ) -> PollEventsResult:
        from fastmcp_events.subscription import list_events, poll_events_mcp

        async with await self._client() as client:
            if not _offers_events(client):
                raise MCPError(
                    code=NOT_FOUND,
                    message=f"Unknown event: {params.name}",
                    data={"kind": "event"},
                )
            # Listing first learns which arguments the backend wants carried
            # in headers; a fresh client per request has not seen the listing.
            await list_events(client)
            return await poll_events_mcp(
                client,
                params.name,
                params.arguments,
                cursor=params.cursor,
                max_age_ms=params.max_age_ms,
                max_events=params.max_events,
            )


def _with_events(client: Client) -> Client:
    from fastmcp_events.client import EventsClientExtension

    extensions = list(client._extensions_arg or ())
    if any(isinstance(e, EventsClientExtension) for e in extensions):
        return client
    client._extensions_arg = [*extensions, EventsClientExtension()]
    client._session_kwargs.update(client._build_extension_kwargs())
    return client


def _offers_events(client: Client) -> bool:
    capabilities = client.server_capabilities
    extensions = capabilities.extensions if capabilities else None
    return bool(extensions) and EVENTS_EXTENSION_ID in extensions

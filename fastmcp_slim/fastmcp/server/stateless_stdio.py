from __future__ import annotations

import json
import os
import tempfile
from collections.abc import Mapping
from contextlib import suppress
from dataclasses import dataclass, replace
from pathlib import Path
from typing import TYPE_CHECKING, Any, Literal

import anyio
import mcp_types
from mcp.server.connection import Connection, NotifyOnlyOutbound
from mcp.server.models import InitializationOptions
from mcp.server.runner import ServerRunner, aclose_shielded, serve_one
from mcp.shared._stream_protocols import ReadStream, WriteStream
from mcp.shared.dispatcher import CallOptions, DispatchContext
from mcp.shared.exceptions import MCPError, NoBackChannelError
from mcp.shared.inbound import InboundLadderRejection, classify_inbound_request
from mcp.shared.jsonrpc_dispatcher import (
    JSONRPCDispatcher,
    handler_exception_to_error_data,
)
from mcp.shared.message import MessageMetadata, SessionMessage
from mcp.shared.transport_context import TransportContext
from mcp_types import methods as mcp_methods
from mcp_types.version import (
    HANDSHAKE_PROTOCOL_VERSIONS,
    LATEST_HANDSHAKE_VERSION,
    LATEST_MODERN_VERSION,
    MODERN_PROTOCOL_VERSIONS,
)
from pydantic import ValidationError

from fastmcp.utilities.logging import get_logger

if TYPE_CHECKING:
    from fastmcp.server.low_level import LowLevelServer

logger = get_logger(__name__)

_HANDSHAKE_FILE_ENV = "FASTMCP_STDIO_HANDSHAKE_FILE"
_LEGACY_ONLY_CLIENT_NOTIFICATIONS = frozenset(
    method
    for method in mcp_methods.SPEC_CLIENT_NOTIFICATION_METHODS
    if (method, LATEST_MODERN_VERSION) not in mcp_methods.CLIENT_NOTIFICATIONS
)


@dataclass(slots=True)
class _NoBackChannelDispatchContext:
    """DispatchContext wrapper forbidding server-initiated JSON-RPC requests."""

    _inner: DispatchContext[TransportContext]

    @property
    def transport(self) -> TransportContext:
        transport = self._inner.transport
        return (
            replace(transport, can_send_request=False)
            if transport.can_send_request
            else transport
        )

    @property
    def can_send_request(self) -> bool:
        return False

    @property
    def request_id(self) -> mcp_types.RequestId | None:
        return self._inner.request_id

    @property
    def message_metadata(self) -> MessageMetadata:
        return self._inner.message_metadata

    @property
    def cancel_requested(self) -> anyio.Event:
        return self._inner.cancel_requested

    async def send_raw_request(
        self,
        method: str,
        params: Mapping[str, Any] | None,
        opts: CallOptions | None = None,
    ) -> dict[str, Any]:
        raise NoBackChannelError(method)

    async def notify(
        self,
        method: str,
        params: Mapping[str, Any] | None,
        opts: CallOptions | None = None,
    ) -> None:
        await self._inner.notify(method, params, opts)

    async def progress(
        self,
        progress: float,
        total: float | None = None,
        message: str | None = None,
    ) -> None:
        await self._inner.progress(progress, total, message)


async def serve_stateless_stdio(
    server: LowLevelServer[Any],
    read_stream: ReadStream[SessionMessage | Exception],
    write_stream: WriteStream[SessionMessage],
    initialization_options: InitializationOptions,
    *,
    raise_exceptions: bool = False,
) -> None:
    """Serve stdio in stateless mode across reload restarts.

    Legacy clients only send `initialize` on the first process, so after a
    reload restart subsequent requests and notifications arrive without a
    new handshake. Serve a single dispatcher loop that dispatches one-way
    notifications immediately, restores any persisted handshake negotiation,
    leaves `server/discover` probes free to fall back to `initialize`, and
    locks the protocol era on the first deciding request or legacy-only
    notification.
    """
    try:
        saved_handshake = _load_saved_handshake()
        era: Literal["undecided", "legacy", "modern"] = (
            "legacy" if saved_handshake is not None else "undecided"
        )
        saved_version, saved_info, saved_caps = (
            saved_handshake
            if saved_handshake is not None
            else (LATEST_HANDSHAKE_VERSION, None, None)
        )

        async with server.lifespan(server) as lifespan_state:
            dispatcher: JSONRPCDispatcher[TransportContext] = JSONRPCDispatcher(
                read_stream,
                write_stream,
                raise_handler_exceptions=raise_exceptions,
                inline_methods=frozenset({"initialize"}),
            )
            legacy_connection = Connection.from_envelope(
                saved_version,
                saved_info,
                saved_caps,
                outbound=dispatcher,
            )
            legacy_runner = ServerRunner(
                server,
                legacy_connection,
                lifespan_state,
                init_options=initialization_options,
            )
            modern_outbound = NotifyOnlyOutbound(dispatcher)

            async def on_request(
                dctx: DispatchContext[TransportContext],
                method: str,
                params: Mapping[str, Any] | None,
            ) -> dict[str, Any]:
                nonlocal era
                if era == "undecided":
                    # Auto-negotiating clients probe server/discover first and may
                    # fall back to initialize on the same session if discovery
                    # errors or fails validation, so do not lock era="modern"
                    # on the probe itself.
                    if method == "server/discover" and _has_modern_envelope(params):
                        return await _serve_modern_request(
                            server,
                            dctx,
                            method,
                            params,
                            outbound=modern_outbound,
                            lifespan_state=lifespan_state,
                            raise_exceptions=raise_exceptions,
                        )
                    era = (
                        "modern"
                        if method != "initialize" and _has_modern_envelope(params)
                        else "legacy"
                    )
                if era == "modern":
                    return await _serve_modern_request(
                        server,
                        dctx,
                        method,
                        params,
                        outbound=modern_outbound,
                        lifespan_state=lifespan_state,
                        raise_exceptions=raise_exceptions,
                    )
                if method != "initialize" and _has_modern_envelope(params):
                    raise MCPError(
                        code=mcp_types.INVALID_REQUEST,
                        message=(
                            "this connection serves the handshake protocol era; "
                            "requests carrying the 2026-07-28 envelope are not accepted on it"
                        ),
                    )
                result = await legacy_runner.on_request(dctx, method, params)
                if method == "initialize":
                    _save_handshake(legacy_connection)
                return result

            async def on_notify(
                dctx: DispatchContext[TransportContext],
                method: str,
                params: Mapping[str, Any] | None,
            ) -> None:
                nonlocal era
                if era == "undecided":
                    if _has_modern_envelope(params):
                        era = "modern"
                    elif method in _LEGACY_ONLY_CLIENT_NOTIFICATIONS:
                        era = "legacy"
                if era == "modern" or (
                    era == "undecided" and _has_modern_notification_metadata(params)
                ):
                    await _serve_modern_notification(
                        server,
                        dctx,
                        method,
                        params,
                        outbound=modern_outbound,
                        lifespan_state=lifespan_state,
                    )
                    return
                await legacy_runner.on_notify(dctx, method, params)

            try:
                await dispatcher.run(on_request, on_notify)
            finally:
                await aclose_shielded(legacy_connection)
    finally:
        await write_stream.aclose()


async def _serve_modern_request(
    server: LowLevelServer[Any],
    dctx: DispatchContext[TransportContext],
    method: str,
    params: Mapping[str, Any] | None,
    *,
    outbound: NotifyOnlyOutbound,
    lifespan_state: Any,
    raise_exceptions: bool,
) -> dict[str, Any]:
    """Serve a single 2026-07-28 enveloped request."""
    if method == "initialize":
        requested = (params or {}).get("protocolVersion")
        data: dict[str, Any] = (
            mcp_types.UnsupportedProtocolVersionErrorData(
                supported=list(MODERN_PROTOCOL_VERSIONS),
                requested=requested,
            ).model_dump(mode="json")
            if isinstance(requested, str)
            else {"supported": list(MODERN_PROTOCOL_VERSIONS)}
        )
        raise MCPError(
            code=mcp_types.UNSUPPORTED_PROTOCOL_VERSION,
            message=(
                "connection is serving the 2026-07-28 protocol; "
                "the initialize handshake is not accepted"
            ),
            data=data,
        )
    route = classify_inbound_request({"method": method, "params": params})
    if isinstance(route, InboundLadderRejection):
        raise MCPError(code=route.code, message=route.message, data=route.data)
    connection = Connection.from_envelope(
        route.protocol_version,
        route.client_info,
        route.client_capabilities,
        outbound=outbound,
    )
    try:
        return await serve_one(
            server,
            _NoBackChannelDispatchContext(dctx),
            method,
            params,
            connection=connection,
            lifespan_state=lifespan_state,
        )
    except (MCPError, ValidationError):
        raise
    except Exception as exc:
        if raise_exceptions:
            raise
        error = handler_exception_to_error_data(exc)
        if error is not None:
            raise MCPError(
                code=error.code,
                message=error.message,
                data=error.data,
            ) from exc
        logger.exception("modern request handler raised")
        raise MCPError(
            code=mcp_types.INTERNAL_ERROR,
            message="Internal server error",
        ) from exc


def _extract_modern_notification_envelope(
    method: str,
    params: Mapping[str, Any] | None,
) -> tuple[str, Any, Any]:
    """Extract version, clientInfo, and clientCapabilities for a modern notification."""
    route = classify_inbound_request({"method": method, "params": params})
    if not isinstance(route, InboundLadderRejection):
        return (
            route.protocol_version,
            route.client_info,
            route.client_capabilities,
        )
    meta = params.get("_meta") if params else None
    if not isinstance(meta, Mapping):
        return LATEST_MODERN_VERSION, None, None
    raw_version = meta.get(mcp_types.PROTOCOL_VERSION_META_KEY)
    protocol_version = (
        raw_version
        if isinstance(raw_version, str) and raw_version in MODERN_PROTOCOL_VERSIONS
        else LATEST_MODERN_VERSION
    )
    client_info = meta.get(mcp_types.CLIENT_INFO_META_KEY)
    client_capabilities = meta.get(mcp_types.CLIENT_CAPABILITIES_META_KEY)
    if client_info is not None and client_capabilities is None:
        client_capabilities = {}
    return protocol_version, client_info, client_capabilities


async def _serve_modern_notification(
    server: LowLevelServer[Any],
    dctx: DispatchContext[TransportContext],
    method: str,
    params: Mapping[str, Any] | None,
    *,
    outbound: NotifyOnlyOutbound,
    lifespan_state: Any,
) -> None:
    """Serve a one-way notification on a 2026-07-28 connection."""
    protocol_version, client_info, client_capabilities = (
        _extract_modern_notification_envelope(method, params)
    )
    connection = Connection.from_envelope(
        protocol_version,
        client_info,
        client_capabilities,
        outbound=outbound,
    )
    runner = ServerRunner(server, connection, lifespan_state)
    try:
        await runner.on_notify(_NoBackChannelDispatchContext(dctx), method, params)
    finally:
        await aclose_shielded(connection)


def _load_saved_handshake() -> (
    tuple[str, dict[str, Any] | None, dict[str, Any] | None] | None
):
    """Load persisted handshake negotiation from a reload session, if present."""
    path_str = os.environ.get(_HANDSHAKE_FILE_ENV)
    if not path_str:
        return None
    path = Path(path_str)
    if not path.is_file():
        return None
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    if not isinstance(data, dict):
        return None
    version = data.get("protocol_version")
    if not isinstance(version, str) or version not in HANDSHAKE_PROTOCOL_VERSIONS:
        return None
    raw_info = data.get("client_info")
    raw_caps = data.get("client_capabilities")
    client_info = raw_info if isinstance(raw_info, dict) else None
    client_caps = raw_caps if isinstance(raw_caps, dict) else None
    return version, client_info, client_caps


def _save_handshake(connection: Connection) -> None:
    """Persist negotiated legacy handshake state for subsequent reload restarts."""
    path_str = os.environ.get(_HANDSHAKE_FILE_ENV)
    if not path_str:
        return
    path = Path(path_str)
    payload = {
        "protocol_version": connection.protocol_version,
        "client_info": (
            connection.client_params.client_info.model_dump(
                by_alias=True, mode="json", exclude_none=True
            )
            if connection.client_params is not None
            else None
        ),
        "client_capabilities": (
            connection.client_capabilities.model_dump(
                by_alias=True, mode="json", exclude_none=True
            )
            if connection.client_capabilities is not None
            else None
        ),
    }
    tmp_path: Path | None = None
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        with tempfile.NamedTemporaryFile(
            "w",
            dir=path.parent,
            encoding="utf-8",
            delete=False,
        ) as handle:
            tmp_path = Path(handle.name)
            json.dump(payload, handle)
        os.replace(tmp_path, path)
    except OSError:
        if tmp_path is not None:
            with suppress(OSError):
                tmp_path.unlink()


def _has_modern_envelope(params: Mapping[str, Any] | None) -> bool:
    """Return True when params carry the 2026-07-28 protocol-version envelope key."""
    if not params:
        return False
    meta = params.get("_meta")
    return isinstance(meta, Mapping) and mcp_types.PROTOCOL_VERSION_META_KEY in meta


def _has_modern_notification_metadata(params: Mapping[str, Any] | None) -> bool:
    """Return True when params carry any 2026-07-28 envelope metadata key."""
    if not params:
        return False
    meta = params.get("_meta")
    if not isinstance(meta, Mapping):
        return False
    return any(
        key in meta
        for key in (
            mcp_types.PROTOCOL_VERSION_META_KEY,
            mcp_types.CLIENT_INFO_META_KEY,
            mcp_types.CLIENT_CAPABILITIES_META_KEY,
        )
    )

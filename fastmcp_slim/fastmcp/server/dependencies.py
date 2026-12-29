"""Dependency injection for FastMCP.

DI features (Depends, CurrentContext, CurrentFastMCP) work without pydocket
using the uncalled-for DI engine. The docket-specific dependencies
(``CurrentDocket``, ``CurrentWorker``) and background task execution live in the
``fastmcp-tasks`` package.
"""

from __future__ import annotations

import copy
import importlib.metadata
import inspect
import sys
import weakref
from collections.abc import AsyncGenerator, Awaitable, Callable, Generator, Mapping
from contextlib import AsyncExitStack, asynccontextmanager, contextmanager
from contextvars import ContextVar
from dataclasses import dataclass
from functools import lru_cache, partial, update_wrapper
from types import TracebackType
from typing import (
    TYPE_CHECKING,
    Annotated,
    Any,
    Literal,
    Protocol,
    cast,
    get_args,
    get_origin,
    get_type_hints,
    runtime_checkable,
)

from mcp.server.auth.middleware.auth_context import (
    get_access_token as _sdk_get_access_token,
)
from mcp.server.auth.middleware.bearer_auth import AuthenticatedUser
from mcp.server.auth.provider import (
    AccessToken as _SDKAccessToken,
)
from mcp.server.context import ServerRequestContext
from mcp.server.session import ServerSession
from packaging.version import Version
from starlette.requests import Request
from uncalled_for import (
    CycleError,
    Dependency,
    Provider,
    frame_scope,
    get_call_argument_parameters,
    get_dependency_parameters,
    get_signature,
)
from uncalled_for.annotations import _metadata
from uncalled_for.functional import _FunctionalDependency
from uncalled_for.resolution import _Depends

from fastmcp.exceptions import FastMCPError
from fastmcp.server.auth import AccessToken
from fastmcp.server.http import _current_http_request
from fastmcp.utilities.async_utils import (
    call_sync_fn_in_threadpool,
    is_coroutine_function,
)
from fastmcp.utilities.logging import get_logger
from fastmcp.utilities.tasks import TASKS_EXTENSION_ID, TaskMode
from fastmcp.utilities.types import (
    find_kwarg_by_type,
    get_function_type_hints,
    is_class_member_of_type,
)

if TYPE_CHECKING:
    from fastmcp.server.context import Context
    from fastmcp.server.server import FastMCP
    from fastmcp.server.sessions import Session

logger = get_logger(__name__)


@dataclass
class FastMCPRequestContext:
    """FastMCP-owned wrapper around the SDK's per-request context.

    The SDK v2 runner hands each handler a fresh ``ServerRequestContext`` as an
    argument rather than exposing it through a ContextVar. FastMCP owns this
    ContextVar (``fastmcp_request_ctx``) and each request adapter binds a
    ``FastMCPRequestContext`` at the top of the handler (and the initialize
    middleware binds it too).

    A wrapper rather than the raw context because the SDK's
    ``ServerRequestContext.meta`` is a bare ``RequestParamsMeta`` TypedDict that
    only carries ``progress_token`` — it does not carry ``_meta.fastmcp`` or the
    distributed-trace parent. Those live in the raw params dict under ``_meta``,
    which this wrapper lifts once so downstream consumers have a stable surface.
    """

    session: ServerSession
    request_id: str | None
    meta: dict[str, Any] | None
    """The raw ``_meta`` block lifted from the request params, if any."""
    request: Request | None
    protocol_version: str
    close_sse_stream: Any | None
    lifespan_context: Any
    _srctx: ServerRequestContext
    """Escape hatch to the underlying SDK request context."""


fastmcp_request_ctx: ContextVar[FastMCPRequestContext | None] = ContextVar(
    "fastmcp_request_ctx", default=None
)


def _lift_meta(ctx: ServerRequestContext) -> dict[str, Any] | None:
    """Lift the raw ``_meta`` block from the request params.

    ``ctx.params`` is the raw params mapping (or None); its ``_meta`` key holds
    the full metadata block (``fastmcp.version``, traceparent, progressToken,
    ...). ``ctx.meta`` (a TypedDict) only carries ``progress_token``, so version
    and trace extraction must read from here.
    """
    if ctx.params and isinstance(ctx.params, Mapping):
        meta = ctx.params.get("_meta")
        if isinstance(meta, Mapping):
            return dict(meta)
    return None


@contextmanager
def bind_request_context(
    ctx: ServerRequestContext,
) -> Generator[FastMCPRequestContext, None, None]:
    """Bind a ``FastMCPRequestContext`` for the duration of a handler.

    Constructs the wrapper from the SDK's per-request context and sets/resets
    the ``fastmcp_request_ctx`` ContextVar. Every request adapter and the
    initialize middleware enters this so ``Context`` and dependency helpers can
    read the active request from the ContextVar.
    """
    wrapper = FastMCPRequestContext(
        session=ctx.session,
        request_id=str(ctx.request_id) if ctx.request_id is not None else None,
        meta=_lift_meta(ctx),
        request=ctx.request,
        protocol_version=ctx.protocol_version,
        close_sse_stream=ctx.close_sse_stream,
        lifespan_context=ctx.lifespan_context,
        _srctx=ctx,
    )
    token = fastmcp_request_ctx.set(wrapper)
    try:
        yield wrapper
    finally:
        fastmcp_request_ctx.reset(token)


def extract_version_spec(meta: dict[str, Any] | None) -> str | None:
    """Extract the FastMCP component version from a lifted ``_meta`` block."""
    if not meta:
        return None
    fastmcp_meta = meta.get("fastmcp")
    if isinstance(fastmcp_meta, Mapping):
        version = fastmcp_meta.get("version")
        if isinstance(version, str):
            return version
    return None


__all__ = [
    "AccessToken",
    "CurrentAccessToken",
    "CurrentContext",
    "CurrentFastMCP",
    "CurrentHeaders",
    "CurrentRequest",
    "FastMCPRequestContext",
    "Progress",
    "TokenClaim",
    "bind_request_context",
    "extract_version_spec",
    "fastmcp_request_ctx",
    "get_access_token",
    "get_context",
    "get_http_headers",
    "get_http_request",
    "get_server",
    "get_session",
    "is_docket_available",
    "resolve_dependencies",
    "transform_context_annotations",
    "without_injected_parameters",
]


_current_server: ContextVar[weakref.ref[FastMCP] | None] = ContextVar(
    "server", default=None
)


#: Hook installed by the tasks extension (``fastmcp-tasks``) so a ``ctx: Context``
#: parameter resolves inside a background-task worker, where there is no
#: foreground request context. Core ships no task engine; the extension
#: registers a factory here that builds and enters a worker ``Context`` (reading
#: the task snapshot restored by the worker). ``_CurrentContext`` falls back to
#: it when no foreground context is active. ``None`` means no tasks extension,
#: so worker context injection is unavailable and the usual "no active context"
#: error applies.
_background_context_factory: Callable[[], Awaitable[Context | None]] | None = None


def set_background_context_factory(
    factory: Callable[[], Awaitable[Context | None]] | None,
) -> None:
    """Install (or clear) the background-task ``Context`` factory.

    The factory returns an already-entered ``Context`` (so ``_current_context``
    is set for cleanup) when called inside a worker, or ``None`` when there is
    no task context. Passing ``None`` restores core's no-worker-fallback
    behavior.
    """
    global _background_context_factory
    _background_context_factory = factory


#: Hook installed by the tasks extension so ``get_server()`` (and thus
#: ``CurrentFastMCP()``) resolves to the server a mounted task's tool lives on
#: rather than the root that started the worker (#3571). Returns that server
#: inside a worker, or ``None`` outside one. Core has no task engine, so this is
#: ``None`` unless the extension is active.
_worker_server_resolver: Callable[[], FastMCP | None] | None = None


def set_worker_server_resolver(
    resolver: Callable[[], FastMCP | None] | None,
) -> None:
    """Install (or clear) the worker-server resolver used by ``get_server()``."""
    global _worker_server_resolver
    _worker_server_resolver = resolver


#: Headers a background task carries from its originating request. A worker has
#: no live HTTP request — especially a Redis-backed worker in a separate process
#: — so ``get_http_request()`` correctly raises there. The tasks extension sets
#: this from the task snapshot so ``get_http_headers()`` still returns the
#: submitting request's headers without fabricating a fake ``Request`` (which
#: would make ``get_http_request()``/``CurrentRequest()`` wrongly succeed).
_background_task_headers: ContextVar[dict[str, str] | None] = ContextVar(
    "fastmcp_background_task_headers", default=None
)


#: The originating request's stable session id, carried into a background task.
#: A worker has no live session, so ``Context.session_id`` (and the session-scoped
#: ``get_state``/``set_state`` built on it) would otherwise raise. The tasks
#: extension sets this from the task snapshot so session-scoped state keyed by the
#: submitting client survives into the worker.
_background_task_session_id: ContextVar[str | None] = ContextVar(
    "fastmcp_background_task_session_id", default=None
)

#: The storage key behind that session id, when it differs (``Context._session_key``).
_background_task_session_key: ContextVar[str | None] = ContextVar(
    "fastmcp_background_task_session_key", default=None
)


class _ClientToolCall:
    """One ``tools/call`` a client sent, until its first dispatch claims it."""

    claimed: bool = False


#: The wire ``tools/call`` being served. Per-request client settings, such as
#: the tasks opt-in, describe the tool the client named; the first dispatch of
#: that request claims them. Calls a tool body makes in turn, and reads of
#: resources or prompts, find nothing to claim.
_client_tool_call: ContextVar[_ClientToolCall | None] = ContextVar(
    "fastmcp_client_tool_call", default=None
)


@contextmanager
def _serving_client_tool_call() -> Generator[None, None, None]:
    token = _client_tool_call.set(_ClientToolCall())
    try:
        yield
    finally:
        _client_tool_call.reset(token)


def _claim_client_tool_call() -> bool:
    """True once per client ``tools/call``: for the dispatch the client addressed."""
    call = _client_tool_call.get()
    if call is None or call.claimed:
        return False
    call.claimed = True
    return True


#: Whether the ``call_tool`` dispatch in progress is the client's own call. Each
#: dispatch sets it on entry, before middleware runs, so a tool that middleware
#: or a tool body calls sets its own (False) value without disturbing this one.
_client_dispatch: ContextVar[bool] = ContextVar(
    "fastmcp_client_dispatch", default=False
)


@contextmanager
def _dispatching_tool_call() -> Generator[None, None, None]:
    token = _client_dispatch.set(_claim_client_tool_call())
    try:
        yield
    finally:
        _client_dispatch.reset(token)


def _is_client_tool_call() -> bool:
    """Whether the tool being dispatched is the one the client's ``tools/call`` named."""
    return _client_dispatch.get()


def _task_dispatch(
    mode: TaskMode, context: Context
) -> Literal["inline", "submit", "nested_required", "missing_capability"]:
    """Decide whether a tool call can return an inline result, including a cached one."""
    if mode == "forbidden":
        return "inline"
    # A client's opt-in covers only the tool it named, never nested calls.
    if not _is_client_tool_call():
        return "nested_required" if mode == "required" else "inline"
    # Legacy connections cannot negotiate extensions, even with an opt-in in _meta.
    if (
        context._is_modern_protocol()
        and context.client_extension_settings(TASKS_EXTENSION_ID) is not None
    ):
        return "submit"
    return "missing_capability" if mode == "required" else "inline"


# --- Docket availability check ---

_DOCKET_AVAILABLE: bool | None = None


_MIN_DOCKET_VERSION = Version("0.19.0")


def is_docket_available() -> bool:
    """Check if a compatible pydocket (>= 0.19.0) is installed and importable.

    Three things have to be true for fastmcp's task features to work:
      1. pydocket distribution metadata is discoverable
      2. its version is at least ``_MIN_DOCKET_VERSION`` (older versions are
         missing symbols like ``docket.dependencies.current_execution``,
         which fastmcp imports on the request hot path)
      3. the package actually imports — guards against broken/partial
         installs where metadata exists but ``import docket`` blows up

    Any of those failing means we treat docket as unavailable and fall back
    to the no-tasks code paths instead of crashing deep inside a request.
    """
    global _DOCKET_AVAILABLE
    if _DOCKET_AVAILABLE is None:
        try:
            installed = Version(importlib.metadata.version("pydocket"))
            if installed < _MIN_DOCKET_VERSION:
                _DOCKET_AVAILABLE = False
            else:
                import docket  # noqa: F401

                _DOCKET_AVAILABLE = True
        except (importlib.metadata.PackageNotFoundError, ImportError):
            _DOCKET_AVAILABLE = False
    return _DOCKET_AVAILABLE


# --- Context utilities ---


def _resolve_partial_annotations(
    fn: partial[Any], sig: inspect.Signature
) -> Callable[..., Any]:
    """Resolve a partial's annotations where its function was defined."""
    try:
        annotations = getattr(fn.func, "__annotations__", {})
        if not any(isinstance(hint, str) for hint in annotations.values()):
            return fn
        hints = get_function_type_hints(fn.func)
    except (NameError, TypeError):
        return fn

    # Pydantic reads a partial's annotations from fn.func, but evaluates
    # strings in the adapter's namespace. Give it a function with the
    # resolved types and only the parameters the partial still exposes.
    if is_coroutine_function(fn):

        async def call(*args: Any, **kwargs: Any) -> Any:
            return await fn(*args, **kwargs)
    else:

        def call(*args: Any, **kwargs: Any) -> Any:
            return fn(*args, **kwargs)

    update_wrapper(call, fn)
    call.__annotations__ = {
        k: v for k, v in hints.items() if k in sig.parameters or k == "return"
    }
    call.__signature__ = sig.replace(  # ty: ignore[invalid-assignment]
        parameters=[
            p.replace(annotation=hints.get(p.name, p.annotation))
            for p in sig.parameters.values()
        ],
        return_annotation=hints.get("return", sig.return_annotation),
    )
    return call


def transform_context_annotations(fn: Callable[..., Any]) -> Callable[..., Any]:
    """Transform injected-by-type params into Dependency-defaulted params.

    Transforms ALL params typed as Context (into ``= CurrentContext()``) and as
    UserSession (into ``= CurrentSession()``) to use Docket's DI system, unless
    they already have a Dependency-based default.

    This unifies the legacy type annotation DI with Docket's Depends() system,
    allowing both patterns to work through a single resolution path.

    Note: Only POSITIONAL_OR_KEYWORD parameters are reordered (params with defaults
    after those without). KEYWORD_ONLY parameters keep their position since Python
    allows them to have defaults in any order.

    Args:
        fn: Function to transform

    Returns:
        Function with the transformed signature and resolved partial annotations.
    """
    from fastmcp.server.context import Context
    from fastmcp.server.sessions import UserSession

    # Get the function's signature
    try:
        sig = inspect.signature(fn)
    except (ValueError, TypeError):
        return fn

    if isinstance(fn, partial):
        fn = _resolve_partial_annotations(fn, sig)
        sig = inspect.signature(fn)

    # Get type hints for accurate type checking
    try:
        type_hints = get_type_hints(fn, include_extras=True)
    except Exception:
        type_hints = getattr(fn, "__annotations__", {})

    # A parameter that already names its dependency, as a default or as
    # `Annotated` provider metadata, keeps it.
    try:
        declared = set(get_dependency_parameters(fn))
    except TypeError:
        declared = set()

    # First pass: identify which params need transformation
    params_to_transform: set[str] = set()
    optional_context_params: set[str] = set()
    session_params: set[str] = set()
    optional_session_params: set[str] = set()
    for name, param in sig.parameters.items():
        annotation = type_hints.get(name, param.annotation)
        if name in declared or isinstance(param.default, Dependency):
            continue
        if is_class_member_of_type(annotation, Context):
            params_to_transform.add(name)
            if param.default is None:
                optional_context_params.add(name)
        elif is_class_member_of_type(annotation, UserSession):
            # `session: UserSession` rides the same DI path as `ctx: Context`:
            # injected per authenticated principal, excluded from the schema. A
            # bare `session: Session` is NOT injected — only the `UserSession`
            # marker keys the per-user injection.
            params_to_transform.add(name)
            # A `UserSession | None = None` param opts into the unauthenticated
            # case: inject `None` instead of raising, mirroring optional Context.
            if param.default is None:
                optional_session_params.add(name)
            else:
                session_params.add(name)

    if not params_to_transform:
        return fn

    # Second pass: build new param list preserving parameter kind structure
    # Python signature structure: [POSITIONAL_ONLY] / [POSITIONAL_OR_KEYWORD] *args [KEYWORD_ONLY] **kwargs
    # Within POSITIONAL_ONLY and POSITIONAL_OR_KEYWORD: params without defaults must come first
    # KEYWORD_ONLY params can have defaults in any order
    P = inspect.Parameter

    # Group params by section, preserving order within each
    positional_only_no_default: list[P] = []
    positional_only_with_default: list[P] = []
    positional_or_keyword_no_default: list[P] = []
    positional_or_keyword_with_default: list[P] = []
    var_positional: list[P] = []  # *args (at most one)
    keyword_only: list[P] = []  # After * or *args, order preserved
    var_keyword: list[P] = []  # **kwargs (at most one)

    for name, param in sig.parameters.items():
        # Transform injected-by-type params by adding a Dependency default
        if name in params_to_transform:
            # We use CurrentContext() instead of Depends(get_context) because
            # get_context() returns the Context which is an AsyncContextManager,
            # and the DI system would try to enter it again (it's already entered)
            if name in session_params:
                from fastmcp.server.sessions import CurrentSession

                param = param.replace(default=CurrentSession())
            elif name in optional_session_params:
                from fastmcp.server.sessions import OptionalCurrentSession

                param = param.replace(default=OptionalCurrentSession())
            elif name in optional_context_params:
                param = param.replace(default=OptionalCurrentContext())
            else:
                param = param.replace(default=CurrentContext())

        # Sort into buckets based on parameter kind
        if param.kind == P.POSITIONAL_ONLY:
            if param.default is P.empty:
                positional_only_no_default.append(param)
            else:
                positional_only_with_default.append(param)
        elif param.kind == P.POSITIONAL_OR_KEYWORD:
            if param.default is P.empty:
                positional_or_keyword_no_default.append(param)
            else:
                positional_or_keyword_with_default.append(param)
        elif param.kind == P.VAR_POSITIONAL:
            var_positional.append(param)
        elif param.kind == P.KEYWORD_ONLY:
            keyword_only.append(param)
        elif param.kind == P.VAR_KEYWORD:
            var_keyword.append(param)

    # Reconstruct parameter list maintaining Python's required structure
    new_params: list[P] = (
        positional_only_no_default
        + positional_only_with_default
        + positional_or_keyword_no_default
        + positional_or_keyword_with_default
        + var_positional
        + keyword_only
        + var_keyword
    )

    # Update function's signature in place
    # Handle methods by setting signature on the underlying function
    # For bound methods, we need to preserve the 'self' parameter because
    # inspect.signature(bound_method) automatically removes the first param
    if inspect.ismethod(fn):
        # Get the original __func__ signature which includes 'self'
        func_sig = inspect.signature(fn.__func__)
        # Insert 'self' at the beginning of our new params
        self_param = next(iter(func_sig.parameters.values()))  # Should be 'self'
        new_sig = func_sig.replace(parameters=[self_param, *new_params])
        fn.__func__.__signature__ = new_sig  # type: ignore[union-attr]  # ty:ignore[missing-attribute]
    else:
        new_sig = sig.replace(parameters=new_params)
        fn.__signature__ = new_sig  # type: ignore[attr-defined]  # ty:ignore[invalid-assignment]

    # Clear caches that may have cached the old signature
    # This ensures get_dependency_parameters and without_injected_parameters
    # see the transformed signature
    _clear_signature_caches(fn)

    return fn


def _clear_signature_caches(fn: Callable[..., Any]) -> None:
    """Clear signature-related caches for a function.

    Called after modifying a function's signature to ensure downstream
    code sees the updated signature.
    """
    from uncalled_for.introspection import _parameter_cache, _signature_cache

    _signature_cache.pop(fn, None)
    _parameter_cache.pop(fn, None)

    if inspect.ismethod(fn):
        _signature_cache.pop(fn.__func__, None)
        _parameter_cache.pop(fn.__func__, None)


def get_context() -> Context:
    """Get the current FastMCP Context instance directly."""
    from fastmcp.server.context import _current_context

    context = _current_context.get()
    if context is None:
        raise RuntimeError("No active context found.")
    return context


def get_server() -> FastMCP:
    """Get the current FastMCP server instance directly.

    In a background-task worker the tasks extension's resolver is consulted
    first, so a mounted-child task resolves to the child server rather than the
    root that started the worker (#3571).

    Returns:
        The active FastMCP server

    Raises:
        RuntimeError: If no server in context
    """
    resolver = _worker_server_resolver
    if resolver is not None:
        worker_server = resolver()
        if worker_server is not None:
            return worker_server

    server_ref = _current_server.get()
    if server_ref is None:
        raise RuntimeError("No FastMCP server instance in context")
    server = server_ref()
    if server is None:
        raise RuntimeError("FastMCP server instance is no longer available")
    return server


async def get_session(session_id: str) -> Session:
    """Resolve and validate a `Session` for an explicit `session_id`.

    Pair with a `session_id: SessionId` tool argument (the agent obtains an id
    from `create_session` and passes it back). For a single per-user bucket with
    nothing for the agent to pass, inject `session: UserSession` instead.

    State is keyed by `(principal, session_id)`: the authenticated principal is
    the isolation wall and `session_id` organizes sessions within it. The id must
    have been minted by `create_session` under the current principal; an id that
    was never created, or created under a different principal, raises
    `InvalidSession` rather than resolving to a fresh empty bucket (the specific
    reason is logged at debug level, never returned to the caller).

    Like `get_server()`, this resolves through the task-aware server, so it needs
    no foreground context — it works from a `task=True` tool's Docket worker as
    well as a normal request.
    """
    from fastmcp.server.sessions import InvalidSession, Session, current_principal

    session = Session(
        store=get_server()._state_store,
        principal=current_principal(),
        session_id=session_id,
        public_id=session_id,
    )
    if not await session._exists():
        logger.debug(
            "Rejected session id %r: no record for the current principal.",
            session_id,
        )
        raise InvalidSession
    return session


def get_http_request() -> Request:
    """Get the current HTTP request.

    Tries MCP SDK's request_ctx first, then falls back to FastMCP's HTTP context.
    """
    # Try FastMCP's request context first (set during normal MCP request handling)
    request = None
    fastmcp_ctx = fastmcp_request_ctx.get()
    if fastmcp_ctx is not None:
        request = fastmcp_ctx.request

    # Fallback to FastMCP's HTTP context variable
    # This is needed during `on_initialize` middleware where request_ctx isn't set yet
    if request is None:
        request = _current_http_request.get()

    if request is None:
        raise RuntimeError("No active HTTP request found.")
    return request


def get_http_headers(
    include_all: bool = False,
    include: set[str] | None = None,
) -> dict[str, str]:
    """Extract headers from the current HTTP request if available.

    Never raises an exception, even if there is no active HTTP request (in which case
    an empty dict is returned).

    By default, strips problematic headers like `content-length`, and credential
    headers like `authorization` and `cookie`, that cause issues if forwarded to
    downstream services. If `include_all` is True, all headers are returned.

    The `include` parameter allows specific headers to be included even if they would
    normally be excluded. This is useful for proxy transports that need to forward
    authorization headers to upstream MCP servers.
    """
    if include_all:
        exclude_headers: set[str] = set()
    else:
        exclude_headers = {
            "host",
            "content-length",
            "content-type",
            "connection",
            "transfer-encoding",
            "upgrade",
            "te",
            "keep-alive",
            "expect",
            "accept",
            "authorization",
            "cookie",
            # Proxy-related headers
            "proxy-authenticate",
            "proxy-authorization",
            "proxy-connection",
            # MCP-related headers
            "mcp-session-id",
        }
        if include:
            exclude_headers -= {h.lower() for h in include}
        # Sanity check: all entries must already be lowercase
        if not all(h.lower() == h for h in exclude_headers):
            raise ValueError("Excluded headers must be lowercase")
    headers: dict[str, str] = {}

    try:
        source: Any = get_http_request().headers.items()
    except RuntimeError:
        # No live request: inside a background-task worker, fall back to the
        # headers the task carried from its originating request (set by the
        # tasks extension from the snapshot). Empty elsewhere.
        task_headers = _background_task_headers.get()
        if task_headers is None:
            return {}
        source = task_headers.items()

    for name, value in source:
        lower_name = name.lower()
        if lower_name not in exclude_headers:
            headers[lower_name] = str(value)
    return headers


def get_access_token() -> AccessToken | None:
    """Get the FastMCP access token from the current context.

    This function first tries to get the token from the current HTTP request's scope,
    which is more reliable for long-lived connections where the SDK's auth_context_var
    may become stale after token refresh. Falls back to the SDK's context var if no
    request is available.

    Returns:
        The access token if an authenticated user is available, None otherwise.
    """
    access_token: _SDKAccessToken | None = None

    # First, try to get from current HTTP request's scope (issue #1863)
    # This is more reliable than auth_context_var for Streamable HTTP sessions
    # where tokens may be refreshed between MCP messages
    try:
        request = get_http_request()
        user = request.scope.get("user")
        if isinstance(user, AuthenticatedUser):
            access_token = user.access_token
    except RuntimeError:
        # No HTTP request available, fall back to context var
        pass

    # Fall back to SDK's context var if we didn't get a token from the request
    if access_token is None:
        access_token = _sdk_get_access_token()

    if access_token is None or isinstance(access_token, AccessToken):
        return access_token

    # If the object is not a FastMCP AccessToken, convert it to one if the
    # fields are compatible (e.g. `claims` is not present in the SDK's AccessToken).
    # This is a workaround for the case where the SDK or auth provider returns a different type
    # If it fails, it will raise a TypeError
    try:
        access_token_as_dict = access_token.model_dump()
        return AccessToken(
            token=access_token_as_dict["token"],
            client_id=access_token_as_dict["client_id"],
            scopes=access_token_as_dict["scopes"],
            # Optional fields
            expires_at=access_token_as_dict.get("expires_at"),
            resource=access_token_as_dict.get("resource"),
            subject=access_token_as_dict.get("subject"),
            claims=access_token_as_dict.get("claims") or {},
        )
    except Exception as e:
        raise TypeError(
            f"Expected fastmcp.server.auth.auth.AccessToken, got {type(access_token).__name__}. "
            "Ensure the SDK is using the correct AccessToken type."
        ) from e


# --- Schema generation helper ---


def _reject_fastapi_depends(fn: Callable[..., Any]) -> None:
    """Raise if FastAPI's `Depends(function)` is all that provides a parameter.

    FastMCP doesn't run FastAPI's dependencies, so the parameter would be an
    ordinary argument for the client to fill in, even when it holds the current
    user.

    `Annotated[Filters, Depends()]` is different: FastAPI builds `Filters` from
    the request, so the client is meant to supply it. That is allowed unless a
    field of `Filters` is itself provided by a dependency.
    """
    # A function can only carry FastAPI's marker if FastAPI is imported.
    fastapi_params = sys.modules.get("fastapi.params")
    if fastapi_params is None:
        return

    try:
        hints = get_function_type_hints(fn.__init__ if inspect.isclass(fn) else fn)
    except Exception:
        hints = {}

    fn_name = getattr(fn, "__name__", repr(fn))
    dependencies = get_dependency_parameters(fn)

    for name, param in get_signature(fn).parameters.items():
        if name in dependencies:
            _reject_fastapi_depends_in_factory(
                dependencies[name], fn_name, fastapi_params.Depends
            )
            continue

        annotation = hints.get(name, param.annotation)
        annotated_type = (
            get_args(annotation)[0]
            if get_origin(annotation) is Annotated
            else annotation
        )
        provided_by = [
            marker.dependency or annotated_type
            for marker in (param.default, *_metadata(annotation))
            if isinstance(marker, fastapi_params.Depends)
        ]
        if not provided_by:
            continue

        if inspect.isclass(annotated_type) and all(
            provider is annotated_type for provider in provided_by
        ):
            _reject_fastapi_depends(annotated_type)
        else:
            raise TypeError(
                f"Parameter {name!r} of {fn_name}() uses FastAPI's Depends(), "
                "which FastMCP does not run. Use Depends() from "
                "fastmcp.dependencies, or put both in the parameter's Annotated "
                "type if FastAPI also calls this function. If the client should "
                "supply the value, remove FastAPI's Depends()."
            )


def _reject_fastapi_depends_in_factory(
    dependency: Dependency[Any], dependency_of: str, marker_type: type
) -> None:
    """Raise if a dependency's function would receive FastAPI's marker as a value.

    FastMCP calls the function with its defaults, so `token=fastapi.Depends(check)`
    would pass the marker object as `token` and never run `check`. A marker in the
    annotation is allowed: the function then gets its real default, or whatever a
    decorator supplies.
    """
    if not isinstance(dependency, _FunctionalDependency):
        return

    # Shared() only has bindings as of uncalled-for 0.7.
    bindings: dict[str, Any] = getattr(dependency, "bindings", {})
    for binding in bindings.values():
        if isinstance(binding, Dependency):
            _reject_fastapi_depends_in_factory(binding, dependency_of, marker_type)

    factory = dependency.factory
    factory_name = getattr(factory, "__name__", repr(factory))
    dependencies = get_dependency_parameters(factory)

    for name, param in get_signature(factory).parameters.items():
        if name in bindings:
            continue
        if name in dependencies:
            _reject_fastapi_depends_in_factory(
                dependencies[name], factory_name, marker_type
            )
        elif isinstance(param.default, marker_type):
            raise TypeError(
                f"Parameter {name!r} of {factory_name}(), a dependency of "
                f"{dependency_of}(), uses FastAPI's Depends() as its default, "
                "which FastMCP does not run. Use Depends() from "
                "fastmcp.dependencies, or put both in the parameter's Annotated "
                "type if FastAPI also calls this function."
            )


@lru_cache(maxsize=5000)
def without_injected_parameters(
    fn: Callable[..., Any], *, run_in_thread: bool = True
) -> Callable[..., Any]:
    """Create a wrapper function without injected parameters.

    Returns a wrapper that excludes Context, UserSession, and Docket dependency
    parameters, making it safe to use with Pydantic TypeAdapter for schema
    generation and validation. The wrapper internally handles all dependency resolution and
    Context injection when called.

    Handles:
    - Legacy Context injection (always works)
    - Depends() injection (always works - uses docket or vendored DI engine)

    Args:
        fn: Original function with Context and/or dependencies
        run_in_thread: For sync ``fn``, whether to dispatch the call to a worker
            thread after resolving dependencies. Defaults to True. Set to False
            to call ``fn`` inline on the event loop thread — required for
            thread-affinity libraries (e.g. Windows COM). Ignored for async fns.

    Returns:
        Async wrapper function without injected parameters

    Raises:
        TypeError: If FastAPI's `Depends(function)` is all that provides a parameter
    """
    from fastmcp.server.context import Context
    from fastmcp.server.sessions import UserSession

    _reject_fastapi_depends(fn)

    # Identify parameters to exclude
    context_kwarg = find_kwarg_by_type(fn, Context)
    session_kwarg = find_kwarg_by_type(fn, UserSession)
    dependency_params = get_dependency_parameters(fn)

    exclude = set()
    if context_kwarg:
        exclude.add(context_kwarg)
    if session_kwarg:
        exclude.add(session_kwarg)
    if dependency_params:
        exclude.update(dependency_params.keys())

    if not exclude:
        return fn

    # A dependency's CallArgument can own an argument the function doesn't
    # declare. It joins the public signature; its value reaches only the
    # dependency, never fn.
    referenced = get_call_argument_parameters(fn)
    referenced_names = {param.name for param in referenced}

    # Build new signature with only user parameters
    sig = inspect.signature(fn)
    user_params = [
        param for name, param in sig.parameters.items() if name not in exclude
    ]
    variadic = [p for p in user_params if p.kind is inspect.Parameter.VAR_KEYWORD]
    user_params = [
        p for p in user_params if p.kind is not inspect.Parameter.VAR_KEYWORD
    ]
    new_sig = inspect.Signature([*user_params, *referenced, *variadic])

    # Create async wrapper that handles dependency resolution
    fn_is_async = is_coroutine_function(fn)

    async def wrapper(**user_kwargs: Any) -> Any:
        async with resolve_dependencies(fn, user_kwargs) as resolved_kwargs:
            if referenced_names:
                resolved_kwargs = {
                    name: value
                    for name, value in resolved_kwargs.items()
                    if name not in referenced_names
                }
            if fn_is_async:
                result = await fn(**resolved_kwargs)
            elif run_in_thread:
                # Run sync functions in threadpool to avoid blocking the event loop
                result = await call_sync_fn_in_threadpool(fn, **resolved_kwargs)
                # Handle sync wrappers that return awaitables (e.g., partial(async_fn))
                if inspect.isawaitable(result):
                    result = await result
            else:
                # Call inline on the event loop thread (thread affinity opt-in).
                result = fn(**resolved_kwargs)
                if inspect.isawaitable(result):
                    result = await result
            # Consume generators before dependencies are torn down so
            # generator bodies still see open context-manager dependencies.
            if inspect.isasyncgen(result):
                return [item async for item in result]
            if inspect.isgenerator(result):
                return list(result)
            return result

    # Resolve string annotations (from `from __future__ import annotations`) using
    # the original function's module context. The wrapper's __globals__ points to
    # this module (dependencies.py) and is read-only, so some Pydantic versions
    # can't resolve names like Annotated or Literal from string annotations.
    try:
        resolved_hints = get_function_type_hints(fn)
    except Exception:
        resolved_hints = getattr(fn, "__annotations__", {})

    wrapper.__signature__ = new_sig  # type: ignore[attr-defined]  # ty:ignore[missing-attribute]
    wrapper.__annotations__ = {
        k: v for k, v in resolved_hints.items() if k not in exclude and k != "return"
    } | {param.name: param.annotation for param in referenced}
    wrapper.__name__ = getattr(fn, "__name__", "wrapper")
    wrapper.__doc__ = getattr(fn, "__doc__", None)
    wrapper.__module__ = fn.__module__
    wrapper.__qualname__ = getattr(fn, "__qualname__", wrapper.__qualname__)

    return wrapper


def _resolve_foreground_docket_retry(dependency: Any) -> Any | None:
    """Resolve a Docket Retry dependency when a tool runs in the foreground.

    In a Docket worker, ``Retry.__aenter__`` reads ``current_execution`` to copy
    itself with the active attempt number. Foreground calls have no Docket
    execution context, so return a shallow copy with ``attempt = 1`` to match
    ``Retry.__aenter__``'s per-call copy semantics.
    """
    docket_deps = sys.modules.get("docket.dependencies")
    if docket_deps is None:
        return None
    retry_cls = getattr(docket_deps, "Retry", None)
    current_execution = getattr(docket_deps, "current_execution", None)
    if (
        retry_cls is None
        or current_execution is None
        or not isinstance(dependency, retry_cls)
        or current_execution.get(None) is not None
    ):
        return None
    retry_copy = copy.copy(dependency)
    retry_copy.attempt = 1
    return retry_copy


# --- Dependency resolution ---


@asynccontextmanager
async def _resolve_fastmcp_dependencies(
    fn: Callable[..., Any], arguments: dict[str, Any]
) -> AsyncGenerator[dict[str, Any], None]:
    """Resolve uncalled-for dependencies for a FastMCP function.

    Sets up the context that uncalled-for's Depends() needs:
    - A cache for resolved dependencies
    - An AsyncExitStack for managing context manager lifetimes
    - A resolution frame, so CallArgument() can read the call's arguments

    The Docket instance (for CurrentDocket dependency) is managed separately
    by the server's lifespan and made available via ContextVar.

    Note: This does NOT set up Docket's Execution context. If user code needs
    Docket-specific dependencies like TaskArgument(), TaskKey(), etc., those
    will fail with clear errors about missing context.

    Args:
        fn: The function to resolve dependencies for
        arguments: The arguments passed to the function

    Yields:
        Dictionary of resolved dependencies merged with provided arguments
    """
    dependency_params = get_dependency_parameters(fn)

    if not dependency_params:
        yield arguments
        return

    # Initialize dependency cache and exit stack
    cache_token = _Depends.cache.set({})
    try:
        async with AsyncExitStack() as stack:
            stack_token = _Depends.stack.set(stack)
            try:
                # The frame memoizes each parameter per call, so a
                # CallArgument() that references a sibling dependency gets
                # the same value the function receives for it.
                with frame_scope(fn, arguments) as frame:
                    resolved: dict[str, Any] = {}

                    for parameter, dependency in dependency_params.items():
                        # Resolve the dependency. The frame returns an
                        # explicitly provided argument as-is.
                        try:
                            resolved[parameter] = await frame.resolve(parameter)
                        except (FastMCPError, CycleError):
                            # Let FastMCPError subclasses (ToolError,
                            # ResourceError, etc.) propagate unchanged so they
                            # can be handled appropriately. CycleError already
                            # names the cyclic reference path, so wrapping it
                            # would only hide that.
                            raise
                        except Exception as error:
                            if isinstance(error, LookupError):
                                foreground_retry = _resolve_foreground_docket_retry(
                                    dependency
                                )
                                if foreground_retry is not None:
                                    resolved[parameter] = foreground_retry
                                    continue
                            fn_name = getattr(fn, "__name__", repr(fn))
                            raise RuntimeError(
                                f"Failed to resolve dependency '{parameter}' "
                                f"for {fn_name}"
                            ) from error

                    # Merge resolved dependencies with provided arguments
                    final_arguments = {**arguments, **resolved}

                    yield final_arguments
            finally:
                _Depends.stack.reset(stack_token)
    finally:
        _Depends.cache.reset(cache_token)


@asynccontextmanager
async def resolve_dependencies(
    fn: Callable[..., Any], arguments: dict[str, Any]
) -> AsyncGenerator[dict[str, Any], None]:
    """Resolve dependencies for a FastMCP function.

    This function:
    1. Filters out any dependency parameter names from user arguments (security)
    2. Resolves Depends() parameters via the DI system

    The filtering prevents external callers from overriding injected parameters by
    providing values for dependency parameter names. This is a security feature.
    The filtered arguments also feed the resolution frame, so a CallArgument()
    reference to a dependency parameter resolves the dependency and never a
    caller-supplied value.

    Note: Context injection is handled via transform_context_annotations() which
    converts `ctx: Context` to `ctx: Context = Depends(get_context)` at registration
    time, so all injection goes through the unified DI system.

    Args:
        fn: The function to resolve dependencies for
        arguments: User arguments (may contain keys that match dependency names,
                  which will be filtered out)

    Yields:
        Dictionary of filtered user args + resolved dependencies

    Example:
        ```python
        async with resolve_dependencies(my_tool, {"name": "Alice"}) as kwargs:
            result = my_tool(**kwargs)
            if inspect.isawaitable(result):
                result = await result
        ```
    """
    # Filter out dependency parameters from user arguments to prevent override
    # This is a security measure - external callers should never be able to
    # provide values for injected parameters
    dependency_params = get_dependency_parameters(fn)
    user_args = {k: v for k, v in arguments.items() if k not in dependency_params}

    async with _resolve_fastmcp_dependencies(fn, user_args) as resolved_kwargs:
        yield resolved_kwargs


# --- Dependency classes ---
# These must inherit from docket.dependencies.Dependency when docket is available
# so that get_dependency_parameters can detect them.


class _CurrentContext(Provider["Context"]):
    """Async context manager for Context dependency.

    Returns the active context from _current_context (normal MCP request).

    The shared default instance is a stateless factory. All per-invocation
    state lives on the returned Context, so concurrent calls never share
    mutable state.
    """

    async def __aenter__(self) -> Context:
        from fastmcp.server.context import _current_context

        # Try foreground context first (normal MCP request)
        context = _current_context.get()
        if context is not None:
            return context

        # In a background-task worker there is no foreground context; the tasks
        # extension installs a factory that builds and enters a worker Context
        # from the restored task snapshot. Core has no task engine of its own,
        # so this is None unless the extension is active.
        factory = _background_context_factory
        if factory is not None:
            background = await factory()
            if background is not None:
                return background

        raise RuntimeError(
            "No active context found. This can happen if:\n"
            "  - Called outside an MCP request handler\n"
            "  - Called in a background task before the context was established\n"
            "Check `context.request_context` for None before accessing."
        )

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc_value: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        from fastmcp.server.context import _current_context

        ctx = _current_context.get()
        if ctx is not None and ctx.is_background_task:
            await ctx.__aexit__(exc_type, exc_value, traceback)


class _OptionalCurrentContext(Provider["Context | None"]):
    """Context dependency that returns None instead of raising when no context
    is active. Used for ``ctx: Context = None`` parameter patterns.

    Delegates entirely to ``_CurrentContext`` — just catches the RuntimeError.
    Cleanup is handled by ``_CurrentContext.__aexit__`` reading from the
    task-local ContextVar.
    """

    async def __aenter__(self) -> Context | None:
        try:
            return await _CurrentContext().__aenter__()
        except RuntimeError as exc:
            if "No active context found" in str(exc):
                return None
            raise

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc_value: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        from fastmcp.server.context import _current_context

        ctx = _current_context.get()
        if ctx is not None and ctx.is_background_task:
            await _CurrentContext().__aexit__(exc_type, exc_value, traceback)


def CurrentContext() -> Context:
    """Get the current FastMCP Context instance.

    This dependency provides access to the active FastMCP Context for the
    current MCP operation (tool/resource/prompt call).

    Returns:
        A dependency that resolves to the active Context instance

    Raises:
        RuntimeError: If no active context found (during resolution)

    Example:
        ```python
        from fastmcp.dependencies import CurrentContext

        @mcp.tool()
        async def log_progress(ctx: Context = CurrentContext()) -> str:
            ctx.report_progress(50, 100, "Halfway done")
            return "Working"
        ```
    """
    return cast("Context", _CurrentContext())


def OptionalCurrentContext() -> Context | None:
    """Get the current FastMCP Context, or None when no context is active."""
    return cast("Context | None", _OptionalCurrentContext())


class _CurrentFastMCP(Provider["FastMCP"]):
    """Async context manager for FastMCP server dependency."""

    async def __aenter__(self) -> FastMCP:
        return get_server()

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc_value: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        pass


def CurrentFastMCP() -> FastMCP:
    """Get the current FastMCP server instance.

    This dependency provides access to the active FastMCP server.

    Returns:
        A dependency that resolves to the active FastMCP server

    Raises:
        RuntimeError: If no server in context (during resolution)

    Example:
        ```python
        from fastmcp.dependencies import CurrentFastMCP

        @mcp.tool()
        async def introspect(server: FastMCP = CurrentFastMCP()) -> str:
            return f"Server: {server.name}"
        ```
    """
    from fastmcp.server.server import FastMCP

    return cast(FastMCP, _CurrentFastMCP())


class _CurrentRequest(Provider[Request]):
    """Async context manager for HTTP Request dependency."""

    async def __aenter__(self) -> Request:
        return get_http_request()

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc_value: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        pass


def CurrentRequest() -> Request:
    """Get the current HTTP request.

    This dependency provides access to the Starlette Request object for the
    current HTTP request. Only available when running over HTTP transports
    (SSE or Streamable HTTP).

    Returns:
        A dependency that resolves to the active Starlette Request

    Raises:
        RuntimeError: If no HTTP request in context (e.g., STDIO transport)

    Example:
        ```python
        from fastmcp.server.dependencies import CurrentRequest
        from starlette.requests import Request

        @mcp.tool()
        async def get_client_ip(request: Request = CurrentRequest()) -> str:
            return request.client.host if request.client else "Unknown"
        ```
    """
    return cast(Request, _CurrentRequest())


class _CurrentHeaders(Provider[dict[str, str]]):
    """Async context manager for HTTP Headers dependency."""

    async def __aenter__(self) -> dict[str, str]:
        # Credential headers are denied by default because most callers forward
        # what they get. This dependency only exposes the current request to the
        # handler, so it opts them back in.
        return get_http_headers(include={"authorization", "cookie"})

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc_value: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        pass


def CurrentHeaders() -> dict[str, str]:
    """Get the current HTTP request headers.

    This dependency provides access to the HTTP headers for the current request,
    including the `authorization` and `cookie` headers, which `get_http_headers()`
    withholds by default. Returns an empty dictionary when no HTTP request is
    available, making it safe to use in code that might run over any transport.

    Returns:
        A dependency that resolves to a dictionary of header name -> value

    Example:
        ```python
        from fastmcp.server.dependencies import CurrentHeaders

        @mcp.tool()
        async def get_auth_type(headers: dict = CurrentHeaders()) -> str:
            auth = headers.get("authorization", "")
            return "Bearer" if auth.startswith("Bearer ") else "None"
        ```
    """
    return cast(dict[str, str], _CurrentHeaders())


# --- Progress dependency ---


@runtime_checkable
class ProgressLike(Protocol):
    """Protocol for progress tracking interface.

    Defines the common interface between InMemoryProgress (server context)
    and Docket's Progress (worker context).
    """

    @property
    def current(self) -> int | None:
        """Current progress value."""
        ...

    @property
    def total(self) -> int:
        """Total/target progress value."""
        ...

    @property
    def message(self) -> str | None:
        """Current progress message."""
        ...

    async def set_total(self, total: int) -> None:
        """Set the total/target value for progress tracking."""
        ...

    async def increment(self, amount: int = 1) -> None:
        """Atomically increment the current progress value."""
        ...

    async def set_message(self, message: str | None) -> None:
        """Update the progress status message."""
        ...


class InMemoryProgress:
    """In-memory progress tracker for immediate tool execution.

    Provides the same interface as Docket's Progress but stores state in memory
    instead of Redis. Useful for testing and immediate execution where
    progress doesn't need to be observable across processes.
    """

    def __init__(self) -> None:
        self._current: int | None = None
        self._total: int = 1
        self._message: str | None = None

    async def __aenter__(self) -> InMemoryProgress:
        return self

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc_value: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        pass

    @property
    def current(self) -> int | None:
        return self._current

    @property
    def total(self) -> int:
        return self._total

    @property
    def message(self) -> str | None:
        return self._message

    async def set_total(self, total: int) -> None:
        """Set the total/target value for progress tracking."""
        if total < 1:
            raise ValueError("Total must be at least 1")
        self._total = total

    async def increment(self, amount: int = 1) -> None:
        """Atomically increment the current progress value."""
        if amount < 1:
            raise ValueError("Amount must be at least 1")
        if self._current is None:
            self._current = amount
        else:
            self._current += amount

    async def set_message(self, message: str | None) -> None:
        """Update the progress status message."""
        self._message = message


class Progress(Provider["Progress"]):
    """Progress dependency that works in both server and worker contexts.

    In a Docket worker, delegates to the execution's Redis-backed progress
    (observable across processes). Otherwise, uses in-memory tracking.

    The shared default instance acts as a stateless factory — ``__aenter__``
    creates a fresh ``Progress`` per invocation so concurrent tasks never
    share mutable state.
    """

    _impl: ProgressLike | None = None

    async def __aenter__(self) -> Progress:
        server_ref = _current_server.get()
        if server_ref is None or server_ref() is None:
            raise RuntimeError("Progress dependency requires a FastMCP server context.")

        instance = Progress()

        if is_docket_available():
            try:
                from docket.dependencies import current_execution

                instance._impl = current_execution.get().progress
                return instance
            except LookupError:
                pass

        instance._impl = InMemoryProgress()
        return instance

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc_value: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        pass

    @property
    def current(self) -> int | None:
        """Current progress value."""
        assert self._impl is not None, "Progress must be used as a dependency"
        return self._impl.current

    @property
    def total(self) -> int:
        """Total/target progress value."""
        assert self._impl is not None, "Progress must be used as a dependency"
        return self._impl.total

    @property
    def message(self) -> str | None:
        """Current progress message."""
        assert self._impl is not None, "Progress must be used as a dependency"
        return self._impl.message

    async def set_total(self, total: int) -> None:
        """Set the total/target value for progress tracking."""
        assert self._impl is not None, "Progress must be used as a dependency"
        await self._impl.set_total(total)

    async def increment(self, amount: int = 1) -> None:
        """Atomically increment the current progress value."""
        assert self._impl is not None, "Progress must be used as a dependency"
        await self._impl.increment(amount)

    async def set_message(self, message: str | None) -> None:
        """Update the progress status message."""
        assert self._impl is not None, "Progress must be used as a dependency"
        await self._impl.set_message(message)


# --- Access Token dependency ---


class _CurrentAccessToken(Provider[AccessToken]):
    """Async context manager for AccessToken dependency."""

    async def __aenter__(self) -> AccessToken:
        token = get_access_token()

        if token is None:
            raise RuntimeError(
                "No access token found. Ensure authentication is configured "
                "and the request is authenticated."
            )
        return token

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc_value: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        pass


def CurrentAccessToken() -> AccessToken:
    """Get the current access token for the authenticated user.

    This dependency provides access to the AccessToken for the current
    authenticated request. Raises an error if no authentication is present.

    Returns:
        A dependency that resolves to the active AccessToken

    Raises:
        RuntimeError: If no authenticated user (use get_access_token() for optional)

    Example:
        ```python
        from fastmcp.server.dependencies import CurrentAccessToken
        from fastmcp.server.auth import AccessToken

        @mcp.tool()
        async def get_user_id(token: AccessToken = CurrentAccessToken()) -> str:
            return token.claims.get("sub", "unknown")
        ```
    """
    return cast(AccessToken, _CurrentAccessToken())


# --- Token Claim dependency ---


class _TokenClaim(Provider[str]):
    """Dependency that extracts a specific claim from the access token."""

    def __init__(self, claim_name: str):
        self.claim_name = claim_name

    async def __aenter__(self) -> str:
        token = get_access_token()
        if token is None:
            raise RuntimeError(
                f"No access token available. Cannot extract claim '{self.claim_name}'."
            )
        value = token.claims.get(self.claim_name)
        if value is None:
            raise RuntimeError(
                f"Claim '{self.claim_name}' not found in access token. "
                f"Available claims: {list(token.claims.keys())}"
            )
        return str(value)

    async def __aexit__(
        self,
        exc_type: type[BaseException] | None,
        exc_value: BaseException | None,
        traceback: TracebackType | None,
    ) -> None:
        pass


def TokenClaim(name: str) -> str:
    """Get a specific claim from the access token.

    This dependency extracts a single claim value from the current access token.
    It's useful for getting user identifiers, roles, or other token claims
    without needing the full token object.

    Args:
        name: The name of the claim to extract (e.g., "oid", "sub", "email")

    Returns:
        A dependency that resolves to the claim value as a string

    Raises:
        RuntimeError: If no access token is available or claim is missing

    Example:
        ```python
        from fastmcp.server.dependencies import TokenClaim

        @mcp.tool()
        async def add_expense(
            user_id: str = TokenClaim("oid"),  # Azure object ID
            amount: float,
        ):
            # user_id is automatically injected from the token
            await db.insert({"user_id": user_id, "amount": amount})
        ```
    """
    return cast(str, _TokenClaim(name))

"""The SEP-2663 tasks extension: `io.modelcontextprotocol/tasks`.

`TasksExtension` is the wire adapter that turns FastMCP's task engine into an
`io.modelcontextprotocol/tasks` server extension. Registering it enables
`task=True` tools:

```python
from fastmcp import FastMCP
from fastmcp_tasks import TasksExtension

mcp = FastMCP("Server")
mcp.add_extension(TasksExtension(url="redis://localhost:6379/0"))


@mcp.tool(task=True)
async def crunch(dataset: str) -> str:
    ...
```

The extension contributes the negotiated capability, the three additive request
methods (`tasks/get`, `tasks/update`, `tasks/cancel`), a `tools/call` interceptor
that decides whether to run a call as a task, and a lifespan that starts the
Docket backend/worker and installs the worker-side `Context` hooks core exposes.
"""

from __future__ import annotations

import copy
from collections.abc import AsyncGenerator, Awaitable, Callable, Mapping, Sequence
from contextlib import asynccontextmanager
from datetime import timedelta
from typing import TYPE_CHECKING, Any

from mcp.server.context import ServerRequestContext
from mcp.shared.exceptions import MCPError
from mcp.shared.inbound import MCP_NAME_HEADER, decode_header_value
from mcp_types.jsonrpc import HEADER_MISMATCH
from mcp_types.version import MODERN_PROTOCOL_VERSIONS
from packaging.version import Version
from pydantic.json_schema import SkipJsonSchema

from fastmcp.exceptions import NotFoundError, ToolError
from fastmcp.server.dependencies import (
    _is_client_tool_call,
    extract_version_spec,
    get_http_request,
)
from fastmcp.server.extensions import (
    MethodBinding,
    ServerExtension,
    read_client_extension_settings,
)
from fastmcp.tools.base import Tool, ToolResult
from fastmcp.utilities.logging import get_logger
from fastmcp.utilities.tasks import TASKS_EXTENSION_ID
from fastmcp.utilities.versions import VersionSpec
from fastmcp_tasks.components import colliding_components, registered_components
from fastmcp_tasks.creation import create_task
from fastmcp_tasks.dependencies import _current_docket
from fastmcp_tasks.handlers import tasks_cancel, tasks_get, tasks_update
from fastmcp_tasks.models import (
    MISSING_REQUIRED_CLIENT_CAPABILITY,
    CancelTaskParams,
    CancelTaskResult,
    GetTaskParams,
    GetTaskResult,
    UpdateTaskParams,
    UpdateTaskResult,
    missing_capability_error_data,
)
from fastmcp_tasks.settings import DocketSettings

if TYPE_CHECKING:
    import mcp_types
    from redis.credentials import CredentialProvider

    from fastmcp.server.context import Context
    from fastmcp.server.extensions import ToolCallContinuation, ToolCallOutcome
    from fastmcp.tools.tool_transform import TransformedTool

logger = get_logger(__name__)

# SEP-2663's request methods exist only at the 2026-07-28 era (the extensions
# mechanism itself is era-gated). Off that era the methods report as not found.
_TASK_METHOD_VERSIONS = frozenset(MODERN_PROTOCOL_VERSIONS)


def _check_streaming_support(provider: CredentialProvider) -> None:
    """Refuse streaming providers on redis-py versions that share busy connections.

    Before 8.2.1, redis-py returned a connection to the pool and then
    re-authenticated it, so a token refresh could hand one connection to two
    commands at once (redis/redis-py#4433).
    """
    import redis
    from redis.credentials import StreamingCredentialProvider

    if isinstance(provider, StreamingCredentialProvider) and (
        Version(redis.__version__) < Version("8.2.1")
    ):
        raise ValueError(
            "Streaming credential providers need redis 8.2.1 or later, but redis "
            f"{redis.__version__} is installed. Upgrade redis, or use a "
            "CredentialProvider that returns current credentials for each new "
            "connection."
        )


class TasksExtension(ServerExtension):
    """FastMCP server extension implementing SEP-2663 background tasks.

    Construct with backend/worker configuration; anything omitted falls back to
    the ``FASTMCP_DOCKET_*`` environment defaults (unchanged from FastMCP 3), so
    ``TasksExtension()`` works out of the box on an env-configured deployment.

    Pass a redis-py `credential_provider` for rotating backend credentials,
    with no credentials in the URL. The provider is runtime configuration,
    not an environment setting; Docket manages its connections. Streaming
    providers, which refresh tokens on open connections, need redis-py 8.2.1.
    """

    identifier = TASKS_EXTENSION_ID

    def __init__(
        self,
        *,
        credential_provider: CredentialProvider | None = None,
        url: str | None = None,
        name: str | None = None,
        worker_name: str | None = None,
        concurrency: int | None = None,
        redelivery_timeout: timedelta | None = None,
        reconnection_delay: timedelta | None = None,
        minimum_check_interval: timedelta | None = None,
        execution_ttl: timedelta | None = None,
        parent_task_spans: bool | None = None,
    ) -> None:
        if credential_provider is not None:
            _check_streaming_support(credential_provider)
        self._credential_provider = credential_provider
        overrides: dict[str, Any] = {
            "url": url,
            "name": name,
            "worker_name": worker_name,
            "concurrency": concurrency,
            "redelivery_timeout": redelivery_timeout,
            "reconnection_delay": reconnection_delay,
            "minimum_check_interval": minimum_check_interval,
            "execution_ttl": execution_ttl,
            "parent_task_spans": parent_task_spans,
        }
        self._settings = DocketSettings(
            **{k: v for k, v in overrides.items() if v is not None}
        )

    @property
    def docket_settings(self) -> DocketSettings:
        """The resolved Docket settings (backend URL, worker options)."""
        return self._settings

    def clone(self) -> TasksExtension:
        """Return an unbound copy sharing the configured credential provider.

        Providers may own locks or token-refresh clients that cannot be copied.
        All other extension state, including resolved settings, is deep-copied.
        """
        provider = self._credential_provider
        extension = copy.deepcopy(self, {id(provider): provider})
        extension._server_ref = None
        return extension

    def settings(self) -> dict[str, Any]:
        """The tasks extension advertises no per-extension settings."""
        return {}

    def methods(self) -> Sequence[MethodBinding]:
        return [
            MethodBinding(
                method="tasks/get",
                params_type=GetTaskParams,
                handler=self._handle_get,
                protocol_versions=_TASK_METHOD_VERSIONS,
            ),
            MethodBinding(
                method="tasks/update",
                params_type=UpdateTaskParams,
                handler=self._handle_update,
                protocol_versions=_TASK_METHOD_VERSIONS,
            ),
            MethodBinding(
                method="tasks/cancel",
                params_type=CancelTaskParams,
                handler=self._handle_cancel,
                protocol_versions=_TASK_METHOD_VERSIONS,
            ),
        ]

    def _require_tasks_capability(self, ctx: ServerRequestContext[Any, Any]) -> None:
        """Reject a task method from a client that did not declare the extension.

        SEP-2663: a client issuing `tasks/get`/`tasks/update`/`tasks/cancel`
        without the tasks capability in the request's `_meta` gets -32021. A
        client normally only holds a taskId because it declared the capability
        on the creating `tools/call`, but the method-level check is an explicit
        MUST, so enforce it here rather than assume.
        """
        if read_client_extension_settings(ctx, TASKS_EXTENSION_ID) is None:
            raise MCPError(
                code=MISSING_REQUIRED_CLIENT_CAPABILITY,
                message=(
                    "This request targets the tasks extension "
                    f"({TASKS_EXTENSION_ID}); the client did not declare it for "
                    "this request."
                ),
                data=missing_capability_error_data(),
            )

    def _require_matching_task_route(self, task_id: str) -> None:
        """Reject a task method whose `Mcp-Name` header disagrees with its body.

        SEP-2243 mirrors a request's name-shaped field into `Mcp-Name` so
        intermediaries can route without parsing the body, and requires servers
        that read the body to check the two agree. SEP-2663 extends that to the
        tasks namespace, where the name-shaped field is `taskId`. The core SDK's
        pre-dispatch ladder only knows the base protocol's name-bearing methods,
        so the extension enforces its own.
        """
        try:
            request = get_http_request()
        except RuntimeError:
            # Not an HTTP transport, so there are no routing headers to check.
            return
        header = request.headers.get(MCP_NAME_HEADER)
        if header is None:
            return
        if decode_header_value(header) != task_id:
            raise MCPError(
                code=HEADER_MISMATCH,
                message=(
                    f"{MCP_NAME_HEADER} header does not match the request body's "
                    "'taskId' parameter"
                ),
            )

    def _check_task_request(
        self, ctx: ServerRequestContext[Any, Any], task_id: str
    ) -> None:
        """Run both gates every `tasks/*` method shares."""
        self._require_tasks_capability(ctx)
        self._require_matching_task_route(task_id)

    async def _handle_get(
        self, ctx: ServerRequestContext[Any, Any], params: GetTaskParams
    ) -> GetTaskResult:
        self._check_task_request(ctx, params.task_id)
        return await tasks_get(self.server, params.task_id)

    async def _handle_update(
        self, ctx: ServerRequestContext[Any, Any], params: UpdateTaskParams
    ) -> UpdateTaskResult:
        self._check_task_request(ctx, params.task_id)
        return await tasks_update(self.server, params.task_id, params.input_responses)

    async def _handle_cancel(
        self, ctx: ServerRequestContext[Any, Any], params: CancelTaskParams
    ) -> CancelTaskResult:
        self._check_task_request(ctx, params.task_id)
        return await tasks_cancel(self.server, params.task_id)

    async def intercept_tool_call(
        self,
        params: mcp_types.CallToolRequestParams,
        context: Context,
        call_next: ToolCallContinuation,
    ) -> ToolCallOutcome:
        """Decide whether to run this ``tools/call`` as a task.

        Consults the tool's ``TaskConfig`` mode and the client's per-request
        opt-in: ``required`` always tasks (raising -32021 if the client did not
        opt in), ``optional`` tasks only when the client opted in, ``forbidden``
        never tasks. A non-task call passes straight through to the tool body.
        """
        # The client's opt-in covers the tool it named. A tool that middleware,
        # a tool body (a search proxy, CodeMode's execute), a resource, or a
        # prompt calls in turn runs in the foreground and returns inline.
        from_client = _is_client_tool_call()

        # Resolve the same version core would dispatch: a versioned tools/call
        # carries its VersionSpec in the request _meta, so omitting it here would
        # task the highest version even when the client targeted an older one
        # (which may differ in task mode or implementation).
        version_str = extract_version_spec(params.meta)
        version = VersionSpec(eq=version_str) if version_str else None
        try:
            tool = await context.fastmcp.get_tool(params.name, version)
        except NotFoundError:
            tool = None
        if tool is None or not tool.task_config.supports_tasks():
            return await call_next()

        # Extension negotiation exists only on the modern era: the SDK strips
        # `capabilities.extensions` from pre-2026 handshakes, so a legacy client
        # cannot have negotiated this extension — a `_meta` opt-in arriving on a
        # handshake-era connection is treated as absent. This also keeps a
        # `CreateTaskResult` off legacy connections, whose result validation
        # does not admit it.
        rc = context.request_context
        on_modern_era = (
            rc is not None and rc.protocol_version in MODERN_PROTOCOL_VERSIONS
        )
        opted_in = (
            on_modern_era
            and context.client_extension_settings(TASKS_EXTENSION_ID) is not None
        )
        mode = tool.task_config.mode

        if not from_client:
            if mode == "required":
                raise ToolError(
                    f"Tool {tool.name!r} only runs as a background task, which "
                    "the client has to request by calling it directly."
                )
            return await call_next()

        if mode == "required":
            if not opted_in:
                raise MCPError(
                    code=MISSING_REQUIRED_CLIENT_CAPABILITY,
                    message=(
                        f"Tool {tool.name!r} requires the tasks extension "
                        f"({TASKS_EXTENSION_ID}); the client did not declare it "
                        "for this request."
                    ),
                    data=missing_capability_error_data(),
                )
            return await _submit_through_mounts(tool, params, context)

        if mode == "optional" and opted_in:
            return await _submit_through_mounts(tool, params, context)

        return await call_next()

    @asynccontextmanager
    async def lifespan(self) -> AsyncGenerator[None, None]:
        """Start the Docket backend/worker and install the worker-side hooks.

        Installs core's background-context factory and worker-server resolver for
        the duration so a worker's ``ctx`` (progress, server resolution) works,
        then runs the Docket lifespan. The hooks are process-global and
        refcounted: with several servers in one process (each its own
        runtime-tree root), the hooks stay installed until the last tasks
        extension shuts down, so one server's exit cannot strand another
        server's in-flight workers.
        """
        from fastmcp_tasks.lifespan import docket_lifespan

        _install_worker_hooks()
        try:
            async with docket_lifespan(
                self.server,
                self._settings,
                credential_provider=self._credential_provider,
            ):
                yield
        finally:
            _release_worker_hooks()


async def _submit_through_mounts(
    tool: Any,
    params: mcp_types.CallToolRequestParams,
    context: Context,
) -> ToolCallOutcome:
    """Create the task inside the middleware of every server it was mounted from.

    A foreground call to a mounted tool runs each child server's middleware on
    its way to the tool body. The interceptor runs at the root, so without this
    a tasked call would skip a child's `AuthMiddleware` (or any other gate) and
    hand the tool straight to the worker. Each mount level's chain wraps the
    submission here, with the arguments that chain passes on.

    A transformed tool (a renamed mount, a `ToolTransform`) reaches the mounted
    server through its argument mapping, so its mount levels are run as gates
    with the mapped arguments, and the task is created for the transformed tool
    with the arguments it received: the worker applies the same mapping when it
    runs the task.

    A tool built with `Tool.from_tool()` around a mounted tool is different: the
    worker runs that wrapper itself, which calls the mounted server and its
    middleware. Such a level isn't gated here, or its middleware would run twice.
    """
    import mcp_types

    from fastmcp.server.context import Context as FastMCPContext
    from fastmcp.server.middleware import MiddlewareContext
    from fastmcp.server.providers.fastmcp_provider import FastMCPProviderTool
    from fastmcp.tools.tool_transform import TransformedTool

    worker_mount = _wrapped_mount(_registered_component(tool, context))
    # What the call resolves to: the transforms it passes, then the tool.
    resolved: list[Any] = []

    async def descend(
        current: Any, arguments: dict[str, Any] | None, *, gate_only: bool
    ) -> Any:
        mounted = _wrapped_mount(current)
        if mounted is not None and not _same_mounted_tool(mounted, worker_mount):
            resolved.append(_transform_step(current))
            outcome = await _run_transform_gate(current, arguments)
            if gate_only or outcome is not _GATE_PASSED:
                # A mount level that answered the call itself (a refusal or a
                # cached result) answers the submission too, as it does for a
                # mount without a transform.
                return outcome
            _require_registered_target(resolved, tool, context)
            return await create_task(tool, arguments, context)
        if not isinstance(current, FastMCPProviderTool):
            resolved.extend(_transform_path(current))
            if gate_only:
                return _GATE_PASSED
            _require_registered_target(resolved, tool, context)
            return await create_task(tool, arguments, context)
        server = current._server
        name = current._original_name or current.name
        version = VersionSpec(eq=current.version) if current.version else None
        async with FastMCPContext(fastmcp=server) as child_ctx:
            mw_context = MiddlewareContext[mcp_types.CallToolRequestParams](
                message=mcp_types.CallToolRequestParams(
                    name=name,
                    arguments=dict(arguments or {}),
                    _meta=_with_version_meta(params.meta, version),
                ),
                source="client",
                type="request",
                method="tools/call",
                fastmcp_context=child_ctx,
            )

            async def terminal(ctx: MiddlewareContext[Any]) -> Any:
                from fastmcp.server.server import _message_version

                if _message_version(ctx.message.meta, version) != version:
                    raise ToolError(
                        f"Tool {tool.name!r} can't run as a background task: "
                        "middleware on a mounted server changed the version "
                        "it runs."
                    )
                if ctx.message.name != name:
                    raise ToolError(
                        f"Tool {tool.name!r} can't run as a background task: "
                        "middleware on a mounted server sent the call to a "
                        "different tool."
                    )
                inner = await server.get_tool(ctx.message.name, version)
                if inner is None:
                    raise NotFoundError(f"Unknown tool: {ctx.message.name!r}")
                if gate_only and (ctx.message.arguments or {}) != (arguments or {}):
                    raise ToolError(
                        f"Tool {tool.name!r} can't run as a background task: "
                        "middleware on a mounted server changed its arguments, "
                        "and the task would run without that change."
                    )
                return await descend(inner, ctx.message.arguments, gate_only=gate_only)

            return await server._dispatch_component_middleware(
                context=mw_context, call_next=terminal
            )

    async def _run_transform_gate(
        transformed: TransformedTool, arguments: dict[str, Any] | None
    ) -> Any:
        if transformed.fn is not transformed.forwarding_fn:
            raise ToolError(
                f"Tool {tool.name!r} can't run as a background task: a custom "
                "transform function sits in front of a mounted server."
            )
        parent = transformed.parent_tool
        outcome: Any = None

        async def gate(parent_arguments: dict[str, Any]) -> None:
            nonlocal outcome
            outcome = await descend(parent, parent_arguments, gate_only=True)

        probe = TransformedTool.from_tool(
            _SubmissionGate(name=parent.name, parameters=parent.parameters, gate=gate),
            transform_args=transformed.transform_args,
        )
        await probe.run(dict(arguments or {}))
        return outcome

    return await descend(tool, params.arguments, gate_only=False)


#: What a gated mount level returns when its middleware let the call through.
_GATE_PASSED: Any = object()


def _wrapped_mount(tool: Any) -> Any:
    """The mounted tool a transformed tool calls, or None if it calls none."""
    from fastmcp.server.providers.fastmcp_provider import FastMCPProviderTool
    from fastmcp.tools.tool_transform import TransformedTool

    if not isinstance(tool, TransformedTool):
        return None
    current: Any = tool
    while isinstance(current, TransformedTool):
        current = current.parent_tool
    return current if isinstance(current, FastMCPProviderTool) else None


def _same_mounted_tool(a: Any, b: Any) -> bool:
    return (
        b is not None
        and a._server is b._server
        and a._original_name == b._original_name
        and a.version == b.version
    )


def _registered_component(tool: Any, context: Context) -> Any:
    """The component the worker runs for `tool`, or None if it isn't registered."""
    docket = context.fastmcp._docket or _current_docket.get()
    return registered_components(docket).get(tool.key) if docket is not None else None


class _SubmissionGate(Tool):
    """Stands in for a transformed tool's parent while its mount levels are gated.

    Receives the arguments the transform maps to and runs the mount levels'
    middleware on them, without executing the tool.
    """

    gate: SkipJsonSchema[Callable[[dict[str, Any]], Awaitable[None]]]

    async def run(self, arguments: dict[str, Any]) -> ToolResult:
        await self.gate(arguments)
        return ToolResult(content=[])


def _with_version_meta(
    meta: Mapping[str, Any] | None, version: VersionSpec | None
) -> dict[str, Any] | None:
    """The request's `_meta` with the version a mount level runs pinned in it.

    A foreground call through a mount names the exact version to the mounted
    server, so its middleware (an `AuthMiddleware` checking that version)
    decides on the version that runs. The submission names it the same way.
    """
    from fastmcp.server.server import _version_request_meta

    version_meta = _version_request_meta(version)
    if version_meta is None:
        return dict(meta) if meta is not None else None
    merged: dict[str, Any] = dict(meta or {})
    fastmcp_meta = merged.get("fastmcp")
    merged["fastmcp"] = {
        **(fastmcp_meta if isinstance(fastmcp_meta, dict) else {}),
        **version_meta["fastmcp"],
    }
    return merged


def _transform_step(transformed: TransformedTool) -> tuple[Any, ...]:
    """What a transform does to a call: its argument mapping and custom function."""
    custom = transformed.fn is not transformed.forwarding_fn
    return transformed.transform_args, transformed.fn if custom else None


def _transform_path(tool: Any) -> list[Any]:
    """The transforms a tool applies, outermost first, then what it runs."""
    from fastmcp.tools.function_tool import FunctionTool
    from fastmcp.tools.tool_transform import TransformedTool

    path: list[Any] = []
    while isinstance(tool, TransformedTool):
        path.append(_transform_step(tool))
        tool = tool.parent_tool
    path.append(tool.fn if isinstance(tool, FunctionTool) else tool)
    return path


def _require_registered_target(
    resolved: list[Any], tool: Any, context: Context
) -> None:
    """Refuse a task whose worker would run a different tool than the call resolved.

    When several components shared the tool's key at startup, the worker runs
    the one registered then. A call can resolve to another of them, for example
    because the first is disabled or hidden from the caller. `resolved` is the
    call's `_transform_path`; the task is refused unless the registered tool's
    is the same.
    """
    docket = context.fastmcp._docket or _current_docket.get()
    if docket is None:
        return
    registered = colliding_components(docket).get(tool.key)
    if registered is None:
        return
    path = _transform_path(registered)
    # Tools compare by value, so match the one that runs by identity.
    if resolved[-1] is path[-1] and resolved[:-1] == path[:-1]:
        return
    raise ToolError(
        f"Tool {tool.name!r} can't run as a background task: more than one "
        "tool is defined under that name."
    )


# The worker-side hooks core exposes are process-global, but several servers in
# one process may each run a TasksExtension (sibling roots in tests, or two
# apps sharing an interpreter). Refcount the installs so the hooks are cleared
# only when the last active extension lifespan exits. The installed callables
# are stateless module functions that resolve their target per task, so
# repeated installs are idempotent.
_active_worker_hook_holds: int = 0


def _install_worker_hooks() -> None:
    from fastmcp.server.dependencies import (
        set_background_context_factory,
        set_worker_server_resolver,
    )
    from fastmcp_tasks import wire_production
    from fastmcp_tasks.context import make_task_context, resolve_worker_server

    global _active_worker_hook_holds
    _active_worker_hook_holds += 1
    set_background_context_factory(make_task_context)
    set_worker_server_resolver(resolve_worker_server)
    # Enable server-side production of the claimed CreateTaskResult on tools/call
    # (the SDK ships only claim consumption). Refcounted independently but
    # installed/released in lockstep with the worker hooks.
    wire_production.install()


def _release_worker_hooks() -> None:
    from fastmcp.server.dependencies import (
        set_background_context_factory,
        set_worker_server_resolver,
    )
    from fastmcp_tasks import wire_production

    global _active_worker_hook_holds
    _active_worker_hook_holds -= 1
    if _active_worker_hook_holds <= 0:
        _active_worker_hook_holds = 0
        set_worker_server_resolver(None)
        set_background_context_factory(None)
    wire_production.uninstall()

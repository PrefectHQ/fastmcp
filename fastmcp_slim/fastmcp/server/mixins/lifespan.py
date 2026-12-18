"""Lifespan infrastructure for FastMCP Server."""

from __future__ import annotations

import warnings
import weakref
from collections.abc import AsyncGenerator
from contextlib import AsyncExitStack, asynccontextmanager, nullcontext
from contextvars import ContextVar
from typing import TYPE_CHECKING

import anyio
from uncalled_for import SharedContext

from fastmcp._warnings import FastMCPDeprecationWarning
from fastmcp.utilities.logging import get_logger

if TYPE_CHECKING:
    from docket import Docket

    from fastmcp.server.server import FastMCP

logger = get_logger(__name__)


# Set True by `FastMCPProvider.lifespan` immediately before it enters the
# wrapped (mounted) server's `_lifespan_manager`, and reset on exit. The
# mounted server's `_shared_context_lifespan` reads this and becomes a no-op so
# that SharedContext and the server ContextVar are not re-initialized — there's
# one set per runtime tree, owned by the root. Extension lifespans (e.g. the
# tasks extension's Docket/Worker) defer to the root the same way.
#
# Independent servers entered as siblings (e.g. via `AsyncExitStack` in the
# same async context) are NOT in a parent/child relationship; the flag is not
# set in that case, so each independently establishes its own server context.
_lifespan_root_active: ContextVar[bool] = ContextVar(
    "fastmcp_lifespan_root_active", default=False
)


class LifespanMixin:
    """Mixin providing lifespan infrastructure for FastMCP."""

    @asynccontextmanager
    async def lifespan_context(self: FastMCP) -> AsyncGenerator[None, None]:
        """Own the server's resources without starting a transport.

        Use this context when several HTTP apps share one server. Enter it
        before starting any app lifespans, and exit it only after every app
        has stopped. The user lifespan, providers, and extensions start once
        and remain available throughout the enclosing context.

        Each HTTP app's lifespan must still run to manage its own transport.
        Nested entries reuse the active server resources; independent,
        overlapping contexts without an enclosing owner are not supported
        by this API. Enter and exit the context in the same async task.

        A single app manages the server lifespan automatically and does not
        need this explicit owner.
        """
        async with self._lifespan_manager():
            yield

    @property
    def docket(self: FastMCP) -> Docket | None:
        """The Docket instance owned by this server, if the tasks extension is active.

        Returns the Docket that the tasks extension initialized as the root of a
        runtime tree, or None when no task backend is running. Mounted children do
        not own their own Docket — they share the root's via ``_current_docket``
        ContextVar inheritance — so accessing ``.docket`` on a mounted child
        returns None even while its tasks run on the root's Docket.

        Deprecated: the task runtime belongs to the tasks package. Use
        `fastmcp_tasks.runtime.get_docket(server)` instead.
        """
        warnings.warn(
            "`FastMCP.docket` is deprecated; use "
            "`fastmcp_tasks.runtime.get_docket(server)` instead.",
            FastMCPDeprecationWarning,
            stacklevel=2,
        )
        try:
            from fastmcp_tasks.runtime import get_docket
        except ImportError:
            return None
        return get_docket(self)

    @asynccontextmanager
    async def _shared_context_lifespan(self: FastMCP) -> AsyncGenerator[None, None]:
        """Set up the process-level ``SharedContext`` and server ContextVar.

        ``SharedContext`` backs app-scoped ``Shared()`` dependencies and is
        process-level, not server-level: only the first server in a runtime tree
        establishes it. Mounted children entered via ``FastMCPProvider.lifespan``
        see ``_lifespan_root_active=True`` (set by the provider before delegating
        to ``_lifespan_manager``) and become no-ops, sharing the root's context
        via ContextVars.

        Independent servers entered as siblings — for example two unrelated
        ``FastMCP`` instances each entered through ``AsyncExitStack`` in the same
        async context — are not in a parent/child relationship; no provider has
        set the flag for them, so each runs the full root setup.
        """
        if _lifespan_root_active.get():
            yield
            return

        from fastmcp.server.dependencies import _current_server

        # Set FastMCP server in ContextVar so CurrentFastMCP can access it
        # (use weakref to avoid reference cycles)
        server_token = _current_server.set(weakref.ref(self))
        try:
            async with SharedContext():
                self._capture_shared_context()
                yield
        finally:
            _current_server.reset(server_token)

    @asynccontextmanager
    async def _extensions_lifespan(self: FastMCP) -> AsyncGenerator[None, None]:
        """Enter each registered extension's lifespan, exit them on shutdown.

        Extension lifespans are entered once per runtime tree, at the root. A
        mounted child sees ``_lifespan_root_active`` set by its
        ``FastMCPProvider`` and defers to the root: an extension whose lifespan
        starts shared infrastructure (a task-queue backend and worker, say) is
        therefore owned by the tree root, and mounted children reach it through
        the same context rather than starting a second copy.

        Extensions are entered in registration order; the ``AsyncExitStack``
        exits them in reverse on teardown.
        """
        # Mounts and aggregates remain live during setup. Reconcile once more
        # after the user lifespan, before any extension lifespan is entered.
        for provider in self.providers:
            self._register_provider_extensions(provider)
        self._extensions_started = True
        try:
            if _lifespan_root_active.get():
                yield
                return

            # Each root tracks the complete provider tree, even when mounted
            # children reuse a resource lifespan started by another root.
            with self._extension_runtime(frozenset(self._extensions), root=self):
                async with AsyncExitStack() as stack:
                    for extension in self._extensions.values():
                        await stack.enter_async_context(extension.lifespan())
                    yield
        finally:
            self._extensions_started = False

    async def _validate_task_extension_registered(self: FastMCP) -> None:
        """Fail loudly if a task-enabled tool has no tasks extension registered.

        `task=True` on a tool is only an intent declaration; the engine that runs
        it lives in the `fastmcp-tasks` package and is installed by registering a
        `ServerExtension` whose identifier is `TASKS_EXTENSION_ID`
        (`mcp.add_extension(...)`). A task-configured tool serving without that
        extension would silently never run as a task — a correctness bug — so we
        raise at serve time instead.
        """
        from fastmcp.utilities.tasks import TASKS_EXTENSION_ID

        # A mounted child defers to the root, which owns the extension and whose
        # aggregated get_tasks() already covers this child's task tools — the
        # same root-deferral the extension lifespan uses. Validating here would
        # fail a child that legitimately relies on the root's registration.
        if _lifespan_root_active.get():
            return

        if TASKS_EXTENSION_ID in self._extensions:
            return

        candidates = list(await self.get_tasks())

        # ``get_tasks()`` applies server-level transforms, which can inject
        # non-task tools (e.g. ResourcesAsTools' synthetic list/read tools) into
        # the result, so re-filter by the actual task config here — mirroring the
        # guard the old per-component docket registration applied.
        task_components = [c for c in candidates if c.task_config.supports_tasks()]
        if not task_components:
            return

        names = ", ".join(sorted(c.name for c in task_components))
        raise RuntimeError(
            f"Task-enabled tools ({names}) require the tasks extension, but no "
            f"extension with identifier {TASKS_EXTENSION_ID!r} is registered. "
            "Install it with `pip install 'fastmcp[tasks]'` and register it via "
            "`mcp.add_extension(TasksExtension(...))`."
        )

    def _capture_shared_context(self: FastMCP) -> None:
        """Snapshot the live ``SharedContext`` ContextVar values.

        The SDK v2 dispatcher runs each request handler in the *message
        sender's* contextvars (via ``ContextReceiveStream.last_context``), not
        the server-lifespan context. App-scoped ``Shared()`` dependencies rely
        on ``uncalled_for.SharedContext`` ContextVars set during the lifespan,
        which are therefore invisible to handlers. We capture those values here
        so ``FastMCPServerMiddleware`` can re-apply them per request.
        """
        try:
            self._shared_context_snapshot = {
                SharedContext.resolved: SharedContext.resolved.get(),
                SharedContext.lock: SharedContext.lock.get(),
                SharedContext.stack: SharedContext.stack.get(),
            }
        except LookupError:  # pragma: no cover - SharedContext not active
            self._shared_context_snapshot = None

    @asynccontextmanager
    async def _lifespan_manager(self: FastMCP) -> AsyncGenerator[None, None]:
        while True:
            async with self._lifespan_lock:
                starting = self._lifespan_starting
                if starting is None:
                    if self._lifespan_result_set:
                        self._lifespan_ref_count += 1
                        should_enter_lifespan = False
                    else:
                        self._lifespan_ref_count = 1
                        self._lifespan_starting = anyio.Event()
                        should_enter_lifespan = True
                    break
            # Another entry is starting the lifespan: share it once it is up,
            # or start it ourselves if that attempt failed.
            await starting.wait()

        if not should_enter_lifespan:
            try:
                # A server can also start standalone after a mounted entry
                # owns its resource lifespan. Track that independent runtime
                # even though its setup is reused.
                runtime = (
                    nullcontext()
                    if _lifespan_root_active.get()
                    else self._extension_runtime(frozenset(self._extensions), root=self)
                )
                with runtime:
                    yield
            finally:
                async with self._lifespan_lock:
                    self._lifespan_ref_count -= 1
                    if self._lifespan_ref_count == 0:
                        self._lifespan_result_set = False
                        self._lifespan_result = None
            return

        # Shield teardown from cancellation so Ctrl-C doesn't abort async
        # cleanup in lifespan finally blocks (closing DB connections,
        # flushing buffers). The scope is opened before anything is entered
        # and only flipped to shielded at teardown: a fresh shielded scope
        # around `stack.aclose()` would sit on top of any cancel scope a
        # lifespan holds across its yield (e.g. an anyio task group), and
        # exiting that inner scope would then fail with "Attempted to exit a
        # cancel scope that isn't the current task's current cancel scope".
        # Pay for imports the first list request would otherwise run on the
        # event loop, stalling every other request while they load.
        self._warm_request_imports()
        with anyio.CancelScope() as teardown_scope:
            stack = AsyncExitStack()
            try:
                user_lifespan_result = await stack.enter_async_context(
                    self._lifespan(self)
                )
                await stack.enter_async_context(self._shared_context_lifespan())
                await stack.enter_async_context(self._extensions_lifespan())

                self._lifespan_result = user_lifespan_result
                self._lifespan_result_set = True

                # Start lifespans for all providers. An earlier provider's lifespan
                # can add bundled providers to a later one, so reconcile against
                # each provider immediately before it starts.
                for provider in self.providers:
                    self._register_provider_extensions(provider)
                    await stack.enter_async_context(provider.lifespan())

                await self._validate_task_extension_registered()

                # Only now is the server ready for the entries waiting on it.
                self._end_lifespan_start()
                self._started.set()
                try:
                    yield
                finally:
                    self._started.clear()
            finally:
                teardown_scope.shield = True
                try:
                    await stack.aclose()
                finally:
                    async with self._lifespan_lock:
                        self._lifespan_ref_count -= 1
                        if self._lifespan_ref_count == 0:
                            self._lifespan_result_set = False
                            self._lifespan_result = None
                    # If startup failed or was cancelled, release the waiters
                    # only now, so they retry the start instead of sharing a
                    # lifespan that is being torn down.
                    self._end_lifespan_start()

    def _end_lifespan_start(self: FastMCP) -> None:
        """Release the entries waiting for this lifespan to start."""
        if self._lifespan_starting is not None:
            self._lifespan_starting.set()
            self._lifespan_starting = None

"""AggregateProvider for combining multiple providers into one.

This module provides `AggregateProvider`, a utility class that presents
multiple providers as a single unified provider. Useful when you want to
combine custom providers without creating a full FastMCP server.

Example:
    ```python
    from fastmcp.server.providers import AggregateProvider

    # Combine multiple providers into one
    combined = AggregateProvider()
    combined.add_provider(provider1)
    combined.add_provider(provider2, namespace="api")  # Tools become "api_foo"

    # Use like any other provider
    tools = await combined.list_tools()
    ```
"""

from __future__ import annotations

import logging
from collections.abc import AsyncGenerator, Generator, Sequence
from contextlib import AsyncExitStack, ExitStack, asynccontextmanager, contextmanager
from dataclasses import dataclass
from typing import TYPE_CHECKING, Literal, TypeVar

import fastmcp
from fastmcp.exceptions import NotFoundError, ToolError
from fastmcp.server.providers.base import Provider
from fastmcp.server.transforms import Namespace
from fastmcp.utilities.async_utils import gather
from fastmcp.utilities.components import FastMCPComponent
from fastmcp.utilities.versions import VersionSpec, version_sort_key

if TYPE_CHECKING:
    from fastmcp.prompts.base import Prompt
    from fastmcp.resources.base import Resource
    from fastmcp.resources.template import ResourceTemplate
    from fastmcp.server.extensions import ServerExtension
    from fastmcp.server.server import FastMCP
    from fastmcp.tools.base import Tool

logger = logging.getLogger(__name__)

T = TypeVar("T")
_ComponentT = TypeVar("_ComponentT", bound=FastMCPComponent)
ProviderErrorStrategy = Literal["warn", "raise"]


def _with_provider_path(component: _ComponentT, index: int) -> _ComponentT:
    component = component.model_copy()
    component._provider_path = (index, *component._provider_path)
    return component


@dataclass(eq=False)
class _ExtensionScope:
    available: frozenset[str]
    root: FastMCP | None
    stack: ExitStack


class AggregateProvider(Provider):
    """Utility provider that combines multiple providers into one.

    Components are aggregated from all providers. For get_* operations,
    providers are queried in parallel and the highest version is returned.

    When adding providers with a namespace, wrap_transform() is used to apply
    the Namespace transform. This means namespace transformation is handled
    by the wrapped provider, not by AggregateProvider.

    Errors from individual providers are logged and skipped by default. Set
    ``provider_error_strategy="raise"`` to fail the aggregate operation when
    any provider fails. The ``mounted_components_raise_on_load_error`` setting
    does the same for every aggregate.

    Example:
        ```python
        combined = AggregateProvider()
        combined.add_provider(db_provider)
        combined.add_provider(api_provider, namespace="api")
        # db_provider's tools keep original names
        # api_provider's tools become "api_foo", "api_bar", etc.
        ```
    """

    def __init__(
        self,
        providers: Sequence[Provider] | None = None,
        *,
        provider_error_strategy: ProviderErrorStrategy = "warn",
    ) -> None:
        """Initialize with an optional sequence of providers.

        Args:
            providers: Optional initial providers (without namespacing).
                For namespaced providers, use add_provider() instead.
            provider_error_strategy: How provider errors should affect aggregate
                operations. ``"warn"`` logs and skips failed providers.
                ``"raise"`` propagates the first provider error.
        """
        super().__init__()
        self.provider_error_strategy = provider_error_strategy
        self.providers: list[Provider] = list(providers or [])
        self._extension_scopes: list[_ExtensionScope] = []
        # Identities already warned about for mixing versioned and
        # unversioned components across providers; warned once each.
        self._warned_version_mix: set[str] = set()

    def required_extensions(self) -> Sequence[ServerExtension]:
        """Collect bundled extensions from children in provider order."""
        return [
            extension
            for provider in self.providers
            for extension in provider.required_extensions()
        ]

    def _served_servers(self) -> Sequence[FastMCP]:
        return [
            server
            for provider in self.providers
            for server in provider._served_servers()
        ]

    @contextmanager
    def _extension_runtime(
        self, available: frozenset[str], *, root: FastMCP | None
    ) -> Generator[None, None, None]:
        """Carry each root's restrictions through the live provider tree."""
        with ExitStack() as stack:
            scope = _ExtensionScope(available, root, stack)
            self._extension_scopes.append(scope)
            try:
                self._validate_provider_extensions(self)
                for provider in self.providers:
                    stack.enter_context(
                        provider._extension_runtime(available, root=root)
                    )
                yield
            finally:
                self._extension_scopes.remove(scope)

    def add_provider(self, provider: Provider, *, namespace: str = "") -> None:
        """Add a provider with optional namespace.

        If the provider is a FastMCP server, it's automatically wrapped in
        FastMCPProvider to ensure middleware is invoked correctly.

        Args:
            provider: The provider to add.
            namespace: Optional namespace prefix. When set:
                - Tools become "namespace_toolname"
                - Resources become "protocol://namespace/path"
                - Prompts become "namespace_promptname"

        Raises:
            ValueError: If adding the provider would create a composition cycle.
        """
        # Import here to avoid circular imports
        from fastmcp.server.server import FastMCP

        self._check_provider_cycle(provider)
        self._validate_provider_extensions(provider)

        # Auto-wrap FastMCP servers to ensure middleware is invoked
        if isinstance(provider, FastMCP):
            from fastmcp.server.providers.fastmcp_provider import FastMCPProvider

            provider = FastMCPProvider(provider)

        # Apply namespace via wrap_transform if specified
        if namespace:
            provider = provider.wrap_transform(Namespace(namespace))

        # New descendants inherit every active root, including roots whose
        # mounted child's resource lifespan is already running elsewhere.
        with ExitStack() as pending:
            attached: list[tuple[_ExtensionScope, ExitStack]] = []
            for scope in self._extension_scopes:
                stack = pending.enter_context(ExitStack())
                stack.enter_context(
                    provider._extension_runtime(scope.available, root=scope.root)
                )
                attached.append((scope, stack))
            for scope, stack in attached:
                scope.stack.enter_context(stack.pop_all())
            self.providers.append(provider)

    def _check_provider_cycle(self, provider: Provider) -> None:
        """Reject a new edge back to this aggregate before changing any state."""
        from fastmcp.server.providers.fastmcp_provider import FastMCPProvider
        from fastmcp.server.providers.wrapped_provider import _WrappedProvider

        pending = [provider]
        visited: set[int] = set()
        while pending:
            current = pending.pop()
            if current is self:
                raise ValueError(
                    "Cannot add provider: cycle detected in the provider graph"
                )
            if id(current) in visited:
                continue
            visited.add(id(current))
            if isinstance(current, AggregateProvider):
                pending.extend(current.providers)
            elif isinstance(current, FastMCPProvider):
                pending.append(current.server)
            elif isinstance(current, _WrappedProvider):
                pending.append(current._inner)

    def _validate_provider_extensions(self, provider: Provider) -> None:
        """Require a provider's bundles in every active runtime using this aggregate."""
        if not self._extension_scopes:
            return
        required = {e.identifier for e in provider.required_extensions()}
        for scope in self._extension_scopes:
            missing = required - scope.available
            if missing:
                raise RuntimeError(
                    f"Cannot use {provider!r}: extensions {sorted(missing)!r} "
                    "are unavailable in a running server using this provider. "
                    "Its lifespan has already started. "
                    "Finish composing providers before serving."
                )

    def _raises_on_provider_error(self) -> bool:
        """Whether a failing provider fails the aggregate operation.

        The global setting is read on every call so it can be toggled at runtime.
        """
        return (
            self.provider_error_strategy == "raise"
            or fastmcp.settings.mounted_components_raise_on_load_error
        )

    def _collect_list_results(
        self, results: list[Sequence[T] | BaseException], operation: str
    ) -> list[T]:
        """Collect successful list results, logging any exceptions.

        Emits a warning when the same MCP identity is returned by more than
        one provider — surfaces composition mistakes to the server author.
        This is always a warning: cross-provider collisions happen at runtime
        (sometimes dynamically), so an errorable/strict mode would give the
        author no way to react and would crash list calls in production.
        """
        collected: list[T] = []
        # FastMCPComponent.key encodes type, identifier, and version —
        # so version variants of the same component are NOT reported as
        # collisions (matching _get_highest_version_result behavior).
        seen_keys: dict[str, int] = {}
        # Identity without the version -> {versioned?: first provider index}.
        # One server refuses to mix the two under one identity; across
        # providers nothing does, so it is warned about once per identity.
        seen_versioning: dict[str, dict[bool, int]] = {}
        for i, result in enumerate(results):
            if isinstance(result, BaseException):
                if self._raises_on_provider_error():
                    raise result
                logger.warning(
                    f"Error during {operation} from provider "
                    f"{self.providers[i]}: {result}"
                )
                continue
            for item in result:
                if isinstance(item, FastMCPComponent):
                    item = _with_provider_path(item, i)
                key = getattr(item, "key", None)
                if key is not None:
                    first = seen_keys.setdefault(key, i)
                    if first != i:
                        logger.warning(
                            f"Duplicate {operation} component {key!r} "
                            f"from provider {self.providers[i]} "
                            f"(first seen from provider {self.providers[first]})"
                        )
                    if operation != "get_tasks":
                        self._warn_version_mix(key, item, i, seen_versioning)
                collected.append(item)
        return collected

    def _warn_version_mix(
        self,
        key: str,
        item: object,
        index: int,
        seen: dict[str, dict[bool, int]],
    ) -> None:
        """Warn once when one identity is versioned in one provider only."""
        version = getattr(item, "version", None)
        # The key always ends "@{version}" (an empty version keys like none),
        # so this leaves the identity, e.g. "tool:calc".
        identity = key.removesuffix(version or "").removesuffix("@")
        by_kind = seen.setdefault(identity, {})
        versioned = bool(version)
        by_kind.setdefault(versioned, index)
        other = by_kind.get(not versioned)
        if other is None or other == index or identity in self._warned_version_mix:
            return
        self._warned_version_mix.add(identity)
        versioned_in, unversioned_in = (index, other) if versioned else (other, index)
        logger.warning(
            f"Component {identity!r} is versioned in provider "
            f"{self.providers[versioned_in]} and unversioned in provider "
            f"{self.providers[unversioned_in]}. A request for a version the "
            "versioned one lacks can run the unversioned one, which is not "
            "listed. Give the mounted server a namespace, or version both."
        )

    def _get_highest_version_result(
        self,
        results: list[FastMCPComponent | None | BaseException],
        operation: str,
    ) -> FastMCPComponent | None:
        """Get the highest version from successful non-None results.

        Used for versioned components where we want the highest version
        across all providers rather than the first match.
        """
        valid: list[FastMCPComponent] = []
        for i, result in enumerate(results):
            if isinstance(result, BaseException):
                if not isinstance(result, NotFoundError):
                    if self._raises_on_provider_error():
                        raise result
                    logger.warning(
                        f"Error during {operation} from provider "
                        f"{self.providers[i]}: {result}"
                    )
                continue
            if result is not None:
                valid.append(_with_provider_path(result, i))
        if not valid:
            return None
        return max(valid, key=version_sort_key)

    def __repr__(self) -> str:
        return f"AggregateProvider(providers={self.providers!r})"

    # -------------------------------------------------------------------------
    # Tools
    # -------------------------------------------------------------------------

    async def _list_tools(self) -> Sequence[Tool]:
        """List all tools from all providers."""
        results = await gather(
            (p.list_tools() for p in self.providers),
            return_exceptions=True,
        )
        return self._collect_list_results(results, "list_tools")

    async def _get_tool(
        self, name: str, version: VersionSpec | None = None
    ) -> Tool | None:
        """Get tool by name from providers."""
        results = await gather(
            (p.get_tool(name, version) for p in self.providers),
            return_exceptions=True,
        )
        return self._get_highest_version_result(results, f"get_tool({name!r})")  # type: ignore[return-value]  # ty:ignore[invalid-argument-type, invalid-explicit-return]

    async def get_app_tool(self, app_name: str, tool_name: str) -> Tool | None:
        """Query all child providers for an app tool."""
        results = await gather(
            (p.get_app_tool(app_name, tool_name) for p in self.providers),
            return_exceptions=True,
        )
        for i, r in enumerate(results):
            if isinstance(r, BaseException):
                if self._raises_on_provider_error():
                    raise r
                continue
            if r is not None:
                return _with_provider_path(r, i)
        return None

    async def _get_tool_by_hash(self, tool_hash: str, tool_name: str) -> Tool | None:
        """Query all child providers for a tool matching a hash.

        Each child applies its own transforms, so a child that hides the tool
        does not answer.

        The hash identifies a tool by app name and registered name, with no
        mount-point component, so composing one app into two branches yields
        two distinct tools claiming the same identity. That is ambiguous
        rather than resolvable: picking either one silently routes a UI's
        call into the wrong branch. Raise instead.

        An ambiguity raised by a child is a verdict, not a provider failure,
        so it propagates whatever the error strategy is. Swallowing it would
        turn a duplicated app into "unknown tool", which sends whoever hits
        it looking for a missing registration instead of a duplicate one.
        """
        results = await gather(
            (p.get_tool_by_hash(tool_hash, tool_name) for p in self.providers),
            return_exceptions=True,
        )
        matches: list[Tool] = []
        for i, r in enumerate(results):
            if isinstance(r, BaseException):
                if isinstance(r, ToolError) or self._raises_on_provider_error():
                    raise r
                continue
            if r is not None:
                matches.append(_with_provider_path(r, i))

        if not matches:
            return None
        if len(matches) > 1:
            raise ToolError(
                f"Ambiguous app tool {tool_name!r}: {len(matches)} components share "
                f"the identity {tool_hash!r}. The same app is composed more than "
                f"once, so this call cannot be routed to a single tool."
            )
        return matches[0]

    # -------------------------------------------------------------------------
    # Resources
    # -------------------------------------------------------------------------

    async def _list_resources(self) -> Sequence[Resource]:
        """List all resources from all providers."""
        results = await gather(
            (p.list_resources() for p in self.providers),
            return_exceptions=True,
        )
        return self._collect_list_results(results, "list_resources")

    async def _get_resource(
        self, uri: str, version: VersionSpec | None = None
    ) -> Resource | None:
        """Get resource by URI from providers."""
        results = await gather(
            (p.get_resource(uri, version) for p in self.providers),
            return_exceptions=True,
        )
        return self._get_highest_version_result(results, f"get_resource({uri!r})")  # type: ignore[return-value]  # ty:ignore[invalid-argument-type, invalid-explicit-return]

    # -------------------------------------------------------------------------
    # Resource Templates
    # -------------------------------------------------------------------------

    async def _list_resource_templates(self) -> Sequence[ResourceTemplate]:
        """List all resource templates from all providers."""
        results = await gather(
            (p.list_resource_templates() for p in self.providers),
            return_exceptions=True,
        )
        return self._collect_list_results(results, "list_resource_templates")

    async def _get_resource_template(
        self, uri: str, version: VersionSpec | None = None
    ) -> ResourceTemplate | None:
        """Get resource template by URI from providers."""
        results = await gather(
            (p.get_resource_template(uri, version) for p in self.providers),
            return_exceptions=True,
        )
        return self._get_highest_version_result(
            list(results), f"get_resource_template({uri!r})"
        )  # type: ignore[return-value]  # ty:ignore[invalid-explicit-return]

    # -------------------------------------------------------------------------
    # Prompts
    # -------------------------------------------------------------------------

    async def _list_prompts(self) -> Sequence[Prompt]:
        """List all prompts from all providers."""
        results = await gather(
            (p.list_prompts() for p in self.providers),
            return_exceptions=True,
        )
        return self._collect_list_results(results, "list_prompts")

    async def _get_prompt(
        self, name: str, version: VersionSpec | None = None
    ) -> Prompt | None:
        """Get prompt by name from providers."""
        results = await gather(
            (p.get_prompt(name, version) for p in self.providers),
            return_exceptions=True,
        )
        return self._get_highest_version_result(results, f"get_prompt({name!r})")  # type: ignore[return-value]  # ty:ignore[invalid-argument-type, invalid-explicit-return]

    # -------------------------------------------------------------------------
    # Tasks
    # -------------------------------------------------------------------------

    async def get_tasks(self) -> Sequence[FastMCPComponent]:
        """Get all task-eligible components from all providers."""
        results = await gather(
            (p.get_tasks() for p in self.providers),
            return_exceptions=True,
        )
        components = self._collect_list_results(results, "get_tasks")
        return await self._apply_task_transforms(components)

    # -------------------------------------------------------------------------
    # Lifecycle
    # -------------------------------------------------------------------------

    @asynccontextmanager
    async def lifespan(self) -> AsyncGenerator[None, None]:
        """Combine lifespans of all providers."""
        from fastmcp.server.dependencies import get_server

        # An aggregate can be shared by independent running servers. A new
        # provider's extensions must be available in every active runtime;
        # mutating the aggregate must not bypass FastMCP.add_provider's guard.
        try:
            root = get_server()
        except RuntimeError:
            root = None
            available = frozenset(e.identifier for e in self.required_extensions())
        else:
            available = frozenset(root._extensions)
        async with AsyncExitStack() as stack:
            # FastMCP tracks the entire tree before extension lifespans start.
            # Keep direct aggregate lifespan usage protected as well.
            if root is None or not any(
                scope.root is root for scope in self._extension_scopes
            ):
                stack.enter_context(self._extension_runtime(available, root=root))
            for p in self.providers:
                self._validate_provider_extensions(p)
                await stack.enter_async_context(p.lifespan())
            yield

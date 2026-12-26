"""Authorization middleware for FastMCP.

This module provides middleware-based authorization using callable auth checks.
AuthMiddleware applies auth checks globally to all components on the server.

Example:
    ```python
    from fastmcp import FastMCP
    from fastmcp.server.auth import require_scopes, restrict_tag
    from fastmcp.server.middleware import AuthMiddleware

    # Require specific scope for all components
    mcp = FastMCP(middleware=[
        AuthMiddleware(auth=require_scopes("api"))
    ])

    # Tag-based: components tagged "admin" require "admin" scope
    mcp = FastMCP(middleware=[
        AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"]))
    ])
    ```
"""

from __future__ import annotations

import logging
from collections.abc import Awaitable, Callable, Mapping, Sequence
from typing import Any, TypeVar

import mcp_types as mt

from fastmcp.exceptions import AuthorizationError, InsufficientScopeError
from fastmcp.prompts.base import Prompt, PromptResult
from fastmcp.resources.base import Resource, ResourceResult
from fastmcp.resources.template import ResourceTemplate
from fastmcp.server.dependencies import get_access_token
from fastmcp.server.middleware.middleware import (
    CallNext,
    Middleware,
    MiddlewareContext,
)
from fastmcp.server.providers.addressing import parse_hashed_backend_name
from fastmcp.tools.base import Tool, ToolResult
from fastmcp.utilities.authorization import (
    AuthCheck,
    AuthContext,
    run_auth_checks,
    run_auth_checks_with_shortfall,
    scope_requirements,
)
from fastmcp.utilities.components import FastMCPComponent
from fastmcp.utilities.versions import VersionSpec

logger = logging.getLogger(__name__)


def _requested_version(meta: Mapping[str, Any] | None) -> VersionSpec | None:
    # SDK v2: request `_meta` is a plain dict (the `Meta` type alias), not the
    # old `RequestParams.Meta` nested model.
    if not meta:
        return None

    fastmcp_meta = meta.get("fastmcp")
    if not isinstance(fastmcp_meta, dict):
        return None

    version = fastmcp_meta.get("version")
    if isinstance(version, str):
        return VersionSpec(eq=version)

    if isinstance(version, dict):
        gte = version.get("gte")
        lt = version.get("lt")
        eq = version.get("eq")

        if not all(value is None or isinstance(value, str) for value in (gte, lt, eq)):
            return None

        return VersionSpec(gte=gte, lt=lt, eq=eq)

    return None


_ParamsT = TypeVar(
    "_ParamsT",
    mt.CallToolRequestParams,
    mt.ReadResourceRequestParams,
    mt.GetPromptRequestParams,
)


_AUTH_PINNED = "auth_pinned"
"""Marks a version an `AuthMiddleware` chose, as opposed to one the caller named."""


async def _pin_listed_version(
    context: MiddlewareContext[_ParamsT],
    listed_version: Callable[[], Awaitable[VersionSpec | None]],
) -> MiddlewareContext[_ParamsT]:
    """Pin the version the caller's list shows when the request names none.

    A request without a version resolves to the highest version, but the
    list hooks show the highest version the caller may use. When those
    differ, the request carries the listed version from here on, so this
    check, every later middleware, and the core path all use that version.
    Each `AuthMiddleware` chooses from inside the chain, counting only itself
    and the ones before it, so checks that depend on context set by earlier
    middleware see that context. A later one may lower a version an earlier
    one chose, but never a version the caller named.
    """
    fastmcp_meta = (context.message.meta or {}).get("fastmcp")
    chosen_by_auth = isinstance(fastmcp_meta, dict) and bool(
        fastmcp_meta.get(_AUTH_PINNED)
    )
    if _requested_version(context.message.meta) is not None and not chosen_by_auth:
        return context
    version = await listed_version()
    if version is None:
        return context
    meta: dict[str, Any] = dict(context.message.meta or {})
    meta["fastmcp"] = {
        **(fastmcp_meta if isinstance(fastmcp_meta, dict) else {}),
        "version": version.eq,
        _AUTH_PINNED: True,
    }
    return context.copy(message=context.message.model_copy(update={"meta": meta}))


class AuthMiddleware(Middleware):
    """Global authorization middleware using callable checks.

    This middleware applies auth checks to all components (tools, resources,
    prompts) on the server. It uses the same callable API as component-level
    auth checks.

    The middleware:
    - Filters tools/resources/prompts from list responses based on auth checks
    - Checks auth before tool execution, resource read, and prompt render
    - Skips all auth checks for STDIO transport (no OAuth concept)

    Args:
        auth: A single auth check function or list of check functions.
            All checks must pass for authorization to succeed (AND logic).

    Example:
        ```python
        from fastmcp import FastMCP
        from fastmcp.server.auth import require_scopes

        # Require specific scope for all components
        mcp = FastMCP(middleware=[AuthMiddleware(auth=require_scopes("api"))])

        # Multiple scopes (AND logic)
        mcp = FastMCP(middleware=[
            AuthMiddleware(auth=require_scopes("read", "api"))
        ])
        ```
    """

    def __init__(self, auth: AuthCheck | list[AuthCheck]) -> None:
        self.auth = auth

    async def allows(self, component: FastMCPComponent) -> bool:
        """Whether this middleware's list hooks would show `component`.

        The server uses this to pick the version a request that names none
        runs: the one the caller sees listed.
        """
        from fastmcp.server.context import _current_transport

        if _current_transport.get() == "stdio":
            return True
        ctx = AuthContext(token=get_access_token(), component=component)
        try:
            return await run_auth_checks(self.auth, ctx)
        except AuthorizationError:
            return False

    async def on_request(
        self,
        context: MiddlewareContext[Any],
        call_next: CallNext[Any, Any],
    ) -> Any:
        """Answer completion for a denied reference like an unknown one."""
        if context.method != "completion/complete" or await self._may_complete(context):
            return await call_next(context)
        # The result envelope differs by protocol era, so keep the one the
        # server builds and drop only the suggestions.
        result = await call_next(context)
        if isinstance(result, Mapping):
            return {**result, "completion": {"values": []}}
        return result

    async def _may_complete(self, context: MiddlewareContext[Any]) -> bool:
        from fastmcp.server.context import _current_transport

        if _current_transport.get() == "stdio":
            return True
        message = context.message
        ref = message.get("ref") if isinstance(message, Mapping) else None
        if not isinstance(ref, Mapping) or context.fastmcp_context is None:
            return False
        ref_type = str(ref.get("type"))
        key = str(ref.get("name") if ref_type == "ref/prompt" else ref.get("uri"))
        component = await context.fastmcp_context.fastmcp._completion_target(
            ref_type, key
        )
        if component is None:
            # Unknown or already hidden; the server answers empty.
            return True
        try:
            return await run_auth_checks(
                self.auth, AuthContext(token=get_access_token(), component=component)
            )
        except AuthorizationError:
            return False

    def _chain_shortfall(
        self,
        own_missing: list[str],
        ctx: AuthContext,
        server: Any,
    ) -> list[str]:
        """Widen this middleware's shortfall to cover the rest of the chain.

        Scope requirements are commonly split across several `AuthMiddleware`
        instances (the tag-based configuration does exactly this). Raising as
        soon as the first one finds a shortfall means the middleware further in
        never runs, so a caller told only the outer scope would obtain it, retry,
        and be denied for the next — the same non-convergent loop that reporting
        a union within one middleware avoids.

        Sibling requirements are read without evaluating them: `scope_requirements`
        is a pure comparison against the token and component. Only the layers the
        request would actually reach next may contribute, so the walk starts after
        this middleware and stops at the first one whose requirements cannot be
        read — a layer holding an opaque check is an unverified gate, and anything
        at or beyond it might be unreachable for reasons that have nothing to do
        with scopes. Disclosing those requirements would leak what sits behind a
        policy the request never passed.

        Layers *before* this one are already known to have passed, so they neither
        block the walk nor contribute anything. This middleware's own shortfall
        always counts: the request demonstrably reached it.

        The result is therefore complete when the reachable chain is scope-only,
        and deliberately partial otherwise — never a disclosure past an
        unevaluated gate.
        """
        middleware = getattr(server, "middleware", None)
        if not isinstance(middleware, list):
            return own_missing

        position = next(
            (i for i, mw in enumerate(middleware) if mw is self),
            None,
        )
        if position is None:
            return own_missing

        missing = set(own_missing)
        for mw in middleware[position + 1 :]:
            if not isinstance(mw, AuthMiddleware):
                continue
            sibling = scope_requirements(mw.auth, ctx)
            if sibling is None:
                # An unverified gate. Nothing at or beyond it may contribute.
                break
            missing |= set(sibling)
        return sorted(missing)

    async def on_list_tools(
        self,
        context: MiddlewareContext[mt.ListToolsRequest],
        call_next: CallNext[mt.ListToolsRequest, Sequence[Tool]],
    ) -> Sequence[Tool]:
        """Filter tools/list response based on auth checks."""
        tools = await call_next(context)

        # STDIO has no auth concept, skip filtering
        # Late import to avoid circular import with context.py
        from fastmcp.server.context import _current_transport

        if _current_transport.get() == "stdio":
            return tools

        token = get_access_token()

        authorized_tools: list[Tool] = []
        for tool in tools:
            ctx = AuthContext(token=token, component=tool)
            try:
                if await run_auth_checks(self.auth, ctx):
                    authorized_tools.append(tool)
            except AuthorizationError:
                continue

        return authorized_tools

    async def on_call_tool(
        self,
        context: MiddlewareContext[mt.CallToolRequestParams],
        call_next: CallNext[mt.CallToolRequestParams, ToolResult],
    ) -> ToolResult:
        """Check auth before tool execution."""
        # STDIO has no auth concept, skip enforcement
        # Late import to avoid circular import with context.py
        from fastmcp.server.context import _current_transport

        if _current_transport.get() == "stdio":
            return await call_next(context)

        # Get the tool being called
        tool_name = context.message.name
        fastmcp = context.fastmcp_context
        if fastmcp is None:
            # Fail closed: deny access when context is missing
            logger.warning(
                f"AuthMiddleware: fastmcp_context is None for tool '{tool_name}'. "
                "Denying access for security."
            )
            raise AuthorizationError(
                f"Authorization failed for tool '{tool_name}': missing context"
            )
        context = await _pin_listed_version(
            context, lambda: fastmcp.fastmcp._listed_tool_version(tool_name, upto=self)
        )

        # get_tool returns None both when the tool does not exist and when
        # component-level auth denied access, so the two cases are
        # indistinguishable here. Keep the message ambiguous to avoid
        # disclosing existence of tools the caller is not authorized to see.
        version = _requested_version(context.message.meta)
        tool = await fastmcp.fastmcp.get_tool(tool_name, version=version)
        if tool is None:
            # Core routing retries a failed display-name lookup as a hashed
            # backend name: backend tools callable by apps are addressed as
            # `<hash>_<local_name>` and resolved through `get_tool_by_hash`.
            # Mirror that path so such a tool is authorized as the same
            # component however it was addressed. `get_tool_by_hash` applies
            # the transforms, visibility, enabled state, and component auth
            # a name lookup applies, so a refused tool still resolves to None.
            hashed = parse_hashed_backend_name(tool_name)
            if hashed is not None:
                digest, local_name = hashed
                tool = await fastmcp.fastmcp.get_tool_by_hash(
                    digest, local_name, version=version
                )
        if tool is None:
            raise AuthorizationError(
                f"Authorization failed for tool '{tool_name}': "
                "not found or not authorized"
            )

        # Global auth check
        token = get_access_token()
        ctx = AuthContext(token=token, component=tool)
        authorized, missing = await run_auth_checks_with_shortfall(self.auth, ctx)
        if not authorized:
            if missing:
                missing = self._chain_shortfall(missing, ctx, fastmcp.fastmcp)
                raise InsufficientScopeError(
                    missing,
                    message=(
                        f"Authorization failed for tool '{tool_name}': "
                        f"insufficient scope (required: {', '.join(missing)})"
                    ),
                )
            raise AuthorizationError(
                f"Authorization failed for tool '{tool_name}': insufficient permissions"
            )

        return await call_next(context)

    async def on_list_resources(
        self,
        context: MiddlewareContext[mt.ListResourcesRequest],
        call_next: CallNext[mt.ListResourcesRequest, Sequence[Resource]],
    ) -> Sequence[Resource]:
        """Filter resources/list response based on auth checks."""
        resources = await call_next(context)

        # STDIO has no auth concept, skip filtering
        from fastmcp.server.context import _current_transport

        if _current_transport.get() == "stdio":
            return resources

        token = get_access_token()

        authorized_resources: list[Resource] = []
        for resource in resources:
            ctx = AuthContext(token=token, component=resource)
            try:
                if await run_auth_checks(self.auth, ctx):
                    authorized_resources.append(resource)
            except AuthorizationError:
                continue

        return authorized_resources

    async def on_read_resource(
        self,
        context: MiddlewareContext[mt.ReadResourceRequestParams],
        call_next: CallNext[mt.ReadResourceRequestParams, ResourceResult],
    ) -> ResourceResult:
        """Check auth before resource read."""
        context = await self._pin_resource_version(context)
        await self.check_resource_access(context)
        return await call_next(context)

    async def _pin_resource_version(
        self, context: MiddlewareContext[mt.ReadResourceRequestParams]
    ) -> MiddlewareContext[mt.ReadResourceRequestParams]:
        """Return the read with the version the caller's list shows."""
        from fastmcp.server.context import _current_transport

        fastmcp = context.fastmcp_context
        if _current_transport.get() == "stdio" or fastmcp is None:
            return context
        uri = str(context.message.uri)
        return await _pin_listed_version(
            context,
            lambda: fastmcp.fastmcp._listed_resource_version(uri, upto=self),
        )

    async def check_resource_access(
        self, context: MiddlewareContext[mt.ReadResourceRequestParams]
    ) -> None:
        """Apply the resource policy shared by reads and extension discovery."""
        # STDIO has no auth concept, skip enforcement
        from fastmcp.server.context import _current_transport

        if _current_transport.get() == "stdio":
            return

        # Get the resource being read
        uri = context.message.uri
        fastmcp = context.fastmcp_context
        if fastmcp is None:
            logger.warning(
                f"AuthMiddleware: fastmcp_context is None for resource '{uri}'. "
                "Denying access for security."
            )
            raise AuthorizationError(
                f"Authorization failed for resource '{uri}': missing context"
            )
        if _requested_version(context.message.meta) is not None:
            context = await self._pin_resource_version(context)

        # get_resource/get_resource_template return None both when the resource
        # does not exist and when component-level auth denied access, so the two
        # cases are indistinguishable here. Keep the message ambiguous to avoid
        # disclosing existence of resources the caller is not authorized to see.
        version = _requested_version(context.message.meta)
        component = await fastmcp.fastmcp.get_resource(str(uri), version=version)
        # Without a requested version, only templates and versioned resources
        # need a second lookup to select the version the caller can see.
        if version is None and (component is None or component.version is not None):
            context = await self._pin_resource_version(context)
            version = _requested_version(context.message.meta)
            if version is not None:
                component = await fastmcp.fastmcp.get_resource(
                    str(uri), version=version
                )
        if component is None:
            component = await fastmcp.fastmcp.get_resource_template(
                str(uri),
                version=version,
            )
        if component is None:
            # Prefab renderer resources (`ui://prefab/renderer/<sha256>/
            # renderer.html`, plus legacy per-tool hashed URIs) are synthesized
            # on demand by core `read_resource` rather than stored on a
            # provider, so neither lookup above can see them. Mirror that path
            # so the global checks below run against the component core would
            # actually read.
            from fastmcp.server.providers.prefab_synthesis import (
                synthesize_prefab_resource_by_uri,
            )

            component = await synthesize_prefab_resource_by_uri(
                fastmcp.fastmcp, str(uri)
            )
        if component is None:
            raise AuthorizationError(
                f"Authorization failed for resource '{uri}': "
                "not found or not authorized"
            )

        # Global auth check
        token = get_access_token()
        ctx = AuthContext(token=token, component=component)
        authorized, missing = await run_auth_checks_with_shortfall(self.auth, ctx)
        if not authorized:
            if missing:
                missing = self._chain_shortfall(missing, ctx, fastmcp.fastmcp)
                raise InsufficientScopeError(
                    missing,
                    message=(
                        f"Authorization failed for resource '{uri}': "
                        f"insufficient scope (required: {', '.join(missing)})"
                    ),
                )
            raise AuthorizationError(
                f"Authorization failed for resource '{uri}': insufficient permissions"
            )

    async def on_list_resource_templates(
        self,
        context: MiddlewareContext[mt.ListResourceTemplatesRequest],
        call_next: CallNext[
            mt.ListResourceTemplatesRequest, Sequence[ResourceTemplate]
        ],
    ) -> Sequence[ResourceTemplate]:
        """Filter resource templates/list response based on auth checks."""
        templates = await call_next(context)

        # STDIO has no auth concept, skip filtering
        from fastmcp.server.context import _current_transport

        if _current_transport.get() == "stdio":
            return templates

        token = get_access_token()

        authorized_templates: list[ResourceTemplate] = []
        for template in templates:
            ctx = AuthContext(token=token, component=template)
            try:
                if await run_auth_checks(self.auth, ctx):
                    authorized_templates.append(template)
            except AuthorizationError:
                continue

        return authorized_templates

    async def on_list_prompts(
        self,
        context: MiddlewareContext[mt.ListPromptsRequest],
        call_next: CallNext[mt.ListPromptsRequest, Sequence[Prompt]],
    ) -> Sequence[Prompt]:
        """Filter prompts/list response based on auth checks."""
        prompts = await call_next(context)

        # STDIO has no auth concept, skip filtering
        from fastmcp.server.context import _current_transport

        if _current_transport.get() == "stdio":
            return prompts

        token = get_access_token()

        authorized_prompts: list[Prompt] = []
        for prompt in prompts:
            ctx = AuthContext(token=token, component=prompt)
            try:
                if await run_auth_checks(self.auth, ctx):
                    authorized_prompts.append(prompt)
            except AuthorizationError:
                continue

        return authorized_prompts

    async def on_get_prompt(
        self,
        context: MiddlewareContext[mt.GetPromptRequestParams],
        call_next: CallNext[mt.GetPromptRequestParams, PromptResult],
    ) -> PromptResult:
        """Check auth before prompt render."""
        # STDIO has no auth concept, skip enforcement
        from fastmcp.server.context import _current_transport

        if _current_transport.get() == "stdio":
            return await call_next(context)

        # Get the prompt being rendered
        prompt_name = context.message.name
        fastmcp = context.fastmcp_context
        if fastmcp is None:
            logger.warning(
                f"AuthMiddleware: fastmcp_context is None for prompt '{prompt_name}'. "
                "Denying access for security."
            )
            raise AuthorizationError(
                f"Authorization failed for prompt '{prompt_name}': missing context"
            )
        context = await _pin_listed_version(
            context,
            lambda: fastmcp.fastmcp._listed_prompt_version(prompt_name, upto=self),
        )

        # get_prompt returns None both when the prompt does not exist and when
        # component-level auth denied access, so the two cases are
        # indistinguishable here. Keep the message ambiguous to avoid
        # disclosing existence of prompts the caller is not authorized to see.
        version = _requested_version(context.message.meta)
        prompt = await fastmcp.fastmcp.get_prompt(prompt_name, version=version)
        if prompt is None:
            raise AuthorizationError(
                f"Authorization failed for prompt '{prompt_name}': "
                "not found or not authorized"
            )

        # Global auth check
        token = get_access_token()
        ctx = AuthContext(token=token, component=prompt)
        authorized, missing = await run_auth_checks_with_shortfall(self.auth, ctx)
        if not authorized:
            if missing:
                missing = self._chain_shortfall(missing, ctx, fastmcp.fastmcp)
                raise InsufficientScopeError(
                    missing,
                    message=(
                        f"Authorization failed for prompt '{prompt_name}': "
                        f"insufficient scope (required: {', '.join(missing)})"
                    ),
                )
            raise AuthorizationError(
                f"Authorization failed for prompt '{prompt_name}': insufficient permissions"
            )

        return await call_next(context)

"""How Skills discovery checks a manifest file against the server's reads."""


from __future__ import annotations

from collections.abc import Mapping
from contextlib import suppress
from typing import TYPE_CHECKING

import anyio
import mcp_types

from fastmcp.exceptions import AuthorizationError
from fastmcp.server.context import Context
from fastmcp.server.dependencies import get_context
from fastmcp.server.middleware.middleware import MiddlewareContext
from fastmcp.utilities.versions import version_sort_key

if TYPE_CHECKING:
    from fastmcp.resources.base import Resource
    from fastmcp.resources.template import ResourceTemplate
    from fastmcp.server.server import FastMCP




async def _resolve_read(
    server: FastMCP, uri: str
) -> Resource | ResourceTemplate | None:
    """Return the component a read of `uri` would use, without reading it."""
    resource, exists = await server._lookup_resource(uri)
    if resource is not None or exists:
        # A hidden concrete resource blocks the template, as in reads.
        return resource
    return await server.get_resource_template(uri)




async def _may_read(server: FastMCP, uri: str) -> bool:
    try:
        await server._check_resource_access(uri)
    except AuthorizationError:
        return False
    return True


async def _served_resources(server: FastMCP) -> Mapping[str, Resource]:
    """The resources a read could serve, keyed by URI, from one list call.

    Built once per request and shared by every Skills source in it, so
    `skills/list` stops re-resolving each skill file through the full read
    path. `list_resources(run_middleware=False)` applies the same session
    transforms, enabled filtering, and component auth as `_lookup_resource`,
    without the list-middleware hooks, which reads never consult. When two
    resources share a URI, the one a read would return wins: the highest
    version, with the first provider winning ties.
    """
    context = None
    with suppress(RuntimeError):
        context = get_context()
    if context is None:
        return await _scan_resources(server)
    # Concurrent lookups in one request wait on the same lock, so the scan
    # runs once and every caller sees the same result.
    key = f"_fastmcp_skill_resources:{id(server)}"
    lock = context._request_state.setdefault(f"{key}:lock", anyio.Lock())
    async with lock:
        if key not in context._request_state:
            context._request_state[key] = await _scan_resources(server)
        return context._request_state[key]


async def _scan_resources(server: FastMCP) -> dict[str, Resource]:
    resources: dict[str, Resource] = {}
    for resource in await server.list_resources(run_middleware=False):
        uri = str(resource.uri)
        current = resources.get(uri)
        if current is None or version_sort_key(resource) > version_sort_key(current):
            resources[uri] = resource
    return resources


async def _may_read_resolved(server: FastMCP, uri: str) -> bool:
    """Like `_may_read`, for a URI already known to resolve to a resource.

    A concrete resource at `uri` makes the canonical URI `uri` itself, so
    the lookup `_check_resource_access` would repeat to prove that is
    skipped and only the middleware access check runs.
    """
    try:
        async with Context(fastmcp=server) as ctx:
            context = MiddlewareContext(
                message=mcp_types.ReadResourceRequestParams(uri=uri),
                method="resources/read",
                fastmcp_context=ctx,
            )
            for middleware in server.middleware:
                await middleware.check_resource_access(context)
    except AuthorizationError:
        return False
    return True

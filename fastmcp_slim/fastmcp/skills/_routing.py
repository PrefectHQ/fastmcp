"""How Skills discovery checks a manifest file against the server's reads."""

from __future__ import annotations

from collections import Counter
from collections.abc import Mapping
from typing import TYPE_CHECKING

from fastmcp.exceptions import AuthorizationError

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


async def _may_read(server: FastMCP, uri: str, *, canonical: bool = False) -> bool:
    try:
        await server._check_resource_access(uri, canonical=canonical)
    except AuthorizationError:
        return False
    return True


async def _listed_reads(server: FastMCP) -> Mapping[str, Resource]:
    """Map each URI whose read one resource listing settles to its resource.

    A URI qualifies when exactly one resource is listed there and the caller
    may see it, checked as `_lookup_resource` checks a lookup's result, so a
    read resolves to it with no fallback. A URI listed more than once
    (shadowed or versioned), hidden, or not listed at all (served by a
    template, or by a provider that doesn't list it) is left out, and callers
    resolve it as a read would.
    """
    from fastmcp.server.server import FastMCP, _component_auth_allows
    from fastmcp.server.transforms.visibility import (
        apply_session_transforms,
        is_enabled,
    )

    resources = await super(FastMCP, server).list_resources()
    counts = Counter(str(r.uri) for r in resources)
    unique = [r for r in resources if counts[str(r.uri)] == 1]
    return {
        str(r.uri): r
        for r in await apply_session_transforms(unique)
        if is_enabled(r) and await _component_auth_allows(r)
    }

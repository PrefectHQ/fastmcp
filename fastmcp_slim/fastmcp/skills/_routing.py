"""How Skills discovery checks a manifest file against the server's reads."""

from __future__ import annotations

from collections import Counter
from collections.abc import Mapping, Sequence
from dataclasses import dataclass
from typing import TYPE_CHECKING

from fastmcp.exceptions import AuthorizationError
from fastmcp.utilities.async_utils import gather

if TYPE_CHECKING:
    from fastmcp.resources.base import Resource
    from fastmcp.resources.template import ResourceTemplate
    from fastmcp.server.providers.base import Provider
    from fastmcp.server.server import FastMCP
    from fastmcp.server.transforms import Transform


async def _resolve_read(
    server: FastMCP, uri: str
) -> Resource | ResourceTemplate | None:
    """Return the component a read of `uri` would use, without reading it."""
    resource, exists = await server._lookup_resource(uri)
    if resource is not None or exists:
        # A hidden concrete resource blocks the template, as in reads.
        return resource
    return await server.get_resource_template(uri)


async def _may_read(
    server: FastMCP, uri: str, component: Resource | ResourceTemplate | None
) -> bool:
    """Whether access checks let this caller read `uri`, served by `component`."""
    from fastmcp.resources.base import Resource

    # A resource is read at its own URI; a template may respell or forward it,
    # so the access check resolves it first.
    canonical = isinstance(component, Resource)
    try:
        await server._check_resource_access(uri, canonical=canonical)
    except AuthorizationError:
        return False
    return True


def _changes_lookups(transform: Transform) -> bool:
    from fastmcp.server.transforms import Transform

    return type(transform).get_resource is not Transform.get_resource


def _look_up_as_they_list(transforms: Sequence[Transform]) -> bool:
    """Whether transforms that change lookups change listings the same way."""
    from fastmcp.server.transforms import Visibility
    from fastmcp.server.transforms.version_filter import VersionFilter

    return all(
        type(t) in (Visibility, VersionFilter)
        for t in transforms
        if _changes_lookups(t)
    )


async def _transform_as_lookup(
    resources: Sequence[Resource], transforms: Sequence[Transform]
) -> Sequence[Resource]:
    """Transform a listing as a lookup would, skipping list-only changes."""
    for transform in filter(_changes_lookups, transforms):
        resources = await transform.list_resources(resources)
    return resources


def _serves_only_what_it_lists(provider: Provider) -> bool:
    """Whether `provider` answers a resource lookup only for what it lists.

    The base lookup filters the provider's own listing; `LocalProvider` and
    `SkillManifestProvider` look up the same components they list, unless a
    subclass changes one side. Any other lookup may serve unlisted URIs.
    """
    from fastmcp.server.providers.base import Provider
    from fastmcp.server.providers.local_provider import LocalProvider
    from fastmcp.skills.provider import SkillManifestProvider

    cls = type(provider)
    if cls.get_resource is not Provider.get_resource:
        return False
    if not _look_up_as_they_list(provider.transforms):
        return False
    if cls._get_resource is Provider._get_resource:
        return True
    return any(
        cls._get_resource is known._get_resource
        and cls._list_resources is known._list_resources
        for known in (LocalProvider, SkillManifestProvider)
    )


async def _list_served(provider: Provider) -> Sequence[Resource] | None:
    """List every resource `provider` serves, or None if it may serve others."""
    if not _serves_only_what_it_lists(provider):
        return None
    return await _transform_as_lookup(
        await provider._list_resources(), provider.transforms
    )


@dataclass(frozen=True)
class _ListedReads:
    """The reads one resource listing settles, shared by a whole `skills/list`."""

    resources: Mapping[str, Resource]
    # Providers that may serve a URI they don't list, so every `get` asks them.
    others: Sequence[Provider]

    async def get(self, uri: str) -> Resource | None:
        """Return the resource a read of `uri` uses, or None if unsettled."""
        from fastmcp.server.server import _component_auth_allows

        resource = self.resources.get(uri)
        if resource is None or not await _component_auth_allows(resource):
            return None
        if self.others:
            answers = await gather(
                (p.get_resource(uri, None) for p in self.others),
                return_exceptions=True,
            )
            if any(answer is not None for answer in answers):
                return None
        return resource


async def _listed_reads(server: FastMCP) -> _ListedReads:
    """Map each URI whose read one resource listing settles to its resource.

    A URI qualifies when exactly one resource is listed there and the caller
    may see it, checked as `_lookup_resource` checks a lookup's result, so a
    read resolves to it with no fallback. A URI listed more than once
    (shadowed or versioned), hidden, or not listed at all (served by a
    template, or by a provider that doesn't list it) is left out, and callers
    resolve it as a read would.

    A provider that may answer a lookup for a URI it doesn't list, such as a
    mounted server, can shadow a listed resource. It isn't listed: `get` asks
    it about each URI, and checks the resource's own auth. When the server's
    own lookup may differ from its listing, the map is empty and every URI is
    resolved as a read.
    """
    from fastmcp.server.server import FastMCP
    from fastmcp.server.transforms.visibility import (
        apply_session_transforms,
        is_enabled,
    )

    custom_lookup = type(server)._get_resource is not FastMCP._get_resource
    if custom_lookup or not _look_up_as_they_list(server.transforms):
        return _ListedReads({}, ())
    served = await gather(
        (_list_served(p) for p in server.providers), return_exceptions=True
    )
    others = [
        p
        for p, listing in zip(server.providers, served, strict=True)
        if listing is None
    ]
    listings = [() if listing is None else listing for listing in served]
    resources = await _transform_as_lookup(
        server._collect_list_results(listings, "list_resources"), server.transforms
    )
    counts = Counter(str(r.uri) for r in resources)
    unique = [r for r in resources if counts[str(r.uri)] == 1]
    shown = await apply_session_transforms(unique)
    return _ListedReads({str(r.uri): r for r in shown if is_enabled(r)}, others)

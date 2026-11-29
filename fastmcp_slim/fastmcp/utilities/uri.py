"""Helpers for resource URI validation and normalization."""

from __future__ import annotations

from typing import Annotated
from urllib.parse import urlsplit

from pydantic import AnyUrl, TypeAdapter, UrlConstraints

_ResourceUrl = Annotated[AnyUrl, UrlConstraints(host_required=False)]
_resource_url_adapter: TypeAdapter[AnyUrl] = TypeAdapter(_ResourceUrl)


def resource_uri_str(uri: AnyUrl | str) -> str:
    """Validate a resource URI and return the string to store or send.

    Most values are normalized through ``AnyUrl`` so HTTP host casing, trailing
    slashes, and empty-authority ``file:`` aliases stay consistent. A ``file:``
    URI with a host and either no path or a path that starts with ``//`` is
    kept as written: ``AnyUrl`` would lowercase a name like ``README.md``,
    append ``/``, or collapse the empty path segment used by namespaced
    ``file://host//path`` URIs.
    """
    if not isinstance(uri, str):
        return str(uri)
    validated = _resource_url_adapter.validate_python(uri)
    parsed = urlsplit(uri)
    if (
        parsed.scheme == "file"
        and parsed.netloc
        and (parsed.path == "" or parsed.path.startswith("//"))
    ):
        return uri
    return str(validated)

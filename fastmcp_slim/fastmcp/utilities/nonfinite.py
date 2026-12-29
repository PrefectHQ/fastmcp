"""Find floats that JSON cannot represent."""

from __future__ import annotations

import math
from typing import Any, NamedTuple

import pydantic_core


class NonFinite(NamedTuple):
    """A NaN or Infinity, and where it was found."""

    path: str
    value: float


def find_nonfinite(value: Any, path: str) -> NonFinite | None:
    """Return the first NaN or Infinity in JSON-like data, or None."""
    if isinstance(value, float):
        return None if math.isfinite(value) else NonFinite(path, value)
    if isinstance(value, dict):
        items = ((f"{path}.{key}", item) for key, item in value.items())
    elif isinstance(value, list | tuple):
        items = ((f"{path}[{index}]", item) for index, item in enumerate(value))
    else:
        return None
    for item_path, item in items:
        if found := find_nonfinite(item, item_path):
            return found
    return None


def tool_arguments_to_jsonable(
    name: str, arguments: dict[str, Any] | None
) -> dict[str, Any] | None:
    """Convert a call's arguments to JSON types, refusing NaN and Infinity.

    The MCP SDK would send a non-finite float as null, so the tool would run
    with a value the caller never passed. The options match the SDK's own dump
    of a request, so every other value is sent as before.
    """
    if not arguments:
        return arguments
    # Return the converted arguments instead of only checking them: a generator
    # can be read once.
    converted = pydantic_core.to_jsonable_python(
        arguments, by_alias=True, exclude_none=True, inf_nan_mode="constants"
    )
    for key, value in converted.items():
        if found := find_nonfinite(value, key):
            raise ValueError(
                f"Argument {found.path!r} of tool {name!r} is {found.value!r}; "
                "JSON cannot represent NaN or Infinity"
            )
    return converted

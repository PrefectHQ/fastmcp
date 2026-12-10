"""Deprecated: moved to `fastmcp.utilities.auth_pages`.

The old name read like MCP Apps UI; these are the OAuth sign-in pages.
"""

import warnings

from fastmcp._warnings import FastMCPDeprecationWarning
from fastmcp.utilities.auth_pages import *  # noqa: F403

warnings.warn(
    "fastmcp.utilities.ui was renamed to fastmcp.utilities.auth_pages in FastMCP 4.2 "
    "and will be removed in FastMCP 5; import from fastmcp.utilities.auth_pages instead.",
    FastMCPDeprecationWarning,
    stacklevel=2,
)

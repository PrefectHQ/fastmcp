import importlib
import sys

import pytest

from fastmcp._warnings import FastMCPDeprecationWarning
from fastmcp.utilities import auth_pages


def test_old_ui_module_warns_and_reexports():
    sys.modules.pop("fastmcp.utilities.ui", None)
    with pytest.warns(FastMCPDeprecationWarning, match="fastmcp.utilities.auth_pages"):
        ui = importlib.import_module("fastmcp.utilities.ui")

    assert ui.create_page is auth_pages.create_page
    assert ui.create_secure_html_response is auth_pages.create_secure_html_response
    assert ui.BASE_STYLES is auth_pages.BASE_STYLES

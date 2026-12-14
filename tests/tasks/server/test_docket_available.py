"""The pydocket availability probe and the task runtime's public accessors."""

import pytest

from fastmcp import FastMCP, FastMCPDeprecationWarning
from fastmcp.client import Client


def test_is_docket_available():
    """Test is_docket_available returns True when docket is installed."""
    from fastmcp_tasks.dependencies import is_docket_available

    assert is_docket_available() is True


def test_is_docket_available_false_when_pydocket_too_old(monkeypatch):
    """``is_docket_available()`` must treat pre-0.19.0 pydocket as unavailable.

    Older pydocket versions (e.g. 0.16.x, pulled in transitively by
    packages like prefect) import cleanly but lack the APIs fastmcp
    uses (``docket.dependencies.current_execution``, etc.). Without a
    version floor, the check would report available and then crash at
    runtime. Simulate by forcing ``importlib.metadata`` to report an
    old version.
    """
    import importlib.metadata

    from fastmcp_tasks import dependencies

    original_version = importlib.metadata.version

    def fake_version(name: str) -> str:
        if name == "pydocket":
            return "0.16.6"
        return original_version(name)

    monkeypatch.setattr(dependencies, "_DOCKET_AVAILABLE", None)
    monkeypatch.setattr(importlib.metadata, "version", fake_version)

    assert dependencies.is_docket_available() is False


def test_is_docket_available_false_when_pydocket_not_installed(monkeypatch):
    """``is_docket_available()`` returns False when pydocket is absent."""
    import importlib.metadata

    from fastmcp_tasks import dependencies

    original_version = importlib.metadata.version

    def fake_version(name: str) -> str:
        if name == "pydocket":
            raise importlib.metadata.PackageNotFoundError(name)
        return original_version(name)

    monkeypatch.setattr(dependencies, "_DOCKET_AVAILABLE", None)
    monkeypatch.setattr(importlib.metadata, "version", fake_version)

    assert dependencies.is_docket_available() is False


def test_is_docket_available_false_when_import_broken(monkeypatch):
    """Metadata says installed but ``import docket`` fails — treat as unavailable.

    Catches the broken/partial-install case where ``importlib.metadata``
    still reports a usable version but the package itself isn't actually
    importable (corrupted wheel, sys.path weirdness, etc.). Without the
    import probe, fastmcp would later crash on its first ``from docket
    ...`` instead of falling back gracefully.
    """
    import builtins

    from fastmcp_tasks import dependencies

    original_import = builtins.__import__

    def fake_import(name, *args, **kwargs):
        if name == "docket" or name.startswith("docket."):
            raise ImportError("simulated broken docket install")
        return original_import(name, *args, **kwargs)

    monkeypatch.setattr(dependencies, "_DOCKET_AVAILABLE", None)
    monkeypatch.setattr(builtins, "__import__", fake_import)

    assert dependencies.is_docket_available() is False


def test_core_is_docket_available_is_deprecated():
    from fastmcp_tasks.dependencies import is_docket_available

    from fastmcp.server import dependencies

    with pytest.warns(FastMCPDeprecationWarning, match="fastmcp_tasks.dependencies"):
        probe = dependencies.is_docket_available

    assert probe is is_docket_available


async def test_server_docket_property_is_deprecated():
    mcp = FastMCP("deprecated-docket")

    @mcp.tool()
    def plain() -> str:
        return "ok"

    async with Client(mcp):
        with pytest.warns(FastMCPDeprecationWarning, match="get_docket"):
            assert mcp.docket is None

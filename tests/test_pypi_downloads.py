"""Shaping PyPI download rows and GitHub releases for the status page."""

import importlib.util
from pathlib import Path

import pytest


@pytest.fixture
def downloads():
    spec = importlib.util.spec_from_file_location(
        "pypi_downloads", Path(__file__).parents[1] / "scripts" / "pypi_downloads.py"
    )
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_days_carry_every_line_and_a_total(downloads):
    rows = [
        {"day": "2026-11-30", "line": "3.x", "downloads": "4"},
        {"day": "2026-11-29", "line": "4.x", "downloads": "2"},
        {"day": "2026-11-30", "line": "4.x", "downloads": "1"},
    ]
    assert downloads.group_downloads(rows) == [
        {
            "day": "2026-11-29",
            "total": 2,
            "lines": {"4.x": 2, "3.x": 0, "2.x and older": 0},
        },
        {
            "day": "2026-11-30",
            "total": 5,
            "lines": {"4.x": 1, "3.x": 4, "2.x and older": 0},
        },
    ]


@pytest.mark.parametrize(
    ("name", "title"),
    [
        ("v4.2.6: Turn of Events", "Turn of Events"),
        ("v4.2.6", ""),
        (None, ""),
        ("Turn of Events", "Turn of Events"),
    ],
)
def test_release_title_drops_the_version_prefix(downloads, name, title):
    entry = downloads.release_entry(
        {
            "tag_name": "v4.2.6",
            "name": name,
            "published_at": "2026-11-25T00:40:46Z",
            "prerelease": False,
            "html_url": "https://github.com/PrefectHQ/fastmcp/releases/tag/v4.2.6",
        }
    )
    assert entry["version"] == "4.2.6"
    assert entry["title"] == title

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


def test_versions_line_up_with_the_days(downloads):
    rows = [
        {
            "version": "3.4.7",
            "days": ["2026-11-30", "2026-11-28"],
            "downloads": ["4", "1"],
        },
        {"version": "4.2.6", "days": ["2026-11-30"], "downloads": ["2"]},
    ]
    days = ["2026-11-28", "2026-11-29", "2026-11-30"]
    assert downloads.group_versions(rows, days) == {
        "3.4.7": [1, 0, 4],
        "4.2.6": [0, 0, 2],
    }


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


@pytest.fixture
def stats_export():
    spec = importlib.util.spec_from_file_location(
        "fastmcp_stats_export",
        Path(__file__).parents[1] / "scripts" / "fastmcp_stats_export.py",
    )
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def stats_artifacts(last_day: str) -> dict:
    return {
        "fastmcp-downloads-daily": [
            {
                "day": "2026-12-12",
                "fastmcp": 5,
                "@prefecthq/fastmcp-ts": 1,
                "fastmcp-slim": 9,
            },
            {
                "day": last_day,
                "fastmcp": 7,
                "@prefecthq/fastmcp-ts": 2,
                "fastmcp-slim": 9,
            },
        ],
        "fastmcp-github": [{"day": "2026-12-14", "stars": 3, "contributors": 2}],
    }


def test_stats_keep_only_the_counted_packages(stats_export):
    from datetime import date

    report = stats_export.build(stats_artifacts("2026-12-13"), date(2026, 12, 14))

    assert report["through"] == "2026-12-13"
    assert report["daily"][-1] == {"day": "2026-12-13", "python": 7, "typescript": 2}
    assert report["github"] == {"stars": 3, "contributors": 2}


def test_stale_stats_fail_the_refresh(stats_export):
    from datetime import date

    with pytest.raises(SystemExit, match="fastmcp-stats flow"):
        stats_export.build(stats_artifacts("2026-12-13"), date(2026, 12, 20))

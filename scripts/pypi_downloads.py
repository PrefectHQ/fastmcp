"""Daily fastmcp downloads from PyPI, split by major version, plus GitHub releases.

Download counts come from ClickHouse's public copy of the PyPI download logs
(https://clickhouse.com/blog/clickhouse-pypi-stats), which keeps every day since
late 2024 and the version of each download. pypistats.org keeps only 180 days
and no versions, and BigQuery needs a billed project. The ClickHouse numbers
track pypistats.org's "without mirrors" totals to within a few percent.

Releases are the GitHub releases of PrefectHQ/fastmcp, so the status page can
mark each one on the downloads timeline.

    uv run scripts/pypi_downloads.py --output status-site/downloads.json
"""

import argparse
import json
import os
import re
import urllib.parse
import urllib.request
from datetime import UTC, datetime
from pathlib import Path

SCHEMA = "fastmcp-downloads/1"
CLICKHOUSE = "https://sql-clickhouse.clickhouse.com/?user=demo"
RELEASES = "https://api.github.com/repos/PrefectHQ/fastmcp/releases"
LINES = ("4.x", "3.x", "2.x and older")
QUERY = """
SELECT
    toString(date) AS day,
    multiIf(startsWith(version, '4.'), '4.x', startsWith(version, '3.'), '3.x', '2.x and older') AS line,
    sum(count) AS downloads
FROM pypi.pypi_downloads_per_day_by_version
WHERE project = 'fastmcp'
GROUP BY day, line
ORDER BY day
FORMAT JSONEachRow
"""


def fetch_downloads() -> list[dict]:
    request = urllib.request.Request(
        CLICKHOUSE, data=QUERY.encode(), headers={"User-Agent": "fastmcp-status"}
    )
    with urllib.request.urlopen(request, timeout=120) as response:
        rows = [json.loads(line) for line in response.read().decode().splitlines()]
    return group_downloads(rows)


def group_downloads(rows: list[dict]) -> list[dict]:
    """One entry per day, with every major-version line present."""
    by_day: dict[str, dict[str, int]] = {}
    for row in rows:
        by_day.setdefault(row["day"], dict.fromkeys(LINES, 0))[row["line"]] = int(
            row["downloads"]
        )
    if not by_day:
        raise SystemExit("ClickHouse returned no fastmcp downloads")
    return [
        {"day": day, "total": sum(lines.values()), "lines": lines}
        for day, lines in sorted(by_day.items())
    ]


def fetch_releases() -> list[dict]:
    headers = {"Accept": "application/vnd.github+json", "User-Agent": "fastmcp-status"}
    if token := os.environ.get("GH_TOKEN"):
        headers["Authorization"] = f"Bearer {token}"
    releases = []
    for page in range(1, 20):
        url = f"{RELEASES}?{urllib.parse.urlencode({'per_page': 100, 'page': page})}"
        with urllib.request.urlopen(
            urllib.request.Request(url, headers=headers), timeout=60
        ) as response:
            batch = json.load(response)
        if not batch:
            break
        releases += [
            release_entry(r) for r in batch if not r["draft"] and r["published_at"]
        ]
    return sorted(releases, key=lambda r: r["published_at"])


def release_entry(release: dict) -> dict:
    tag = release["tag_name"]
    # Release names read "v4.2.6: Turn of Events"; keep only the title.
    title = re.sub(rf"^{re.escape(tag)}\s*[:\-–—]\s*", "", release["name"] or "")
    return {
        "version": tag.removeprefix("v"),
        "title": "" if title == tag else title,
        "published_at": release["published_at"],
        "prerelease": release["prerelease"],
        "url": release["html_url"],
    }


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    daily = fetch_downloads()
    report = {
        "schema": SCHEMA,
        "as_of": datetime.now(UTC).isoformat(timespec="seconds"),
        "lines": list(LINES),
        "daily": daily,
        "releases": fetch_releases(),
    }
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(report, separators=(",", ":")) + "\n")
    print(
        f"{len(daily)} days through {daily[-1]['day']}, {len(report['releases'])} releases"
    )


if __name__ == "__main__":
    main()

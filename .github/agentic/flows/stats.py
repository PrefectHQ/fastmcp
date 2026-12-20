"""FastMCP usage stats for the status page. No model runs."""

from __future__ import annotations

import json
import re
import urllib.parse
import urllib.request
from collections import defaultdict
from datetime import UTC, date, datetime, timedelta

from prefect import flow, get_run_logger, task
from prefect.artifacts import create_markdown_artifact, create_table_artifact
from prefect.events import emit_event

# FastMCP usage stats: daily downloads from PyPI and npm, plus GitHub counts. No model runs.
#
# Where the numbers come from:
#
# - PyPI: ClickHouse's public copy of the PyPI download logs (ClickPy,
#   https://clickpy.clickhouse.com/dashboard/fastmcp), which keeps every day since
#   2024-11-30 and the version of each download. It reads the same BigQuery logs
#   that pypistats.org and pepy.tech read, without a billed Google project, and
#   pypistats.org keeps only 180 days.
# - npm: api.npmjs.org's daily download counts for `@prefecthq/fastmcp-ts`. The
#   unscoped `fastmcp` package on npm is someone else's project.
# - GitHub: the repository's stars, forks, watchers, contributors and releases.
#
# The headline total is `fastmcp` on PyPI plus `@prefecthq/fastmcp-ts` on npm. The
# other PyPI packages (`fastmcp-slim`, `fastmcp-tasks`, `fastmcp-remote`,
# `fastmcp-events`) are reported on their own and never added to it: every
# install of `fastmcp` 4.x also downloads `fastmcp-slim`, and the others depend on
# it too, so adding them would count one install two or more times.
#
# Every run recomputes the whole history from the sources, so a missed day fills
# itself in the next day. GitHub counts are only available as of now, so each run's
# counts are kept as a new version of the `fastmcp-github` artifact, which is the
# history of stars and contributors over time.
#
# Each run saves three artifacts, each the latest under its key:
#
# - `fastmcp-stats`: the headline numbers in one readable page;
# - `fastmcp-downloads-daily`: one row per day, one column per package;
# - `fastmcp-github`: today's GitHub counts.
#
# It also emits a `fastmcp.stats.collected` event carrying the headline numbers.
# Nothing here writes to GitHub.

CLICKHOUSE = "https://sql-clickhouse.clickhouse.com/?user=demo"
NPM = "https://api.npmjs.org/downloads/range"
NPM_REGISTRY = "https://registry.npmjs.org"
GITHUB = "https://api.github.com/repos/PrefectHQ/fastmcp"
USER_AGENT = "fastmcp-stats"

PYTHON = "fastmcp"
TYPESCRIPT = "@prefecthq/fastmcp-ts"
# Installed alongside `fastmcp` (or depend on fastmcp-slim), so never summed.
PYPI_COMPANIONS = ("fastmcp-slim", "fastmcp-tasks", "fastmcp-remote", "fastmcp-events")
PYPI_PACKAGES = (PYTHON, *PYPI_COMPANIONS)
LINES = ("4.x", "3.x", "2.x and older")
# npm serves at most 18 months per range request.
NPM_CHUNK_DAYS = 365

PACKAGE_QUERY = """
SELECT toString(date) AS day, project, sum(count) AS downloads
FROM pypi.pypi_downloads_per_day
WHERE project IN ({projects})
GROUP BY day, project
ORDER BY day
FORMAT JSONEachRow
"""
LINE_QUERY = """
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


def _request(url: str, data: bytes | None = None, headers: dict | None = None):
    request = urllib.request.Request(
        url, data=data, headers={"User-Agent": USER_AGENT, **(headers or {})}
    )
    return urllib.request.urlopen(request, timeout=120)


def _clickhouse(query: str) -> list[dict]:
    with _request(CLICKHOUSE, data=query.encode()) as response:
        return [json.loads(line) for line in response.read().decode().splitlines()]


@task(retries=2, retry_delay_seconds=60)
def pypi_daily() -> dict[str, dict[str, int]]:
    """Downloads per day for every PyPI package, plus `fastmcp` by major line."""
    projects = ", ".join(f"'{name}'" for name in PYPI_PACKAGES)
    days: dict[str, dict[str, int]] = defaultdict(dict)
    for row in _clickhouse(PACKAGE_QUERY.format(projects=projects)):
        days[row["day"]][row["project"]] = int(row["downloads"])
    for row in _clickhouse(LINE_QUERY):
        days[row["day"]][f"{PYTHON} {row['line']}"] = int(row["downloads"])
    if not any(PYTHON in counts for counts in days.values()):
        raise RuntimeError("ClickHouse returned no fastmcp downloads")
    return dict(days)


@task(retries=2, retry_delay_seconds=60)
def npm_daily(package: str, through: date) -> dict[str, int]:
    """Downloads per day for an npm package since it was first published."""
    with _request(f"{NPM_REGISTRY}/{package}") as response:
        created = date.fromisoformat(json.load(response)["time"]["created"][:10])
    days: dict[str, int] = {}
    start = created
    while start <= through:
        end = min(start + timedelta(days=NPM_CHUNK_DAYS - 1), through)
        with _request(f"{NPM}/{start}:{end}/{package}") as response:
            for row in json.load(response)["downloads"]:
                days[row["day"]] = int(row["downloads"])
        start = end + timedelta(days=1)
    return days


def _last_page(link_header: str | None) -> int | None:
    match = re.search(r'[?&]page=(\d+)>; rel="last"', link_header or "")
    return int(match.group(1)) if match else None


def _count(path: str, headers: dict) -> int:
    """Number of items behind a paginated GitHub list, read from one request."""
    query = urllib.parse.urlencode({"per_page": 1, "anon": 1})
    with _request(f"{GITHUB}/{path}?{query}", headers=headers) as response:
        last = _last_page(response.headers.get("Link"))
        return last if last is not None else len(json.load(response))


@task(retries=2, retry_delay_seconds=60)
def github_counts(token: str | None) -> dict[str, int]:
    headers = {"Accept": "application/vnd.github+json"}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    with _request(GITHUB, headers=headers) as response:
        repository = json.load(response)
    return {
        "stars": repository["stargazers_count"],
        "forks": repository["forks_count"],
        "watchers": repository["subscribers_count"],
        "contributors": _count("contributors", headers),
        "releases": _count("releases", headers),
    }


def daily_rows(
    pypi: dict[str, dict[str, int]], npm: dict[str, int], through: date
) -> list[dict]:
    """One row per day through `through`, every column present."""
    columns = [PYTHON, *(f"{PYTHON} {line}" for line in LINES), TYPESCRIPT]
    columns += list(PYPI_COMPANIONS)
    rows = []
    for day in sorted(set(pypi) | set(npm)):
        if date.fromisoformat(day) > through:
            continue
        counts = {**pypi.get(day, {}), TYPESCRIPT: npm.get(day, 0)}
        values = {column: counts.get(column, 0) for column in columns}
        combined = values[PYTHON] + values[TYPESCRIPT]
        rows.append({"day": day, **values, "python + typescript": combined})
    return rows


def summarize(rows: list[dict]) -> dict:
    """Headline numbers: lifetime, by year, last 30 days and last full month."""
    combined = "python + typescript"
    last = date.fromisoformat(rows[-1]["day"])
    month_end = last.replace(day=1) - timedelta(days=1)
    if last.month != (last + timedelta(days=1)).month:
        month_end = last  # the last day is itself a month's end
    month = month_end.strftime("%Y-%m")

    def total(column: str, keep=lambda day: True) -> int:
        return sum(row[column] for row in rows if keep(row["day"]))

    def recent(day: str) -> bool:
        return date.fromisoformat(day) > last - timedelta(days=30)

    by_year: dict[str, int] = defaultdict(int)
    for row in rows:
        by_year[row["day"][:4]] += row[combined]
    return {
        "through": last.isoformat(),
        "lifetime": {
            combined: total(combined),
            PYTHON: total(PYTHON),
            TYPESCRIPT: total(TYPESCRIPT),
        },
        "by_year": dict(by_year),
        "last_30_days": {
            combined: total(combined, recent),
            PYTHON: total(PYTHON, recent),
            TYPESCRIPT: total(TYPESCRIPT, recent),
        },
        "last_full_month": {
            "month": month,
            combined: total(combined, lambda day: day.startswith(month)),
        },
        "last_day": {combined: rows[-1][combined]},
        "companions_lifetime": {name: total(name) for name in PYPI_COMPANIONS},
    }


def _n(value: int) -> str:
    return f"{value:,}"


def summary_markdown(summary: dict, github: dict[str, int]) -> str:
    combined = "python + typescript"
    lifetime, recent = summary["lifetime"], summary["last_30_days"]
    month = summary["last_full_month"]
    lines = [
        f"# FastMCP downloads through {summary['through']}",
        "",
        "| | python + typescript | python (`fastmcp`) | typescript (`@prefecthq/fastmcp-ts`) |",
        "|---|---:|---:|---:|",
        f"| lifetime | {_n(lifetime[combined])} | {_n(lifetime[PYTHON])} | {_n(lifetime[TYPESCRIPT])} |",
        f"| last 30 days | {_n(recent[combined])} | {_n(recent[PYTHON])} | {_n(recent[TYPESCRIPT])} |",
        "",
        f"{month['month']}, the last full month: {_n(month[combined])}. "
        f"The last day: {_n(summary['last_day'][combined])}.",
        "",
        "| year | downloads |",
        "|---|---:|",
        *(f"| {year} | {_n(n)} |" for year, n in sorted(summary["by_year"].items())),
        "",
        "## GitHub",
        "",
        "| stars | forks | watchers | contributors | releases |",
        "|---:|---:|---:|---:|---:|",
        "| "
        + " | ".join(
            _n(github[key])
            for key in ("stars", "forks", "watchers", "contributors", "releases")
        )
        + " |",
        "",
        "## Companion packages (not in the totals)",
        "",
        "Installing `fastmcp` also downloads `fastmcp-slim`, and the other packages "
        "depend on it, so these overlap with the totals above.",
        "",
        "| package | lifetime |",
        "|---|---:|",
        *(
            f"| `{name}` | {_n(n)} |"
            for name, n in summary["companions_lifetime"].items()
        ),
        "",
        "PyPI counts come from ClickPy (ClickHouse's public copy of the PyPI logs, "
        "from 2024-11-30); npm counts from api.npmjs.org.",
    ]
    return "\n".join(lines) + "\n"


def _github_token() -> str | None:
    from flows.runtime import secret_sync

    try:
        return secret_sync("fastmcp-triage-gh-token")
    except ValueError:
        return None


@flow(name="fastmcp-stats", log_prints=True)
def fastmcp_stats() -> dict:
    logger = get_run_logger()
    pypi = pypi_daily()
    # Both sources publish a day once it is over; stop at the last day both have.
    pypi_last = max(day for day, counts in pypi.items() if PYTHON in counts)
    yesterday = datetime.now(UTC).date() - timedelta(days=1)
    through = min(date.fromisoformat(pypi_last), yesterday)
    npm = npm_daily(TYPESCRIPT, through)
    github = github_counts(_github_token())

    rows = daily_rows(pypi, npm, through)
    summary = summarize(rows)
    create_markdown_artifact(
        key="fastmcp-stats",
        markdown=summary_markdown(summary, github),
        description="FastMCP downloads and GitHub counts",
    )
    create_table_artifact(
        key="fastmcp-downloads-daily",
        table=rows,
        description="FastMCP downloads per day, one column per package",
    )
    create_table_artifact(
        key="fastmcp-github",
        table=[{"day": datetime.now(UTC).date().isoformat(), **github}],
        description="PrefectHQ/fastmcp GitHub counts as of this run",
    )
    emit_event(
        event="fastmcp.stats.collected",
        resource={"prefect.resource.id": "fastmcp.stats"},
        payload={"summary": summary, "github": github},
    )
    logger.info(
        "%s downloads through %s (%s in the last 30 days), %s stars",
        _n(summary["lifetime"]["python + typescript"]),
        summary["through"],
        _n(summary["last_30_days"]["python + typescript"]),
        _n(github["stars"]),
    )
    return {"summary": summary, "github": github}


if __name__ == "__main__":
    fastmcp_stats()

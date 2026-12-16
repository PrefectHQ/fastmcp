from datetime import date

from flows.fastmcp_stats import (
    PYTHON,
    TYPESCRIPT,
    _last_page,
    daily_rows,
    summarize,
)


def test_rows_fill_missing_columns_and_stop_at_the_last_complete_day():
    pypi = {
        "2026-10-31": {PYTHON: 10, f"{PYTHON} 4.x": 7, "fastmcp-slim": 9},
        "2026-11-01": {PYTHON: 20},
        "2026-11-02": {PYTHON: 99},
    }
    npm = {"2026-10-31": 1, "2026-11-01": 2, "2026-11-02": 3}

    rows = daily_rows(pypi, npm, through=date(2026, 11, 1))

    assert [row["day"] for row in rows] == ["2026-10-31", "2026-11-01"]
    assert rows[0]["python + typescript"] == 11
    assert rows[0]["fastmcp-events"] == 0
    assert rows[1][f"{PYTHON} 4.x"] == 0
    assert rows[1][TYPESCRIPT] == 2


def test_companion_packages_never_reach_the_totals():
    rows = daily_rows(
        {"2026-11-30": {PYTHON: 5, "fastmcp-slim": 1000}},
        {"2026-11-30": 1},
        through=date(2026, 11, 30),
    )
    summary = summarize(rows)

    assert summary["lifetime"]["python + typescript"] == 6
    assert summary["companions_lifetime"]["fastmcp-slim"] == 1000


def test_last_full_month_is_the_month_before_a_partial_one():
    pypi = {
        "2026-11-15": {PYTHON: 4},
        "2026-11-30": {PYTHON: 1},
        "2026-12-01": {PYTHON: 100},
    }
    summary = summarize(daily_rows(pypi, {}, through=date(2026, 12, 1)))
    assert summary["last_full_month"] == {
        "month": "2026-11",
        "python + typescript": 5,
    }

    ended = summarize(daily_rows(pypi, {}, through=date(2026, 11, 30)))
    assert ended["last_full_month"]["month"] == "2026-11"


def test_last_30_days_and_years():
    pypi = {
        "2025-12-31": {PYTHON: 1},
        "2026-01-01": {PYTHON: 2},
        "2026-01-30": {PYTHON: 4},
    }
    summary = summarize(daily_rows(pypi, {}, through=date(2026, 1, 30)))
    assert summary["by_year"] == {"2025": 1, "2026": 6}
    assert summary["last_30_days"]["python + typescript"] == 6


def test_count_reads_the_last_page_link():
    link = (
        '<https://api.github.com/repositories/1/contributors?per_page=1&anon=1&page=2>; rel="next", '
        '<https://api.github.com/repositories/1/contributors?per_page=1&anon=1&page=459>; rel="last"'
    )
    assert _last_page(link) == 459
    assert _last_page(None) is None

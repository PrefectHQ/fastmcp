"""When the goals check looks, what it hands on, and what it does with the answer."""

from datetime import UTC, datetime, timedelta

import pytest

from flows import goals
from flows.plans import Cause

NOW = datetime(2026, 12, 24, 22, tzinfo=UTC)


def history(prs: list[int], issues: int = 50) -> dict:
    """Hourly counts ending now."""
    return {
        "goals": {
            "issues": {"goal": 100, "slack": 0},
            "prs": {"goal": 10, "slack": 2},
        },
        "samples": [
            {
                "at": (NOW - timedelta(hours=len(prs) - 1 - i)).isoformat(),
                "source": "live",
                "issues": {"open": issues},
                "prs": {"open": count},
            }
            for i, count in enumerate(prs)
        ],
        "daily": [],
    }


def item(number: int, *, pr: bool = True, login: str = "ada", **extra) -> dict:
    return {
        "number": number,
        "title": f"Item {number}",
        "body": "",
        "state": "open",
        "user": {"login": login, "type": "User"},
        "author_association": "NONE",
        "labels": [],
        "created_at": f"2026-12-{number:02}T00:00:00Z",
        "updated_at": "2026-12-20T00:00:00Z",
        **({"pull_request": {}} if pr else {}),
        **extra,
    }


def queue(**groups: list[int]) -> dict:
    return {
        "groups": [
            {
                "id": name.replace("_", "-"),
                "owner": "maintainer",
                "label": name,
                "action": "act",
                "items": [{"n": n, "since": "2026-12-20T00:00:00Z"} for n in numbers],
            }
            for name, numbers in groups.items()
        ]
    }


def cause(numbers: list[int], action: str = "revisit") -> Cause:
    return Cause.model_validate(
        {
            "kind": "nobody_deciding",
            "numbers": numbers,
            "what": "are drafts that nobody reads.",
            "step": "The backlog pass decides them.",
            "evidence": "Untouched since December 8.",
            "action": action,
        }
    )


def context(items: list[dict], groups: dict, records: dict | None = None) -> dict:
    found = history([70] * 13)
    over = goals.missed(found, NOW)
    return goals.gather(over, found, groups, items, items, records or {}, [], NOW)


@pytest.mark.parametrize(
    ("prs", "over"),
    [
        ([12] * 13, False),  # within the slack
        ([13] * 13, True),
        ([10] * 11 + [40, 40], False),  # a burst that just arrived
        ([40] * 12 + [9], False),  # cleared this hour
        ([40] * 6 + [11] + [40] * 6, True),  # one dip doesn't reset it
    ],
)
def test_a_goal_is_missed_only_when_it_has_been_for_most_of_the_window(prs, over):
    assert ("prs" in goals.missed(history(prs), NOW)) is over


def test_a_miss_is_dated_from_when_the_count_last_went_over():
    found = goals.missed(history([8, 9] + [20] * 12), NOW)
    assert found["prs"]["since"] == (NOW - timedelta(hours=11)).isoformat()
    assert goals.missed(history([20] * 13), NOW)["prs"]["since"] is None


def test_one_finding_covers_a_miss_until_something_changes():
    counts = history([20] * 48)
    over = goals.missed(counts, NOW)

    def why(hours: int, missed: dict, seen: dict = counts) -> str | None:
        last = {"at": (NOW - timedelta(hours=hours)).isoformat(), "missed": missed}
        return goals.why_now(over, last, seen, NOW)

    same = {"prs": {"open": 20, "goal": 10}}
    assert goals.why_now({}, None, counts, NOW) is None
    assert goals.why_now(over, None, counts, NOW)
    assert why(2, same) is None
    assert why(30, same) is None
    assert why(73, same)
    assert why(2, {"issues": {"open": 120, "goal": 100}})
    grown = {"prs": {"open": 17, "goal": 10}}
    assert why(30, grown)
    assert why(2, grown) is None  # never twice in a day for the same goal
    assert why(30, same, history([20] * 30 + [9] + [20] * 17))


def test_security_items_are_counted_but_never_named():
    secret = item(3, labels=[{"name": "security"}], login="mallory")
    found = context([item(1), secret], queue(drafts=[1]))
    assert found["security_items_left_out"] == 1
    assert [row["number"] for row in found["items"]] == [1]
    assert "mallory" not in str(found)


def test_only_undecided_items_can_go_back_to_the_backlog_pass():
    judged = {
        "at": "2026-12-21T00:00:00Z",
        "item_updated_at": "2026-12-20T00:00:00Z",
        "verdict": "WAIT",
    }
    found = context(
        [item(1), item(2), item(3), item(4, login="x[bot]"), item(5)],
        queue(drafts=[1, 2, 4], batch_ready=[3], on_hold=[5]),
        {2: judged},
    )
    # 2 was judged and hasn't changed, 3 is the fix batch's, 5 is on hold.
    assert found["can_revisit"] == [1]
    causes = goals.settle([cause([5, 3, 2, 1])], found)
    assert goals.revisits(causes, found) == [1]
    kept = goals.settle([cause([1], "maintainer")], found)
    assert goals.revisits(kept, found) == []


def test_revisits_are_bounded_and_oldest_first():
    items = [item(n) for n in range(1, 25)]
    found = context(items, queue(drafts=list(range(1, 25))))
    causes = goals.settle([cause(list(range(24, 0, -1)))], found)
    assert goals.revisits(causes, found) == list(range(1, 17))


def test_each_item_is_counted_once_and_only_if_it_is_open():
    found = context([item(1), item(2), item(3)], queue(drafts=[1, 2, 3]))
    settled = goals.settle([cause([1, 999]), cause([1, 2, 2])], found)
    assert [row["numbers"] for row in settled] == [[1], [2]]
    with pytest.raises(ValueError, match="No cause"):
        goals.settle([cause([999])], found)


def test_the_message_counts_the_items_itself():
    found = context([item(n) for n in range(1, 16)], queue(drafts=[1]))
    causes = goals.settle([cause(list(range(1, 9)))], found)
    text = goals.message(found, causes, [1])
    assert text.splitlines() == [
        "*Open PRs: 15, and the goal is 10.* It has been over for as long as we "
        "have counts.",
        "• 8 PRs are drafts that nobody reads. The backlog pass decides them. ("
        + ", ".join(
            f"<https://github.com/PrefectHQ/fastmcp/issues/{n}|#{n}>"
            for n in range(1, 7)
        )
        + " and 2 more)",
        "• 7 others with no shared cause.",
        "Triage is judging 1 of these again now.",
    ]


def test_arrivals_show_who_opened_the_most_and_what_is_left():
    rows = goals.arrivals(
        [
            item(23, login="flood"),
            item(24, login="flood", state="closed"),
            item(2, login="ada", pr=False),
        ],
        NOW,
    )
    assert rows[0]["author"] == "flood"
    assert rows[0]["prs_opened"] == 2
    assert rows[0]["prs_still_open"] == 1
    assert rows[0]["last_two_days"] == 2


def test_stopped_publishers_fail_the_check():
    with pytest.raises(ValueError, match="publisher stopped"):
        goals.fresh((NOW - timedelta(hours=4)).isoformat(), "backlog.json", NOW)


def test_a_finding_is_posted_once_and_retires_by_itself():
    record = {
        "at": NOW.isoformat(),
        "text": "70 open PRs, and the goal is 10",
        "missed": {"prs": {"open": 70, "goal": 10}},
    }
    later = NOW + timedelta(hours=5)
    still = [item(n) for n in range(60)]

    def unposted(posts=(), items=still, now=later):
        return goals.unposted(record, list(posts), items, now)

    assert unposted() == record
    assert unposted(posts=[{"text": f"{record['text']}\n\nmore"}]) is None
    # Its own post has long scrolled out of the recent ones.
    assert unposted(now=NOW + goals.AGAIN) is None
    # Most of what it explains was cleared before anyone posted it.
    assert unposted(items=still[:30]) is None
    assert goals.unposted(None, [], still, later) is None


def test_a_change_nobody_made_reads_as_a_suggestion():
    found = context([item(1)], queue(drafts=[1]))
    causes = goals.settle([cause([1], "change_triage")], found)
    text = goals.message(found, causes, [])
    assert "Suggested: The backlog pass decides them." in text

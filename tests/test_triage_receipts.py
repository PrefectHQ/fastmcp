import importlib
import json
import sys
from datetime import UTC, datetime
from pathlib import Path

import pytest

SCRIPTS = Path(__file__).parents[1] / "scripts"
sys.path.insert(0, str(SCRIPTS))
queue = importlib.import_module("triage_floor_queue")
receipts = importlib.import_module("triage_receipts")

NOW = datetime(2026, 12, 8, 5, 0, tzinfo=UTC)
RULE = "Close a settled decision with that history linked; leave a deferred design open as its tracker."
AGREED = {
    "at": "2026-12-07T00:00:00Z",
    "rule": RULE,
    "verdict": "KEEP",
    "upheld": True,
    "done": True,
}


def checked(receipt, *, updated="2026-12-01T00:00:00Z", agreed=True, **on):
    on = {"triage_acts": False, "late": False} | on
    return receipts.failed(
        {"updated": updated}, receipt, receipts.guide(), agreed, now=NOW, **on
    )


@pytest.mark.parametrize(
    ("change", "on", "fails"),
    [
        ({}, {}, []),
        ({}, {"updated": "2026-12-07T12:00:00Z"}, ["looked"]),
        # The hourly pass hasn't had time to get to it.
        ({}, {"updated": "2026-12-08T04:00:00Z"}, []),
        ({"rule": "Close whatever is old."}, {}, ["rule"]),
        ({"rule": ""}, {}, ["rule"]),
        ({"upheld": False, "done": None}, {}, ["done"]),
        ({"done": None}, {"triage_acts": True}, ["done"]),
        # It waits on the maintainer's yes.
        ({"verdict": "MERGE", "done": None}, {}, []),
        ({}, {"late": True}, ["on-time"]),
    ],
)
def test_an_item_fails_the_steps_triage_skipped(change, on, fails):
    assert checked(AGREED | change, **on) == fails


def test_without_a_receipt_an_item_was_never_looked_at():
    assert checked(None) == ["looked"]


def test_what_triage_did_needs_a_receipt_from_that_run_the_second_agent_agreed_to():
    just_after = datetime(2026, 12, 7, 0, 5, tzinfo=UTC)
    long_after = datetime(2026, 12, 7, 9, 0, tzinfo=UTC)
    before = datetime(2026, 12, 6, 16, 0, tzinfo=UTC)
    later = AGREED | {"at": "2026-12-07T08:00:00Z"}
    assert receipts.behind([later, AGREED], just_after) == AGREED
    # A verdict from another run that day doesn't vouch for this write.
    assert receipts.behind([AGREED], long_after) is None
    assert receipts.behind([AGREED], before) is None
    assert receipts.behind([AGREED | {"upheld": False}], just_after) is None
    assert checked(None, agreed=False) == ["looked", "agreed"]


def test_a_rule_matches_however_its_markdown_was_copied():
    linked = (
        "It leans toward closing, and a PR closes for the same reasons as an issue."
    )
    assert receipts.plain(linked) in receipts.guide()
    marked = linked.replace("leans", "[leans").replace("closing,", "closing](#x),")
    assert receipts.plain(marked) in receipts.guide()


def test_only_triages_own_writes_count(monkeypatch):
    def event(n, kind, by, at="2026-12-08T00:00:00Z", labels=()):
        item = {"number": n, "labels": [{"name": name} for name in labels]}
        return {"event": kind, "actor": {"login": by}, "created_at": at, "issue": item}

    assigned = event(3, "assigned", "someone")
    pages = [
        event(1, "closed", receipts.TRIAGE),
        event(2, "closed", "someone"),
        assigned | {"assigner": {"login": receipts.TRIAGE}},
        event(4, "labeled", receipts.TRIAGE),
        event(5, "closed", receipts.TRIAGE, labels=["security"]),
        event(6, "closed", receipts.TRIAGE, at="2026-12-06T00:00:00Z"),
    ]
    monkeypatch.setattr(receipts, "gh", lambda path: pages)
    assert sorted(receipts.recent_writes(NOW)) == [1, 3]


def test_the_floor_counts_open_items_and_what_triage_closed_today():
    rows = [
        {"n": n, "updated": "2026-12-01T00:00:00Z", "created": "2026-11-01T00:00:00Z"}
        | {"pr": False, "labels": [], "t": ""}
        for n in (1, 2)
    ]
    since = "2026-12-07T20:00:00Z"
    groups = {1: ("ask", since), 2: ("not-assessed", since)}
    record = queue.queue_record(rows, groups, None, NOW)
    wrote = datetime(2026, 12, 7, 0, 5, tzinfo=UTC)
    verdicts = {1: AGREED, 8: AGREED}
    # 11 is the PR that assigning its author on issue 12 reopened.
    fix = AGREED | {"verdict": "ASSIGN", "pr": 11}
    written = {8: [AGREED], 10: [AGREED | {"rule": ""}], 12: [fix]}
    writes = dict.fromkeys((8, 9, 10, 11), wrote)
    out = queue.receipts(record, rows, verdicts, writes, written, NOW)
    assert (out["items"], out["passing"]) == (6, 3)
    assert {c["id"]: c["failing"] for c in out["checks"]} == {
        "looked": [2],
        "rule": [10],
        "agreed": [9],
        "done": [],
        "on-time": [2],
    }
    lexicon = SCRIPTS / "lexicons/io/prefect/triage/floor/queue.json"
    defs = json.loads(lexicon.read_text())["defs"]
    assert set(out) == set(defs["receipts"]["required"])
    assert set(out["checks"][0]) == set(defs["check"]["required"])

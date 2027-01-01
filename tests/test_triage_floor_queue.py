import importlib
import importlib.util
import json
import re
import sys
from datetime import UTC, datetime
from pathlib import Path

import pytest

SCRIPTS = Path(__file__).parents[1] / "scripts"
sys.path.insert(0, str(SCRIPTS))
spec = importlib.util.spec_from_file_location(
    "triage_floor_queue", SCRIPTS / "triage_floor_queue.py"
)
assert spec and spec.loader
queue = importlib.util.module_from_spec(spec)
spec.loader.exec_module(queue)
triage_receipts = importlib.import_module("triage_receipts")

NOW = datetime(2026, 12, 8, 5, 0, tzinfo=UTC)
HEAD = "a" * 40


def row(
    n,
    *,
    pr=False,
    labels=(),
    as_="NONE",
    draft=False,
    bot=False,
    a="someone",
    asg=(),
    links=(),
):
    return {
        "n": n,
        "pr": pr,
        "labels": list(labels),
        "as": as_,
        "draft": draft,
        "bot": bot,
        "a": a,
        "asg": list(asg),
        "links": list(links),
        "created": "2026-11-01T00:00:00Z",
        "updated": "2026-12-01T00:00:00Z",
    }


def judged(verdict, **fields):
    """The backlog pass's record of a `row` that hasn't changed since."""
    updated = row(1)["updated"]
    return {
        "verdict": verdict,
        "upheld": True,
        "item_updated_at": updated,
        "at": "2026-12-06T00:00:00Z",
        **fields,
    }


def review(outcome, head=HEAD, at="2026-12-05T00:00:00Z"):
    return {
        "user": {"login": queue.TRIAGE_REVIEWER},
        "submitted_at": at,
        "body": f"<!-- fastmcp-triage-review:v1 pr:1 head:{head} base:{'b' * 40} -->\n"
        f'<!-- fastmcp-triage-feedback:v1 {{"outcome": "{outcome}"}} -->',
    }


def test_triage_review_reads_only_the_current_head():
    assert queue.triage_review([review("no_findings")], HEAD) == "no_findings"
    assert queue.triage_review([review("no_findings", head="c" * 40)], HEAD) is None
    extended = review("no_findings", head="c" * 40)
    extended["body"] += (
        f"\n\n<!-- fastmcp-triage-review-covers:v1 head:{HEAD} -->\nAlso covers it."
    )
    assert queue.triage_review([extended], HEAD) == "no_findings"
    assert queue.triage_review([extended], "d" * 40) is None


def test_pr_groups():
    reviewed = "2026-12-05T00:00:00Z"
    assert (
        queue.pr_group(row(1, pr=True, labels=[queue.GATE_LABEL]), None)[0] == "gated"
    )
    assert queue.pr_group(row(1, pr=True, as_="MEMBER"), None)[0] == "own-prs"
    assert queue.pr_group(row(1, pr=True, draft=True), None)[0] == "drafts"
    detail = {"review": None, "pushed": reviewed}
    assert queue.pr_group(row(1, pr=True), detail)[0] == "pr-unreviewed"
    detail = {"review": "no_findings", "reviewed": reviewed}
    assert queue.pr_group(row(1, pr=True), detail)[0] == "pr-clean"
    detail = {"review": "inconclusive", "reviewed": reviewed}
    assert queue.pr_group(row(1, pr=True), detail)[0] == "pr-inconclusive"
    detail = {
        "review": "findings",
        "reviewed": reviewed,
        "author_last": "2026-12-04T00:00:00Z",
    }
    assert queue.pr_group(row(1, pr=True), detail)[0] == "pr-findings"
    detail = {
        "review": "findings",
        "reviewed": reviewed,
        "author_last": "2026-12-06T00:00:00Z",
    }
    assert queue.pr_group(row(1, pr=True), detail) == (
        "pr-answered",
        "2026-12-06T00:00:00Z",
    )


def test_every_open_item_lands_in_exactly_one_group():
    items = [
        row(1),
        row(2, labels=["needs:triage"]),
        row(3, as_="COLLABORATOR"),
        row(4),
        row(5, pr=True, bot=True),
    ]
    groups = queue.classify(items, {4}, {})
    assert {n: g for n, (g, _) in groups.items()} == {
        1: "not-assessed",
        2: "not-assessed",
        3: "own-issues",
        4: "other",
        5: "bot-prs",
    }
    record = queue.queue_record(items, groups, None, NOW)
    numbers = [i["n"] for g in record["groups"] for i in g["items"]]
    assert sorted(numbers) == [1, 2, 3, 4, 5]
    lexicons = Path(__file__).parents[1] / "scripts" / "lexicons"
    doc = json.loads(
        lexicons.joinpath(*record["$type"].split(".")).with_suffix(".json").read_text()
    )
    schema = doc["defs"]["main"]["record"]
    assert set(schema["required"]) <= set(record)
    assert set(record) - {"$type"} <= set(schema["properties"])
    for group in record["groups"]:
        assert set(group) <= set(doc["defs"]["group"]["properties"])


def test_an_issue_goes_by_what_github_shows_now():
    items = [
        row(1),
        row(2),  # an open PR closes it
        row(3, asg=["contributor"]),
        row(4, asg=["boss"]),
        row(5, bot=True, a="renovate[bot]"),  # dependency dashboard
        row(10, pr=True, links=[2]),
    ]
    groups = queue.classify(items, {1, 2, 3, 4}, {10: {"review": None}}, {"boss"})
    assert {n: g for n, (g, _) in groups.items() if n < 10} == {
        1: "other",
        2: "has-pr",
        3: "assigned",
        4: "other",
        5: "bot-issues",
    }
    assert queue.SECTION_OF["bot-issues"]["acts"] == "follows"


def test_records_that_come_back_empty_are_not_an_answer(monkeypatch):
    asked = []

    def prefect(path, body):
        asked.append(body["artifacts"])
        return found

    monkeypatch.setattr(queue, "prefect", prefect)
    found = [{"key": "fastmcp-triage-handled-7", "data": {"revision": "x"}}]
    keys = ["fastmcp-triage-handled-7"]
    assert queue.records("intake", keys) == {7: {"revision": "x"}}
    assert queue.records("intake")
    assert asked == [
        {"type": {"any_": ["intake"]}, "key": {"any_": keys}},
        {"type": {"any_": ["intake"]}},
    ]
    found = []
    with pytest.raises(RuntimeError, match="no intake records"):
        queue.records("intake")


def test_maintainer_logins_reads_repo_permission(monkeypatch):
    permissions = {"boss": "admin", "helper": "write", "guest": "read"}

    def fake_gh(path):
        login = path.split("/")[-2]
        if login == "ghost":
            raise queue.subprocess.CalledProcessError(1, "gh")
        return {"permission": permissions[login]}

    monkeypatch.setattr(queue, "gh", fake_gh)
    items = [row(1, asg=["boss", "guest"]), row(2, asg=["helper", "ghost"])]
    assert queue.maintainer_logins(items) == {"boss", "helper", "ghost"}


def test_since_holds_while_the_group_holds_and_resets_when_it_changes():
    items = [row(1), row(2)]
    previous = {
        "groups": [
            {
                "id": "not-assessed",
                "items": [{"n": 1, "since": "2026-11-02T00:00:00Z"}],
            },
            {"id": "decision", "items": [{"n": 2, "since": "2026-11-02T00:00:00Z"}]},
        ]
    }
    groups = {1: ("not-assessed", None), 2: ("reproduced", "2026-12-07T00:00:00Z")}
    record = queue.queue_record(items, groups, previous, NOW)
    since = {i["n"]: i["since"] for g in record["groups"] for i in g["items"]}
    assert since == {1: "2026-11-02T00:00:00Z", 2: "2026-12-07T00:00:00Z"}


def test_items_waiting_on_another_item_sort_last():
    items = [row(1), row(2)]
    groups = {1: ("has-pr", "2026-01-01T00:00:00Z"), 2: ("merge", None)}
    record = queue.queue_record(items, groups, None, NOW)
    assert [g["id"] for g in record["groups"]] == ["merge", "has-pr"]


def test_an_inline_reply_after_findings_hands_the_pr_back(monkeypatch):
    reviewed = "2026-12-05T00:00:00Z"
    replies = {
        "pulls/9": {"head": {"sha": HEAD}, "mergeable": False},
        "pulls/9/reviews": [review("findings", at=reviewed)],
        "issues/9/comments": [],
        "pulls/9/comments": [
            {"user": {"login": "jane"}, "created_at": "2026-12-06T00:00:00Z"}
        ],
        f"commits/{HEAD}": {"commit": {"committer": {"date": "2026-12-04T00:00:00Z"}}},
    }

    def fake_gh(path, paginate=False):
        return replies[path.split(f"{queue.REPO}/", 1)[1].split("?", 1)[0]]

    monkeypatch.setattr(queue, "gh", fake_gh)
    detail = queue.pr_detail(9, "jane")
    assert detail["author_last"] == "2026-12-06T00:00:00Z"
    assert detail["conflicts"] is True
    assert queue.pr_group(row(9, pr=True), detail)[0] == "pr-answered"


@pytest.mark.parametrize(
    ("name", "group"), [("ASK", "pr-findings"), ("KEEP", "waiting")]
)
def test_what_triage_did_about_a_pr_says_who_acts_next(name: str, group: str):
    verdict = judged(name, done=True, at="2026-12-18")
    pr = row(1, pr=True)
    assert queue.pr_group(pr, None, verdict) == (group, "2026-12-18")
    # Until it is done, the pull request's own state says so.
    for undone in ({**verdict, "upheld": False}, {**verdict, "done": None}):
        assert queue.pr_group(pr, None, undone)[0] == "pr-unreviewed"
    own = row(1, pr=True, as_="MEMBER")
    assert queue.pr_group(own, None, verdict)[0] == "own-prs"


def test_an_upheld_verdict_places_an_item():
    at = "2026-12-06T00:00:00Z"
    items = [row(n, pr=n == 4) for n in range(1, 10)]
    verdicts = {
        1: judged("KEEP", waits=False, done=True, at=at),
        2: judged("KEEP", waits=False, at=at),
        3: judged("ASK", upheld=False, at=at),
        5: judged("ASK", done=True, at=at),
        6: judged("ASK", at=at),
        7: judged("ASSIGN", at=at),
        8: judged("KEEP", waits=True, done=True, at=at),
        # A record from before a KEEP had to say which.
        9: judged("KEEP", done=True, at=at),
    }
    groups = queue.classify(items, set(verdicts), {}, set(), verdicts, {4})
    assert groups == {
        1: ("reproduced", at),
        2: ("other", None),
        3: ("other", None),
        4: ("on-hold", None),
        5: ("asked", at),
        6: ("ask", at),
        7: ("gate-assign", at),
        8: ("waiting", at),
        9: ("other", None),
    }


def test_a_verdict_on_an_older_state_of_the_item_places_nothing():
    # A newer record can go missing, and then the latest one left is an old one.
    old = {"item_updated_at": "2026-11-18T00:00:00Z"}
    verdicts = {
        1: judged("KEEP", done=True, **old),
        2: judged("ASK", done=True, **old),
        3: {"verdict": "KEEP", "upheld": True, "done": True},
    }
    items = [row(1), row(2, pr=True), row(3)]
    detail = {2: {"review": "no_findings", "reviewed": None}}
    groups = queue.classify(items, {1, 3}, detail, verdicts=verdicts)
    assert {n: group for n, (group, _) in groups.items()} == {
        1: "other",
        2: "pr-clean",
        3: "other",
    }


def test_a_pr_triage_would_merge_waits_on_a_yes():
    at = "2026-12-06T00:00:00Z"
    verdict = {"verdict": "MERGE", "upheld": True, "at": at, "head_sha": HEAD}
    clean = {"head": HEAD, "review": "no_findings"}
    for pr in (row(1, pr=True), row(1, pr=True, as_="MEMBER")):
        assert queue.pr_group(pr, clean, verdict) == ("merge", at)
    # Findings or a conflict since then come first.
    found = {"head": HEAD, "review": "findings"}
    assert queue.pr_group(row(1, pr=True), found, verdict)[0] == "pr-findings"
    pushed = {"head": "b" * 40, "review": None}
    group = queue.pr_group(row(1, pr=True), pushed, verdict)[0]
    assert group == "pr-unreviewed"
    # So does what code found, such as tests that show no bug.
    unproven = {**verdict, "held": "none of its tests fail on main"}
    assert queue.pr_group(row(1, pr=True), clean, unproven)[0] == "pr-clean"
    conflicts = {**clean, "conflicts": True}
    assert queue.pr_group(row(1, pr=True), conflicts, verdict)[0] == "pr-clean"


def case(ask: str) -> dict:
    return {
        "ask": ask,
        "today": "It fails.",
        "after": "It works.",
        "because": "It's safe.",
        "attacked": "Private.",
    }


def test_items_say_what_they_need():
    at = "2026-12-06T00:00:00Z"
    link = "https://github.com/PrefectHQ/fastmcp/issues/7"
    verdicts = {
        1: {"verdict": "ASK", "done": True, "public_note": "Which version?"},
        2: {
            "verdict": "KEEP",
            "done": True,
            "waits": False,
            "change": f"Correct the docs, as {link} says.",
        },
        3: {"verdict": "CLOSE", "why": "A burner.", "public_note": "Repeats #9."},
        4: {"verdict": "KEEP", "done": True, "why": "Needs a reply."},
        5: {
            "verdict": "MERGE",
            "head_sha": HEAD,
            "case": case("Keep a mounted tool's title?"),
        },
    }
    verdicts = {n: judged(v.pop("verdict"), at=at, **v) for n, v in verdicts.items()}
    items = [row(n, pr=n == 5) for n in verdicts]
    details = {5: {"head": HEAD, "review": "no_findings"}}
    groups = queue.classify(items, set(), details, verdicts=verdicts)
    record = queue.queue_record(items, groups, None, NOW, verdicts)
    said = {
        item["n"]: item.get("needs")
        for group in record["groups"]
        for item in group["items"]
    }
    assert said == {
        1: None,
        2: "Correct the docs, as #7 says.",
        3: None,
        4: None,
        5: "Keep a mounted tool's title? Today: It fails. After: It works. "
        "Triage would say yes: It's safe.",
    }


@pytest.mark.parametrize(
    ("title", "question"),
    [
        ("Tools ignore a setting", "Route this through private assessment first?"),
        ("Token exploit in the proxy", "Should the default change?"),
        ("Tools ignore a setting", "Assign them, though the graph is skeptical?"),
    ],
)
def test_text_that_must_stay_private_is_left_out(title: str, question: str):
    verdict = {"verdict": "MERGE", "upheld": True, "case": case(question)}
    assert queue.needs({"t": title}, "merge", verdict) is None


@pytest.mark.parametrize("name", ["CLOSE", "MERGE", "KEEP", "ASK"])
def test_private_reasoning_is_never_published(name: str):
    verdict = {
        "verdict": name,
        "upheld": True,
        "why": "The account posts generated filler.",
        "challenge": "Its author looks automated.",
    }
    items = [row(1, pr=name == "MERGE")]
    group = {"MERGE": "merge", "KEEP": "reproduced"}.get(name, "other")
    record = queue.queue_record(items, {1: (group, None)}, None, NOW, {1: verdict})
    assert record["groups"][0]["items"] == [{"n": 1, "since": "2026-12-01T00:00:00Z"}]


def test_an_old_verdict_never_speaks_for_a_group_it_did_not_choose():
    verdict = {"verdict": "MERGE", "upheld": True, "case": case("Should X?")}
    assert queue.needs({"t": ""}, "assigned", verdict) is None


@pytest.mark.parametrize(
    ("name", "done", "group"),
    [
        ("ASK", True, "asked"),
        ("ASK", None, "ask"),
        ("ASK", False, "ask"),
    ],
)
def test_an_issue_waits_on_the_contributor_once_they_were_told(
    name: str, done: bool | None, group: str
):
    at = "2026-12-06T00:00:00Z"
    verdicts = {1: judged(name, done=done, at=at)}
    assert queue.classify([row(1)], set(), {}, verdicts=verdicts) == {1: (group, at)}


def test_pressure_counts_what_is_open_against_the_goals():
    goals = {"issues": {"goal": 1, "slack": 0}, "prs": {"goal": 10, "slack": 2}}
    rows = [row(1), row(2), row(3, pr=True)]
    assert queue.pressure(rows, goals) == {
        "issues": {"open": 2, "goal": 1},
        "prs": {"open": 1, "goal": 10},
    }


def test_health_names_the_problem_and_never_quotes_it():
    report = {
        "checked_at": "2026-12-08T04:20:00+00:00",
        "problems": [
            {
                "key": "runs-bad:backlog:Failed",
                "what": "First message: a private error",
            },
            {"key": "actions-failed:backlog-status.yml", "what": "failed"},
            {"key": "gave-up:3", "what": "out of tries"},
            {"key": "gave-up:9", "what": "an item the floor doesn't show"},
        ],
    }
    assert queue.health(report, {3}) == {
        "checkedAt": "2026-12-08T04:20:00Z",
        "problems": [
            {"kind": "runs-bad", "on": "backlog"},
            {"kind": "actions-failed", "on": "backlog-status.yml"},
            {"kind": "gave-up", "n": 3},
        ],
    }
    assert queue.health(None, {3}) is None


def test_the_floor_has_words_for_every_problem_the_health_check_reports():
    root = Path(__file__).parents[1]
    check = (root / ".github/agentic/flows/followup.py").read_text()
    page = (root / "triage-floor/site/alerts.js").read_text()
    reported = set(re.findall(r'"key": f?"([a-z-]+):', check))
    worded = set(re.findall(r'^  "?([a-z-]+)"?: \["', page, re.MULTILINE))
    assert reported and reported == worded


def test_every_group_and_every_job_is_in_one_section():
    groups = [group for section in queue.SECTIONS for group in section["groups"]]
    jobs = [job for section in queue.SECTIONS for job in section["jobs"]]
    assert sorted(groups) == sorted(queue.GROUPS)
    assert sorted(jobs) == sorted(queue.ENTRIES)
    assert len({s["id"] for s in queue.SECTIONS}) == len(queue.SECTIONS)
    assert {s["acts"] for s in queue.SECTIONS} == {
        "triage",
        "maintainer",
        "contributor",
        "follows",
    }


def test_the_sections_add_up_and_say_what_moved_and_what_is_late():
    items = [row(1), row(2), row(3)]
    moved = "2026-12-08T04:30:00Z"
    previous = {
        "groups": [
            {"id": "ask", "items": [{"n": 1, "since": "2026-11-30T00:00:00Z"}]},
            {"id": "gate-assign", "items": [{"n": 2, "since": "2026-11-20T00:00:00Z"}]},
            {"id": "merge", "items": [{"n": 9, "since": "2026-11-20T00:00:00Z"}]},
        ],
        "left": [
            {"n": 7, "group": "merge", "at": "2026-12-07T06:00:00Z"},
            {"n": 8, "group": "merge", "at": "2026-12-06T00:00:00Z"},
        ],
    }
    # 1 goes to the maintainer, 2 only changes group, 3 is new, and 9 was closed.
    groups = {1: ("merge", moved), 2: ("ask", moved), 3: ("ask", moved)}
    record = queue.queue_record(items, groups, previous, NOW)
    record["health"] = {
        "problems": [
            {"kind": "runs-bad", "on": "backlog"},
            {"kind": "actions-failed", "on": "require-issue-link.yml"},
            {"kind": "setting", "on": "github_writes.nope"},
            {"kind": "gave-up", "n": 3},
        ]
    }
    record["left"] = queue.departures(record, previous, NOW)
    record["sections"] = queue.sections(record, NOW)
    by_group = {g: s for s in record["sections"] for g in s["groups"]}

    decided, asked = by_group["ask"], by_group["merge"]
    assert (decided["open"], decided["late"], decided["oldest"]) == (
        2,
        1,
        "2026-11-20T00:00:00Z",
    )
    assert (decided["cameToday"], decided["leftToday"]) == (1, 1)
    assert (asked["open"], asked["late"], asked["cameToday"]) == (1, 0, 1)
    assert [left["n"] for left in record["left"]] == [7, 1, 9]
    assert asked["leftToday"] == 2
    assert sum(s.get("open", 0) for s in record["sections"]) == record["open"]
    assert decided["problems"] == ["backlog"]
    assert by_group["gated"]["problems"] == ["issue-link-gate"]
    assert [s["problems"] for s in record["sections"]].count(
        ["github_writes.nope"]
    ) == 1

    path = SCRIPTS.joinpath("lexicons", *record["$type"].split("."))
    defs = json.loads(path.with_suffix(".json").read_text())["defs"]
    for section in record["sections"]:
        assert set(defs["section"]["required"]) <= set(section)
        assert set(section) <= set(defs["section"]["properties"])
    assert set(record["left"][0]) == set(defs["left"]["required"])


def test_each_section_says_what_its_jobs_do():
    sections = queue.sections(queue.queue_record([], {}, None, NOW) | {"left": []}, NOW)
    said = {job["id"]: job for section in sections for job in section["jobs"]}
    assert said.keys() == queue.ENTRIES.keys()
    assert said["backlog"] == {
        "id": "backlog",
        **{key: queue.ENTRIES["backlog"][key] for key in ("flow", "starts", "does")},
    }


def test_a_renamed_section_changes_nothing_but_its_name(monkeypatch):
    items = [row(1), row(2)]
    groups = {1: ("merge", None), 2: ("ask", None)}
    record = queue.queue_record(items, groups, None, NOW)
    record["left"] = [{"n": 3, "group": "merge", "at": "2026-12-08T04:00:00Z"}]
    before = queue.sections(record, NOW)
    for i, section in enumerate(queue.SECTIONS):
        monkeypatch.setitem(section, "name", f"new name {i}")
    after = queue.sections(record, NOW)
    assert [s.pop("name") for s in after] == [
        f"new name {i}" for i in range(len(after))
    ]
    assert after == [{k: v for k, v in s.items() if k != "name"} for s in before]


def test_the_workflow_checks_out_everything_the_queue_reads():
    workflow = (SCRIPTS.parent / ".github/workflows/triage-floor-feed.yml").read_text()
    for path in (
        "scripts/backlog_status.py",
        ".github/goals.json",
        ".github/languages.json",
        ".github/agentic/jobs.toml",
        ".github/agentic/sections.toml",
        "scripts/triage_receipts.py",
        *(f"docs/development/{name}" for name in triage_receipts.GUIDE),
    ):
        assert f"            {path}\n" in workflow

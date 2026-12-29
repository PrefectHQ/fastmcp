import importlib.util
import json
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


def test_issue_lines_sort_into_groups():
    open_prs = {6865}
    cases = {
        "PR #6865 is gate-closed: assign @x to reopen it, or decline": "gate-assign",
        "Should FastMCP support tasks?": "decision",
        "Will you assign issue #7088 to someone?": "decision",
        "close? Not an unmet need": "decision",
        "reproduced: Prepare a localized fix": "reproduced",
        "Reviewer found the triage record needs repair: x": "repair",
        "Assigned work requires coordination; do not launch": "assigned",
        "review PR #6865": "has-pr",
        "review PR #1": "fix-pr-closed",
        "For issue #6785 and existing PR #6787 at 8aa6": "fix-pr-closed",
        "review the linked contribution": "fix-pr-closed",
        "Reviewer recommends a fix, but reproduction was maintainer: x": "decision",
        "something new": "other",
    }
    for line, group in cases.items():
        assert queue.issue_group(line, open_prs) == group, line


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


def test_a_fix_triage_wrote_waits_with_the_fixes_not_the_bots():
    detail = {"review": "no_findings", "reviewed": None, "triage_fix": True}
    assert queue.pr_group(row(1, pr=True, bot=True), detail)[0] == "pr-clean"
    detail["triage_fix"] = False
    assert queue.pr_group(row(1, pr=True, bot=True), detail)[0] == "bot-prs"


def test_every_open_item_lands_in_exactly_one_group():
    items = [
        row(1),
        row(2, labels=["needs:triage"]),
        row(3, as_="COLLABORATOR"),
        row(4),
        row(5, pr=True, bot=True),
    ]
    steps = {4: {"line": "Should we?", "at": "2026-12-02T00:00:00Z"}}
    groups = queue.classify(items, steps, {})
    assert {n: g for n, (g, _) in groups.items()} == {
        1: "lost",
        2: "not-assessed",
        3: "own-issues",
        4: "decision",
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


def test_what_github_shows_now_beats_an_old_next_step_record():
    gate = "PR #9 is gate-closed: assign @x to reopen it, or decline"
    items = [
        row(1),  # record says gate-assign, and nothing has changed
        row(2),  # record says gate-assign, but an open PR now closes it
        row(3, asg=["contributor"]),  # record says gate-assign, author assigned
        row(4, asg=["maint"]),  # assigned to a maintainer: still the record
        row(5, bot=True, a="renovate[bot]"),  # dependency dashboard
        row(10, pr=True, links=[2]),
        row(11, pr=True, as_="MEMBER", a="maint"),
    ]
    steps = {n: {"line": gate, "at": None} for n in (1, 2, 3, 4)}
    groups = queue.classify(items, steps, {10: {"review": None}})
    assert {n: g for n, (g, _) in groups.items() if n < 10} == {
        1: "gate-assign",
        2: "has-pr",
        3: "assigned",
        4: "gate-assign",
        5: "bot-issues",
    }
    assert queue.SECTION_OF["bot-issues"]["acts"] == "follows"


def test_an_issue_assigned_to_a_maintainer_with_nothing_open_stays_theirs():
    items = [row(1, asg=["boss"]), row(2, asg=["guest"])]
    steps = {n: {"line": "Should we?", "at": None} for n in (1, 2)}
    groups = queue.classify(items, steps, {}, {"boss"})
    assert groups[1][0] == "decision"
    assert groups[2][0] == "assigned"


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
            {"id": "lost", "items": [{"n": 1, "since": "2026-11-02T00:00:00Z"}]},
            {"id": "decision", "items": [{"n": 2, "since": "2026-11-02T00:00:00Z"}]},
        ]
    }
    groups = {1: ("lost", None), 2: ("reproduced", "2026-12-07T00:00:00Z")}
    record = queue.queue_record(items, groups, previous, NOW)
    since = {i["n"]: i["since"] for g in record["groups"] for i in g["items"]}
    assert since == {1: "2026-11-02T00:00:00Z", 2: "2026-12-07T00:00:00Z"}


def test_items_waiting_on_another_item_sort_last():
    items = [row(1), row(2)]
    groups = {1: ("has-pr", "2026-01-01T00:00:00Z"), 2: ("decision", None)}
    record = queue.queue_record(items, groups, None, NOW)
    assert [g["id"] for g in record["groups"]] == ["decision", "has-pr"]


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


def test_the_fix_batch_decides_the_group_of_the_commit_it_judged():
    detail = {"head": HEAD, "review": "no_findings"}
    fix = {"head_sha": HEAD, "status": "ready", "at": "2026-12-06T00:00:00Z"}

    def group(as_="NONE", **changes):
        return queue.pr_group(row(1, pr=True, as_=as_), detail, {**fix, **changes})[0]

    assert group() == "batch-ready"
    assert group(as_="MEMBER") == "batch-ready"
    assert group(status="needs_decision") == "batch-question"
    assert group(status="not_worth_it") == "batch-unwanted"
    assert group(conflicts=True) == "batch-changes"
    assert group(fails_together=True) == "batch-apart"
    # Main moved after the batch ran, and the PR conflicts with it now.
    moved = {**detail, "conflicts": True}
    assert queue.pr_group(row(1, pr=True), moved, fix)[0] == "batch-changes"
    # A new commit, or a run that broke, says nothing about the PR as it is.
    assert group(head_sha="b" * 40) == "pr-clean"
    assert group(status="unproven", broke=True) == "pr-clean"


def test_an_accepted_takeover_stops_waiting_on_its_author():
    verdict = {"verdict": "TAKEOVER", "upheld": True, "at": "2026-12-18T00:00:00Z"}
    pr = row(1, pr=True)
    assert queue.pr_group(pr, None, None, verdict)[0] == "takeover"
    assert queue.pr_group(pr, None, None, {**verdict, "upheld": False})[0] != "takeover"


def test_a_hold_and_a_settled_question_beat_the_next_step():
    items = [row(1), row(2), row(3), row(4, pr=True), row(5)]
    steps = {n: {"line": "reproduced: fix it", "at": None} for n in (1, 2, 3, 5)}
    at = "2026-12-06T00:00:00Z"
    verdicts = {
        1: {"verdict": "DECIDE", "upheld": True, "at": at},
        2: {"verdict": "CLOSE", "upheld": True, "at": at},
        3: {"verdict": "CLOSE", "upheld": False, "at": at},
        5: {"verdict": "WAIT", "upheld": True, "at": at},
    }
    groups = queue.classify(items, steps, {}, set(), {}, verdicts, {4})
    assert groups == {
        1: ("decision", at),
        2: ("close", at),
        3: ("reproduced", None),
        4: ("on-hold", None),
        5: ("waiting", at),
    }


def test_a_verdict_beats_a_next_step_that_says_to_assign_the_author():
    line = "PR #90 is gate-closed: assign @x to reopen it, or decline"
    at = "2026-12-06T00:00:00Z"
    verdicts = {
        n: {"verdict": verdict, "upheld": True, "at": at}
        for n, verdict in enumerate(("FIX", "GUIDE", "WAIT", "ASSIGN"), 1)
    }
    verdicts[5] = {"verdict": "FIX", "upheld": False, "at": at}
    items = [row(n) for n in verdicts]
    steps = {n: {"line": line, "at": None} for n in verdicts}
    groups = queue.classify(items, steps, {}, verdicts=verdicts)
    assert groups == {
        1: ("reproduced", at),
        2: ("guide", at),
        3: ("waiting", at),
        4: ("gate-assign", at),
        5: ("gate-assign", None),
    }


def test_a_pr_the_pass_would_guide_keeps_the_group_of_its_review():
    verdict = {"verdict": "GUIDE", "upheld": True, "at": "2026-12-06T00:00:00Z"}
    detail = {"head": HEAD, "review": "findings"}
    assert queue.pr_group(row(1, pr=True), detail, None, verdict)[0] == "pr-findings"


def test_a_pr_triage_would_merge_waits_on_a_yes():
    at = "2026-12-06T00:00:00Z"
    verdict = {"verdict": "MERGE", "upheld": True, "at": at}
    clean = {"head": HEAD, "review": "no_findings"}
    for pr in (row(1, pr=True), row(1, pr=True, as_="MEMBER")):
        assert queue.pr_group(pr, clean, None, verdict) == ("merge", at)
    # Findings or a conflict since then come first.
    found = {"head": HEAD, "review": "findings"}
    assert queue.pr_group(row(1, pr=True), found, None, verdict)[0] == "pr-findings"
    pushed = {"head": "b" * 40, "review": None}
    group = queue.pr_group(row(1, pr=True), pushed, None, verdict)[0]
    assert group == "pr-unreviewed"
    conflicts = {**clean, "conflicts": True}
    assert queue.pr_group(row(1, pr=True), conflicts, None, verdict)[0] == "pr-clean"


def test_items_say_what_they_need():
    at = "2026-12-06T00:00:00Z"
    link = "https://github.com/PrefectHQ/fastmcp/issues/7"
    verdicts = {
        1: {"verdict": "DECIDE", "question": "Should X? Recommend yes: it's safe."},
        2: {"verdict": "FIX", "change": f"Correct the docs, as {link} says."},
        3: {"verdict": "CLOSE", "why": "A burner.", "public_note": "Repeats #9."},
        4: {"verdict": "WAIT", "why": "Needs a reply."},
    }
    verdicts = {n: {**v, "upheld": True, "at": at} for n, v in verdicts.items()}
    fixes = {
        5: {
            "head_sha": HEAD,
            "status": "needs_decision",
            "why": "It changes a default.",
            "verdict": {"question": "Change the default? Recommend no."},
            "at": at,
        }
    }
    items = [row(n) for n in verdicts] + [row(5, pr=True)]
    groups = queue.classify(
        items, {}, {5: {"head": HEAD}}, fixes=fixes, verdicts=verdicts
    )
    record = queue.queue_record(items, groups, None, NOW, fixes, verdicts)
    said = {
        item["n"]: item.get("needs")
        for group in record["groups"]
        for item in group["items"]
    }
    assert said == {
        1: "Should X? Recommend yes: it's safe.",
        2: "Correct the docs, as #7 says.",
        3: "Repeats #9.",
        4: None,
        5: "Change the default? Recommend no.",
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
    verdict = {"verdict": "DECIDE", "upheld": True, "question": question}
    assert queue.needs({"t": title}, "decision", None, verdict) is None


@pytest.mark.parametrize("name", ["CLOSE", "MERGE", "DECIDE", "FIX", "GUIDE", "ASK"])
def test_private_reasoning_is_never_published(name: str):
    verdict = {
        "verdict": name,
        "upheld": True,
        "why": "The account posts generated filler.",
        "challenge": "Its author looks automated.",
    }
    items = [row(1, pr=name == "MERGE")]
    group = "merge" if name == "MERGE" else queue.ISSUE_VERDICT_GROUPS[name]
    record = queue.queue_record(items, {1: (group, None)}, None, NOW, {}, {1: verdict})
    assert record["groups"][0]["items"] == [{"n": 1, "since": "2026-12-01T00:00:00Z"}]


def test_an_old_verdict_never_speaks_for_a_group_it_did_not_choose():
    verdict = {"verdict": "DECIDE", "upheld": True, "question": "Should X?"}
    assert queue.needs({"t": ""}, "assigned", None, verdict) is None


@pytest.mark.parametrize(
    ("name", "done", "group"),
    [
        ("GUIDE", True, "guided"),
        ("GUIDE", None, "guide"),
        ("ASK", True, "asked"),
        ("ASK", None, "ask"),
        ("ASK", False, "ask"),
    ],
)
def test_an_issue_waits_on_the_contributor_once_they_were_told(
    name: str, done: bool | None, group: str
):
    at = "2026-12-06T00:00:00Z"
    verdicts = {1: {"verdict": name, "upheld": True, "done": done, "at": at}}
    assert queue.classify([row(1)], {}, {}, verdicts=verdicts) == {1: (group, at)}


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
            {"key": "runs-bad:goals:Failed", "what": "First message: a private error"},
            {"key": "actions-failed:backlog-status.yml", "what": "failed"},
            {"key": "pr-unreviewed:3", "what": "not reviewed"},
            {"key": "handoff-missing:9", "what": "an item the floor doesn't show"},
        ],
    }
    assert queue.health(report, {3}) == {
        "checkedAt": "2026-12-08T04:20:00Z",
        "problems": [
            {"kind": "runs-bad", "on": "goals"},
            {"kind": "actions-failed", "on": "backlog-status.yml"},
            {"kind": "pr-unreviewed", "n": 3},
        ],
    }
    assert queue.health(None, {3}) is None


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
            {"id": "guide", "items": [{"n": 1, "since": "2026-11-30T00:00:00Z"}]},
            {"id": "gate-assign", "items": [{"n": 2, "since": "2026-11-20T00:00:00Z"}]},
            {"id": "decision", "items": [{"n": 9, "since": "2026-11-20T00:00:00Z"}]},
        ],
        "left": [
            {"n": 7, "group": "decision", "at": "2026-12-07T06:00:00Z"},
            {"n": 8, "group": "decision", "at": "2026-12-06T00:00:00Z"},
        ],
    }
    # 1 goes to the maintainer, 2 only changes group, 3 is new, and 9 was closed.
    groups = {1: ("decision", moved), 2: ("guide", moved), 3: ("guide", moved)}
    record = queue.queue_record(items, groups, previous, NOW)
    record["health"] = {
        "problems": [
            {"kind": "runs-bad", "on": "fix-batch"},
            {"kind": "actions-failed", "on": "require-issue-link.yml"},
            {"kind": "setting", "on": "github_writes.nope"},
            {"kind": "pr-unreviewed", "n": 3},
        ]
    }
    record["left"] = queue.departures(record, previous, NOW)
    record["sections"] = queue.sections(record, NOW)
    by_group = {g: s for s in record["sections"] for g in s["groups"]}

    decided, asked = by_group["guide"], by_group["decision"]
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
    assert decided["problems"] == ["fix-batch"]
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
    assert said["goals"] == {
        "id": "goals",
        **{key: queue.ENTRIES["goals"][key] for key in ("flow", "starts", "does")},
    }


def test_a_renamed_section_changes_nothing_but_its_name(monkeypatch):
    items = [row(1), row(2)]
    groups = {1: ("decision", None), 2: ("guide", None)}
    record = queue.queue_record(items, groups, None, NOW)
    record["left"] = [{"n": 3, "group": "decision", "at": "2026-12-08T04:00:00Z"}]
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
    ):
        assert f"            {path}\n" in workflow

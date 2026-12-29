import subprocess
import time
from datetime import UTC, datetime
from pathlib import Path
from unittest.mock import Mock

import pytest

from flows import open_fixes
from flows.backlog import author_mark
from flows.fixes import (
    POLICY,
    ROOT,
    apply_edits,
    branch_of,
    credit,
    heard_since,
    reporter,
    settle,
    sort_attempts,
    unfinished,
    unopened,
    wanted,
)
from flows.github import is_triage_fix
from flows.plans import FixAttempt
from flows.pr_review import skip_reason

OLD = "2026-12-01T00:00:00Z"
HEAD = "a" * 40
REVIEWER = "reviewer[bot]"


def issue(number: int, **changes) -> dict:
    return {
        "number": number,
        "title": "It breaks",
        "body": "",
        "user": {"login": "sam", "id": 5, "type": "User"},
        "author_association": "NONE",
        "labels": [],
        "assignees": [],
        "created_at": f"2026-12-{number:02}T00:00:00Z",
        "updated_at": OLD,
        **changes,
    }


def decided(**changes) -> dict:
    return {"verdict": "FIX", "upheld": True, "item_updated_at": OLD, **changes}


def attempt(**changes) -> dict:
    return {
        "number": 1,
        "outcome": "fixed",
        "title": "Keep the port when a URL has no scheme",
        "body": "The port was dropped.\n\n```python\n@mcp.tool\ndef f(): ...\n```\n\nFixes #1",
        "edits": [{"path": "tests/test_x.py", "old": "", "new": "x = 1\n"}],
        "why": "ran it",
        **changes,
    }


def finished(**changes) -> dict:
    return {
        "number": 1,
        "status": "ready",
        "policy": POLICY,
        "at": "2026-12-20T00:00:00+00:00",
        "patch": "a patch",
        **changes,
    }


@pytest.mark.parametrize(
    "item, record, held",
    [
        ({"assignees": [{"login": "kim"}]}, {}, set()),
        ({"title": "Security vulnerability in auth"}, {}, set()),
        ({"user": {"login": "x[bot]", "type": "Bot"}}, {}, set()),
        ({"pull_request": {}}, {}, set()),
        ({"updated_at": "2026-12-02T00:00:00Z"}, {}, set()),
        ({}, {"upheld": False}, set()),
        ({}, {"verdict": "DECIDE"}, set()),
        ({}, {}, {1}),
    ],
)
def test_only_an_agreed_fix_nobody_has_is_written(item, record, held):
    assert not wanted([issue(1, **item)], {1: decided(**record)}, held)


def test_the_longest_waiting_fix_is_written_first():
    records = {1: decided(), 2: decided(), 3: decided()}
    pull = issue(9, pull_request={}, body="Fixes #2")
    found = wanted([issue(3), pull, issue(2), issue(1)], records, set())
    assert [item["number"] for item in found] == [1, 3]


def test_an_issue_is_tried_again_only_when_a_person_adds_something():
    def comment(login: str, kind: str, at: str) -> dict:
        return {"user": {"login": login, "type": kind}, "created_at": at}

    said = [
        comment("sam", "User", "2026-12-19T00:00:00Z"),
        comment("marvin[bot]", "Bot", "2026-12-21T00:00:00Z"),
    ]
    assert not heard_since(lambda _: said, 1, finished())
    said.append(comment("sam", "User", "2026-12-21T00:00:00Z"))
    assert heard_since(lambda _: said, 1, finished())
    assert heard_since(lambda _: [], 1, None)
    assert heard_since(lambda _: [], 1, finished(policy=POLICY - 1))


def test_a_finished_fix_is_opened_once():
    asked = []

    def pages(path: str) -> list[dict]:
        asked.append(path)
        return []

    assert unopened({1: finished()}, [issue(1)], pages) == [finished()]
    assert asked == [f"{ROOT}/pulls?state=all&head=PrefectHQ:{branch_of(finished())}"]
    # Closed, not wanted: its branch had a pull request before.
    assert not unopened({1: finished()}, [issue(1)], lambda _: [{"number": 4}])
    # Someone took the issue in the meantime.
    taken = issue(1, assignees=[{"login": "kim"}])
    assert not unopened({1: finished()}, [taken], pages)
    assert not unopened({1: finished(status="failed")}, [issue(1)], pages)


def test_a_pull_request_its_author_left_is_finished_when_they_do_not_answer():
    now = datetime(2026, 12, 20, tzinfo=UTC)
    kim = {"login": "kim", "id": 6, "type": "User"}
    mark = author_mark("takeover", 9, {"head_sha": HEAD})

    def comment(user: dict, day: int, body: str = "") -> dict:
        return {"user": user, "created_at": f"2026-12-{day}T00:00:00Z", "body": body}

    asked = comment({"login": "marvin[bot]", "id": 1, "type": "Bot"}, 16, mark)

    class Api:
        def __init__(self, comments: list[dict]):
            self.comments = comments

        def request(self, path: str) -> dict:
            assert path == f"{ROOT}/pulls/9"
            return {**theirs, "head": {"sha": HEAD}}

        def pages(self, path: str) -> list[dict]:
            return self.comments if "/issues/" in path else []

    verdict = decided(verdict="TAKEOVER")

    def found(comments: list[dict], **bug) -> list[tuple[int, str]]:
        return [
            (item["number"], pull["author"])
            for item, pull in unfinished(
                [issue(1, **bug), theirs, *others],
                {9: verdict},
                set(),
                Api(comments),
                now,
            )
        ]

    theirs = issue(9, pull_request={}, body="Fixes #1", user=kim)
    others: list[dict] = []
    assert found([asked]) == [(1, "kim")]
    assert found([asked], assignees=[kim]) == [(1, "kim")]
    assert not found([asked], assignees=[{"login": "sam"}])
    assert not found([])
    assert not found([{**asked, "created_at": "2026-12-18T00:00:00Z"}])
    # They answered. The backlog pass reads that before anything else happens.
    assert not found([asked, comment(kim, 17)])
    # Triage asked about an older commit, or someone else pasted its mark.
    old = author_mark("takeover", 9, {"head_sha": "b" * 40})
    assert not found([{**asked, "body": old}])
    assert not found([comment({"login": "sam", "id": 5, "type": "User"}, 16, mark)])
    # One of several machines wrote it and another holds the issue. Nobody is asked, but
    # a person on the issue still keeps it.
    verdict["at_once"] = ["kim", "max"]
    assert found([], assignees=[{"login": "max"}]) == [(1, "kim")]
    assert not found([], assignees=[{"login": "max"}, {"login": "sam"}])
    others.append(issue(8, pull_request={}, body="Fixes #1"))
    assert not found([])
    verdict["at_once"] = []
    assert not found([asked])
    others[:] = [issue(2)]
    theirs["body"] = "Fixes #1, fixes #2"
    assert not found([asked])


def test_work_left_in_a_closed_pull_request_is_finished_too():
    left_over = decided(verdict="TAKEOVER", pr=9)
    assert wanted([issue(1)], {1: left_over}, set())
    assert not wanted([issue(1)], {1: decided(verdict="TAKEOVER")}, set())


def test_a_finished_takeover_replaces_the_pull_request_it_came_from():
    kim = "Co-authored-by: kim <6+kim@users.noreply.github.com>"
    sam = "Co-authored-by: sam <5+sam@users.noreply.github.com>"
    assert credit(issue(1), {"credit": kim}) == f"{sam}\n{kim}"
    assert credit(issue(1), {"credit": sam}) == sam

    theirs = {
        "number": 9,
        "at": "2026-12-19T00:00:00+00:00",
        "author": "kim",
        "others": ["max"],
        "head_sha": HEAD,
        "credit": kim,
    }
    record = finished(takes_over=theirs, title="x", body="Fixes #1", credit=kim)
    assert "Continues #9." in open_fixes.body(record)
    replies: dict[str, list[dict]] = {
        "commits": [{"sha": HEAD}],
        "comments": [],
    }

    def pages(path: str) -> list[dict]:
        return replies.get(path.rsplit("/", 1)[1], [])

    bug = issue(1, assignees=[{"login": "max"}])
    items = [bug, issue(9, pull_request={}, body="Fixes #1")]
    assert unopened({1: record}, items, pages) == [record]
    # Most are taken over from their author alone.
    alone = {**record, "takes_over": {**theirs, "others": []}}
    assert not unopened({1: alone}, items, pages)
    bug["assignees"] = [{"login": "kim"}]
    del alone["takes_over"]["others"]
    assert unopened({1: alone}, items, pages) == [alone]
    # They answered while the fix was being written, before it was recorded.
    answer = {"user": {"login": "kim"}, "created_at": "2026-12-19T12:00:00Z"}
    replies["comments"] = [answer]
    assert not unopened({1: record}, items, pages)
    replies.update(comments=[], commits=[{"sha": "b" * 40}])
    assert not unopened({1: record}, items, pages)

    head = {**own_pull()["head"], "ref": branch_of(record)}
    ours, original = own_pull(head=head), own_pull(number=9, user={"type": "User"})
    assert open_fixes.replaced({1: record}, [ours, original]) == [(record, ours)]
    assert not open_fixes.replaced({1: record}, [ours])
    calls = []

    class Api:
        def request(self, path, body=None, method=None):
            calls.append((path, method, body))

    open_fixes.hand_over(Api(), record, ours)
    comment, closed, freed = calls
    assert comment[0] == f"{ROOT}/issues/9/comments" and "#40" in comment[2]["body"]
    assert closed == (f"{ROOT}/pulls/9", "PATCH", {"state": "closed"})
    assert freed == (
        f"{ROOT}/issues/1/assignees",
        "DELETE",
        {"assignees": ["kim", "max"]},
    )


@pytest.mark.parametrize("back", [False, True])
def test_whoever_comes_back_before_the_handover_keeps_their_work(back, monkeypatch):
    """Their pull request stayed open after ours opened, because a run failed there."""
    theirs = {
        "number": 9,
        "at": "2026-12-19T00:00:00+00:00",
        "author": "kim",
        "others": ["max"],
        "head_sha": HEAD,
    }
    record = finished(takes_over=theirs)
    ours = own_pull(head={**own_pull()["head"], "ref": branch_of(record)})
    answer = {"user": {"login": "kim"}, "created_at": "2026-12-21T00:00:00Z"}
    closed = []

    class Api:
        def __init__(self, token: str): ...

        def pages(self, path: str) -> list[dict]:
            if path.endswith("pulls?state=open"):
                return [ours, own_pull(number=9, user={"type": "User"})]
            if path.endswith("/pulls/9/commits"):
                return [{"sha": HEAD}]
            return [answer] if back and path.endswith("/issues/9/comments") else []

        def request(self, path, body=None, method=None):
            if method == "PATCH":
                closed.append(path)

    monkeypatch.setenv("GH_TOKEN", "x")
    monkeypatch.setattr(open_fixes, "GitHub", Api)
    monkeypatch.setattr(open_fixes, "latest_items", dict)
    monkeypatch.setattr(open_fixes, "latest_attempts", lambda: {1: record})
    monkeypatch.setattr(open_fixes, "turned_down", lambda *_: None)
    monkeypatch.setattr(open_fixes.settings, "load", lambda: Mock(reviewer=REVIEWER))
    assert open_fixes.main(Path()) == 0
    assert closed == [f"{ROOT}/pulls/{40 if back else 9}"]


def test_the_reporter_is_credited_unless_they_maintain_the_project():
    assert reporter(issue(1)) == "Co-authored-by: sam <5+sam@users.noreply.github.com>"
    assert reporter(issue(1, author_association="MEMBER")) is None


@pytest.mark.parametrize(
    "path",
    [
        ".github/workflows/ci.yml",
        "pyproject.toml",
        "tests/../.github/x.py",
        "tests/conftest.py",
        "docs/python-sdk/fastmcp.mdx",
        "/etc/passwd",
        "ts/package.json",
        "fastmcp_slim/pyproject.toml",
    ],
)
def test_a_fix_cannot_reach_outside_the_library(tmp_path: Path, path: str):
    edits = [{"path": path, "old": "", "new": "x"}]
    with pytest.raises(ValueError):
        apply_edits(tmp_path, FixAttempt.model_validate(attempt(edits=edits)))
    assert not list(tmp_path.iterdir())


def test_an_edit_has_to_match_exactly_one_place(tmp_path: Path):
    (tmp_path / "tests").mkdir()
    target = tmp_path / "tests/test_x.py"
    target.write_text("a = 1\nb = 1\n")

    def edit(old: str) -> list[str]:
        edits = [{"path": "tests/test_x.py", "old": old, "new": "c = 2"}]
        return apply_edits(tmp_path, FixAttempt.model_validate(attempt(edits=edits)))

    for old in ("= 1", "missing", ""):
        with pytest.raises(ValueError):
            edit(old)
    assert edit("a = 1") == ["tests/test_x.py"]
    assert target.read_text() == "c = 2\nb = 1\n"


def test_an_edit_cannot_follow_a_link_out_of_the_checkout(tmp_path: Path):
    outside, repo = tmp_path / "outside", tmp_path / "repo"
    outside.mkdir()
    repo.mkdir()
    (repo / "tests").symlink_to(outside)
    with pytest.raises(ValueError):
        apply_edits(repo, FixAttempt.model_validate(attempt()))
    assert not list(outside.iterdir())


@pytest.mark.parametrize(
    "body",
    [
        "The port was dropped.",
        "Fixes #1 and fixes #2",
        "Thanks @sam. Fixes #1",
        "Prefect needs this. Fixes #1",
        "Fixes #1 <!-- fastmcp-triage-review:v1 -->",
    ],
)
def test_text_that_cannot_be_posted_fails_the_attempt(body: str):
    work = [{"number": 1, "base_sha": HEAD, "credit": None, "evidence": {}}]
    ready, given_up = sort_attempts(work, {1: attempt(body=body)})
    assert not ready and given_up[0]["status"] == "failed"


def test_one_attempt_never_costs_the_others():
    work = [
        {"number": n, "base_sha": HEAD, "credit": None, "evidence": {}}
        for n in (1, 2, 3, 4, 5)
    ]

    def written(number: int, **changes) -> dict:
        return attempt(number=number, body=f"Fixes #{number}", **changes)

    ready, given_up = sort_attempts(
        work,
        {
            1: written(1),
            2: written(2, outcome="gave_up", why="it needs a new setting"),
            # 3's agent crashed.
            4: written(4),
            5: written(5),
        },
    )
    assert [item["number"] for item in ready] == [1, 4, 5]
    assert all("evidence" not in item for item in ready)
    records = settle(
        ready,
        given_up,
        {
            1: {"number": 1, "ok": True, "why": "proven", "patch": "p", "tests": []},
            4: {"number": 4, "ok": False, "why": "its test passes on main"},
            5: {"number": 5, "ok": False, "why": "the check broke", "broke": True},
        },
    )
    # 3 and 5 leave no record, so the next run tries them again.
    assert {r["number"]: r["status"] for r in records} == {
        1: "ready",
        2: "gave_up",
        4: "failed",
    }


def own_pull(**changes) -> dict:
    return {
        "number": 40,
        "title": "Keep the port",
        "body": "Fixes #1",
        "state": "open",
        "draft": False,
        "labels": [],
        "user": {"login": "marvin[bot]", "type": "Bot"},
        "head": {
            "sha": HEAD,
            "ref": "triage-fix-1-0a1b2c3d",
            "repo": {"full_name": "PrefectHQ/fastmcp"},
        },
        "base": {"ref": "main"},
        **changes,
    }


def test_the_reviewer_reads_a_fix_triage_wrote():
    assert is_triage_fix(own_pull())
    assert skip_reason(own_pull()) is None
    fork = {**own_pull()["head"], "repo": {"full_name": "sam/fastmcp"}}
    assert skip_reason(own_pull(head=fork)) == "bot author"
    assert skip_reason(own_pull(draft=True)) == "draft"


def reviewed(outcome: str) -> dict:
    return {
        "id": 1,
        "user": {"login": REVIEWER, "type": "Bot"},
        "commit_id": HEAD,
        "body": f'<!-- fastmcp-pr-review:v1 {{"tier": "light", "outcome": "{outcome}"}} -->',
    }


@pytest.mark.parametrize(
    "outcome, verdict, comments, commits, closes",
    [
        ("findings", None, [], 1, True),
        ("no_findings", None, [], 1, False),
        ("no_findings", {"status": "not_worth_it", "head_sha": HEAD}, [], 1, True),
        ("no_findings", {"status": "needs_decision", "head_sha": HEAD}, [], 1, False),
        ("no_findings", {"status": "not_worth_it", "head_sha": "b" * 40}, [], 1, False),
        # A maintainer picked it up.
        ("findings", None, ["MEMBER"], 1, False),
        ("findings", None, [], 2, False),
        ("findings", None, ["NONE"], 1, True),
    ],
)
def test_a_fix_that_was_turned_down_is_closed(
    outcome, verdict, comments, commits, closes
):
    replies = {
        "commits": [{}] * commits,
        "reviews": [reviewed(outcome)],
        "comments": [
            {"user": {"login": "kim", "type": "User"}, "author_association": who}
            for who in comments
        ],
    }
    why = open_fixes.turned_down(
        own_pull(), lambda path: replies[path.rsplit("/", 1)[1]], verdict, REVIEWER
    )
    assert bool(why) is closes


@pytest.fixture
def checkout(tmp_path: Path) -> tuple[Path, str]:
    origin, repo = tmp_path / "origin", tmp_path / "repo"
    for command in (
        ["init", "--quiet", "--initial-branch=main", str(origin)],
        ["-C", str(origin), "config", "uploadpack.allowAnySHA1InWant", "true"],
    ):
        subprocess.run(["git", *command], check=True)
    (origin / "tests").mkdir()
    (origin / "tests/test_x.py").write_text("x = 1\n")
    who = ["-c", "user.name=a", "-c", "user.email=a@example.invalid"]
    for command in (["add", "."], [*who, "commit", "--quiet", "-m", "start"]):
        subprocess.run(["git", "-C", str(origin), *command], check=True)
    subprocess.run(["git", "clone", "--quiet", str(origin), str(repo)], check=True)
    return repo, open_fixes.git(repo, "rev-parse", "HEAD").strip()


def patch(path: str) -> str:
    return (
        f"diff --git a/{path} b/{path}\nnew file mode 100644\n--- /dev/null\n"
        f"+++ b/{path}\n@@ -0,0 +1 @@\n+y = 2\n"
    )


def test_a_fix_is_committed_on_the_main_it_was_proven_on(checkout):
    repo, base = checkout
    record = finished(
        base_sha=base,
        title="Keep the port",
        credit=reporter(issue(1)),
        patch=patch("tests/test_y.py"),
    )
    assert open_fixes.commit(repo, record) == branch_of(record)
    shown = open_fixes.git(repo, "log", "-1", "--format=%an%n%P%n%B")
    assert shown.startswith(f"{open_fixes.BOT}\n{base}\nKeep the port\n")
    assert "Co-authored-by: sam" in shown


def test_a_fix_pushed_without_its_pull_request_is_finished_by_the_next_run(checkout):
    repo, base = checkout
    record = finished(base_sha=base, title="x", body="", patch=patch("tests/test_y.py"))
    down = True

    class Api:
        def request(self, path, body):
            if down:
                raise OSError("502")
            return {"number": 7}

    with pytest.raises(OSError):
        open_fixes.open_pull(Api(), repo, record)
    time.sleep(1.1)  # a commit's date counts whole seconds
    down = False
    assert open_fixes.open_pull(Api(), repo, record) == 7

    branch = branch_of(record)
    who = ("-c", "user.name=a", "-c", "user.email=a@example.invalid")
    open_fixes.git(repo, *who, "commit", "--quiet", "--allow-empty", "-m", "theirs")
    open_fixes.git(repo, "push", "--quiet", "origin", f"HEAD:refs/heads/{branch}")
    with pytest.raises(subprocess.CalledProcessError):
        open_fixes.open_pull(Api(), repo, record)


def test_a_recorded_fix_that_touches_ci_is_never_committed(checkout):
    repo, base = checkout
    record = finished(base_sha=base, title="x", patch=patch(".github/workflows/x.py"))
    with pytest.raises(ValueError):
        open_fixes.commit(repo, record)
    assert open_fixes.git(repo, "rev-parse", "HEAD").strip() == base

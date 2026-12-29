"""The closers act only on complete evidence, and a reply undoes their closures."""

import json
from datetime import UTC, datetime, timedelta

import httpx
import pytest

from scripts import close_unanswered_issues as closer

NOW = datetime(2026, 1, 20, tzinfo=UTC)
REPORTER = {"id": 1, "type": "User"}
OTHER = {"id": 2, "type": "User"}
BOT = {"id": 3, "type": "Bot"}
ACTIONS = {"id": closer.ACTIONS_BOT_ID, "type": "Bot"}
MARVIN = {"id": closer.MARVIN_BOT_ID, "type": "Bot"}


def days_ago(days: float) -> str:
    return (NOW - timedelta(days=days)).isoformat()


def said(user: dict | None, body: str, at: str, id: int = 9) -> dict:
    return {
        "event": "commented",
        "id": id,
        "user": user,
        "body": body,
        "created_at": at,
    }


def did(event: str, user: dict, at: str, **fields) -> dict:
    return {"event": event, "actor": user, "created_at": at, **fields}


def labeled(name: str, at: str) -> dict:
    return did("labeled", BOT, at, label={"name": name})


class FakeGitHub:
    """One issue on GitHub. `writes` records every change made to it."""

    def __init__(self, issue: dict, timeline=(), reactions=(), edits=(), broken=None):
        self.issue = issue
        self.timeline: list[dict] = list(timeline)
        self.reactions = list(reactions)
        self.edits = list(edits)
        self.broken = broken
        self.permission = "read"
        self.writes: list[tuple] = []
        client = httpx.Client(
            base_url="https://api.github.com", transport=httpx.MockTransport(self)
        )
        self.api = closer.GitHub(client, "o/r")

    def __call__(self, request: httpx.Request) -> httpx.Response:
        path = request.url.path.removeprefix("/repos/o/r/")
        body = json.loads(request.content) if request.content else None
        if self.broken == (request.method, path):
            return httpx.Response(503)
        if path == "/graphql":
            if self.broken == "graphql":
                return httpx.Response(200, json={"errors": [{"message": "no"}]})
            edits = {"userContentEdits": {"nodes": self.edits}}
            return httpx.Response(200, json={"data": {"repository": {"issue": edits}}})
        if request.method != "GET":
            self.writes.append((request.method, path, body))
            if path == "issues/1" and body:
                self.issue = {**self.issue, **body}
            return httpx.Response(200, json={"id": 77})
        if path == "issues" and self.issue["state"] != "open":
            return httpx.Response(200, json=[])
        if path == "issues" and "assignee" in request.url.params:
            assigned = self.issue.get("assignees")
            return httpx.Response(200, json=[self.issue] if assigned else [])
        if path == "issues":
            names = {label["name"] for label in self.issue["labels"]}
            wanted = request.url.params["labels"] in names
            return httpx.Response(200, json=[self.issue] if wanted else [])
        if self.broken == ("endless", path):
            return httpx.Response(
                200, json=[], headers={"Link": f'<{request.url}>; rel="next"'}
            )
        return httpx.Response(
            200,
            json={
                "issues/1": self.issue,
                "issues/1/timeline": self.timeline,
                "issues/comments/5/reactions": self.reactions,
                "collaborators/kim/permission": {"permission": self.permission},
            }[path],
        )

    def run(self) -> bool:
        return closer.close_unanswered(self.api, NOW)


def issue(*labels: str, **fields) -> dict:
    return {
        "number": 1,
        "state": "open",
        "user": REPORTER,
        "author_association": "NONE",
        "labels": [{"name": name} for name in labels],
        **fields,
    }


# The notice .github/agentic/flows/backlog.py posts, and Marvin's older wording.
WARNINGS = [
    "Possible duplicate issue: #5\n\nSame crash.",
    "Found 2 possible duplicate issues:\n\n1. #5",
]


def duplicate(*after: dict, body: str = WARNINGS[0], age: float = 4, **fields):
    return FakeGitHub(
        issue("potential-duplicate"),
        [said(BOT, body, days_ago(age), id=5), *after],
        **fields,
    )


CLEARED = [("DELETE", "issues/1/labels/potential-duplicate", None)]


@pytest.mark.parametrize("body", WARNINGS)
def test_an_unanswered_duplicate_is_closed_as_one(body: str):
    github = duplicate(body=body)
    assert github.run()
    assert github.writes == [
        ("POST", "issues/1/labels", {"labels": ["duplicate"]}),
        ("POST", "issues/1/comments", {"body": closer.DUPLICATE_NOTICE}),
        ("PATCH", "issues/1", {"state": "closed", "state_reason": "not_planned"}),
        *CLEARED,
    ]


def test_a_duplicate_waits_three_days():
    github = duplicate(age=2.9)
    assert github.run()
    assert github.writes == []


@pytest.mark.parametrize(
    "github",
    [
        duplicate(said(OTHER, "Not the same", days_ago(3.5))),
        duplicate(said(None, "Deleted account", days_ago(3.5))),
        duplicate(reactions=[{"content": "-1"}]),
        duplicate(reactions=[{"content": "confused"}]),
        duplicate(said(ACTIONS, closer.DUPLICATE_NOTICE, days_ago(1))),
        FakeGitHub(
            issue("potential-duplicate"), [said(OTHER, WARNINGS[0], days_ago(4))]
        ),
    ],
    ids=["comment", "ghost", "thumbs-down", "confused", "closed-once", "no-notice"],
)
def test_a_contested_duplicate_only_loses_the_label(github: FakeGitHub):
    assert github.run()
    assert github.writes == CLEARED


def test_other_bots_and_reactions_do_not_contest_a_duplicate():
    github = duplicate(
        said(BOT, "Coverage report", days_ago(1)), reactions=[{"content": "+1"}]
    )
    assert github.run()
    assert ("PATCH", "issues/1") in [write[:2] for write in github.writes]


def needs_mre(*events: dict, age: float = 8, association: str = "NONE", **fields):
    return FakeGitHub(
        issue("needs MRE", author_association=association),
        [labeled("needs MRE", days_ago(age)), *events],
        **fields,
    )


def edit(user: dict, at: str) -> dict:
    return {"editedAt": at, "editor": {"databaseId": user["id"]}}


@pytest.mark.parametrize(
    "github",
    [
        needs_mre(),
        needs_mre(association="CONTRIBUTOR"),
        needs_mre(said(OTHER, "Me too", days_ago(1))),
        needs_mre(said(REPORTER, "Before the label", days_ago(9))),
        needs_mre(
            edits=[
                edit(REPORTER, days_ago(9)),
                edit(OTHER, days_ago(1)),
                {"editedAt": days_ago(1), "editor": None},
            ]
        ),
    ],
    ids=["silent", "contributor", "other-comment", "old-comment", "old-edit"],
)
def test_an_issue_without_an_mre_is_closed_as_not_planned(github: FakeGitHub):
    assert github.run()
    assert github.writes == [
        ("POST", "issues/1/comments", {"body": closer.MRE_NOTICE}),
        ("PATCH", "issues/1", {"state": "closed", "state_reason": "not_planned"}),
    ]


@pytest.mark.parametrize(
    "github",
    [
        needs_mre(age=6.9),
        needs_mre(labeled("needs MRE", days_ago(1))),
        needs_mre(association="OWNER"),
        needs_mre(association="MEMBER"),
        needs_mre(association="COLLABORATOR"),
        needs_mre(said(REPORTER, "Here it is", days_ago(1))),
        needs_mre(did("renamed", REPORTER, days_ago(1))),
        needs_mre(edits=[edit(REPORTER, days_ago(1))]),
        needs_mre(did("reopened", OTHER, days_ago(1))),
        FakeGitHub(issue("needs MRE")),
    ],
    ids=[
        "recent",
        "relabeled",
        "owner",
        "member",
        "collaborator",
        "comment",
        "renamed",
        "edited",
        "reopened",
        "unknown-label-date",
    ],
)
def test_an_mre_issue_stays_open(github: FakeGitHub):
    assert github.run()
    assert github.writes == []


@pytest.mark.parametrize(
    "github",
    [
        duplicate(broken=("GET", "issues/1/timeline")),
        duplicate(broken=("endless", "issues/1/timeline")),
        duplicate(broken=("GET", "issues/comments/5/reactions")),
        needs_mre(broken=("GET", "issues/1/timeline")),
        needs_mre(broken=("endless", "issues/1/timeline")),
        needs_mre(broken="graphql"),
    ],
)
def test_incomplete_evidence_changes_nothing_and_fails_the_run(github: FakeGitHub):
    assert not github.run()
    assert github.writes == []


def test_a_failed_close_takes_its_notice_back():
    github = needs_mre(broken=("PATCH", "issues/1"))
    assert not github.run()
    assert [write[:2] for write in github.writes] == [
        ("POST", "issues/1/comments"),
        ("DELETE", "issues/comments/77"),
    ]


def closed(label: str, *before: dict, by: dict = ACTIONS, lag: int = 1) -> FakeGitHub:
    """An issue the script closed a day ago; `lag` puts its notice after the close."""
    at = NOW - timedelta(days=1)
    close = did("closed", by, (at + timedelta(seconds=1)).isoformat())
    notice = said(
        by, closer.CLOSING_LINES[label], (at + timedelta(seconds=lag)).isoformat()
    )
    pair = [notice, close] if lag < 0 else [close, notice]
    return FakeGitHub(
        issue(label, state="closed", closed_at=at.isoformat()), [*before, *pair]
    )


def reply(github: FakeGitHub, user=REPORTER, association="NONE", at=None, **fields):
    event = {
        "issue": {**github.issue, **fields},
        "comment": {
            "id": 6,
            "user": user,
            "author_association": association,
            "created_at": at or days_ago(0.5),
        },
    }
    closer.reopen_on_reply(github.api, event)


REOPEN = ("PATCH", "issues/1", {"state": "open"})
REOPENED = {
    "duplicate": [REOPEN],
    "needs MRE": [REOPEN, ("DELETE", "issues/1/labels/needs MRE", None)],
}


@pytest.mark.parametrize("label", REOPENED)
@pytest.mark.parametrize("by", [ACTIONS, MARVIN], ids=["actions", "marvin"])
@pytest.mark.parametrize("lag", [-2, 2], ids=["notice-first", "close-first"])
@pytest.mark.parametrize(
    ("user", "association"),
    [(REPORTER, "NONE"), (OTHER, "CONTRIBUTOR"), (OTHER, "MEMBER")],
)
def test_a_reply_reopens_our_closure(label, by, lag, user, association):
    github = closed(label, by=by, lag=lag)
    reply(github, user, association)
    assert github.writes == REOPENED[label]


@pytest.mark.parametrize("label", REOPENED)
def test_replies_that_do_not_count(label: str):
    github = closed(label)
    reply(github, OTHER, "NONE")
    reply(github, {**REPORTER, "type": "Bot"})
    reply(github, at=days_ago(2))
    reply(github, pull_request={})
    reply(github, state="open")
    reply(github, labels=[{"name": "bug"}])
    assert github.writes == []


@pytest.mark.parametrize("label", REOPENED)
def test_a_closure_that_is_not_ours_stays_closed(label: str):
    by_hand = closed(label)
    by_hand.timeline[0]["actor"] = OTHER
    reply(by_hand)
    assert by_hand.writes == []

    # Our notice belongs to an earlier closure that was already reopened.
    earlier = closed(label, lag=-3)
    earlier.timeline.insert(1, did("reopened", OTHER, days_ago(1)))
    reply(earlier)
    assert earlier.writes == []

    # The notice is for the other rule's label.
    other_rule = closed(label)
    other_rule.issue["labels"] = [{"name": name} for name in REOPENED if name != label]
    reply(other_rule)
    assert other_rule.writes == []


@pytest.mark.parametrize("label", REOPENED)
@pytest.mark.parametrize(
    "change", [{"state": "open"}, {"closed_at": days_ago(0.1)}, {"labels": []}]
)
def test_an_issue_that_changed_after_the_reply_is_left_alone(label: str, change: dict):
    github = closed(label)
    snapshot = dict(github.issue)
    github.issue.update(change)
    reply(github, **snapshot)
    assert github.writes == []


KIM = {"id": 4, "type": "User", "login": "kim"}


def assignment(*after: dict, age: float = 20, permission: str = "read") -> FakeGitHub:
    given = did("assigned", OTHER, days_ago(age), assignee=KIM)
    github = FakeGitHub(issue(assignees=[KIM]), [given, *after])
    github.permission = permission
    return github


def pull(user: dict, state: str, updated: float) -> dict:
    source = {
        "user": user,
        "state": state,
        "updated_at": days_ago(updated),
        "pull_request": {},
    }
    return did("cross-referenced", user, days_ago(18), source={"issue": source})


CHECK = closer.CHECK_NOTICE.format(login="kim", number=1)


@pytest.mark.parametrize(
    "github",
    [
        assignment(age=3),
        assignment(),
        # Other people's work on it isn't theirs.
        assignment(said(OTHER, "Any news?", days_ago(2)), pull(OTHER, "open", 1)),
        assignment(said(KIM, "On it", days_ago(15)), pull(KIM, "closed", 16)),
        # They answered the last time, then went quiet again.
        assignment(said(ACTIONS, CHECK, days_ago(12)), said(KIM, "Yes", days_ago(10))),
        # Only our own question starts the clock.
        assignment(said(OTHER, CHECK, days_ago(9))),
    ],
)
def test_a_quiet_assignee_is_asked_first(github: FakeGitHub):
    assert github.run()
    assert github.writes == [("POST", "issues/1/comments", {"body": CHECK})]


def test_an_assignment_is_let_go_when_nobody_answers():
    github = assignment(said(ACTIONS, CHECK, days_ago(4)))
    assert github.run()
    notice = closer.UNASSIGN_NOTICE.format(login="kim", number=1)
    assert github.writes == [
        ("DELETE", "issues/1/assignees", {"assignees": ["kim"]}),
        ("POST", "issues/1/comments", {"body": notice}),
    ]


@pytest.mark.parametrize(
    "github",
    [
        assignment(age=1),
        assignment(said(ACTIONS, CHECK, days_ago(2))),
        # They answered, and may have said when they'll get to it.
        assignment(
            said(ACTIONS, CHECK, days_ago(6)), said(KIM, "Next week", days_ago(5))
        ),
        assignment(said(KIM, "Still on it", days_ago(1))),
        assignment(pull(KIM, "open", 17)),
        assignment(pull(KIM, "closed", 1)),
        assignment(permission="write"),
        # GitHub's record of the assignment is missing, so nothing says how old it is.
        FakeGitHub(issue(assignees=[KIM])),
        FakeGitHub(issue(assignees=[{**BOT, "login": "a[bot]"}])),
    ],
)
def test_an_assignment_someone_works_on_is_kept(github: FakeGitHub):
    assert github.run()
    assert github.writes == []


def test_an_issue_one_rule_closed_is_left_alone_by_the_others():
    old = days_ago(20)
    github = FakeGitHub(
        issue("potential-duplicate", "needs MRE", assignees=[KIM]),
        [
            did("assigned", OTHER, old, assignee=KIM),
            labeled("needs MRE", old),
            said(BOT, WARNINGS[0], old, id=5),
        ],
    )
    assert github.run()
    notices = [body for _, path, body in github.writes if path == "issues/1/comments"]
    assert notices == [{"body": closer.DUPLICATE_NOTICE}]
    assert ("DELETE", "issues/1/assignees", {"assignees": ["kim"]}) not in github.writes

#!/usr/bin/env python
# /// script
# requires-python = ">=3.11"
# dependencies = [
#     "httpx",
# ]
# ///
"""
Close issues whose question went unanswered, reopen them on a reply, and let go of
assignments nobody is working on.

Once a day it closes:
- a `potential-duplicate` issue, 3 days after the bot's duplicate notice, if no
  person commented and nobody reacted 👎 or 😕 to the notice;
- a `needs MRE` issue, 7 days after the label, if its author hasn't commented
  or edited the issue since and nobody reopened it. Maintainers' own issues are
  skipped.

It also asks a contributor how it is going 2 days after their last sign of work on an
issue: the assignment itself, a comment of theirs, or activity on a pull request of
theirs that names it. After 3 more days without an answer it unassigns them. Someone who
answers isn't asked again for a week, since they may have said when they'll get to it.
While an issue is assigned, triage leaves it alone and nobody else picks it up, so an
assignment nobody works on keeps a bug from being fixed. An open pull request keeps the assignment:
the backlog pass judges it, and triage finishes one its author left
(.github/agentic/flows/fixes.py).

The five days in all come from the 320 assignments made between April and December 2026:
of the people whose pull request merged, half opened it within a day of being assigned
and nine in ten within 5 days.

When the author or an established contributor replies to one of these closures,
the issue reopens.
"""

import json
import os
from datetime import UTC, datetime, timedelta
from pathlib import Path
from urllib.parse import quote

import httpx

MARVIN_BOT_ID = 225465937
# github-actions[bot] closes now; Marvin's older closures stay recognized.
ACTIONS_BOT_ID = 41898282
CLOSER_IDS = {MARVIN_BOT_ID, ACTIONS_BOT_ID}
MAINTAINER_ASSOCIATIONS = {"COLLABORATOR", "MEMBER", "OWNER"}
ESTABLISHED_ASSOCIATIONS = {"CONTRIBUTOR", *MAINTAINER_ASSOCIATIONS}

MAYBE_DUPLICATE_LABEL = "potential-duplicate"
DUPLICATE_LABEL = "duplicate"
MRE_LABEL = "needs MRE"
DUPLICATE_COOLDOWN = timedelta(days=3)
MRE_COOLDOWN = timedelta(days=7)
# How long an assignment is quiet before we ask about it, and then before we let it go.
ASSIGNMENT_CHECK = timedelta(days=2)
ASSIGNMENT_COOLDOWN = timedelta(days=3)
# How long an answer keeps us from asking again.
ANSWER_LASTS = timedelta(days=7)
MAINTAINER_ROLES = {"admin", "maintain", "write"}

# The triage flow's duplicate notice contains this (duplicate_notice in
# .github/agentic/flows/backlog.py).
DUPLICATE_WARNING = "possible duplicate issue"
# How each closing comment starts, by the label a closed issue carries. A reply
# only reopens an issue closed with one of these, so don't reword them.
CLOSING_LINES = {
    DUPLICATE_LABEL: "Closing this issue as a duplicate based on the automated analysis above.",
    MRE_LABEL: (
        "This issue is being automatically closed because we requested a minimal "
        "reproducible example (MRE) 7 days ago and haven't received a response "
        "from the issue author."
    ),
}
DUPLICATE_NOTICE = (
    f"{CLOSING_LINES[DUPLICATE_LABEL]}\n\n"
    "The duplicate issues identified contain existing discussions and potential "
    "solutions. Please add your 👍 to those issues if they match your use case.\n\n"
    "If you opened this issue and it isn't a duplicate, reply here saying why and "
    "it will reopen."
)
MRE_NOTICE = (
    f"{CLOSING_LINES[MRE_LABEL]}\n\n"
    "If you opened this issue, reply here with an MRE, or say why this was closed "
    "in error, and it will reopen. An MRE should be a complete, runnable code "
    "snippet that demonstrates the problem."
)

CHECK_MARK = "<!-- fastmcp-assignment-check:{login} -->"
CHECK_NOTICE = (
    "@{login} Are you still working on this? A comment here or a pull request with "
    "`Fixes #{number}` in it keeps the issue yours. If you don't have the time, that's "
    "fine: without an answer in three days, I'll unassign you so it can move on.\n\n"
    f"{CHECK_MARK}"
)
UNASSIGN_NOTICE = (
    "@{login} I'm unassigning you, since I haven't heard back and "
    "that keeps the issue open for someone else. If you're still on it, open your pull "
    "request with `Fixes #{number}` in it. Triage reads it and can assign you again."
)

# GitHub's REST timeline has no event for an edit to the issue's description.
BODY_EDITS = """
query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    issue(number: $number) {
      userContentEdits(first: 100) {
        nodes { editedAt editor { ... on User { databaseId } } }
      }
    }
  }
}
"""


class GitHub:
    def __init__(self, client: httpx.Client, repository: str):
        self.client = client
        self.repository = repository

    def request(self, method: str, path: str, **kwargs) -> httpx.Response:
        response = self.client.request(
            method, f"/repos/{self.repository}/{path}", **kwargs
        )
        response.raise_for_status()
        return response

    def read_all(self, path: str, **params: str) -> list[dict]:
        """Every record, or an error: partial evidence must not close an issue."""
        records = []
        for page in range(1, 11):
            response = self.request(
                "GET", path, params={**params, "per_page": 100, "page": page}
            )
            records.extend(response.json())
            if "next" not in response.links:
                return records
        raise ValueError(f"{path} has more than ten pages")

    def open_issues(self, label: str) -> list[dict]:
        items = self.read_all("issues", state="open", labels=label)
        return [item for item in items if "pull_request" not in item]

    def assigned_issues(self) -> list[dict]:
        items = self.read_all("issues", state="open", assignee="*")
        return [item for item in items if "pull_request" not in item]

    def maintains(self, login: str) -> bool:
        found = self.request("GET", f"collaborators/{login}/permission").json()
        roles = {found.get("permission"), found.get("role_name")}
        return bool(roles & MAINTAINER_ROLES)

    def unassign(self, number: int, login: str) -> None:
        self.request(
            "DELETE", f"issues/{number}/assignees", json={"assignees": [login]}
        )
        notice = UNASSIGN_NOTICE.format(login=login, number=number)
        self.request("POST", f"issues/{number}/comments", json={"body": notice})

    def ask_assignee(self, number: int, login: str) -> None:
        notice = CHECK_NOTICE.format(login=login, number=number)
        self.request("POST", f"issues/{number}/comments", json={"body": notice})

    def timeline(self, number: int) -> list[dict]:
        return self.read_all(f"issues/{number}/timeline")

    def reactions(self, comment_id: int) -> list[dict]:
        return self.read_all(f"issues/comments/{comment_id}/reactions")

    def body_edits(self, number: int) -> list[dict]:
        owner, name = self.repository.split("/")
        response = self.client.post(
            "/graphql",
            json={
                "query": BODY_EDITS,
                "variables": {"owner": owner, "name": name, "number": number},
            },
        )
        response.raise_for_status()
        result = response.json()
        if result.get("errors"):
            raise ValueError(f"could not read edits: {result['errors']}")
        edits = result["data"]["repository"]["issue"]["userContentEdits"]
        return edits["nodes"] if edits else []

    def remove_label(self, number: int, label: str) -> None:
        try:
            self.request("DELETE", f"issues/{number}/labels/{quote(label)}")
        except httpx.HTTPStatusError as error:
            if error.response.status_code != 404:  # 404: already gone
                raise

    def close(self, number: int, notice: str) -> None:
        comment = self.request(
            "POST", f"issues/{number}/comments", json={"body": notice}
        ).json()
        try:
            self.request(
                "PATCH",
                f"issues/{number}",
                json={"state": "closed", "state_reason": "not_planned"},
            )
        except httpx.HTTPStatusError:
            # Don't leave a closing notice on an open issue.
            self.request("DELETE", f"issues/comments/{comment['id']}")
            raise


def when(value: str) -> datetime:
    return datetime.fromisoformat(value)


def user_of(item: dict) -> dict:
    """Who opened an issue, or wrote or did a timeline entry; {} if unknown."""
    return item.get("user") or item.get("actor") or {}


def labels_of(issue: dict) -> set[str]:
    return {label["name"] for label in issue["labels"]}


def check_duplicate(github: GitHub, issue: dict, now: datetime) -> None:
    number = issue["number"]
    comments = [e for e in github.timeline(number) if e["event"] == "commented"]
    bot_comments = [c for c in comments if user_of(c).get("type") == "Bot"]
    warning = next(
        (c for c in bot_comments if DUPLICATE_WARNING in (c["body"] or "").lower()),
        None,
    )
    closed_before = any(
        "closing this issue as a duplicate" in (c["body"] or "").lower()
        for c in bot_comments
    )
    if warning is None or closed_before:
        # Nothing to act on, or someone reopened it after an earlier close.
        github.remove_label(number, MAYBE_DUPLICATE_LABEL)
        print(f"#{number}: cleared, no notice or already closed once")
        return
    warned_at = when(warning["created_at"])
    if now - warned_at < DUPLICATE_COOLDOWN:
        return
    if any(
        user_of(c).get("type") != "Bot" and when(c["created_at"]) > warned_at
        for c in comments
    ) or any(
        r["content"] in {"-1", "confused"} for r in github.reactions(warning["id"])
    ):
        github.remove_label(number, MAYBE_DUPLICATE_LABEL)
        print(f"#{number}: cleared, someone answered the duplicate notice")
        return
    # Labeled first: a reply only reopens an issue that carries the label.
    github.request(
        "POST", f"issues/{number}/labels", json={"labels": [DUPLICATE_LABEL]}
    )
    github.close(number, DUPLICATE_NOTICE)
    github.remove_label(number, MAYBE_DUPLICATE_LABEL)
    print(f"#{number}: closed as a duplicate")


def check_mre(github: GitHub, issue: dict, now: datetime) -> None:
    number = issue["number"]
    if issue["author_association"] in MAINTAINER_ASSOCIATIONS:
        return
    timeline = github.timeline(number)
    # The latest time the label went on.
    asked_at = max(
        (
            when(e["created_at"])
            for e in timeline
            if e["event"] == "labeled" and e["label"]["name"] == MRE_LABEL
        ),
        default=None,
    )
    if asked_at is None:
        print(f"#{number}: skipped, no record of when it was labeled")
        return
    if now - asked_at < MRE_COOLDOWN:
        return
    if any(
        e["event"] == "reopened" and when(e["created_at"]) > asked_at for e in timeline
    ):
        return
    author = user_of(issue).get("id")
    if any(
        e["event"] in {"commented", "renamed"}
        and user_of(e).get("id") == author
        and when(e["created_at"]) > asked_at
        for e in timeline
    ) or any(
        (edit["editor"] or {}).get("databaseId") == author
        and when(edit["editedAt"]) > asked_at
        for edit in github.body_edits(number)
    ):
        return
    github.close(number, MRE_NOTICE)
    print(f"#{number}: closed, no reproducible example")


def last_sign(timeline: list[dict], assignee: int) -> datetime | None:
    """When the assignee last did something about the issue; None while a pull request
    of theirs is open, or when the timeline doesn't say when they were assigned."""
    seen, assigned = [], False
    for entry in timeline:
        if entry["event"] == "assigned":
            if (entry.get("assignee") or {}).get("id") == assignee:
                assigned = True
                seen.append(when(entry["created_at"]))
        elif entry["event"] == "commented" and user_of(entry).get("id") == assignee:
            seen.append(when(entry["created_at"]))
        elif entry["event"] == "cross-referenced":
            source = (entry.get("source") or {}).get("issue") or {}
            if "pull_request" not in source or user_of(source).get("id") != assignee:
                continue
            if source["state"] == "open":
                return None
            seen.append(when(source["updated_at"]))
    return max(seen) if assigned else None


def check_assignment(github: GitHub, issue: dict, now: datetime) -> None:
    number = issue["number"]
    people = [a for a in issue["assignees"] if a.get("type") == "User"]
    timeline = github.timeline(number) if people else []
    for person in people:
        seen = last_sign(timeline, person["id"])
        if seen is None or now - seen < ASSIGNMENT_CHECK:
            continue
        login = person["login"]
        mark = CHECK_MARK.format(login=login)
        asked = max(
            (
                when(entry["created_at"])
                for entry in timeline
                if entry["event"] == "commented"
                and user_of(entry).get("id") in CLOSER_IDS
                and mark in (entry["body"] or "")
            ),
            default=None,
        )
        waiting = asked is not None and asked > seen
        if asked and not waiting and now - seen < ANSWER_LASTS:
            continue
        if waiting and now - asked < ASSIGNMENT_COOLDOWN:
            continue
        if github.maintains(login):
            continue
        if waiting:
            github.unassign(number, login)
            print(f"#{number}: unassigned {login}, quiet since {seen:%Y-%m-%d}")
        else:
            github.ask_assignee(number, login)
            print(f"#{number}: asked {login}, quiet since {seen:%Y-%m-%d}")


def closed_by_this_script(timeline: list[dict], issue: dict) -> bool:
    """Whether the issue's current closure is one of ours, with its notice."""
    changes = [
        i for i, e in enumerate(timeline) if e["event"] in {"closed", "reopened"}
    ]
    if not changes:
        return False
    last = timeline[changes[-1]]
    closed_at = when(issue["closed_at"])
    if (
        last["event"] != "closed"
        or user_of(last).get("id") not in CLOSER_IDS
        # The event can be stamped a second after the issue's own closed_at.
        or abs(when(last["created_at"]) - closed_at) > timedelta(seconds=10)
    ):
        return False
    lines = tuple(CLOSING_LINES[n] for n in labels_of(issue) if n in CLOSING_LINES)
    # Older MRE closures got their notice just after the close, not before.
    since_last_change = timeline[changes[-2] + 1 if len(changes) > 1 else 0 :]
    return any(
        e["event"] == "commented"
        and user_of(e).get("id") in CLOSER_IDS
        and (e["body"] or "").startswith(lines)
        and abs(when(e["created_at"]) - closed_at) <= timedelta(minutes=5)
        for e in since_last_change
    )


def reopen_on_reply(github: GitHub, event: dict) -> None:
    issue, comment = event["issue"], event["comment"]
    number, author = issue["number"], comment["user"]
    if (
        issue["state"] != "closed"
        or "pull_request" in issue
        or not labels_of(issue) & CLOSING_LINES.keys()
        or author["type"] != "User"
        or when(comment["created_at"]) < when(issue["closed_at"])
        or (
            author["id"] != user_of(issue).get("id")
            and comment["author_association"] not in ESTABLISHED_ASSOCIATIONS
        )
        or not closed_by_this_script(github.timeline(number), issue)
    ):
        return
    # The event is a snapshot: check that nothing has changed since.
    current = github.request("GET", f"issues/{number}").json()
    if (
        current["state"] != "closed"
        or current["closed_at"] != issue["closed_at"]
        or not labels_of(current) & labels_of(issue) & CLOSING_LINES.keys()
    ):
        return
    github.request("PATCH", f"issues/{number}", json={"state": "open"})
    if MRE_LABEL in labels_of(current):
        # Left on, the label would close the issue again.
        github.remove_label(number, MRE_LABEL)
    print(f"#{number}: reopened after comment {comment['id']}")


def close_unanswered(github: GitHub, now: datetime) -> bool:
    """Run every rule; False if any issue could not be checked."""
    ok = True
    # Each rule lists its issues when its turn comes, without the ones just closed.
    for issues, check in (
        (lambda: github.open_issues(MAYBE_DUPLICATE_LABEL), check_duplicate),
        (lambda: github.open_issues(MRE_LABEL), check_mre),
        (github.assigned_issues, check_assignment),
    ):
        for issue in issues():
            try:
                check(github, issue, now)
            except (httpx.HTTPError, ValueError, KeyError, TypeError) as error:
                print(f"#{issue['number']}: failed: {error}")
                ok = False
    return ok


def main() -> None:
    headers = {
        "Authorization": f"Bearer {os.environ['GITHUB_TOKEN']}",
        "Accept": "application/vnd.github+json",
    }
    with httpx.Client(base_url="https://api.github.com", headers=headers) as client:
        github = GitHub(client, os.environ["GITHUB_REPOSITORY"])
        if os.environ.get("GITHUB_EVENT_NAME") == "issue_comment":
            event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
            reopen_on_reply(github, event)
        elif not close_unanswered(github, datetime.now(UTC)):
            raise SystemExit(1)


if __name__ == "__main__":
    main()

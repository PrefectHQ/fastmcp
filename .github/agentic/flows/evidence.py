"""Collect the GitHub evidence triage judges an issue on.

Plain Python over GitHub's REST API, so it runs anywhere triage does: a flow,
a code node with no `gh`, `jq` or `git`, or a test with canned responses.
`read` takes an API path (with any query) and returns the parsed JSON.
"""

from __future__ import annotations

import json
import re
from collections.abc import Callable
from datetime import UTC, datetime
from urllib.parse import urlencode

REPOSITORY = "PrefectHQ/fastmcp"
BASES = ("main", "release/3.x", "release/2.x")
MAX_LINKED = 30
MAX_CANONICAL = 3
MAX_BYTES = 250_000
STOPWORDS = frozenset(
    "fastmcp with when from that does doesn have this into after before without "
    "using support fails returns error".split()
)
MAINTAINERS = frozenset({"OWNER", "MEMBER", "COLLABORATOR"})
LOCAL_REFERENCE = (
    r"(?:https://github\.com/PrefectHQ/fastmcp/pull/|(?<![A-Za-z0-9_/=?&])#)"
    r"([1-9][0-9]*)(?![0-9])"
    r"(?!(?:\]\()(?!https://github\.com/PrefectHQ/fastmcp/pull/))"
)
CANONICAL_BEFORE = re.compile(
    r"\b(?:canonical(?:\s+(?:PR|pull\s+request|fix|change|implementation))?"
    r"(?:\s+(?:is|at|in))?|superseded\s+by|superseding\s+(?:PR|pull\s+request)"
    r"|(?:duplicate|redundant)\s+(?:of|with)|in\s+favou?r\s+of)[ \t:*`\[(]*"
    + LOCAL_REFERENCE,
    re.I,
)
CANONICAL_AFTER = re.compile(
    LOCAL_REFERENCE + r"\s+(?:as|is)\s+(?:the\s+)?canonical\b", re.I
)
ALREADY_COVERS = re.compile(LOCAL_REFERENCE + r"\s+already\s+(?:fixes|covers)\b", re.I)
DUPLICATE_WORD = re.compile(r"\b(?:duplicate|redundant)\b", re.I)

Read = Callable[[str], object]


class EvidenceError(RuntimeError):
    """The evidence can't be collected whole; retry or narrow the item."""


def _pick(value: object, *keys: str) -> dict:
    source = value if isinstance(value, dict) else {}
    return {key: source.get(key) for key in keys}


def _user(value: object) -> dict:
    return _pick(value, "id", "login", "type")


def _source(source: object) -> dict | None:
    if not isinstance(source, dict):
        return None
    issue = source.get("issue")
    if isinstance(issue, dict):
        issue = {
            **_pick(issue, "number", "title", "state", "html_url"),
            "pull_request": issue.get("pull_request") is not None,
            "repository": {
                "full_name": (issue.get("repository") or {}).get("full_name")
            },
        }
    return {"type": source.get("type"), "issue": issue}


def _comment(comment: dict) -> dict:
    return {
        **_pick(comment, "id", "body", "html_url", "created_at", "updated_at"),
        "author_association": comment.get("author_association"),
        "user": _user(comment.get("user")),
    }


def references(number: int) -> re.Pattern[str]:
    """Text that names `number` as an issue or PR."""
    return re.compile(rf"(#|/issues/|/pull/){number}(?![0-9])")


def closes(number: int) -> re.Pattern[str]:
    return re.compile(
        rf"(?i)(fix(es|ed)?|close[sd]?|resolve[sd]?)\s+#{number}(?![0-9])"
    )


def title_query(title: str) -> str | None:
    """A search for PRs that share the issue title's distinctive words."""
    words = re.findall(r"[A-Za-z_][A-Za-z0-9_]{3,}", re.sub(r"\[[Bb]ug\]", "", title))
    kept = sorted({word for word in words if word.lower() not in STOPWORDS})
    kept.sort(key=len, reverse=True)
    if not kept:
        return None
    return f"repo:{REPOSITORY} is:pr " + " ".join(f'"{word}"' for word in kept[:6])


def canonical_references(prs: list[dict]) -> list[dict]:
    """PRs that a maintainer's comment names as the canonical one for another PR."""
    found = {}
    for pr in prs:
        for comment in pr.get("comments") or []:
            user = comment.get("user") or {}
            if user.get("type") != "User":
                continue
            if comment.get("author_association") not in MAINTAINERS:
                continue
            body = comment.get("body") or ""
            numbers = CANONICAL_BEFORE.findall(body) + CANONICAL_AFTER.findall(body)
            if DUPLICATE_WORD.search(body):
                numbers += ALREADY_COVERS.findall(body)
            for raw in numbers:
                number = int(raw)
                if number == pr["number"]:
                    continue
                key = (number, pr["number"], comment.get("id"))
                found[key] = {
                    "number": number,
                    "source_pr": pr["number"],
                    "comment_id": comment.get("id"),
                    "comment_url": comment.get("html_url"),
                    "author": user.get("login"),
                    "author_association": comment.get("author_association"),
                }
    return [found[key] for key in sorted(found)]


class Collector:
    def __init__(self, read: Read) -> None:
        self._read = read

    def get(self, path: str) -> object:
        value = self._read(path)
        if value is None:
            raise EvidenceError(f"GitHub returned nothing for {path}")
        return value

    def record(self, path: str) -> dict:
        value = self.get(path)
        if not isinstance(value, dict):
            raise EvidenceError(f"Expected one record from {path}")
        return value

    def pages(self, path: str, key: str | None = None) -> list:
        result: list = []
        separator = "&" if "?" in path else "?"
        for page in range(1, 11):
            batch = self.get(f"{path}{separator}per_page=100&page={page}")
            if key is not None:
                batch = batch.get(key) if isinstance(batch, dict) else None
            if not isinstance(batch, list):
                raise EvidenceError(f"Expected a page from {path}")
            result.extend(batch)
            if len(batch) < 100:
                return result
        raise EvidenceError(
            "Evidence pagination exceeded 1000 records; refusing incomplete intake"
        )

    def search(self, query: str) -> dict:
        found = self.get("search/issues?" + urlencode({"q": query, "per_page": 100}))
        if not isinstance(found, dict):
            raise EvidenceError("Invalid search result")
        return found

    def pr(self, number: int, discussion: bool) -> dict:
        repo = f"repos/{REPOSITORY}"
        raw = self.record(f"{repo}/pulls/{number}")
        pr = {
            **_pick(
                raw,
                "number",
                "title",
                "body",
                "state",
                "draft",
                "merged",
                "html_url",
                "updated_at",
            ),
            "user": _user(raw.get("user")),
            "labels": [label["name"] for label in raw.get("labels") or []],
            "base_ref": raw["base"]["ref"],
            "base_sha": raw["base"]["sha"],
            "head_ref": raw["head"]["ref"],
            "head_sha": raw["head"]["sha"],
            "head_repository": (raw["head"].get("repo") or {}).get("full_name"),
        }
        if not discussion:
            return {**pr, "discussion_collected": False}
        head = pr["head_sha"]
        return {
            **pr,
            "comments": [
                _comment(c) for c in self.pages(f"{repo}/issues/{number}/comments")
            ],
            "timeline": [
                {
                    **_pick(event, "id", "event", "created_at", "label"),
                    "source": _source(event.get("source")),
                    "actor": _user(event.get("actor")),
                }
                for event in self.pages(f"{repo}/issues/{number}/timeline")
            ],
            "reviews": [
                {
                    **_pick(
                        review,
                        "id",
                        "state",
                        "body",
                        "submitted_at",
                        "commit_id",
                        "html_url",
                    ),
                    "user": _user(review.get("user")),
                }
                for review in self.pages(f"{repo}/pulls/{number}/reviews")
            ],
            "review_comments": [
                {
                    **_pick(
                        comment,
                        "id",
                        "body",
                        "path",
                        "line",
                        "original_line",
                        "commit_id",
                        "original_commit_id",
                        "created_at",
                        "updated_at",
                        "html_url",
                        "in_reply_to_id",
                    ),
                    "user": _user(comment.get("user")),
                }
                for comment in self.pages(f"{repo}/pulls/{number}/comments")
            ],
            "checks": [
                _pick(
                    check,
                    "id",
                    "name",
                    "head_sha",
                    "status",
                    "conclusion",
                    "details_url",
                    "completed_at",
                )
                for check in self.pages(
                    f"{repo}/commits/{head}/check-runs?filter=latest", "check_runs"
                )
            ],
            "statuses": [
                _pick(
                    status,
                    "id",
                    "context",
                    "state",
                    "target_url",
                    "created_at",
                    "updated_at",
                )
                for status in self.pages(f"{repo}/commits/{head}/statuses")
            ],
        }


def collect(
    read: Read, issue: int, base: str = "main", publication: bool = False
) -> dict:
    """Everything triage reads about `issue`: the issue, its discussion and its PRs.

    Linked PRs come with their full discussion, reviews and checks; PRs that only
    share title words are leads, listed without discussion and bounded so that
    the linked ones always fit. Raises EvidenceError when the evidence would be
    incomplete or changed while it was read, so the caller retries.
    """
    if issue < 1 or base not in BASES:
        raise ValueError("Invalid evidence request")
    github = Collector(read)
    repo = f"repos/{REPOSITORY}"
    raw = github.record(f"{repo}/issues/{issue}")
    if raw.get("pull_request") is not None:
        raise EvidenceError(f"#{issue} is a pull request")
    item = {
        **_pick(
            raw,
            "number",
            "title",
            "body",
            "state",
            "html_url",
            "updated_at",
            "author_association",
        ),
        "user": _user(raw.get("user")),
        "assignees": [a["login"] for a in raw.get("assignees") or []],
        "labels": [label["name"] for label in raw.get("labels") or []],
        "pull_request": None,
    }
    comments = [_comment(c) for c in github.pages(f"{repo}/issues/{issue}/comments")]
    timeline = [
        {
            **_pick(event, "id", "event", "created_at"),
            "source": _source(event.get("source")),
            **_pick(event, "label", "assignee"),
            "actor": _user(event.get("actor")),
        }
        for event in github.pages(f"{repo}/issues/{issue}/timeline")
    ]
    labels = [
        _pick(label, "name", "description") for label in github.pages(f"{repo}/labels")
    ]
    stacks = github.pages(f"{repo}/stacks")
    base_commit = github.get(f"{repo}/commits/{base}")
    base_sha = base_commit.get("sha") if isinstance(base_commit, dict) else None
    if not base_sha:
        raise EvidenceError(f"No commit for {base}")
    reactions = [
        {
            "comment_id": comment["id"],
            "content": reaction.get("content"),
            "user": _user(reaction.get("user")),
        }
        for comment in comments
        if comment["user"]["type"] == "Bot"
        and "possible duplicate issue" in (comment["body"] or "").lower()
        for reaction in github.pages(
            f"{repo}/issues/comments/{comment['id']}/reactions"
        )
    ]

    names_issue = references(issue)
    by_number = f"repo:{REPOSITORY} is:pr {issue} in:body"
    queries = [by_number, *filter(None, [title_query(str(item["title"] or ""))])]
    searches, matches = [], {}
    for query in queries:
        found = github.search(query)
        complete = (
            found.get("incomplete_results") is False
            and found.get("total_count", 0) <= 100
        )
        # Only the issue-number search finds links; a broad title search just has more leads.
        if query == by_number and not complete:
            raise EvidenceError(f"PR search incomplete: {query}")
        searches.append(
            {
                "query": query,
                "total_count": found.get("total_count"),
                "complete": complete,
            }
        )
        items = found.get("items") or []
        for pr in items:
            if query == by_number and not names_issue.search(pr.get("body") or ""):
                continue
            matches.setdefault(pr["number"], pr)
        if not publication and any(
            closes(issue).search(pr.get("body") or "") for pr in items
        ):
            break

    linked = {
        event["source"]["issue"]["number"]
        for event in timeline
        if event["source"]
        and event["source"]["issue"]
        and event["source"]["issue"]["pull_request"]
        and (
            event["source"]["issue"]["repository"]["full_name"] == REPOSITORY
            or (event["source"]["issue"]["html_url"] or "").startswith(
                f"https://github.com/{REPOSITORY}/pull/"
            )
        )
    }
    linked |= {
        n for n, pr in matches.items() if names_issue.search(pr.get("body") or "")
    }
    if len(linked) > MAX_LINKED:
        raise EvidenceError(
            "More than 30 linked PRs; bounded matching requires narrower investigation"
        )
    # Title-keyword matches are leads, not links: keep the best-ranked ones (search
    # order) that fit the 30 PR bound and say how many were left out, instead of
    # failing the issue. Up to three canonical references are collected beyond it.
    leads = [n for n in matches if n not in linked]
    kept = leads[: MAX_LINKED - len(linked)]
    prs = [github.pr(n, n in linked) for n in sorted(linked | set(kept))]

    refs = canonical_references(prs)
    collected = {
        pr["number"] for pr in prs if pr.get("discussion_collected") is not False
    }
    candidates = sorted({r["number"] for r in refs if r["number"] != issue} - collected)
    if len(candidates) > MAX_CANONICAL:
        raise EvidenceError(
            "More than three canonical PR references; narrow the maintainer discussion before collection"
        )
    canonical = []
    for number in candidates:
        identity = github.get(f"{repo}/issues/{number}")
        if (
            isinstance(identity, dict)
            and identity.get("number") == number
            and identity.get("pull_request") is not None
            and identity.get("html_url")
            == f"https://github.com/{REPOSITORY}/pull/{number}"
        ):
            canonical.append(number)
            prs = [pr for pr in prs if pr["number"] != number]
    prs += [github.pr(n, True) for n in canonical]
    for pr in prs:
        sources = [
            {k: v for k, v in r.items() if k != "number"}
            for r in refs
            if r["number"] == pr["number"]
        ]
        if sources:
            pr["canonical_references"] = sources
    prs.sort(key=lambda pr: pr["number"])

    for pr in prs:
        if pr.get("discussion_collected") is False:
            continue
        now = github.record(f"{repo}/pulls/{pr['number']}")
        if (
            now.get("updated_at") != pr["updated_at"]
            or now["head"]["sha"] != pr["head_sha"]
            or now["base"]["ref"] != pr["base_ref"]
            or now["base"]["sha"] != pr["base_sha"]
            or now.get("state") != pr["state"]
            or now.get("draft") != pr["draft"]
            or sorted(label["name"] for label in now.get("labels") or [])
            != sorted(pr["labels"])
        ):
            raise EvidenceError("Contribution changed during collection; retry intake")
    now = github.record(f"{repo}/issues/{issue}")
    if (
        now.get("updated_at") != item["updated_at"]
        or now.get("state") != item["state"]
        or sorted(label["name"] for label in now.get("labels") or [])
        != sorted(item["labels"])
        or sorted(a["login"] for a in now.get("assignees") or [])
        != sorted(item["assignees"])
    ):
        raise EvidenceError("Issue changed during collection; retry intake")

    numbers = {pr["number"] for pr in prs}
    evidence = {
        "schema_version": 2,
        "collected_at": datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "complete": True,
        "base_sha": base_sha,
        "repository_labels": labels,
        "issue": item,
        "comments": comments,
        "timeline": timeline,
        "reactions": reactions,
        "searches": searches,
        "unlisted_search_matches": len(leads) - len(kept),
        "prs": prs,
        "stacks": [
            stack
            for stack in stacks
            if any(
                pr.get("number") in numbers for pr in stack.get("pull_requests") or []
            )
        ],
    }
    if len(json.dumps(evidence, indent=2, ensure_ascii=False).encode()) > MAX_BYTES:
        raise EvidenceError("Evidence exceeds the 250 KB intake bound")
    return evidence

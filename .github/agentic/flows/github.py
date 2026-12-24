"""GitHub access for triage: the REST client, the triage app's tokens, labels, and posting reviews.

It also holds the pure functions that decide what an incoming event means (which issue a PR
fixes, whether an author holds it back, what evidence intake keeps) and the record of what
triage last handed off for each issue.
"""

from __future__ import annotations

import hashlib
import html
import json
import re
import subprocess
import time
import urllib.error
import urllib.request
from collections.abc import Callable, Generator
from contextlib import contextmanager
from copy import deepcopy
from datetime import UTC, datetime, timedelta
from typing import get_args
from urllib.parse import quote, urlencode
from uuid import UUID

from prefect.client.orchestration import get_client
from prefect.client.schemas.actions import ArtifactCreate
from prefect.client.schemas.filters import ArtifactFilter, FlowFilter, FlowRunFilter
from prefect.client.schemas.sorting import FlowRunSort
from prefect.exceptions import ObjectNotFound
from pydantic import BaseModel, ConfigDict, Field, PositiveInt, ValidationError

from flows.plans import (
    MARKER,
    Area,
    PublicReview,
    attach_feedback,
    digest,
    normalized,
    read_feedback,
    same_json,
)
from flows.plans import keys as language_keys
from flows.plans import label as language_label
from flows.plans import labels as language_labels

REPOSITORY = "PrefectHQ/fastmcp"
WRITE_ROLES = frozenset({"admin", "maintain", "write"})
RETRY_STATUSES = frozenset({500, 502, 503, 504})
READ_DELAYS = (2.0, 10.0)
RATE_LIMIT_WAIT_CAP = 60.0


def can_write(read: Callable[[str], object], login: str) -> bool:
    """Whether `login` has write, maintain or admin access to the repository."""
    grant = read(f"repos/{REPOSITORY}/collaborators/{login}/permission")
    if not isinstance(grant, dict):
        raise ValueError("Invalid collaborator permission")
    # `permission` folds maintain into write; `role_name` names the actual role.
    return (
        grant.get("role_name") in WRITE_ROLES or grant.get("permission") in WRITE_ROLES
    )


def rate_limit_wait(error: urllib.error.HTTPError) -> float | None:
    """Seconds to wait when GitHub refused for a rate limit, else None."""
    headers = error.headers or {}
    retry_after = headers.get("retry-after")
    remaining = headers.get("x-ratelimit-remaining")
    if error.code == 429 or retry_after is not None or remaining == "0":
        pass
    elif error.code == 403:
        try:
            text = error.read().decode(errors="replace").lower()
        except OSError:
            text = ""
        if "rate limit" not in text:
            return None
    else:
        return None
    if retry_after is not None and retry_after.isdigit():
        return min(float(retry_after), RATE_LIMIT_WAIT_CAP)
    reset = headers.get("x-ratelimit-reset")
    if remaining == "0" and reset is not None and reset.isdigit():
        return min(max(float(reset) - time.time(), 1.0), RATE_LIMIT_WAIT_CAP)
    # GitHub: with no timing header, wait at least a minute before retrying.
    return RATE_LIMIT_WAIT_CAP


class GitHub:
    def __init__(self, token: str, url: str = "https://api.github.com") -> None:
        self.token = token
        self.url = url.rstrip("/")

    def request(
        self, path: str, body: dict | None = None, *, method: str | None = None
    ) -> dict | list | None:
        request = urllib.request.Request(
            self.url + "/" + path,
            data=json.dumps(body).encode() if body is not None else None,
            method=method,
            headers={
                "Authorization": "Bearer " + self.token,
                "Accept": "application/vnd.github+json",
                "Content-Type": "application/json",
                "X-GitHub-Api-Version": "2026-03-10",
            },
        )
        # Reads retry GitHub's brief 5xx outages, rate limits and dropped
        # connections; writes are not idempotent.
        delays = READ_DELAYS if body is None else ()
        for attempt in range(len(delays) + 1):
            last = attempt == len(delays)
            try:
                with urllib.request.urlopen(request, timeout=60) as response:
                    return None if response.status == 204 else json.load(response)
            except urllib.error.HTTPError as error:
                # Absent (404) or deleted (410): a read finds nothing.
                if error.code in (404, 410) and body is None:
                    return None
                if last:
                    raise
                wait = rate_limit_wait(error)
                if wait is None and error.code not in RETRY_STATUSES:
                    raise
                time.sleep(max(delays[attempt], wait or 0.0))
            except (urllib.error.URLError, ConnectionError, TimeoutError):
                if last:
                    raise
                time.sleep(delays[attempt])
        raise AssertionError("unreachable")

    def pages(self, path: str, *, limit: int | None = None) -> list[dict]:
        """Every item of a collection, or only its first `limit` items. Without a
        limit, a collection past ten pages raises rather than come back partial."""
        result = []
        for page in range(1, 11):
            separator = "&" if "?" in path else "?"
            batch = self.request(f"{path}{separator}per_page=100&page={page}")
            if not isinstance(batch, list):
                raise ValueError("Expected a complete GitHub collection")
            result.extend(batch)
            if limit is not None and len(result) >= limit:
                return result[:limit]
            if len(batch) < 100:
                return result
        raise ValueError("GitHub collection exceeded the publication bound")


class ReviewApp(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)
    app_id: int = Field(gt=0)
    slug: str = Field(pattern=r"^[a-z0-9-]{1,100}$")
    private_key_block: str = Field(pattern=r"^[a-z0-9-]{1,100}$")


REVIEW_PERMISSIONS = {
    "pull_requests": "write",
    "contents": "read",
    "issues": "read",
    "checks": "read",
    "statuses": "read",
}
# Comments and labels on issues; nothing else.
LABEL_PERMISSIONS = {"issues": "write"}
# Assignments, plus reopening a gate-closed PR when GitHub refuses the assignee.
ASSIGN_PERMISSIONS = {"issues": "write", "pull_requests": "write"}
# Re-running the issue-link gate's failed runs after such a reopen. Kept apart so
# an installation without it still assigns; the re-run is cosmetic.
RERUN_PERMISSIONS = {"actions": "write"}


@contextmanager
def review_client(
    app: ReviewApp,
    private_key: str,
    *,
    url: str = "https://api.github.com",
    permissions: dict[str, str] | None = None,
) -> Generator[GitHub]:
    import jwt

    now = int(time.time())
    assertion = jwt.encode(
        {"iat": now - 60, "exp": now + 300, "iss": str(app.app_id)},
        private_key,
        algorithm="RS256",
    )
    issuer = GitHub(assertion, url)
    identity = issuer.request("app")
    if not isinstance(identity, dict) or (identity.get("id"), identity.get("slug")) != (
        app.app_id,
        app.slug,
    ):
        raise ValueError("Reviewer App differs from its configured identity")
    installation = issuer.request(f"repos/{REPOSITORY}/installation")
    if (
        not isinstance(installation, dict)
        or installation.get("app_id") != app.app_id
        or installation.get("suspended_at") is not None
    ):
        raise ValueError("Reviewer App requires an active FastMCP installation")
    result = issuer.request(
        f"app/installations/{installation['id']}/access_tokens",
        {
            "repositories": ["fastmcp"],
            "permissions": permissions or REVIEW_PERMISSIONS,
        },
    )
    if not isinstance(result, dict) or not isinstance(result.get("token"), str):
        raise ValueError("GitHub did not issue a reviewer installation token")
    client = GitHub(result["token"], url)
    try:
        yield client
    finally:
        client.request("installation/token", method="DELETE")


# Public facts about the people behind an issue, for the assess role.
#
# A maintainer glances at who reported a bug and who sent the fix: followers,
# account age, history in this repository, PR activity elsewhere. These cards put
# the same facts in front of the agent. A lookup that fails leaves `unavailable`
# on that card instead of failing the assessment.

Read = Callable[[str], dict]
REPO = "PrefectHQ/fastmcp"
MAX_PEOPLE = 7
MAX_MAINTAINER_CHECKS = 15
ELSEWHERE_DAYS = 182


LOOKUP_ERRORS = (
    RuntimeError,
    ValueError,
    KeyError,
    OSError,
    subprocess.SubprocessError,
)


def _count(read: Read, query: str, per_page: int = 1) -> dict:
    parameters = {"q": query, "per_page": per_page, "sort": "created", "order": "desc"}
    return read("search/issues?" + urlencode(parameters))


def card(login: str, read: Read, now: datetime) -> dict:
    try:
        user = read(f"users/{login}")
        since = (now - timedelta(days=ELSEWHERE_DAYS)).date().isoformat()
        merged = _count(read, f"repo:{REPO} is:pr author:{login} is:merged")
        unmerged = _count(
            read, f"repo:{REPO} is:pr author:{login} is:closed is:unmerged"
        )
        elsewhere = _count(
            read, f"is:pr author:{login} -repo:{REPO} created:>={since}", 100
        )
    except LOOKUP_ERRORS as error:
        return {"login": login, "unavailable": type(error).__name__}
    repos = {item["repository_url"] for item in elsewhere.get("items", [])}
    return {
        "login": login,
        "account_created": user["created_at"][:10],
        "followers": user["followers"],
        "public_repos": user["public_repos"],
        "prs_merged_here": merged["total_count"],
        "prs_closed_unmerged_here": unmerged["total_count"],
        "prs_elsewhere_last_6_months": elsewhere["total_count"],
        "repos_in_newest_100_of_those": len(repos),
    }


def _graph(standing: Callable[[str], dict], login: str) -> dict:
    found = standing(login)
    return {
        key: found[key]
        for key in (
            "standing",
            "reason",
            "until",
            "vouched_by",
            "skeptical_by",
            "denounced_by",
            "merged_prs",
            "tier",
        )
        if key in found
    }


def _hours(start: str, end: str) -> float:
    delta = datetime.fromisoformat(end.replace("Z", "+00:00")) - datetime.fromisoformat(
        start.replace("Z", "+00:00")
    )
    # A PR opened up to three minutes before its issue rounds to -0.0. Prefect stores run
    # parameters as JSON that comes back as 0.0, so the run's parameter digest
    # would never match the one intake recorded, and intake would fail the item
    # every time (#6941). Adding 0.0 turns -0.0 into 0.0.
    return round(delta.total_seconds() / 3600, 1) + 0.0


def people(
    evidence: dict,
    read: Read,
    now: datetime,
    standing: Callable[[str], dict] | None = None,
) -> dict:
    issue = evidence["issue"]
    reporter = (issue.get("user") or {}).get("login")
    authors = [
        pr["author"].get("login")
        for pr in evidence["prs"]
        if pr["author"].get("type") != "Bot"
    ]
    logins = [login for login in dict.fromkeys([reporter, *authors]) if login]
    logins = logins[:MAX_PEOPLE]
    commenters = [
        comment["author"].get("login")
        for comment in evidence.get("comments", [])
        if comment.get("author", {}).get("type") != "Bot"
    ]
    everyone = [login for login in dict.fromkeys([*logins, *commenters]) if login]
    maintainers, unchecked = [], []
    for login in everyone[:MAX_MAINTAINER_CHECKS]:
        try:
            if can_write(read, login):
                maintainers.append(login)
        except LOOKUP_ERRORS:
            unchecked.append(login)
    # Say who each card is: an assessor once credited a commenter asking for
    # assignment with the reporter's history and first claim (#6692).
    cards = {
        login: {
            **card(login, read, now),
            "role": "reporter" if login == reporter else "pr_author",
            "maintainer": login in maintainers,
            # What the private contributor graph says: vouched (trusted),
            # skeptical (watched), denounced (ignored) or unknown, why, and
            # org tier. Absent when the graph is off.
            **({"graph": _graph(standing, login)} if standing else {}),
        }
        for login in logins
    }
    try:
        opened = read(f"repos/{REPO}/issues/{issue['number']}")["created_at"]
        # String keys: this lands in flow run parameters, which round-trip
        # through JSON, and int keys would come back as strings.
        timing = {
            str(pr["number"]): _hours(
                opened, read(f"repos/{REPO}/pulls/{pr['number']}")["created_at"]
            )
            for pr in evidence["prs"]
            if reporter and pr["author"].get("login") == reporter
        }
    except LOOKUP_ERRORS:
        opened, timing = None, {}
    return {
        "issue_author": reporter,
        "issue_opened_at": opened,
        "reporter_prs_opened_hours_after_issue": timing,
        "cards": list(cards.values()),
        # Write access to the repository, checked directly: a maintainer's issue or
        # comment is a maintainer's, whatever their PR counts say.
        "maintainers": maintainers,
        "maintainer_check_failed": unchecked,
    }


def plain(value: object) -> str:
    if value is None:
        return "unknown"
    text = re.sub(r"\s+", " ", str(value)).strip()
    text = re.sub(r"([\\`*{}\[\]()#+.!_~-])", r"\\\1", text)
    return html.escape(text, quote=False).replace("|", "&#124;")


def published_reviews(result: dict) -> list[dict]:
    receipts = {}

    def collect(item: dict) -> None:
        posted = [
            *item.get("published_reviews", []),
            *item.get("review_delivery", {}).get("posted", []),
        ]
        for receipt in posted:
            identity = (receipt["pr_number"], receipt["review_id"])
            if identity in receipts and {
                key: value
                for key, value in receipts[identity].items()
                if key != "status"
            } != {key: value for key, value in receipt.items() if key != "status"}:
                raise ValueError("Conflicting retained public review receipts")
            receipts[identity] = receipt
        for retained in item.get("retained_outcomes", []):
            collect(retained["result"])

    for items in result.get("bins", {}).values():
        for item in items:
            collect(item)
    return list(receipts.values())


def retain_markdown(owner: UUID, key: str, markdown: str) -> str:
    return retain_artifact(
        owner, key, markdown, "markdown", "FastMCP maintainer review"
    )


def retain_artifact(
    owner: UUID, key: str, data: dict | str, artifact_type: str, description: str
) -> str:
    with get_client(sync_client=True) as client:
        previous = client.read_artifacts(
            artifact_filter=ArtifactFilter(key={"any_": [key]}),
            flow_run_filter=FlowRunFilter(id={"any_": [owner]}),
            limit=2,
        )
        if previous:
            if (
                len(previous) != 1
                or not same_json(previous[0].data, data)
                or previous[0].type != artifact_type
            ):
                raise ValueError("Conflicting retained artifact")
            return str(previous[0].id)
        return str(
            client.create_artifact(
                ArtifactCreate(
                    key=key,
                    type=artifact_type,
                    flow_run_id=owner,
                    data=data,
                    description=description,
                )
            ).id
        )


# Label assessed issues so they sort into the maintainer's queue.
#
# Triage writes only labels that are cheap to be wrong about:
#
# - the issue's area (`client`, `server`, `auth`, ...), when the assessment named one
#   and the issue has none yet;
# - a `lang:<key>` label for each library the assessment says the issue is about
#   (`lang:python`, `lang:ts`, from `.github/languages.json`), when the issue has no
#   `lang:` label yet. The issue forms' labeler usually got there first;
# - `needs:triage` on every issue whose outcome waits on a person: review a linked PR,
#   fix a reproduced bug, decide a direction, ask the reporter for something, or
#   close it. A person removing it clears the hand-off, and triage never re-adds it.
#   An issue triage takes on for the first time gets it on admission, before any
#   outcome, so a run that fails still leaves the issue where follow-through and
#   maintainers look (#6814).
#
# Triage never starts a closing clock on its own. Asking the reporter for a
# reproducer (`needs MRE`, closed after 7 days) and flagging a duplicate
# (`potential-duplicate`, closed after 3) are proposals: they become the issue's next
# step for the digest, and a maintainer decides. When triage isn't sure, it holds.
#
# Writes go out as the triage GitHub App, never a person, and
# `fastmcp_triage_config.github_writes` ("off", "dry_run", "on", or a mapping like
# {"labels": "on", "assign": "dry_run"}; default "dry_run") is read on every run, so
# turning writes on or off needs no deploy.

MRE_LABEL = "needs MRE"
DUPLICATE_LABEL = "potential-duplicate"
TRIAGE_LABEL = "needs:triage"
AREA_LABELS = frozenset(get_args(Area))
LANGUAGE_LABELS = language_labels()
CONFIG_VARIABLE = "fastmcp_triage_config"
MODES = ("off", "dry_run", "on")

Live = Callable[[int], dict | None]


def mode(config: object, feature: str = "labels") -> str:
    """`github_writes` is one mode for everything, or a mode per feature."""
    value = config.get("github_writes") if isinstance(config, dict) else None
    if isinstance(value, dict):
        value = value.get(feature)
    return value if value in MODES else "dry_run"


def labels_of(current: dict | None) -> set[str]:
    return {label.get("name") for label in (current or {}).get("labels") or []}


def writable(current: dict | None) -> bool:
    """An open issue (not a PR) that a person opened."""
    return bool(
        current
        and current.get("state") == "open"
        and "pull_request" not in current
        and (current.get("user") or {}).get("type") == "User"
    )


def area_of(item: dict) -> str:
    assessment = item.get("assessment")
    area = item.get("area") or (
        assessment.get("area") if isinstance(assessment, dict) else None
    )
    return area if isinstance(area, str) and area in AREA_LABELS else ""


def languages_of(item: dict) -> list[str]:
    assessment = item.get("assessment")
    found = item.get("languages") or (
        assessment.get("languages") if isinstance(assessment, dict) else None
    )
    if not isinstance(found, list):
        return []
    return [key for key in language_keys() if key in found]


def waits_on_maintainer(bin_name: str, item: dict) -> bool:
    """Everything except an unchanged item or an operational failure needs a person."""
    return bin_name in {"existing_review", "decisions", "evidence", "pruning"}


def cleared_by_person(events: list[dict]) -> bool:
    """Whether a person took `needs:triage` off the issue.

    That is the person saying the hand-off is done. Triage keeps following the issue
    but never puts the label back; a person can.
    """
    return any(
        event.get("event") == "unlabeled"
        and (event.get("label") or {}).get("name") == TRIAGE_LABEL
        and (event.get("actor") or {}).get("type") == "User"
        for event in events
    )


def triage_labels(
    review: dict, live: Live, cleared: Callable[[int], bool] = lambda number: False
) -> list[dict]:
    """Area, `lang:` and `needs:triage` labels for every assessed issue, without comments."""
    writes: list[dict] = []
    seen: set[int] = set()
    for bin_name, items in (review.get("bins") or {}).items():
        for item in items or []:
            number = item.get("issue_number") if isinstance(item, dict) else None
            if not isinstance(number, int) or number in seen:
                continue
            area = area_of(item)
            found = languages_of(item)
            waiting = waits_on_maintainer(bin_name, item)
            if not area and not found and not waiting:
                continue
            current = live(number)
            if not writable(current):
                continue
            seen.add(number)
            present = labels_of(current)
            if area and not present & AREA_LABELS:
                writes.append({"issue_number": number, "label": area})
            if not present & LANGUAGE_LABELS:
                writes.extend(
                    {"issue_number": number, "label": language_label(key)}
                    for key in found
                )
            if (
                waiting
                and not present & {TRIAGE_LABEL, MRE_LABEL, DUPLICATE_LABEL}
                and not cleared(number)
            ):
                writes.append({"issue_number": number, "label": TRIAGE_LABEL})
    return writes


def admission_labels(
    numbers: list[int],
    live: Live,
    first_time: Callable[[int], bool],
    cleared: Callable[[int], bool] = lambda number: False,
) -> list[dict]:
    """`needs:triage` on each issue intake takes on for the first time.

    Until triage records a result for an issue, it owes one. Labeling on admission
    makes that debt GitHub state instead of a private retry queue: follow-through
    restarts the issue if the run fails, and after the last try it stays in the
    maintainer's queue.
    """
    writes = []
    for number in numbers:
        current = live(number)
        if (
            writable(current)
            and not labels_of(current) & {TRIAGE_LABEL, MRE_LABEL, DUPLICATE_LABEL}
            and first_time(number)
            and not cleared(number)
        ):
            writes.append({"issue_number": number, "label": TRIAGE_LABEL})
    return writes


def apply_writes(writes: list[dict], request: Callable[..., object]) -> list[dict]:
    applied = []
    for write in writes:
        number = write["issue_number"]
        request(
            f"repos/PrefectHQ/fastmcp/issues/{number}/labels",
            {"labels": [write["label"]]},
        )
        applied.append(write)
    return applied


def summary(writes: list[dict], current_mode: str) -> str:
    verb = "Applied" if current_mode == "on" else "Would apply"
    lines = [f"# GitHub label writes ({current_mode})", ""]
    if not writes:
        lines.append("Nothing to write.")
    for write in writes:
        lines.append(f"- {verb} `{write['label']}` to #{write['issue_number']}")
    return "\n".join(lines) + "\n"


# Slow triage down for an author who opens a burst of issues and pull requests.
#
# One person opening a dozen PRs in a few minutes would otherwise start a full
# triage run, and a failure alert, for each. Intake counts what the event's sender
# opened in the repository within `window_hours`; past `max_items` it doesn't
# assess the event's issues itself. It labels them `needs:triage` instead, and the
# hourly follow-through pass triages them a few at a time, so a burst queues up
# rather than dropping out of view. Slack gets one line, from the event that first
# crosses the limit.
#
# The limit lives in the Prefect Variable `fastmcp_triage_config` under `burst`,
# read on every run, so changing it needs no deploy.


class BurstConfig(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)
    # The search lookup returns one page of 100, so the limit must stay below it.
    max_items: int = Field(default=5, ge=1, le=99)
    window_hours: int = Field(default=24, ge=1, le=168)


def burst_config(raw: object) -> BurstConfig:
    value = raw.get("burst") if isinstance(raw, dict) else None
    try:
        return BurstConfig.model_validate(value or {})
    except ValidationError:
        return BurstConfig()


def opened_by(read: Callable[[str], object], login: str, since: datetime) -> list[int]:
    """Issue and PR numbers `login` opened in the repository since `since`.

    GitHub's issue search rejects a query that doesn't say issues or PRs
    (HTTP 422), so each kind is its own search.
    """
    stamp = since.strftime("%Y-%m-%dT%H:%M:%SZ")
    numbers: set[int] = set()
    for kind in ("is:issue", "is:pr"):
        query = f"repo:{REPOSITORY} {kind} author:{login} created:>={stamp}"
        result = read(f"search/issues?q={quote(query)}&per_page=100")
        if not isinstance(result, dict) or not isinstance(result.get("items"), list):
            raise ValueError("Invalid GitHub search result")
        numbers.update(item["number"] for item in result["items"])
    return sorted(numbers)


def burst(
    read: Callable[[str], object],
    login: str,
    trigger: int,
    config: BurstConfig,
    now: datetime,
) -> dict | None:
    """The burst `trigger` belongs to, or None when the author is under the limit.

    Counting only items numbered up to the trigger makes exactly one event, the
    first past the limit, the one that announces it, however late intake runs.
    """
    numbers = opened_by(read, login, now - timedelta(hours=config.window_hours))
    before = [number for number in numbers if number <= trigger]
    if len(before) <= config.max_items:
        return None
    return {
        "login": login,
        "count": len(numbers),
        "window_hours": config.window_hours,
        "announce": len(before) == config.max_items + 1,
        "crossing": before[config.max_items],
        "numbers": numbers,
    }


def burst_line(found: dict) -> str:
    login = found["login"]
    return (
        f"*Triage paused for @{login}:* {found['count']} issues and PRs opened in "
        f"{found['window_hours']}h, over the limit. Their issues are labeled needs:triage "
        f"and follow-through triages them a few an hour. <https://github.com/{REPOSITORY}/issues?q=author%3A{login}|their items>"
    )


# The Slack summary of a finished intake: one line per issue that needs a maintainer.

ISSUE_URL = "https://github.com/PrefectHQ/fastmcp/issues/"
# Bins whose items wait on a maintainer, in the order they are listed. Unchanged
# items need nothing, and operational ones go through the failure alert.
ATTENTION_BINS = ("existing_review", "decisions", "pruning", "evidence")
MAX_LINES = 6


def subjects(originals: dict[int, dict], pending: list[dict]) -> list[dict]:
    """Title and author of each admitted issue, from its collected evidence."""
    titles = {item["issue_number"]: item.get("title") for item in pending}
    found = {
        number: {
            "issue_number": number,
            "title": evidence["issue"].get("title") or titles.get(number),
            "author": (evidence["issue"].get("user") or {}).get("login"),
        }
        for number, evidence in originals.items()
    }
    for number, title in titles.items():
        found.setdefault(
            number, {"issue_number": number, "title": title, "author": None}
        )
    return [found[number] for number in sorted(found)]


def clip(text: object, limit: int) -> str:
    text = " ".join(str(text or "").split())
    return text if len(text) <= limit else text[: limit - 1].rstrip() + "…"


def mrkdwn(text: str) -> str:
    return text.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")


def first_sentence(text: object) -> str:
    return re.split(r"(?<=[.!?])\s", " ".join(str(text or "").split()), maxsplit=1)[0]


def pull_requests(item: dict) -> list[int]:
    numbers = [
        check["pr_number"]
        for check in item.get("verification") or []
        if isinstance(check.get("pr_number"), int)
    ]
    numbers = numbers or list(item.get("verification_prs") or [])
    if not numbers:
        linked = (item.get("route") or {}).get("pull_requests") or []
        numbers = [pr["number"] for pr in linked if pr.get("state") == "open"]
    return list(dict.fromkeys(numbers))


# Reads one issue or pull request from the GitHub issues API, or None if unknown.
GATE_LABEL = "missing-issue-link"


def pr_status(live: Live | None, number: int) -> tuple[str, str | None]:
    """open, merged, gated (closed by the issue-link gate) or closed, plus the author."""
    current = live(number) if live else None
    if not current:
        return "open", None
    author = (current.get("user") or {}).get("login")
    if (current.get("pull_request") or {}).get("merged_at"):
        return "merged", author
    if current.get("state") != "closed":
        return "open", author
    labels = {label.get("name") for label in current.get("labels") or []}
    return ("gated" if GATE_LABEL in labels else "closed"), author


def review_action(item: dict, live: Live | None) -> str:
    numbers = pull_requests(item)[:3]
    if not numbers:
        return "review the linked contribution"
    status = {number: pr_status(live, number) for number in numbers}
    merged = [n for n in numbers if status[n][0] == "merged"]
    if merged:
        return f"PR #{merged[0]} merged: close the issue"
    open_ = [n for n in numbers if status[n][0] == "open"]
    if open_:
        label = "PR" if len(open_) == 1 else "PRs"
        return f"review {label} " + ", ".join(f"#{n}" for n in open_)
    gated = [n for n in numbers if status[n][0] == "gated"]
    if gated:
        number, author = gated[0], status[gated[0]][1]
        who = f"@{author}" if author else "its author"
        return f"PR #{number} is gate-closed: assign {who} to reopen it, or decline"
    return "linked PRs are closed: " + clip(
        first_sentence(item.get("next_step") or "decide on the issue"), 60
    )


def evidence_action(item: dict) -> str:
    decision = item.get("decision")
    detail = item.get("next_step") or item.get("observed") or item.get("reason")
    if decision == "reproduced":
        prefix = "reproduced"
    elif decision == "not_reproduced":
        prefix = "could not reproduce"
    else:
        prefix = "needs repro info"
    offered = (item.get("assessment") or {}).get("fix_offered_by")
    if offered:
        prefix += f", @{offered} offered a fix"
    if not detail:
        return prefix
    return f"{prefix}: " + clip(first_sentence(detail), 70)


def duplicate_of(item: dict) -> int | None:
    """The canonical issue a reviewed close_duplicate recommendation names."""
    review = item.get("adversarial_review")
    if not isinstance(review, dict):
        return None
    for recommendation in review.get("recommendations") or []:
        canonical = recommendation.get("canonical_issue")
        if (
            recommendation.get("action") == "close_duplicate"
            and recommendation.get("target_number") == item.get("issue_number")
            and isinstance(canonical, int)
            and canonical != item.get("issue_number")
        ):
            return canonical
    return None


def action(name: str, item: dict, live: Live | None = None) -> str:
    if name == "existing_review":
        return review_action(item, live)
    if name == "pruning":
        canonical = duplicate_of(item)
        if canonical is not None:
            return f"possible duplicate of #{canonical}: close it?"
        return "close? " + clip(first_sentence(item.get("reason")), 60)
    if name == "evidence":
        return evidence_action(item)
    detail = first_sentence(item.get("next_step") or item.get("reason") or "")
    return clip(item.get("question") or detail or "needs a maintainer decision", 60)


def still_open(live: Live | None, number: int) -> bool:
    current = live(number) if live else None
    return not current or current.get("state") != "closed"


def next_steps(
    review: dict, issues: list[dict], live: Live | None = None
) -> dict[int, str]:
    """The next step for each open issue still waiting on a maintainer.

    An issue triage left unchanged can still carry `needs:triage` from intake (a
    request only a maintainer can carry out, say). It keeps the reviewer's next
    step too, so the label never sits there without one.
    """
    steps: dict[int, str] = {}
    for name in ATTENTION_BINS:
        for item in review["bins"].get(name, []):
            number = item.get("issue_number")
            if isinstance(number, int) and number not in steps:
                if still_open(live, number):
                    steps[number] = action(name, item, live)
    for item in review["bins"].get("unchanged", []):
        number = item.get("issue_number")
        if (
            isinstance(number, int)
            and number not in steps
            and item.get("next_step")
            and live is not None
            and TRIAGE_LABEL in labels_of(live(number))
            and still_open(live, number)
        ):
            steps[number] = action("unchanged", item, live)
    return steps


def outcome_lines(
    review: dict, issues: list[dict], live: Live | None = None
) -> list[str]:
    """One line per issue still waiting on a maintainer.

    With `live`, each line is checked against current GitHub state first: closed
    issues are dropped, and linked PRs are described as they are now (merged,
    open, or closed by the issue-link gate), not as they were at intake.
    """
    known = {issue["issue_number"]: issue for issue in issues}
    lines = []
    for name in ATTENTION_BINS:
        for item in review["bins"].get(name, []):
            number = item.get("issue_number")
            if not isinstance(number, int) or not still_open(live, number):
                continue
            step = action(name, item, live)
            subject = known.get(number, {})
            text = ""
            if subject.get("title"):
                text += " " + clip(subject["title"], 50)
            if subject.get("author"):
                text += f" · @{subject['author']}"
            text += " → " + step
            lines.append(f"<{ISSUE_URL}{number}|#{number}>" + mrkdwn(text))
    if len(lines) > MAX_LINES:
        hidden = len(lines) - (MAX_LINES - 1)
        lines = lines[: MAX_LINES - 1] + [f"…and {hidden} more in the review bins"]
    return lines


POLICY_VERSION = "fastmcp-stacks-2"
EVIDENCE_AREAS = {
    "auth",
    "client",
    "server",
    "http",
    "openapi",
    "cli",
    "provider",
    "tasks",
}
CONTROL_LABELS = {
    "missing-issue-link",
    "bypass-issue-check",
    "trusted-contributor",
    "prs welcome",
    "triage-martian",
}
# An author holds a PR with GitHub's draft flag, a hold label, or an explicit
# marker in the title or description. A bare word is not a marker: "draft" turns up
# in ordinary prose ("draft time", "JSON Schema draft-07"), and a word match held
# #7050 and #7109 back from review without anyone noticing.
STOP_PHRASE = re.compile(
    r"\b(?:dnm|do[\s_-]*not[\s_-]*merge|don['’]?t[\s_-]*merge)\b", re.I
)
DRAFT_TAG = re.compile(r"[\[(]\s*(?:draft|wip)\s*[\])]", re.I)
DRAFT_PREFIX = re.compile(r"^\s*(?:draft|wip)\s*[:\-–—|]", re.I)
HOLD_LABEL = re.compile(
    r"^(?:dnm|do[\s_-]*not[\s_-]*merge|don['’]?t[\s_-]*merge|draft|wip|on[\s_-]*hold)$",
    re.I,
)


def label_names(labels: object) -> list[str]:
    names = []
    for label in labels if isinstance(labels, list) else []:
        name = label.get("name") if isinstance(label, dict) else label
        if isinstance(name, str):
            names.append(name)
    return names


def hold_reason(pr: dict) -> str | None:
    """Why the author is holding this PR back, in plain words, or None."""
    if pr.get("draft"):
        return "it is a draft"
    for name in label_names(pr.get("labels")):
        if HOLD_LABEL.match(name.strip()):
            return f"it has the `{name}` label"
    title, body = pr.get("title") or "", pr.get("body") or ""
    for where, text in (("title", title), ("description", body)):
        if found := STOP_PHRASE.search(text) or DRAFT_TAG.search(text):
            return f"its {where} says “{found.group(0)}”"
    if found := DRAFT_PREFIX.search(title):
        return f"its title starts with “{found.group(0).strip()}”"
    return None


def revision_evidence(evidence: dict) -> dict:
    content = deepcopy(evidence)
    content.pop("collected_at", None)
    timelines = [content.get("timeline", [])]
    timelines.extend(pr.get("timeline", []) for pr in content.get("prs", []))
    for timeline in timelines:
        for event in timeline:
            source = (event.get("source") or {}).get("issue") or {}
            repository = source.get("repository") or {}
            for field in (
                "forks_count",
                "forks",
                "watchers_count",
                "watchers",
                "stargazers_count",
                "open_issues_count",
                "open_issues",
                "size",
                "updated_at",
                "pushed_at",
            ):
                repository.pop(field, None)
    return content


def evidence_revision(evidence: dict) -> str:
    content = revision_evidence(evidence)
    payload = json.dumps(
        [POLICY_VERSION, content], sort_keys=True, separators=(",", ":")
    )
    return hashlib.sha256(payload.encode()).hexdigest()


def directly_addresses(body: str, issue_number: int) -> bool:
    reference = (
        rf"(?:https://(?:redirect\.)?github\.com/PrefectHQ/fastmcp/issues/"
        rf"|PrefectHQ/fastmcp\#|\#){issue_number}(?![\w/])"
    )
    return (
        re.search(
            rf"\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s*{reference}",
            body,
            re.I,
        )
        is not None
    )


def held(pr: dict) -> bool:
    return hold_reason(pr) is not None


def after(value: str | None, cutoff: str) -> bool:
    return bool(
        value
        and datetime.fromisoformat(value.replace("Z", "+00:00"))
        > datetime.fromisoformat(cutoff.replace("Z", "+00:00"))
    )


def duplicate_intervention(evidence: dict) -> bool:
    comments = evidence["comments"]
    markings = [
        comment
        for comment in comments
        if comment["user"]["type"] == "Bot"
        and "possible duplicate issue" in comment["body"].lower()
    ]
    if any(
        comment["user"]["type"] == "Bot"
        and "closing this issue as a duplicate" in comment["body"].lower()
        for comment in comments
    ):
        return True
    if not markings:
        return False
    cutoff = min(comment["created_at"] for comment in markings)
    marked_ids = {comment["id"] for comment in markings}
    return (
        any(
            comment["user"]["type"] != "Bot" and after(comment["created_at"], cutoff)
            for comment in comments
        )
        or any(
            reaction["comment_id"] in marked_ids
            and reaction["content"] in {"-1", "confused"}
            for reaction in evidence["reactions"]
        )
        or any(
            event["event"] == "reopened" and after(event.get("created_at"), cutoff)
            for event in evidence["timeline"]
        )
    )


def route_intake(evidence: dict) -> dict:
    if evidence.get("complete") is not True or evidence.get("schema_version") != 2:
        return {
            "route": "retry",
            "reason": "Incomplete intake; no issue verdict",
            "policy_version": POLICY_VERSION,
        }
    issue = evidence["issue"]
    labels = set(issue["labels"])
    decision = {
        "issue_number": issue["number"],
        "revision": evidence_revision(evidence),
        "policy_version": POLICY_VERSION,
        "areas": sorted(labels & EVIDENCE_AREAS),
        "control_labels": sorted(labels & CONTROL_LABELS),
        "label_writes": [],
    }

    def result(route: str, reason: str, **details: object) -> dict:
        return {**decision, "route": route, "reason": reason, **details}

    if "security" in labels:
        return result(
            "restricted_review", "Security-labeled report requires restricted review"
        )
    if issue["state"] != "open":
        return result(
            "closed", "Already closed; retain history without launching a fixer"
        )
    direct = [
        pr
        for pr in evidence["prs"]
        if directly_addresses(pr.get("body") or "", issue["number"])
    ]
    if direct:
        direct_numbers = {pr["number"] for pr in direct}
        candidates = direct + [
            pr
            for pr in evidence["prs"]
            if pr["number"] not in direct_numbers
            and any(
                source.get("source_pr") in direct_numbers
                for source in pr.get("canonical_references", [])
            )
        ]
        return result(
            "review_existing",
            "Explicit fixing references; inspect contribution history before new work",
            pull_requests=[
                {
                    "number": pr["number"],
                    "held": held(pr),
                    "merged": pr["merged"],
                    "state": pr["state"],
                }
                for pr in candidates
            ],
        )
    if issue["assignees"]:
        return result(
            "claimed",
            "Assigned work requires coordination; do not launch a competing fixer",
        )
    if any(
        event["event"] == "reopened" for event in evidence["timeline"]
    ) or duplicate_intervention(evidence):
        return result(
            "triage",
            "Preserve human intervention; do not repeat an automatic closure verdict",
            human_intervention=True,
        )
    if "potential-duplicate" in labels:
        return result(
            "duplicate_review",
            "Existing duplicate workflow owns its cooldown and closure; verify the proposed match",
        )
    if "needs MRE" in labels:
        applications = [
            event
            for event in evidence["timeline"]
            if event["event"] == "labeled"
            and (event.get("label") or {}).get("name") == "needs MRE"
        ]
        if not applications:
            return result(
                "triage",
                "Missing label application history; do not infer an inactivity deadline",
            )
        cutoff = max(event["created_at"] for event in applications)
        author = issue["user"]["login"]
        responded = any(
            comment["user"]["login"] == author and after(comment["created_at"], cutoff)
            for comment in evidence["comments"]
        )
        edited = any(
            event["event"] == "edited"
            and (event.get("actor") or {}).get("login") == author
            and after(event.get("created_at"), cutoff)
            for event in evidence["timeline"]
        )
        if responded or edited or after(issue["updated_at"], cutoff):
            return result(
                "triage",
                "Report has changed since the MRE request; inspect the new evidence",
            )
        return result(
            "evidence_needed",
            "Existing MRE request is outstanding; reuse it without another public comment",
            requested_at=cutoff,
        )
    if labels & {"invalid", "wontfix"}:
        return result(
            "pruning_review",
            "Existing disposition label is evidence for a recommendation, not permission to close",
        )
    if evidence["prs"]:
        return result("match", "Candidate contributions need bounded semantic matching")
    return result(
        "triage",
        "No direct contribution match; establish impact, intended contract and supported versions",
    )


def policy_outcome(issue_number: int | None, route: dict) -> dict:
    return {"issue_number": issue_number, "reason": route["reason"], "route": route}


def upgrade_policy_outcomes(result: dict) -> dict:
    # Controllers before policy_outcome binned the bare decision, whose
    # "route" is the route name rather than the decision.
    return {
        **result,
        "bins": {
            name: [
                policy_outcome(item.get("issue_number"), item)
                if isinstance(item.get("route"), str)
                else item
                for item in items
            ]
            for name, items in result["bins"].items()
        },
    }


TRIAGE_AREAS = AREA_LABELS


class Intake(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True)
    branch: str = Field(default="main", pattern=r"^(main|release/[23]\.x)$")
    max_items: int = Field(default=3, ge=1, le=3)
    refresh_minutes: int = Field(default=60, ge=1, le=1440)
    issues: list[PositiveInt] = Field(default_factory=list, max_length=30)
    pull_requests: list[PositiveInt] = Field(default_factory=list, max_length=10)
    queue: str | None = Field(default=None, pattern=r"^[a-z0-9-]{1,32}$")
    retry_failed: bool = False
    # GitHub login whose event started this intake; maintainers' own PR events are skipped.
    sender: str | None = Field(default=None, pattern=r"^[A-Za-z0-9][A-Za-z0-9-]{0,38}$")

    def scoped(self) -> bool:
        return bool(self.issues or self.pull_requests)

    def scope(self) -> str:
        identity = [
            self.branch,
            sorted(set(self.issues)),
            sorted(set(self.pull_requests)),
        ]
        if self.queue:
            if self.scoped():
                return f"fastmcp-intake-{self.queue}-{digest(identity)[:24]}"
            return f"fastmcp-intake-{self.queue}-{digest([self.branch])[:12]}"
        return "fastmcp-intake-" + digest(identity)[:24]


# `&` excludes HTML character references such as Renovate's `&#8203;`.
REFERENCE = re.compile(
    r"(?:(?<![\w/&])#|github\.com/PrefectHQ/fastmcp/issues/)([1-9][0-9]*)\b"
)


def referenced_issues(body: str) -> list[int]:
    return sorted({int(number) for number in REFERENCE.findall(body)})[:5]


def inventory(read: Callable[[str], object], config: Intake, page: int) -> dict:
    root = "repos/PrefectHQ/fastmcp"
    if config.scoped():
        numbers = set(config.issues)
        for number in sorted(set(config.pull_requests)):
            pull = read(f"{root}/pulls/{number}")
            if not isinstance(pull, dict):
                raise ValueError("Invalid pull request metadata")
            # The issue-link gate closes most outside PRs seconds after they open;
            # by the time intake runs there's no contribution left to verify.
            if pull.get("state") == "closed":
                continue
            numbers.update(referenced_issues(pull.get("body") or ""))
        rows = [read(f"{root}/issues/{number}") for number in sorted(numbers)]
        pages = {"scoped": len(rows), "pull_requests": len(set(config.pull_requests))}
        next_page = 1
    else:
        backlog = read(
            f"{root}/issues?state=open&sort=created&direction=asc&per_page=30&page={page}"
        )
        recent = read(
            f"{root}/issues?state=open&sort=updated&direction=desc&per_page=30&page=1"
        )
        if not isinstance(backlog, list) or not isinstance(recent, list):
            raise ValueError("Expected bounded GitHub issue pages")
        if len(backlog) > 30 or len(recent) > 30:
            raise ValueError("GitHub page exceeded the inventory bound")
        rows = [*backlog, *recent]
        pages = {
            "backlog_page": page,
            "backlog_rows": len(backlog),
            "recent_rows": len(recent),
        }
        next_page = page + 1 if len(backlog) == 30 else 1
    issues = {}
    for row in rows:
        if not isinstance(row, dict) or not isinstance(row.get("number"), int):
            raise ValueError("Invalid issue metadata")
        if row.get("pull_request") or row["state"] != "open":
            continue
        metadata = {
            name: row[name] for name in ("number", "title", "updated_at", "state")
        }
        metadata["labels"] = sorted(label["name"] for label in row["labels"])
        metadata["assignees"] = sorted(actor["login"] for actor in row["assignees"])
        issues[row["number"]] = {
            "issue_number": row["number"],
            "title": row["title"],
            "metadata_revision": digest(metadata),
            "attempts": 0,
        }
    return {
        "pending": list(issues.values()),
        "next_page": next_page,
        "coverage": {
            **pages,
            "metadata_rows": len(rows),
            "unique_open_issues": len(issues),
            "scope": "explicit issues"
            if config.scoped()
            else "rolling open-issue pages",
            "limitation": "Rolling pages are not a snapshot census. Concurrent changes can shift pages; later sweeps revisit them. PR activity is checked during full intake, not inferred from issue timestamps.",
        },
    }


HANDLED_KEY = "fastmcp-triage-handled-{number}"


def handled_key(number: int) -> str:
    return HANDLED_KEY.format(number=number)


MAINTAINER_ASSOCIATIONS = frozenset({"OWNER", "MEMBER", "COLLABORATOR"})


# How far back a PR the issue-link gate closed still counts as waiting on a
# decision about its author.
GATED_WINDOW = timedelta(days=30)


def gated(pull: dict) -> bool:
    """Closed by the issue-link gate and not merged: waiting on an assignment."""
    labels = {label.get("name") for label in pull.get("labels") or []}
    merged = pull.get("merged_at") or (pull.get("pull_request") or {}).get("merged_at")
    return pull.get("state") == "closed" and not merged and GATE_LABEL in labels


def contributions(pulls: list[dict]) -> list[dict]:
    """Open, ready pull requests from people outside the maintainers, and their
    PRs the issue-link gate closed.

    The gate closes an outside PR within seconds of opening it, so a hand-off
    that counted only open PRs never saw it arrive. Maintainers' own PRs and bot
    PRs are not triage's to review.
    """
    return [
        pull
        for pull in pulls
        if ((pull.get("state") == "open" and not pull.get("draft")) or gated(pull))
        and (pull.get("user") or {}).get("type") == "User"
        and pull.get("author_association") not in MAINTAINER_ASSOCIATIONS
    ]


def addressed(pulls: list[dict]) -> dict[int, list[dict]]:
    """Issue number -> contributions that say they fix it."""
    found: dict[int, list[dict]] = {}
    for pull in contributions(pulls):
        body = pull.get("body") or ""
        for number in referenced_issues(body):
            if directly_addresses(body, number):
                found.setdefault(number, []).append(pull)
    return found


def followed(open_items: list[dict]) -> set[int]:
    """Issues an open PR says it closes. Each one follows its PR, so whatever is
    asked about the PR isn't asked a second time about the issue."""
    found = set()
    for item in open_items:
        if "pull_request" in item:
            body = item.get("body") or ""
            found |= {n for n in referenced_issues(body) if directly_addresses(body, n)}
    return found


def handoff_revision(issue: dict, pulls: list[dict]) -> str:
    """What a handed-off issue looks like to the person who has to act on it.

    It changes when anyone, person or bot, edits, comments on, labels, assigns,
    closes or reopens the issue, or opens, pushes to, reopens, drafts or closes a
    contribution that fixes it. Triage's own labels are left out, so a run never
    makes its own issue look changed.
    """
    number = issue["number"]
    own = {TRIAGE_LABEL, *TRIAGE_AREAS, *LANGUAGE_LABELS}
    return digest(
        {
            "number": number,
            "state": issue.get("state"),
            "title": issue.get("title"),
            "body": digest(issue.get("body") or ""),
            "comments": issue.get("comments", 0),
            "labels": sorted(
                label["name"]
                for label in issue.get("labels") or []
                if label["name"] not in own
            ),
            "assignees": sorted(
                actor["login"] for actor in issue.get("assignees") or []
            ),
            "contributions": sorted(
                [
                    pull["number"],
                    (pull.get("head") or {}).get("sha"),
                    pull.get("comments"),
                ]
                for pull in addressed(pulls).get(number, [])
            ),
        }
    )


def open_pulls(read: Callable[[str], object], pages: int = 3) -> list[dict]:
    pulls: list[dict] = []
    for page in range(1, pages + 1):
        rows = read(
            f"repos/PrefectHQ/fastmcp/pulls?state=open&per_page=100&page={page}"
        )
        if not isinstance(rows, list):
            raise ValueError("Expected a page of pull requests")
        pulls.extend(row for row in rows if isinstance(row, dict))
        if len(rows) < 100:
            return with_discussion(read, pulls)
    raise ValueError("More open pull requests than the follow-through bound")


def gated_pulls(read: Callable[[str], object], now: datetime) -> list[dict]:
    """Outside PRs the issue-link gate closed within `GATED_WINDOW`.

    The issues listing carries each PR's labels, body, author and comment count.
    Its head commit comes from the PR itself, so a push to a closed PR changes
    its issue's hand-off like a push to an open one.
    """
    since = now - GATED_WINDOW
    found: list[dict] = []
    for page in range(1, 4):
        rows = read(
            f"repos/PrefectHQ/fastmcp/issues?state=closed&labels={GATE_LABEL}"
            f"&sort=updated&direction=desc&per_page=100&page={page}"
        )
        if not isinstance(rows, list):
            raise ValueError("Expected a page of gate-closed pull requests")
        for row in rows:
            closed = row.get("closed_at") if isinstance(row, dict) else None
            if (
                closed
                and "pull_request" in row
                and gated(row)
                and datetime.fromisoformat(closed.replace("Z", "+00:00")) >= since
            ):
                pull = read(f"repos/PrefectHQ/fastmcp/pulls/{row['number']}")
                head = pull.get("head") if isinstance(pull, dict) else None
                found.append({**row, "head": head})
        if len(rows) < 100:
            break
    return found


def handoff_pulls(read: Callable[[str], object], now: datetime) -> list[dict]:
    """Every contribution a hand-off depends on: open PRs and gate-closed ones."""
    return open_pulls(read) + gated_pulls(read, now)


def with_discussion(read: Callable[[str], object], pulls: list[dict]) -> list[dict]:
    """Add each PR's conversation comment count, which the pulls listing leaves out.

    A contributor answering on their PR is a change to the hand-off. Triage's own
    output on a PR is a review, which this count doesn't include.
    """
    counts: dict[int, int] = {}
    for page in range(1, 11):
        rows = read(
            f"repos/PrefectHQ/fastmcp/issues?state=open&per_page=100&page={page}"
        )
        if not isinstance(rows, list):
            raise ValueError("Expected a page of issues")
        for row in rows:
            if isinstance(row, dict) and "pull_request" in row:
                counts[row["number"]] = row.get("comments", 0)
        if len(rows) < 100:
            return [{**pull, "comments": counts.get(pull["number"])} for pull in pulls]
    raise ValueError("More open issues than the follow-through bound")


def handoffs(read: Callable[[str], object], numbers: list[int]) -> dict[str, str]:
    """The hand-off revision of each issue as it is now, keyed by issue number.

    Taken when intake admits the issues, so anything that changes while triage
    works on them shows up as a change on the next follow-through pass.
    """
    if not numbers:
        return {}
    pulls = handoff_pulls(read, datetime.now(UTC))
    found = {}
    for number in numbers:
        issue = read(f"repos/PrefectHQ/fastmcp/issues/{number}")
        if isinstance(issue, dict) and isinstance(issue.get("number"), int):
            found[str(number)] = handoff_revision(issue, pulls)
    return found


def due(
    receipt: dict | None, item: dict, config: Intake, now: datetime, source: str
) -> bool:
    if receipt is None or receipt["metadata_revision"] != item["metadata_revision"]:
        return True
    if receipt["status"] == "operational":
        return config.retry_failed or receipt["source_sha"] != source
    return now >= datetime.fromisoformat(receipt["processed_at"]) + timedelta(
        minutes=config.refresh_minutes
    )


def settle(
    pending: list[dict], selected: list[int], result: dict
) -> tuple[list[dict], list[int]]:
    errors = result["bins"]["operational"]
    moving = {
        item.get("issue_number")
        for item in errors
        if item.get("status") == "baseline_changed"
    }
    failed = {item.get("issue_number") for item in errors}
    if any(number is None for number in failed):
        failed.update(selected)
    seen = set()
    for name, items in result["bins"].items():
        if name == "operational":
            continue
        for item in items:
            number = item.get("issue_number")
            if item.get("status") in {"stale", "baseline_changed"} or any(
                check["status"] == "environment_failure"
                for check in item.get("verification", [])
            ):
                failed.add(number)
                if item.get("status") == "baseline_changed":
                    moving.add(number)
            else:
                seen.add(number)
    completed = [n for n in selected if n in seen and n not in failed]
    remaining = []
    for item in pending:
        if item["issue_number"] in completed:
            continue
        if item["issue_number"] in selected and item["issue_number"] not in moving:
            item = {**item, "attempts": item["attempts"] + 1}
        remaining.append(item)
    remaining.sort(key=lambda item: item["issue_number"] in moving)
    return remaining, completed


def assessment_fingerprint(parameters: dict) -> str | None:
    context = parameters.get("context", {})
    revision = context.get("route", {}).get("revision", "")
    if not isinstance(revision, str) or not re.fullmatch(r"[a-f0-9]{64}", revision):
        return None
    value = deepcopy(parameters)
    value["context"].pop("retained_intake_sha256", None)
    # Follower and PR counts drift between events; an unchanged issue keeps its assessment.
    value["context"].pop("people", None)
    return digest(value)


def assessment_key(flow_id: UUID, version_id: UUID, parameters: dict) -> str | None:
    fingerprint = assessment_fingerprint(parameters)
    if fingerprint is None:
        return None
    return "fastmcp-assessment-" + digest([str(flow_id), str(version_id), fingerprint])


def assessment_candidates(
    flow_id: UUID, version_id: UUID, parameters: dict
) -> list[UUID]:
    fingerprint = assessment_fingerprint(parameters)
    key = assessment_key(flow_id, version_id, parameters)
    if key is None:
        return []
    with get_client(sync_client=True) as client:
        records = client.read_artifacts(
            artifact_filter=ArtifactFilter(
                key={"any_": [key]}, type={"any_": ["fastmcp-stack-controller"]}
            ),
            limit=2,
        )
        indexed = []
        for record in records:
            if not isinstance(record.data, dict):
                continue
            try:
                run_id = UUID(str(record.data.get("run_id")))
                run = client.read_flow_run(run_id)
            except (ValueError, ObjectNotFound):
                continue
            if (
                run.flow_id == flow_id
                and run.state is not None
                and run.state.is_completed()
                and assessment_fingerprint(run.parameters) == fingerprint
                and run.id not in indexed
            ):
                indexed.append(run.id)
        if indexed:
            return indexed
        runs = client.read_flow_runs(
            flow_filter=FlowFilter(id={"any_": [flow_id]}),
            flow_run_filter=FlowRunFilter(state={"type": {"any_": ["COMPLETED"]}}),
            sort=FlowRunSort.END_TIME_DESC,
            limit=12,
        )
    return [
        run.id for run in runs if assessment_fingerprint(run.parameters) == fingerprint
    ]


class EvidenceChanged(ValueError):
    """The issue or PR moved after review; the new revision is triaged on its own."""

    def __init__(self, reason: str, posted: list[dict] | None = None):
        super().__init__(reason)
        self.posted = posted or []


def before_delivery(evidence: dict, receipts: list[dict], reviewer: str) -> dict:
    result = deepcopy(evidence)
    for receipt in receipts:
        for pr in result["prs"]:
            if pr["number"] != receipt["pr_number"]:
                continue
            pr.pop("updated_at", None)
            own = {
                review["id"]
                for review in pr.get("reviews", [])
                if review["id"] == receipt["review_id"]
                and review.get("user", {}).get("login") == reviewer
                and review.get("user", {}).get("type") == "Bot"
                and review.get("state") == "COMMENTED"
                and review.get("commit_id") == receipt.get("head_sha")
                and hashlib.sha256((review.get("body") or "").encode()).hexdigest()
                == receipt.get("body_sha256")
            }
            pr["reviews"] = [
                review for review in pr.get("reviews", []) if review["id"] not in own
            ]
            pr["timeline"] = [
                event
                for event in pr.get("timeline", [])
                if not (event.get("id") in own and event.get("event") == "reviewed")
            ]
    return result


# The first words of every review, whichever lane wrote it, so a reader sees the
# verdict before anything else and both lanes read the same way.
VERDICTS = {
    "no_findings": "No blocking issues.",
    "findings": "Needs changes.",
    "inconclusive": "Couldn't finish this review.",
}


def verdict(outcome: str) -> str:
    return f"**{VERDICTS[outcome]}**"


def format_review(
    number: int, head: str, baseline: str, summary: str, details: str
) -> str:
    details = re.sub(
        r"</?(?:details|summary)\b[^>]*>",
        lambda match: html.escape(match.group()),
        details,
        flags=re.IGNORECASE,
    )
    return "\n\n".join(
        [
            f"<!-- fastmcp-triage-review:v1 pr:{number} head:{head} base:{baseline} -->",
            summary,
            "<details>\n<summary>Checks</summary>",
            details,
            "</details>",
        ]
    )


def review_body(number: int, head: str, baseline: str, result: dict) -> str:
    review = result["adversarial_review"]
    if review["decision"] != "review_existing":
        raise ValueError("Publication requires an independent contribution review")
    candidates = [
        item
        for item in review.get("public_reviews", [])
        if item.get("pr_number") == number
    ]
    if len(candidates) != 1:
        raise ValueError("Review needs one retained public-feedback entry for this PR")
    public = PublicReview.model_validate(candidates[0])
    summary = verdict(public.outcome) + " " + public.summary
    if public.requested_change:
        summary += "\n\n" + public.requested_change
    body = format_review(number, head, baseline, summary, public.evidence)
    return attach_feedback(body, public)


def post_review(
    github: GitHub,
    number: int,
    head: str,
    baseline: str,
    reviewer: str,
    body: str,
    guard: Callable[[], None],
    *,
    allow_draft: bool = False,
) -> dict:
    if number < 1 or not all(
        re.fullmatch(r"[a-f0-9]{40}", x) for x in (head, baseline)
    ):
        raise ValueError("Review requires a PR and immutable revisions")
    prefix = f"repos/{REPOSITORY}/pulls/{number}"
    marker = (
        f"<!-- fastmcp-triage-review:v1 pr:{number} head:{head} base:{baseline} -->"
    )
    if not body.startswith(marker) or len(body.encode()) > 50000:
        raise ValueError("Review body is unbound or too large")

    def current() -> dict:
        pr = github.request(prefix)
        if not isinstance(pr, dict) or pr.get("head", {}).get("sha") != head:
            raise EvidenceChanged("PR head changed after review")
        if (
            pr["state"] != "open"
            or pr.get("merged")
            or (pr["draft"] and not allow_draft)
            or hold_reason({**pr, "draft": False})
        ):
            raise EvidenceChanged("PR is closed, draft or explicitly held")
        if pr["user"]["login"] == reviewer:
            raise ValueError("Reviewer must differ from PR author")
        return pr

    current()
    # The caller holds the existing per-PR claim across this read and decision.
    reviews = [
        value
        for value in github.pages(prefix + "/reviews")
        if value.get("user", {}).get("login") == reviewer
        and value.get("user", {}).get("type") == "Bot"
    ]
    latest = max(reviews, key=lambda value: value["id"], default=None)
    existing = bool(
        latest
        and latest.get("state") == "COMMENTED"
        and latest.get("commit_id") == head
        and normalized(latest.get("body") or "") == normalized(body)
    )
    if existing:
        # Reconcile an accepted POST whose response was lost, without posting again.
        review = latest
    else:
        feedback = read_feedback(body, number, head)
        previous = (
            read_feedback(
                latest.get("body") or "", number, latest.get("commit_id") or ""
            )
            if latest and latest.get("state") == "COMMENTED"
            else None
        )
        guard()
        current()
        # Unchanged findings on the head already reviewed need no new post. A new
        # head always gets its own review, even when nothing changed: a reader
        # (and the merge check) needs the latest review to name the latest
        # commit, and when this lane stayed silent the PR review lane's catch-up
        # posted a second review in its own format an hour later. Older
        # reviews are folded instead, so the PR shows one current review.
        if (
            latest is not None
            and latest.get("commit_id") == head
            and feedback is not None
            and feedback["outcome"] != "inconclusive"
            and feedback == previous
        ):
            return {
                "pr_number": number,
                "status": "unchanged_feedback",
                "verified_head_sha": head,
                "verified_baseline_sha": baseline,
                "reason": "Fresh review and verification found unchanged public feedback",
                "previous_review": review_receipt(number, latest, reviewer),
            }
        # A review this app posted on the same head and baseline without
        # comparable findings (the PR reviewer's format, older prose, or a human
        # edit) already stands for this revision. Don't adopt it as this
        # review, and don't post a second one over it: report it as kept. This
        # used to fail delivery, and follow-through re-ran the whole triage on
        # the unchanged revision up to three times per deploy, failing the same
        # way each time. Structured changed findings, including resolutions, can
        # still produce a new guarded review.
        if (
            latest
            and (latest.get("body") or "").startswith(marker)
            and (feedback is None or previous is None)
        ):
            return {
                "pr_number": number,
                "status": "kept_existing_review",
                "verified_head_sha": head,
                "verified_baseline_sha": baseline,
                "reason": "A review of this head and baseline already exists",
                "previous_review": review_receipt(number, latest, reviewer),
            }
        review = github.request(
            prefix + "/reviews", {"commit_id": head, "event": "COMMENT", "body": body}
        )
    if (
        not isinstance(review, dict)
        or review.get("commit_id") != head
        or review.get("state") != "COMMENTED"
        or review.get("user", {}).get("login") != reviewer
        or review.get("user", {}).get("type") != "Bot"
        or not (review.get("body") or "").startswith(marker)
    ):
        raise ValueError(
            "Published review differs from its expected identity or revision"
        )
    if not existing:
        hide_older_reviews(github, number, review["id"], reviews)
    return {
        **review_receipt(number, review, reviewer),
        "status": "already_posted" if existing else "posted",
    }


MINIMIZE = """mutation($id: ID!) {
  minimizeComment(input: {subjectId: $id, classifier: OUTDATED}) {
    minimizedComment { isMinimized }
  }
}"""


def hide_older_reviews(
    github: GitHub, number: int, current: int, reviews: list[dict]
) -> int:
    """Fold this reviewer's earlier reviews of the PR as outdated.

    Each review stays in the PR's history and keeps its marker, so nothing that
    reads reviews loses a record; GitHub just folds it, and the PR shows one
    expanded review from the bot: the current one. Best effort: a review that
    can't be folded is left as it was, and the new review stands either way.
    """
    prefix = f"<!-- fastmcp-triage-review:v1 pr:{number} "
    hidden = 0
    for review in reviews:
        if (
            review["id"] == current
            or not review.get("node_id")
            or not (review.get("body") or "").startswith(prefix)
        ):
            continue
        try:
            result = github.request(
                "graphql", {"query": MINIMIZE, "variables": {"id": review["node_id"]}}
            )
        except (OSError, ValueError):
            continue
        if isinstance(result, dict) and not result.get("errors"):
            hidden += 1
    return hidden


def review_receipt(number: int, review: dict, reviewer: str) -> dict:
    marker = MARKER.fullmatch(normalized(review["body"]).split("\n", 1)[0])
    if marker is None or int(marker[1]) != number or marker[2] != review["commit_id"]:
        raise ValueError("Published review differs from its expected revision")
    return {
        "pr_number": number,
        "head_sha": marker[2],
        "baseline_sha": marker[3],
        "review_id": review["id"],
        "review_url": review["html_url"],
        "reviewer_login": reviewer,
        "body_sha256": hashlib.sha256(review["body"].encode()).hexdigest(),
    }

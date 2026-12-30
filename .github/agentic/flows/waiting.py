"""The waiting check: Slack the maintainer when a real person is waiting for an answer.

The plan is built in `plans.py`; `check` and `deliver` are its code nodes.
"""

from __future__ import annotations

from collections import defaultdict
from collections.abc import Callable
from datetime import UTC, datetime, timedelta
from urllib.parse import quote
from zoneinfo import ZoneInfo

import httpx

from flows.backlog import is_bot, is_pr, parse_time, security_related, trim
from flows.github import (
    LOOKUP_ERRORS,
    MAINTAINER_ASSOCIATIONS,
    can_write,
    labels_of,
    mrkdwn,
)
from flows.plans import WaitingPeople

# Most comments here are written by an agent, and many are posted by someone who only
# passes along what an agent said. The few people who are here themselves and need an
# answer get lost among them, so this check looks for those.
#
# - `check` (code) finds each open question's candidates: issues and pull requests where
#   somebody outside the project has had the last word for `GRACE`, with no maintainer
#   answering since. For each new one it reads the conversation and what GitHub shows
#   about the person (`facts`), including the contributor graph's standing. People a
#   maintainer or triage is watching or ignoring are dropped here.
# - the `waiting` agent says whether that person needs an answer only a maintainer can
#   give, and whether they are taking part themselves. Writing with an agent's help
#   doesn't count against anyone; having nobody behind the words does.
# - `deliver` (code) posts the people to Slack with a mention, and records every answer
#   so the same comment is never judged twice.
#
# His own pull requests get two more cases. A teammate's comment there counts as a
# maintainer's answer above, so `teammates` (code) finds those and nothing judges them.
# And someone the contributor graph vouches for is named for reporting a problem with
# the change, not only for asking a question.
#
# It looks every hour and does nothing outside Chicago office hours, so what comes in
# overnight or on a weekend is in the next working morning's first message. Someone still
# unanswered after `AGAIN` is named once more, then left to the morning digest.
#
# It writes nothing on GitHub, and nothing it concludes about a person leaves Slack and
# the run's own record. `fastmcp_triage_config.waiting` turns it on.

REPOSITORY = "PrefectHQ/fastmcp"
ROOT = f"repos/{REPOSITORY}"
# The maintainer this check interrupts, whose pull requests are "yours" in its messages.
LEAD = "zzstoatzz"
LATEST_KEY = "fastmcp-waiting-latest"
CHICAGO = ZoneInfo("America/Chicago")
OFFICE_HOURS = range(9, 17)
# How far back an unanswered comment still counts.
WINDOW = timedelta(days=7)
# Long enough for a maintainer who is already in the conversation to answer.
GRACE = timedelta(minutes=30)
AGAIN = timedelta(days=3)
# What one run hands the agent, newest first, so that a pile of old bug reports never
# holds up a question someone just asked. The rest wait an hour.
PER_RUN = 12
SHOWN_COMMENTS = 12
ELSEWHERE = 8
WARY = frozenset({"skeptical", "denounced"})
ACTIVITY = frozenset(
    {
        "IssueCommentEvent",
        "IssuesEvent",
        "PullRequestEvent",
        "PullRequestReviewCommentEvent",
        "PullRequestReviewEvent",
    }
)

Read = Callable[[str], object]


def working(now: datetime) -> bool:
    local = now.astimezone(CHICAGO)
    return local.weekday() < 5 and local.hour in OFFICE_HOURS


def login_of(row: dict) -> str:
    return (row.get("user") or {}).get("login") or ""


def number_of(comment: dict) -> int:
    url = comment.get("issue_url") or comment["pull_request_url"]
    return int(url.rsplit("/", 1)[1])


def leads_pr(item: dict) -> bool:
    return is_pr(item) and login_of(item) == LEAD


class Maintainers:
    """Who can write to the repository. A maintainer whose membership is private looks
    like any contributor, so everyone else is looked up once."""

    def __init__(self, read: Read) -> None:
        self.read = read
        self.known: dict[str, bool] = {}

    def __call__(self, row: dict) -> bool:
        login = login_of(row)
        if row.get("author_association") in MAINTAINER_ASSOCIATIONS:
            self.known[login] = True
        if login not in self.known:
            try:
                self.known[login] = can_write(self.read, login)
            except LOOKUP_ERRORS:
                self.known[login] = False
        return self.known[login]


# --- who has had the last word --------------------------------------------------------


def unanswered(rows: list[dict], maintainer: Callable[[dict], bool]) -> list[dict]:
    """What outside people said since a maintainer last spoke, oldest first."""
    said: list[dict] = []
    for row in sorted(rows, key=lambda row: row["created_at"]):
        if is_bot(row.get("user")) or not login_of(row):
            continue
        said = [] if maintainer(row) else [*said, row]
    return said


def settled(item: dict, said: list[dict]) -> bool:
    """Whether the item closed after the last thing they said."""
    closed = item.get("closed_at")
    return bool(closed) and parse_time(closed) >= parse_time(said[-1]["created_at"])


def candidates(
    items: list[dict],
    comments: list[dict],
    maintainer: Callable[[dict], bool],
    judged: dict[str, dict],
    now: datetime,
) -> list[tuple[dict, list[dict]]]:
    """Items whose last word is an outside person's and hasn't been judged yet.

    A new issue counts as its reporter's first words. A new pull request doesn't: its
    review is the answer, and that has its own job.
    """
    said: dict[int, list[dict]] = defaultdict(list)
    for comment in comments:
        said[number_of(comment)].append(comment)
    found = []
    for item in items:
        number = item["number"]
        rows = list(said[number])
        if not is_pr(item) and parse_time(item["created_at"]) >= now - WINDOW:
            rows.append(item)
        rows = [r for r in rows if parse_time(r["created_at"]) >= now - WINDOW]
        waiting = unanswered(rows, maintainer)
        if (
            not waiting
            or security_related(item)
            # His pull requests often merge within the hour, and a problem reported just
            # before that still needs him.
            or (settled(item, waiting) and not leads_pr(item))
            or parse_time(waiting[-1]["created_at"]) > now - GRACE
            or judged.get(str(number), {}).get("last") == waiting[-1]["id"]
        ):
            continue
        found.append((item, waiting))
    return sorted(found, key=lambda pair: pair[1][-1]["created_at"], reverse=True)


def teammates(
    items: list[dict],
    comments: list[dict],
    maintainer: Callable[[dict], bool],
    now: datetime,
) -> list[dict]:
    """The last thing another maintainer said on each of the lead's pull requests since
    the lead last spoke there."""
    his = {item["number"] for item in items if leads_pr(item)}
    latest: dict[int, dict] = {}
    for row in sorted(comments, key=lambda row: row["created_at"]):
        number = number_of(row)
        if number not in his or is_bot(row.get("user")) or not login_of(row):
            continue
        if login_of(row) == LEAD:
            latest.pop(number, None)
        elif maintainer(row):
            latest[number] = row
    return [
        {
            "number": number,
            "login": login_of(row),
            "since": row["created_at"],
            "last": row["id"],
            "text": trim(" ".join((row.get("body") or "").split()), 240),
        }
        for number, row in latest.items()
        if now - WINDOW <= parse_time(row["created_at"]) <= now - GRACE
    ]


# --- who they are ---------------------------------------------------------------------


def busiest_day(events: list[dict], login: str) -> int:
    """The most projects of other people's they were active in on one day."""
    days: dict[str, set[str]] = defaultdict(set)
    for event in events:
        name = event["repo"]["name"]
        if event["type"] in ACTIVITY and not name.lower().startswith(
            login.lower() + "/"
        ):
            days[event["created_at"][:10]].add(name)
    return max(map(len, days.values()), default=0)


def said_elsewhere(events: list[dict]) -> list[dict]:
    """Their latest comments on other projects."""
    rows = [
        {
            "repo": event["repo"]["name"],
            "at": event["created_at"],
            "text": trim(event["payload"]["comment"].get("body"), 400),
        }
        for event in events
        if event["type"] == "IssueCommentEvent"
        and event["repo"]["name"] != REPOSITORY
        and (event.get("payload") or {}).get("comment")
    ]
    return rows[:ELSEWHERE]


def pulls_elsewhere(read: Read, login: str, state: str = "") -> int:
    """How many pull requests they opened on projects they don't own."""
    query = quote(f"is:pr author:{login} -user:{login} {state}".strip())
    return read(f"search/issues?q={query}&per_page=1")["total_count"]  # ty: ignore[not-subscriptable]


def facts(login: str, read: Read, standing: Callable[[str], dict] | None) -> dict:
    """What GitHub and the contributor graph show about one person."""
    graph = standing(login) if standing else {}
    known = {
        "login": login,
        "standing": graph.get("standing", "unknown"),
        "standing_reason": graph.get("reason"),
        "merged_here": graph.get("merged_prs", 0),
    }
    try:
        user = read(f"users/{login}")
        events = read(f"users/{login}/events/public?per_page=100")
        opened = pulls_elsewhere(read, login)
        merged = pulls_elsewhere(read, login, "is:merged")
    except LOOKUP_ERRORS as error:
        return {**known, "unavailable": type(error).__name__}
    if not isinstance(user, dict) or not isinstance(events, list):
        return {**known, "unavailable": "no public profile"}
    return {
        **known,
        "account_created": user["created_at"][:10],
        "followers": user["followers"],
        "public_repos": user["public_repos"],
        "name": user.get("name"),
        "company": user.get("company"),
        "bio": trim(user.get("bio"), 200),
        "website": user.get("blog"),
        "prs_opened_in_other_projects": opened,
        "prs_merged_in_other_projects": merged,
        "most_projects_in_one_day": busiest_day(events, login),
        "recent_comments_elsewhere": said_elsewhere(events),
    }


# --- check ----------------------------------------------------------------------------


def conversation(
    item: dict, rows: list[dict], maintainer: Callable[[dict], bool]
) -> list[dict]:
    """The latest comments, each with who is speaking."""
    ordered = sorted(rows, key=lambda row: row["created_at"])[-SHOWN_COMMENTS:]
    return [
        {
            "by": login_of(row),
            "role": "bot"
            if is_bot(row.get("user"))
            else "maintainer"
            if maintainer(row)
            else "outside",
            "at": row["created_at"],
            "text": trim(row.get("body"), 1500),
        }
        for row in ordered
        if row.get("body")
    ]


def whole_conversation(pages: Callable[[str], list[dict]], item: dict) -> list[dict]:
    """Every comment on an item, with a pull request's reviews, which no repository-wide
    feed lists."""
    rows = pages(f"{ROOT}/issues/{item['number']}/comments")
    if not is_pr(item):
        return rows
    pull = f"{ROOT}/pulls/{item['number']}"
    return [
        *rows,
        *pages(f"{pull}/comments"),
        *(
            {**review, "created_at": review["submitted_at"]}
            for review in pages(f"{pull}/reviews")
            if review.get("submitted_at")
        ),
    ]


def still_unanswered(
    item: dict, rows: list[dict], maintainer: Callable[[dict], bool]
) -> list[dict]:
    return unanswered(rows if is_pr(item) else [item, *rows], maintainer)


def describe(
    item: dict, said: list[dict], rows: list[dict], maintainer: Callable[[dict], bool]
) -> dict:
    return {
        "number": item["number"],
        "kind": "pr" if is_pr(item) else "issue",
        "title": trim(item.get("title"), 200),
        "state": item.get("state"),
        "opened_by": login_of(item),
        "opened": item["created_at"],
        "assignees": [user["login"] for user in item.get("assignees") or []],
        "labels": sorted(labels_of(item)),
        "body": trim(item.get("body"), 2500),
        "conversation": conversation(item, rows, maintainer),
        "unanswered_since": said[0]["created_at"],
        # Oldest first, so each person keeps the time they last wrote.
        "last_wrote": {login_of(row): row["created_at"] for row in said},
    }


def reminders(judged: dict[str, dict], still: set[str], now: datetime) -> list[dict]:
    """People told about once, `AGAIN` ago or more, whom nobody has answered."""
    return [
        {**record, "number": int(number)}
        for number, record in judged.items()
        if number in still
        and len(record.get("told") or []) == 1
        and parse_time(record["told"][0]) <= now - AGAIN
    ]


def check(preview: bool) -> dict:
    """The check code node. A `preview` run looks at any hour and has the agent answer,
    but posts and records nothing; its result shows who would have been named."""
    from flows import settings
    from flows.digest import artifacts
    from flows.github import GitHub
    from flows.runtime import secret_sync
    from flows.vouch import load_standing

    now = datetime.now(UTC)
    if settings.load().waiting.mode == "off":
        return {"done": {"skipped": "the waiting check is off"}}
    if not (preview or working(now)):
        return {"done": {"skipped": "outside office hours"}}
    github = GitHub(secret_sync("fastmcp-triage-gh-token"))
    maintainer = Maintainers(github.request)
    latest = artifacts(LATEST_KEY, 1)
    judged = latest[0]["judged"] if latest else {}
    told = latest[0].get("teammates", {}) if latest else {}
    since = (now - WINDOW).strftime("%Y-%m-%dT%H:%M:%SZ")
    items = github.pages(f"{ROOT}/issues?state=all&since={since}")
    comments = [
        row
        for feed in ("issues", "pulls")
        for row in github.pages(f"{ROOT}/{feed}/comments?since={since}")
    ]
    everyone = candidates(items, comments, maintainer, {}, now)
    still = {
        str(item["number"])
        for item, said in everyone
        if judged.get(str(item["number"]), {}).get("last") == said[-1]["id"]
    }
    due = [pair for pair in everyone if str(pair[0]["number"]) not in still]
    said_by_teammates = teammates(items, comments, maintainer, now)
    new = [
        record
        for record in said_by_teammates
        if told.get(str(record["number"])) != record["last"]
    ]
    standing = load_standing()
    people: dict[str, dict] = {}
    asked = []
    for item, latest_words in due:
        if len(asked) == PER_RUN:
            break
        rows = whole_conversation(github.pages, item)
        said = still_unanswered(item, rows, maintainer)
        logins = list(dict.fromkeys(login_of(row) for row in said))
        for login in logins:
            if login not in people:
                people[login] = facts(login, github.request, standing)
        # Nobody a maintainer or triage is wary of gets to interrupt him.
        logins = [k for k in logins if people[k]["standing"] not in WARY]
        if logins:
            entry = describe(item, said, rows, maintainer)
            asked.append({**entry, "people": logins, "last": latest_words[-1]["id"]})
    items_by_number = {item["number"]: item for item, _ in everyone}
    again = [
        record
        for record in reminders(judged, still, now)
        if still_unanswered(
            items_by_number[record["number"]],
            whole_conversation(github.pages, items_by_number[record["number"]]),
            maintainer,
        )
    ]
    if not asked and not again and not new:
        return {"done": {"open_conversations": len(everyone), "new": 0}}
    return {
        "context": {
            "now": now.isoformat(),
            "preview": preview,
            "asked": asked,
            "people": [k for k in people.values() if k["standing"] not in WARY],
            "maintainers": sorted(k for k, yes in maintainer.known.items() if yes),
            "again": again,
            "judged": {n: r for n, r in judged.items() if n in still},
            "teammates": new,
            "told_teammates": {
                str(record["number"]): record["last"] for record in said_by_teammates
            },
        }
    }


# --- deliver --------------------------------------------------------------------------


def ago(since: str, now: datetime) -> str:
    hours = int((now - parse_time(since)).total_seconds() // 3600)
    if hours < 1:
        return "less than an hour"
    amount, unit = (hours, "hour") if hours < 48 else (hours // 24, "day")
    return f"{amount} {unit}{'' if amount == 1 else 's'}"


def link_and_who(record: dict) -> tuple[str, str]:
    return (
        f"<https://github.com/{REPOSITORY}/issues/{record['number']}|#{record['number']}>",
        f"<https://github.com/{record['login']}|{record['login']}>",
    )


def teammate_line(record: dict, now: datetime) -> str:
    link, who = link_and_who(record)
    return (
        f"{who} commented on your PR {link} ({ago(record['since'], now)} ago). "
        f"{mrkdwn(record['text'])}"
    )


def line(record: dict, now: datetime) -> str:
    link, who = link_and_who(record)
    if record.get("about") == "problem":
        still = ", still unanswered" if record.get("told") else ""
        return (
            f"{who} reported a problem with your PR {link} "
            f"({ago(record['since'], now)} ago{still}). {mrkdwn(record['asks'])} "
            f"_{mrkdwn(record['tell'])}_"
        )
    on = record.get("on") or "you"
    still = "still " if record.get("told") else ""
    return (
        f"{who} is {still}waiting on {mrkdwn(on)} in {link} "
        f"({ago(record['since'], now)}). {mrkdwn(record['asks'])} "
        f"_{mrkdwn(record['tell'])}_"
    )


def settle(result: WaitingPeople, context: dict, now: datetime) -> dict[str, dict]:
    """The agent's answer for each conversation it was given, checked against it."""
    answers = {answer.number: answer for answer in result.answers}
    known = {person["login"]: person for person in context["people"]}
    records = {}
    for entry in context["asked"]:
        answer = answers.get(entry["number"])
        # One it skipped has no record, so the next run asks again.
        if answer is None:
            continue
        real = answer.login in entry["people"] and answer.login in known
        # A problem interrupts him only on his own pull request, from someone vouched for.
        counts = answer.about == "question" or (
            entry["kind"] == "pr"
            and entry["opened_by"] == LEAD
            and known.get(answer.login, {}).get("standing") == "vouched"
        )
        records[str(entry["number"])] = {
            "last": entry["last"],
            # Someone who opened the issue weeks ago and asks today has waited since today.
            "since": entry["last_wrote"].get(answer.login, entry["unanswered_since"]),
            "at": now.isoformat(),
            **answer.model_dump(exclude={"number"}),
            "waiting": answer.waiting and real and counts,
        }
    return records


def send(text: str) -> None:
    """Post to the triage channel. A mention only notifies from a message's own text,
    which the notification automation doesn't write to, so this posts directly."""
    from prefect.blocks.notifications import SlackWebhook
    from prefect.utilities.asyncutils import run_coro_as_sync

    from flows import settings

    config = settings.load().waiting
    if not config.slack_block:
        raise RuntimeError("The waiting setting names no Slack block")
    block = run_coro_as_sync(SlackWebhook.aload(config.slack_block))
    if not isinstance(block, SlackWebhook):
        raise TypeError("Expected a Slack Webhook block")
    response = httpx.post(
        block.url.get_secret_value(),
        json={"text": f"<@{config.mention}> {text}", "unfurl_links": False},
        timeout=30,
    )
    # Not raise_for_status: its message would put the webhook's address in the logs.
    if response.status_code != 200:
        raise RuntimeError(f"Slack refused the message: {response.status_code}")


def deliver(finding: dict, context: dict) -> dict:
    """The deliver code node: name the people waiting, and record every answer."""
    from prefect.client.orchestration import get_client
    from prefect.client.schemas.actions import ArtifactCreate

    now = datetime.now(UTC)
    fresh = settle(WaitingPeople.model_validate(finding), context, now)
    judged = context["judged"] | fresh
    ping = [
        {**record, "number": int(number)}
        for number, record in fresh.items()
        if record["waiting"] and record["who"] == "person"
    ]
    ping = sorted(ping, key=lambda record: record["since"]) + context["again"]
    lines = [
        *(teammate_line(record, now) for record in context["teammates"]),
        *(line(record, now) for record in ping),
    ]
    if context["preview"]:
        return {"done": {"would_post": lines, "answers": list(fresh.values())}}
    if lines:
        send(
            lines[0]
            if len(lines) == 1
            else "\n• ".join([f"{len(lines)} conversations need you:", *lines])
        )
    for record in ping:
        told = judged[str(record["number"])]
        told["told"] = [*(told.get("told") or []), now.isoformat()]
    with get_client(sync_client=True) as client:
        client.create_artifact(
            ArtifactCreate(
                key=LATEST_KEY,
                type="fastmcp-waiting",
                data={
                    "at": now.isoformat(),
                    "judged": judged,
                    "teammates": context["told_teammates"],
                },
            )
        )
    named = [record["number"] for record in [*context["teammates"], *ping]]
    return {"done": {"judged": len(fresh), "named": named}}

"""Who the waiting check hands on, what it knows about them, and what it posts."""

from datetime import UTC, datetime, timedelta
from urllib.error import HTTPError

import pytest

from flows import waiting
from flows.plans import WaitingPeople

NOW = datetime(2026, 12, 29, 16, tzinfo=UTC)


def at(hours: float) -> str:
    return (NOW - timedelta(hours=hours)).strftime("%Y-%m-%dT%H:%M:%SZ")


def person(login: str, kind: str = "User") -> dict:
    return {"login": login, "type": kind}


def item(number: int, hours: float = 100, login: str = "ada", **extra) -> dict:
    return {
        "number": number,
        "title": f"Item {number}",
        "body": "It breaks.",
        "state": "open",
        "id": number * 1000,
        "user": person(login),
        "author_association": "NONE",
        "labels": [],
        "created_at": at(hours),
        "closed_at": None,
        **extra,
    }


def said(number: int, hours: float, login: str = "ada", **extra) -> dict:
    return {
        "id": int(number * 1000 + hours * 10),
        "issue_url": f"https://api.github.com/repos/x/y/issues/{number}",
        "user": person(login),
        "author_association": "NONE",
        "created_at": at(hours),
        "body": "Which one do you want?",
        **extra,
    }


def maintainer(row: dict) -> bool:
    return waiting.login_of(row) == "nate"


def found(items, comments, judged=None) -> list[int]:
    pairs = waiting.candidates(items, comments, maintainer, judged or {}, NOW)
    return [row["number"] for row, _ in pairs]


@pytest.mark.parametrize(
    "comments, expected",
    [
        ([said(1, 5)], [1]),
        # A maintainer's answer clears it; a bot's doesn't.
        ([said(1, 5), said(1, 4, "nate")], []),
        ([said(1, 5), said(1, 4, "robot[bot]", user=person("robot[bot]", "Bot"))], [1]),
        ([said(1, 5), said(1, 4, "nate"), said(1, 3)], [1]),
        # Just now, and too long ago.
        ([said(1, 0.2)], []),
        ([said(1, 24 * 8)], []),
    ],
)
def test_the_last_word_decides_who_is_waiting(comments, expected):
    assert found([item(1, hours=24 * 30)], comments) == expected


def test_a_new_issue_is_its_reporters_first_word_but_a_new_pr_is_not():
    items = [item(1, hours=5), item(2, hours=5, pull_request={})]
    assert found(items, []) == [1]
    assert found(items, [said(2, 4)]) == [2, 1]


def test_a_comment_after_closing_still_waits():
    closed = item(1, hours=24 * 30, closed_at=at(10), state="closed")
    assert found([closed], [said(1, 12)]) == []
    assert found([closed], [said(1, 9)]) == [1]


def test_a_judged_comment_is_not_judged_again_until_they_say_more():
    items = [item(1, hours=24 * 30)]
    first = said(1, 5)
    judged = {"1": {"last": first["id"]}}
    assert found(items, [first], judged) == []
    assert found(items, [first, said(1, 2)], judged) == [1]


def test_the_newest_question_comes_first():
    items = [item(n, hours=24 * 30) for n in (1, 2)]
    assert found(items, [said(1, 30), said(2, 3)]) == [2, 1]


def test_a_maintainers_review_answers_a_pull_request():
    pull = item(1, hours=24 * 30, pull_request={})
    review = {
        "id": 9,
        "user": person("nate"),
        "author_association": "NONE",
        "submitted_at": at(1),
        "body": "The first one.",
    }
    feeds = {
        f"{waiting.ROOT}/issues/1/comments": [said(1, 5)],
        f"{waiting.ROOT}/pulls/1/comments": [],
        f"{waiting.ROOT}/pulls/1/reviews": [],
    }
    rows = waiting.whole_conversation(feeds.__getitem__, pull)
    assert waiting.still_unanswered(pull, rows, maintainer) == [said(1, 5)]
    feeds[f"{waiting.ROOT}/pulls/1/reviews"] = [review]
    rows = waiting.whole_conversation(feeds.__getitem__, pull)
    assert waiting.still_unanswered(pull, rows, maintainer) == []


@pytest.mark.parametrize(
    "when, open_",
    [
        (datetime(2026, 12, 29, 15, tzinfo=UTC), True),
        (datetime(2026, 12, 29, 14, 59, tzinfo=UTC), False),
        (datetime(2026, 12, 29, 23, tzinfo=UTC), False),
        (datetime(2026, 12, 27, 18, tzinfo=UTC), False),
    ],
)
def test_it_works_chicago_office_hours(when, open_):
    assert waiting.working(when) is open_


def test_a_maintainer_with_a_private_membership_is_looked_up_once():
    asked = []

    def read(path):
        asked.append(path)
        return {"permission": "write"}

    check = waiting.Maintainers(read)
    row = {"user": person("alex"), "author_association": "CONTRIBUTOR"}
    assert check(row) and check(row)
    assert len(asked) == 1


def event(repo: str, day: int, body: str = "hi") -> dict:
    return {
        "type": "IssueCommentEvent",
        "repo": {"name": repo},
        "created_at": f"2026-12-{day:02}T10:00:00Z",
        "payload": {"comment": {"body": body}},
    }


def test_facts_describe_what_they_do_on_other_projects():
    events = [event("a/one", 1), event("b/two", 1), event("ada/own", 1)]

    def read(path):
        if path.startswith("search"):
            return {"total_count": 4 if "merged" in path else 9}
        if "events" in path:
            return [*events, event(waiting.REPOSITORY, 2)]
        return {"created_at": at(9), "followers": 3, "public_repos": 2}

    known = waiting.facts("ada", read, lambda login: {"standing": "vouched"})
    assert known["standing"] == "vouched"
    assert known["most_projects_in_one_day"] == 2
    assert known["prs_opened_in_other_projects"] == 9
    assert known["prs_merged_in_other_projects"] == 4
    assert [c["repo"] for c in known["recent_comments_elsewhere"]] == [
        "a/one",
        "b/two",
        "ada/own",
    ]


def test_facts_survive_a_profile_github_wont_show():
    def read(path):
        raise HTTPError(path, 403, "Forbidden", {}, None)

    known = waiting.facts("ada", read, None)
    assert known["standing"] == "unknown"
    assert known["unavailable"] == "HTTPError"


def answer(number: int, **changes) -> dict:
    return {
        "number": number,
        "waiting": True,
        "login": "ada",
        "who": "person",
        "on": None,
        "asks": "Should reads <count> once?",
        "tell": "Runs this at work.",
        **changes,
    }


def context(*numbers: int, **changes) -> dict:
    return {
        "preview": False,
        "asked": [
            {
                "number": n,
                "people": ["ada"],
                "last": n * 10,
                "unanswered_since": at(500),
                "last_wrote": {"ada": at(5)},
            }
            for n in numbers
        ],
        "people": [{"login": "ada"}],
        "again": [],
        "judged": {},
        **changes,
    }


def settle(answers: list[dict], given: dict) -> dict:
    return waiting.settle(
        WaitingPeople.model_validate({"answers": answers}), given, NOW
    )


def test_only_someone_from_the_conversation_can_be_waiting():
    records = settle([answer(1), answer(2, login="eve")], context(1, 2))
    assert records["1"]["waiting"] and not records["2"]["waiting"]
    assert records["1"]["last"] == 10


def test_each_person_has_waited_since_they_last_wrote():
    rows = [said(1, 30), said(1, 20, "bob"), said(1, 2)]
    entry = waiting.describe(item(1, hours=500), rows, rows, maintainer)
    assert entry["last_wrote"] == {"ada": at(2), "bob": at(20)}


def test_a_conversation_the_agent_skipped_is_asked_about_again():
    assert set(settle([answer(1)], context(1, 2))) == {"1"}


def test_the_line_names_who_on_whom_and_what():
    record = {**settle([answer(1, on="jlowin")], context(1))["1"], "number": 1}
    text = waiting.line(record, NOW)
    assert "ada> is waiting on jlowin in " in text
    assert "(5 hours)" in text
    assert "Should reads &lt;count&gt; once?" in text


@pytest.fixture
def posted(monkeypatch):
    """What deliver posts and records."""
    out = {"sent": [], "saved": []}

    class Client:
        def __enter__(self):
            return self

        def __exit__(self, *_):
            return None

        def create_artifact(self, artifact):
            out["saved"].append(artifact.data["judged"])

    monkeypatch.setattr(waiting, "send", out["sent"].append)
    monkeypatch.setattr(
        "prefect.client.orchestration.get_client", lambda sync_client: Client()
    )
    return out


def test_deliver_posts_people_only_and_records_everyone(posted):
    answers = [answer(1), answer(2, who="machine"), answer(3, waiting=False)]
    result = waiting.deliver({"answers": answers}, context(1, 2, 3))
    assert result["done"]["named"] == [1]
    assert len(posted["sent"]) == 1 and "#1>" in posted["sent"][0]
    [saved] = posted["saved"]
    assert set(saved) == {"1", "2", "3"}
    assert "told" in saved["1"] and "told" not in saved["2"]


def test_deliver_posts_nothing_when_nobody_real_is_waiting(posted):
    waiting.deliver({"answers": [answer(1, who="unsure")]}, context(1))
    assert posted["sent"] == [] and len(posted["saved"]) == 1


def test_a_preview_posts_and_records_nothing(posted):
    result = waiting.deliver({"answers": [answer(1)]}, context(1, preview=True))
    assert len(result["done"]["would_post"]) == 1
    assert posted == {"sent": [], "saved": []}


def test_someone_still_waiting_is_named_once_more(posted):
    told = (datetime.now(UTC) - timedelta(days=4)).isoformat()
    record = {**settle([answer(1)], context(1))["1"], "told": [told]}
    judged = {"1": record}
    again = waiting.reminders(judged, {"1"}, datetime.now(UTC))
    waiting.deliver({"answers": []}, context(judged=judged, again=again))
    assert "is still waiting on you" in posted["sent"][0]
    [saved] = posted["saved"]
    assert len(saved["1"]["told"]) == 2
    assert waiting.reminders(saved, {"1"}, datetime.now(UTC)) == []
    # Once answered, they are no longer in `still`.
    assert waiting.reminders(judged, set(), datetime.now(UTC)) == []

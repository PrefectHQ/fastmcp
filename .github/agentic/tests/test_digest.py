from datetime import UTC, datetime

import pytest
from pydantic import ValidationError

import flows.digest as digest
from flows.plans import OUTPUTS, Digest


@pytest.mark.parametrize(
    ("decision", "posted"),
    [
        ({"post": True, "text": "Review #1", "why": "it waits"}, ["Review #1"]),
        ({"post": True, "text": "  ", "why": "nothing to say"}, []),
        ({"post": False, "text": "", "why": "quiet day"}, []),
    ],
)
def test_deliver_posts_only_what_the_agent_wrote(monkeypatch, decision, posted):
    sent = []
    monkeypatch.setattr(digest, "post", lambda text, asks: sent.append(text))
    delivery = digest.deliver(decision)["delivery"]
    assert sent == posted
    assert delivery == {"posted": bool(posted), "mistakes": [], "why": decision["why"]}


def test_check_post_that_only_repeats_recent_posts_is_dropped(monkeypatch):
    sent = []
    monkeypatch.setattr(digest, "post", lambda text, asks: sent.append(text))
    recent = [
        {"text": "Assign <https://github.com/PrefectHQ/fastmcp/issues/7248|#7248>"}
    ]
    repeat = {"post": True, "text": "Still waiting: #7248", "why": "blocked"}
    fresh = {"post": True, "text": "Security report #7600, and #7248", "why": "new"}

    check = {"context": {"mode": "check", "recent": recent}}
    assert digest.deliver(repeat, check)["delivery"]["posted"] is False
    assert digest.deliver(fresh, check)["delivery"]["posted"] is True
    # The morning digest is the one place repeats are allowed.
    morning = {"context": {"mode": "morning", "recent": recent}}
    assert digest.deliver(repeat, morning)["delivery"]["posted"] is True
    assert sent == [fresh["text"], repeat["text"]]


def test_digest_posts_every_morning_and_checks_only_on_weekdays():
    from pathlib import Path

    from flows.plans import build_code_plans

    workflows = Path(__file__).parents[1] / "workflows"
    schedules = build_code_plans(workflows)["digest"]["schedules"]
    assert {
        (entry["schedule"]["cron"], entry["schedule"]["timezone"])
        for entry in schedules
    } == {
        ("0 8 * * *", "America/Chicago"),
        ("30 11,14 * * 1-5", "America/Chicago"),
    }


def _ask(
    number,
    verdict="MERGE",
    ask="Ship it?",
    **extra,
):
    return {
        "number": number,
        "kind": "issue",
        "title": f"Item {number}",
        "verdict": verdict,
        "case": ask and {**CASE, "ask": ask, "noticeable": False},
        "why": "it is sound",
        **extra,
    }


CASE = {
    "ask": "Stop calls from failing?",
    "today": "Calls fail.",
    "after": "They work, but an unset name is refused.",
    "because": "Someone hit it.",
    "noticeable": True,
}


def test_every_open_question_is_listed_with_its_link():
    asks = [
        _ask(2, "MERGE", None, kind="pr", title="Fix <Tool>"),
        _ask(5, "MERGE", None, kind="pr", case=CASE),
    ]
    root = "https://github.com/PrefectHQ/fastmcp"
    assert digest.ask_messages(asks) == [
        "*Waiting on your yes or no: 2*\n"
        f"• <{root}/pull/2|#2> *Merge?* Fix &lt;Tool&gt;\n"
        f"• <{root}/pull/5|#5> *Merge?* Stop calls from failing? I'd say yes. They work, but an unset name is refused."
    ]
    assert digest.ask_messages([]) == []


def test_a_long_list_is_split_between_questions_and_loses_none():
    messages = digest.ask_messages([_ask(n, ask="x" * 600) for n in range(1, 31)])
    assert len(messages) > 1
    assert all(len(message) < 4000 for message in messages)
    assert messages[0].startswith(
        f"*Waiting on your yes or no: 30* (1 of {len(messages)})\n"
    )
    listed = [n for m in messages for n in digest.numbers_in(m)]
    assert sorted(listed) == list(range(1, 31))


def test_the_questions_go_out_on_a_day_the_agent_says_nothing(monkeypatch):
    sent = []
    monkeypatch.setattr(digest, "post", lambda text, asks: sent.append((text, asks)))
    quiet = {"post": False, "text": "", "why": "quiet day"}
    context = {"context": {"mode": "morning", "asks": [_ask(1)]}}
    assert digest.deliver(quiet, context)["delivery"]["posted"] is True
    assert sent == [("", [_ask(1)])]


def test_messages_are_sent_one_after_another(monkeypatch):
    done = []

    class Client:
        def __enter__(self):
            return self

        def __exit__(self, *exc):
            return None

        def create_artifact(self, artifact):
            done.append(artifact.data["asks"])

    monkeypatch.setattr(digest, "get_client", lambda **kwargs: Client())
    monkeypatch.setattr(digest.time, "sleep", lambda seconds: done.append("wait"))
    monkeypatch.setattr(
        digest, "emit_event", lambda **event: done.append(event["payload"]["text"])
    )
    digest.post("The batch", [_ask(1)])
    assert done == ["The batch", "wait", digest.ask_messages([_ask(1)])[0], [1]]


def test_a_check_does_not_repeat_a_question_from_the_morning():
    assert digest.repeats("Look at #5", [{"text": "", "asks": [5]}])
    assert not digest.repeats("Look at #5 and #6", [{"text": "", "asks": [5]}])


def test_deliver_refuses_a_decision_outside_the_schema():
    with pytest.raises(ValidationError):
        digest.deliver({"post": True, "text": "x"})


def test_waiting_drops_pull_requests_and_the_issues_they_fix():
    queued = {"labels": [{"name": "needs:triage"}]}
    waits, fixed = {"number": 1, **queued}, {"number": 3, **queued}
    fix = {"number": 2, "pull_request": {}, "body": "Fixes #3", **queued}
    assert digest.waiting([waits, fix, fixed, {"number": 4}]) == [waits]


def test_queue_entry_carries_the_recorded_next_step(monkeypatch):
    keys = []

    def artifacts(key, limit):
        keys.append((key, limit))
        return [{"line": "Review #6309 against the repro."}]

    monkeypatch.setattr(digest, "artifacts", artifacts)
    item = {
        "number": 6303,
        "title": "Tasks break on Valkey",
        "user": {"login": "reporter"},
        "labels": [{"name": "server"}, {"name": "needs:triage"}],
        "created_at": "2026-11-20T08:00:00Z",
        "comments": 4,
    }
    entry = digest.queue_entry(item, datetime(2026, 11, 23, 9, tzinfo=UTC))
    assert entry == {
        "number": 6303,
        "title": "Tasks break on Valkey",
        "author": "reporter",
        "labels": ["needs:triage", "server"],
        "age_days": 3,
        "comments": 4,
        "next_step": "Review #6309 against the repro.",
    }
    assert keys == [("fastmcp-triage-next-6303", 1)]


def test_queue_entry_without_a_recorded_step(monkeypatch):
    monkeypatch.setattr(digest, "artifacts", lambda key, limit: [])
    item = {"number": 7, "created_at": "2026-11-23T00:00:00Z", "user": None}
    entry = digest.queue_entry(item, datetime(2026, 11, 23, 9, tzinfo=UTC))
    assert entry["next_step"] is None
    assert entry["author"] is None
    assert entry["labels"] == []


def test_digest_output_is_bounded():
    assert OUTPUTS["digest"] is Digest
    with pytest.raises(ValidationError):
        Digest.model_validate({"post": True, "text": "x" * 3001, "why": "too long"})
    with pytest.raises(ValidationError):
        Digest.model_validate({"post": False, "text": "", "why": ""})


NOW = datetime(2026, 11, 26, 18, tzinfo=UTC)

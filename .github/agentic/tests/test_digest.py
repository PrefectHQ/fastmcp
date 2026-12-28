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
    verdict="DECIDE",
    question="Ship it? Recommend yes: users hit this.",
    **extra,
):
    return {
        "number": number,
        "kind": "issue",
        "title": f"Item {number}",
        "verdict": verdict,
        "question": question,
        "why": "it is sound",
        **extra,
    }


def test_every_open_question_is_listed_with_its_link():
    asks = [
        _ask(1),
        _ask(2, "MERGE", None, kind="pr", title="Fix <Tool>"),
        _ask(3, "CLOSE", None),
        _ask(4, question="Which name? Recommend `x`."),
    ]
    root = "https://github.com/PrefectHQ/fastmcp"
    assert digest.ask_messages(asks) == [
        "*Waiting on your yes or no: 4*\n"
        f"• <{root}/pull/2|#2> *Merge?* Fix &lt;Tool&gt;\n"
        f"• <{root}/issues/3|#3> *Close?* Item 3: it is sound\n"
        f"• <{root}/issues/1|#1> *Decide:* Ship it? Recommend yes\n"
        f"• <{root}/issues/4|#4> *Decide:* Which name? Recommend `x`."
    ]
    assert digest.ask_messages([]) == []


def test_a_long_list_is_split_between_questions_and_loses_none():
    messages = digest.ask_messages([_ask(n, question="x" * 600) for n in range(1, 31)])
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


def test_the_batch_opens_the_morning_post_word_for_word(monkeypatch):
    sent = []
    monkeypatch.setattr(digest, "post", lambda text, asks: sent.append(text))
    context = {
        "context": {"mode": "morning", "batch": {"text": "*Fix batch: 2 ready*"}}
    }
    says = {"post": True, "text": "Review #1", "why": "it waits"}
    digest.deliver(says, context)
    # A quiet day for the agent doesn't hold the batch back.
    quiet = {"post": False, "text": "", "why": "quiet day"}
    assert digest.deliver(quiet, context)["delivery"]["posted"] is True
    assert sent == ["*Fix batch: 2 ready*\n\nReview #1", "*Fix batch: 2 ready*"]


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


def _pull(number, sender, body, closed_at="2026-11-25T20:00:00Z", **extra):
    return {
        "number": number,
        "title": f"PR {number}",
        "body": body,
        "user": {"login": sender, "type": "User"},
        "author_association": "CONTRIBUTOR",
        "labels": [{"name": "missing-issue-link"}],
        "merged_at": None,
        "closed_at": closed_at,
        "updated_at": closed_at,
        **extra,
    }


def _issue(number, **extra):
    return {
        "number": number,
        "title": f"Issue {number}",
        "state": "open",
        "assignees": [],
        "user": {"login": "reporter"},
        **extra,
    }


def _reader(pulls, issues, comments=None, writers=()):
    comments = comments or {}

    def read(path):
        if path.startswith("repos/PrefectHQ/fastmcp/pulls?state=closed"):
            return pulls if path.endswith("page=1") else []
        if path.endswith("/permission"):
            login = path.split("/")[-2]
            return {"permission": "write" if login in writers else "read"}
        if "/comments" in path:
            return comments.get(int(path.split("/")[-2]), [])
        return issues.get(int(path.rsplit("/", 1)[1]))

    return read


@pytest.fixture
def steps(monkeypatch):
    lines: dict[int, str] = {}

    def artifacts(key, limit):
        number = int(key.rsplit("-", 1)[1])
        return [{"line": lines[number]}] if number in lines else []

    monkeypatch.setattr(digest, "artifacts", artifacts)
    return lines


def test_gate_closed_contribution_to_an_unassigned_issue_waits_on_a_maintainer(steps):
    steps[6820] = "reproduced: Prepare a focused fix"
    read = _reader([_pull(6821, "Pipe5linger", "Fixes #6820")], {6820: _issue(6820)})
    assert digest.gate_closed(read, None, NOW) == [
        {
            "sender": "Pipe5linger",
            "standing": "unknown",
            "count": 1,
            "prs": [
                {
                    "pr": 6821,
                    "title": "PR 6821",
                    "closed_at": "2026-11-25T20:00:00Z",
                    "issue": 6820,
                    "issue_title": "Issue 6820",
                    "issue_author": "reporter",
                    "next_step": "reproduced: Prepare a focused fix",
                    "reproduced": True,
                }
            ],
        }
    ]


@pytest.mark.parametrize(
    "body",
    [
        "Fixes #6820",
        "Fixes PrefectHQ/fastmcp#6820",
        "closes: https://github.com/PrefectHQ/fastmcp/issues/6820",
    ],
)
def test_gate_closed_reads_every_closing_reference_form(steps, body):
    read = _reader([_pull(6821, "Pipe5linger", body)], {6820: _issue(6820)})
    assert [e["prs"][0]["issue"] for e in digest.gate_closed(read, None, NOW)] == [6820]


@pytest.mark.parametrize(
    "pull, issue",
    [
        # assigning anyone decides it: the author's PR reopens, anyone else's stays closed
        (_pull(1, "a", "Fixes #10"), _issue(10, assignees=[{"login": "x"}])),
        (_pull(1, "a", "Fixes #10"), _issue(10, state="closed")),
        (_pull(1, "a", "Related to #10"), _issue(10)),
        (_pull(1, "a", "Fixes #10", merged_at="2026-11-25T20:00:00Z"), _issue(10)),
        (_pull(1, "a", "Fixes #10", labels=[]), _issue(10)),
        (_pull(1, "a", "Fixes #10", author_association="MEMBER"), _issue(10)),
        (_pull(1, "a", "Fixes #10", closed_at="2026-10-01T00:00:00Z"), _issue(10)),
    ],
)
def test_gate_closed_leaves_out_what_is_decided_or_not_the_gates(steps, pull, issue):
    assert digest.gate_closed(_reader([pull], {10: issue}), None, NOW) == []


def test_a_maintainer_answer_after_the_close_counts_as_a_decision(steps):
    pull = _pull(1, "a", "Fixes #10")
    before = {
        "author_association": "MEMBER",
        "user": {"type": "User"},
        "created_at": "2026-11-25T19:00:00Z",
    }
    after = {**before, "created_at": "2026-11-25T21:00:00Z"}
    bot = {**after, "user": {"type": "Bot"}}
    issues = {10: _issue(10)}
    assert digest.gate_closed(_reader([pull], issues, {1: [before, bot]}), None, NOW)
    assert digest.gate_closed(_reader([pull], issues, {1: [after]}), None, NOW) == []
    # a maintainer with private org membership comments as a plain contributor
    private = {
        **after,
        "author_association": "CONTRIBUTOR",
        "user": {"type": "User", "login": "m"},
    }
    stranger = {**private, "user": {"type": "User", "login": "s"}}
    answered = _reader([pull], issues, {1: [private]}, writers={"m"})
    assert digest.gate_closed(answered, None, NOW) == []
    assert digest.gate_closed(
        _reader([pull], issues, {1: [stranger]}, writers={"m"}), None, NOW
    )


def test_gate_closed_ranks_reproduced_then_vouched_then_recent_and_drops_ignored(steps):
    steps[11] = "reproduced: fix it"
    pulls = [
        _pull(1, "recent", "Fixes #10", closed_at="2026-11-25T23:00:00Z"),
        _pull(2, "older", "Fixes #12", closed_at="2026-11-24T00:00:00Z"),
        _pull(3, "vouched", "Fixes #10", closed_at="2026-11-20T00:00:00Z"),
        _pull(4, "denounced", "Fixes #10", closed_at="2026-11-25T23:30:00Z"),
        _pull(5, "repro", "Fixes #11", closed_at="2026-11-19T00:00:00Z"),
        _pull(6, "older", "Fixes #11", closed_at="2026-11-23T00:00:00Z"),
        _pull(7, "watched", "Fixes #10", closed_at="2026-11-25T23:40:00Z"),
    ]
    issues = {n: _issue(n) for n in (10, 11, 12)}
    known = {"vouched": "vouched", "denounced": "denounced", "watched": "skeptical"}

    def standing(login):
        return {"standing": known.get(login, "unknown")}

    entries = digest.gate_closed(_reader(pulls, issues), standing, NOW)
    assert [entry["sender"] for entry in entries] == [
        "older",  # has a reproduced issue, more recent than "repro"
        "repro",
        "vouched",
        "recent",
        "watched",  # skeptical: after everyone else
    ]  # denounced: ignored, left out
    assert [pr["pr"] for pr in entries[0]["prs"]] == [6, 2]

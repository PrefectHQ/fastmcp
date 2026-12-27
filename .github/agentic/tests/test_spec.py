from copy import deepcopy

import pytest
from fastmcp import FastMCP
from fastmcp.exceptions import ToolError

from flows import digest, spec

URL = "https://voting.modelcontextprotocol.io/p"


def sep(number: int, title: str, status: str) -> dict:
    return {
        "sep": f"SEP-{number}",
        "title": title,
        "status": status,
        "author": "someone",
        "priority": None,
        "url": f"{URL}/seps/{number}",
    }


def tracker(seps: list[dict], shipped: list[dict], votes: list[dict]) -> FastMCP:
    """A stand-in for the tracker, with the shape its real answers have."""
    server = FastMCP("tracker")

    @server.tool
    def get_release(version: str) -> dict:
        assert version == "current"
        return {
            "version": "2027-03-30",
            "phase": "CM review",
            "url": f"{URL}/releases/2027-03-30",
            "milestones": [{"name": "Soft freeze", "date": "2027-01-15"}],
            "seps": [s for s in seps if s["status"] == "accepted"],
        }

    @server.tool
    def list_seps() -> dict:
        return {"seps": seps}

    @server.tool
    def list_decisions(state: str) -> dict:
        assert state == "open"
        return {"decisions": votes}

    @server.tool
    def get_sep(number: int) -> dict:
        for found in shipped:
            if found["sep"] == f"SEP-{number}":
                return found
        raise ToolError("SEP not found.")

    return server


@pytest.fixture
def kept(monkeypatch) -> list[dict]:
    snapshots: list[dict] = []
    monkeypatch.setattr(digest, "artifacts", lambda key, limit: snapshots[-1:])
    return snapshots


def test_the_first_snapshot_says_nothing(kept):
    found = spec.read(tracker([sep(1, "One", "proposed")], [], []))
    assert found["text"] == ""
    assert found["snapshot"]["seps"]["SEP-1"]["status"] == "proposed"


def test_an_unchanged_tracker_says_nothing(kept):
    server = tracker([sep(1, "One", "accepted")], [], [])
    kept.append(spec.read(server)["snapshot"])
    assert spec.read(server)["text"] == ""


def test_what_moved_is_said_once_each(kept):
    before = [sep(1, "One", "in_review"), sep(2, "Two", "final"), sep(3, "Gone", "x")]
    kept.append(spec.read(tracker(before, [], []))["snapshot"])
    vote = {
        "id": "abc",
        "title": "SEP-4",
        "ends_at": "2027-01-13T03:00:00.000Z",
        "url": f"{URL}/abc",
    }
    after = [sep(1, "One", "accepted"), sep(4, "<!channel> hi", "proposed")]
    server = tracker(after, [sep(2, "Two", "withdrawn")], [vote])
    assert spec.read(server)["text"].splitlines() == [
        "*Upcoming MCP spec changes*",
        f"• <{URL}/seps/1|SEP-1> (One) is now planned for "
        f"<{URL}/releases/2027-03-30|2027-03-30>.",
        f"• <{URL}/seps/1|SEP-1> (One) is now accepted.",
        f"• <{URL}/seps/2|SEP-2> (Two) is now withdrawn.",
        f"• Vote open until Jan 13: <{URL}/abc|SEP-4>.",
        f"• Newly proposed: <{URL}/seps/4|SEP-4> (&lt;!channel&gt; hi).",
    ]


def test_release_dates_phase_and_version_changes(kept):
    old = spec.read(tracker([], [], []))["snapshot"]
    new = deepcopy(old)
    new["release"]["phase"] = "Soft freeze"
    new["release"]["dates"]["Soft freeze"] = "2027-01-22"
    release = f"<{URL}/releases/2027-03-30|2027-03-30>"
    assert spec.changes(old, new) == [
        f"{release} moved to Soft freeze.",
        f"{release}: Soft freeze moved from Jan 15 to Jan 22.",
    ]
    new["release"]["version"] = "2027-09-30"
    assert spec.changes(old, new) == [
        "The next spec release is now "
        f"<{URL}/releases/2027-03-30|2027-09-30>. It was 2027-03-30."
    ]


def test_a_broken_tracker_is_reported_and_keeps_the_last_snapshot(kept):
    found = spec.read(FastMCP("empty"))
    assert found["text"].startswith("Couldn't read the MCP spec tracker today")
    assert found["snapshot"] is None
    spec.keep(found)  # writes nothing, so it needs no API


def test_the_digest_posts_spec_news_last_then_keeps_the_snapshot(monkeypatch):
    done = []
    monkeypatch.setattr(digest, "post", lambda text: done.append(text))
    monkeypatch.setattr(spec, "keep", lambda found: done.append(found["snapshot"]))
    context = {
        "context": {"mode": "morning", "spec": {"text": "news", "snapshot": {"a": 1}}}
    }
    says = {"post": True, "text": "Review #1", "why": "it waits"}
    digest.deliver(says, context)
    assert done == ["Review #1\n\nnews", {"a": 1}]

import asyncio
import json

import pytest
from fastmcp import Client
from fastmcp.exceptions import ToolError

import triage_app

HOLDS = {"holds": "yes", "say": "Ran it."}
DECISION = {
    "number": 12,
    "library": "python",
    "place": "openapi",
    "ask": "Send headers as JSON?",
    "start": {"who": "An app", "text": "sends a header"},
    "today": [
        {"who": "FastMCP", "text": "sends a,b"},
        {"who": "The API", "text": "can't read it", "end": "breaks"},
    ],
    "after": [
        {"who": "FastMCP", "text": "sends JSON"},
        {"who": "The API", "text": "reads it", "end": "works"},
    ],
    "checks": {
        "real": HOLDS,
        "works": HOLDS,
        "safe": HOLDS,
        "wanted": {"holds": "part", "say": "One report."},
        "size": HOLDS,
    },
    "pick": "merge",
    "because": "It's broken today.",
}


@pytest.fixture
def server(tmp_path, monkeypatch):
    path = tmp_path / "decisions.json"
    done = {**DECISION, "number": 11, "ask": "Fix a typo?", "answered": "merge"}
    path.write_text(json.dumps({"title": "Two", "decisions": [done, DECISION]}))
    monkeypatch.setenv("TRIAGE_APP_DECISIONS", str(path))
    return triage_app.mcp


def call(server, name, **arguments):
    async def go():
        async with Client(server) as client:
            return await client.call_tool(name, arguments)

    return asyncio.run(go())


def test_explain_takes_the_first_unanswered_one_and_says_its_doubt(server):
    text = call(server, "explain").data
    assert DECISION["ask"] in text and "Web APIs" in text
    assert "4 of 5 checks hold up" in text and "Doubt: One report." in text
    assert "I'd merge it" in text
    assert "12" not in text


def test_waiting_leaves_out_what_was_answered(server):
    text = call(server, "waiting").data
    assert text.startswith("1 waiting") and "typo" not in text


def test_picture_opens_on_the_decision_asked_for(server):
    assert call(server, "show_decision").structured_content["focus"] == 12
    shown = call(server, "show_decision", number=11).structured_content
    assert shown["focus"] == 11
    assert {p["id"] for p in shown["places"]} == set(triage_app.PLACES)


def test_unknown_number_is_refused(server):
    with pytest.raises(ToolError, match="isn't one of these"):
        call(server, "explain", number=99)


def test_nothing_here_can_write(server):
    async def go():
        async with Client(server) as client:
            return await client.list_tools()

    tools = asyncio.run(go())
    assert tools and all(t.annotations.read_only_hint for t in tools)

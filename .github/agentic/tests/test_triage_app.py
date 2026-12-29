import asyncio
import json

import pytest
from fastmcp import Client
from fastmcp.exceptions import ToolError

import triage_app

CHANGE = {
    "number": 12,
    "place": "openapi",
    "library": "python",
    "state": "unfinished",
    "title": "Headers go out as JSON",
    "today": "They went out as plain text.",
    "after": "They go out as JSON.",
    "before_example": "a,b",
    "after_example": '{"a": "b"}',
    "who": "People wrapping a web API.",
    "risk": "An API that wanted plain text stops working.",
    "next": "Write a release note.",
    "checked": "Captured the header.",
}


@pytest.fixture
def server(tmp_path, monkeypatch):
    path = tmp_path / "changes.json"
    fine = {**CHANGE, "number": 13, "state": "fine", "title": "A typo", "next": ""}
    path.write_text(json.dumps({"title": "Two fixes", "changes": [CHANGE, fine]}))
    monkeypatch.setenv("TRIAGE_APP_CHANGES", str(path))
    return triage_app.mcp


def call(server, name, **arguments):
    async def go():
        async with Client(server) as client:
            return await client.call_tool(name, arguments)

    return asyncio.run(go())


def test_explain_says_everything_that_matters_without_the_number(server):
    text = call(server, "explain", number=12).data
    for field in ("title", "today", "after", "who", "risk", "next"):
        assert CHANGE[field] in text
    assert "Web APIs" in text and "12" not in text
    assert CHANGE["checked"] not in text


def test_overview_puts_unfinished_work_first(server):
    text = call(server, "overview").data
    assert text.index(CHANGE["title"]) < text.index("A typo")


def test_map_opens_on_the_change_asked_for(server):
    shown = call(server, "show_map", number=13).structured_content
    assert shown["focus"] == 13
    assert [c["number"] for c in shown["changes"]] == [12, 13]


def test_the_view_has_a_room_for_every_part_of_the_library():
    view = triage_app.map_view()
    for place in triage_app.PLACES:
        assert f'"{place}"' in view


def test_unknown_change_is_refused(server):
    with pytest.raises(ToolError, match="99"):
        call(server, "explain", number=99)


def test_nothing_here_writes(server):
    async def tools():
        async with Client(server) as c:
            return await c.list_tools()

    assert all(t.annotations.read_only_hint for t in asyncio.run(tools()))

"""The comment a triage preview leaves on the pull request it tried."""

import runpy
from pathlib import Path

SCRIPT = Path(__file__).parents[1] / "scripts" / "triage_preview.py"
comment = runpy.run_path(str(SCRIPT))["comment"]

ITEM = {
    "number": 7,
    "verdict": "CLOSE",
    "close_reason": "nobody_hit",
    "confidence": "high",
    "upheld": True,
    "act": "close",
    "held": None,
    "why": "The account posts filler.",
    "challenge": "Looks automated.",
    "needed_by": "someone",
    "machines": ["bot-account"],
    "public_note": "Thanks @dev. ```We wait``` until someone hits #9.",
}


def test_it_says_what_would_happen_and_keeps_private_notes_private():
    decide = {
        **ITEM,
        "number": 8,
        "verdict": "DECIDE",
        "close_reason": None,
        "act": None,
        "upheld": False,
        "public_note": "",
        "case": {
            "ask": "Keep the title?",
            "today": "It's lost.",
            "after": "It fixes a security hole.",
            "pick": "yes",
            "because": "it's safe.",
            "attacked": "Private argument.",
        },
    }
    text = comment({"run": "run-1", "items": [ITEM, decide]}, "a" * 40)
    head, block, tail = text.split("```")
    assert "run-1" in head and tail == "\n"
    assert block.splitlines()[1:] == [
        "7: CLOSE nobody_hit, high confidence; the second agent agreed; would close",
        "  note: Thanks @dev. '''We wait''' until someone hits #9.",
        "8: DECIDE, high confidence; the second agent refused it; would change nothing",
        "  ask: Keep the title?",
        "  today: It's lost.",
        "  after: (kept private)",
        "  pick: yes, because it's safe.",
    ]


def test_items_that_are_not_open_are_said_so():
    text = comment({"run": "run-1", "items": []}, "a" * 40)
    assert "None of those items is open." in text

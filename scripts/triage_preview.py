"""Say on a pull request what its version of the backlog pass would decide.

    python scripts/triage_preview.py preview.json COMMIT > comment.md

Reads what `agentic_stack.sh preview` wrote. The comment is public, so it carries only
the fields the agents are told are public. The rest is on the run in Prefect Cloud.
"""

import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).parent))

from triage_floor_queue import KEPT_PRIVATE  # noqa: E402


def said(item: dict) -> list[str]:
    case = item.get("case") or {}
    # The pull request decides what a verdict holds, so read only what is there.
    stakes = item.get("stakes") or {}
    fields = [(name, stakes.get(name)) for name in ("affected", "loses", "matters")]
    fields += [(name, case.get(name)) for name in ("ask", "today", "after", "because")]
    fields += [("change", item.get("change")), ("note", item.get("public_note"))]
    return [
        f"  {name}: {'(kept private)' if KEPT_PRIVATE.search(text) else text}"
        for name, text in fields
        if text
    ]


def comment(preview: dict, commit: str) -> str:
    lines = []
    for item in preview["items"]:
        verdict = " ".join(filter(None, [item["verdict"], item.get("close_reason")]))
        second = "agreed" if item["upheld"] else "refused it"
        does = f"would {item['act']}" if item["act"] else "would change nothing"
        lines.append(
            f"{item['number']}: {verdict}, {item['confidence']} confidence; "
            f"the second agent {second}; {does}"
        )
        lines += said(item)
    # In a code block, nothing here notifies anyone or links to the items.
    text = "\n".join(lines).replace("```", "'''") or "None of those items is open."
    return (
        f"What the backlog pass at {commit[:9]} would decide. Nothing was posted to "
        f"these items. The reasons are on run `{preview['run']}`.\n\n"
        f"```text\n{text}\n```\n"
    )


if __name__ == "__main__":
    print(comment(json.loads(Path(sys.argv[1]).read_text()), sys.argv[2]))

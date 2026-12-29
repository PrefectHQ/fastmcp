"""Print how triage is doing, then what it left open: who acts next, and what it needs.

Reads the triage floor's public record, which is refreshed every half hour. It needs
no credentials and no installed packages.

    python .agents/skills/triage/scripts/open_work.py                # waits on a maintainer
    python .agents/skills/triage/scripts/open_work.py --state        # how it's doing, only
    python .agents/skills/triage/scripts/open_work.py --owner triage   # triage's own, fixes to write included
    python .agents/skills/triage/scripts/open_work.py --owner all
    python .agents/skills/triage/scripts/open_work.py --group decision --group merge
"""

import argparse
import json
import urllib.request
from datetime import datetime

RECORD = (
    "https://pds.prefect.io/xrpc/com.atproto.repo.getRecord"
    "?repo=did:plc:p4mkz4tnb5fd5oulmwug2e4n"
    "&collection=io.prefect.triage.floor.queue&rkey=prefecthq.fastmcp"
)


def state(record: dict) -> list[str]:
    """Triage in a few lines: what is open against the goals, then each section."""
    now = datetime.fromisoformat(record["updatedAt"])
    counts = record["pressure"]
    out = [
        f"As of {record['updatedAt'][:16]}Z: {counts['prs']['open']} pull requests open "
        f"(goal {counts['prs']['goal']}), {counts['issues']['open']} issues "
        f"(goal {counts['issues']['goal']})."
    ]
    for section in record["sections"]:
        said = []
        if "open" in section:
            said.append(f"{section['open']} open")
            if section.get("late"):
                said.append(f"{section['late']} late (over {section['limitHours']}h)")
            if section.get("oldest"):
                waited = now - datetime.fromisoformat(section["oldest"])
                said.append(f"oldest {waited.days}d")
            said.append(f"{section['cameToday']} in, {section['leftToday']} out today")
        said += [f"{job} has a problem" for job in section["problems"]]
        out.append(f"- {section['name']}: {', '.join(said) or 'no problem found'}")
    if receipts := record.get("receipts"):
        out.append(
            f"- followed its own rules on {receipts['passing']} of {receipts['items']}"
        )
        out += [
            f"  - {len(c['failing'])} fail: {c['label']}"
            for c in receipts["checks"]
            if c["failing"]
        ]
    if record["unplaced"]:
        out.append(f"- not shown here: {record['unplaced']}")
    return out


def lines(record: dict, owner: str, wanted: list[str]) -> list[str]:
    out = state(record)
    for group in record["groups"]:
        if wanted and group["id"] not in wanted:
            continue
        if not wanted and owner not in ("all", group["owner"]):
            continue
        out += ["", f"## {group['id']}: {group['label']} ({len(group['items'])})"]
        out.append(f"Next, by the {group['owner']}: {group['action']}")
        for item in group["items"]:
            # GitHub forwards an issue link to the pull request with that number.
            link = f"https://github.com/{record['repo']}/issues/{item['n']}"
            out.append(f"- {link} since {item['since'][:10]}")
            if item.get("needs"):
                out.append(f"  {item['needs']}")
    return out


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--owner",
        default="maintainer",
        choices=["maintainer", "contributor", "triage", "follows", "all"],
    )
    parser.add_argument("--state", action="store_true", help="print only the state")
    parser.add_argument("--group", action="append", default=[])
    args = parser.parse_args()
    with urllib.request.urlopen(RECORD, timeout=30) as response:
        record = json.load(response)["value"]
    out = state(record) if args.state else lines(record, args.owner, args.group)
    print("\n".join(out))


if __name__ == "__main__":
    main()

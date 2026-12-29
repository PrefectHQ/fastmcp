"""Print what triage left open: who acts next on each item, and what it needs.

Reads the triage floor's public record, which is refreshed every half hour. It needs
no credentials and no installed packages.

    python .agents/skills/triage/scripts/open_work.py                # waits on a maintainer
    python .agents/skills/triage/scripts/open_work.py --owner all
    python .agents/skills/triage/scripts/open_work.py --group decision --group merge
"""

import argparse
import json
import urllib.request

RECORD = (
    "https://pds.prefect.io/xrpc/com.atproto.repo.getRecord"
    "?repo=did:plc:p4mkz4tnb5fd5oulmwug2e4n"
    "&collection=io.prefect.triage.floor.queue&rkey=prefecthq.fastmcp"
)


def lines(record: dict, owner: str, wanted: list[str]) -> list[str]:
    out = [f"{record['open']} open, as of {record['updatedAt']}"]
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
    parser.add_argument("--group", action="append", default=[])
    args = parser.parse_args()
    with urllib.request.urlopen(RECORD, timeout=30) as response:
        record = json.load(response)["value"]
    print("\n".join(lines(record, args.owner, args.group)))


if __name__ == "__main__":
    main()

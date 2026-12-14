"""Copy the latest fastmcp-stats flow results from Prefect Cloud into stats.json.

The daily `fastmcp-stats` flow in the fastmcp-oss workspace
(.github/agentic/flows/fastmcp_stats.py) collects downloads from PyPI and npm
and the repository's GitHub counts, and keeps them as artifacts. This reads the
latest of them and writes the file the status page's lifetime chart reads:

    PREFECT_API_KEY=... python scripts/fastmcp_stats_export.py --output stats.json
"""

import argparse
import json
import os
import urllib.request
from datetime import UTC, date, datetime, timedelta
from pathlib import Path

SCHEMA = "fastmcp-stats/1"
# prefect-technologies/fastmcp-oss
WORKSPACE = (
    "https://api.prefect.cloud/api/accounts/12242a57-9f05-4bf5-8853-9bff595d4bab"
    "/workspaces/b2ae5e38-e3b3-420c-a774-60b1b582b581"
)
KEYS = ("fastmcp-downloads-daily", "fastmcp-github")
PYTHON, TYPESCRIPT = "fastmcp", "@prefecthq/fastmcp-ts"
# A flow that stopped running should fail the page refresh, not freeze it quietly.
MAX_AGE = timedelta(days=3)


def latest_artifacts(api_key: str) -> dict[str, list[dict]]:
    request = urllib.request.Request(
        f"{WORKSPACE}/artifacts/latest/filter",
        data=json.dumps({"artifacts": {"key": {"any_": list(KEYS)}}}).encode(),
        headers={
            "Authorization": f"Bearer {api_key}",
            "Content-Type": "application/json",
            "User-Agent": "fastmcp-status",
        },
    )
    with urllib.request.urlopen(request, timeout=60) as response:
        artifacts = json.load(response)
    found = {
        a["key"]: json.loads(a["data"]) if isinstance(a["data"], str) else a["data"]
        for a in artifacts
    }
    if missing := set(KEYS) - set(found):
        raise SystemExit(f"Missing artifacts: {', '.join(sorted(missing))}")
    return found


def build(artifacts: dict[str, list[dict]], today: date) -> dict:
    rows = artifacts["fastmcp-downloads-daily"]
    github = artifacts["fastmcp-github"][-1]
    through = date.fromisoformat(rows[-1]["day"])
    if today - through > MAX_AGE:
        raise SystemExit(f"Stats stop at {through}; is the fastmcp-stats flow running?")
    return {
        "schema": SCHEMA,
        "as_of": datetime.now(UTC).isoformat(timespec="seconds"),
        "through": through.isoformat(),
        "daily": [
            {"day": r["day"], "python": r[PYTHON], "typescript": r[TYPESCRIPT]}
            for r in rows
        ],
        "github": {key: value for key, value in github.items() if key != "day"},
        "github_as_of": github["day"],
    }


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    report = build(
        latest_artifacts(os.environ["PREFECT_API_KEY"]), datetime.now(UTC).date()
    )
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(report, separators=(",", ":")) + "\n")
    print(f"{len(report['daily'])} days through {report['through']}")


if __name__ == "__main__":
    main()

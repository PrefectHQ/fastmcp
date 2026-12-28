"""Keep a public atproto record of every security advisory fastmcp has published.

Each published advisory on PrefectHQ/fastmcp becomes one
`io.prefect.security.advisory` record, keyed by its GHSA id. The status page
charts these records.

GitHub is read signed out, on purpose: a signed-out reader can only see
published advisories, so a draft or a private report can't reach a record. The
script never looks for a GitHub token, refuses to write anything if GitHub
returns an advisory that isn't published, and copies only the fields named in
`advisory_record`.

It reconciles, so a rerun is always safe: missing records are created, records
whose advisory was edited are updated, and nothing is ever deleted.

    python3 scripts/advisory_records.py            # print the plan, write nothing
    python3 scripts/advisory_records.py --write    # publish (needs ATPROTO_PASSWORD)
"""

import argparse
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request

from release_records import Pds, rkey_of

REPO = "PrefectHQ/fastmcp"
NSID = "io.prefect.security.advisory"
GITHUB = "https://api.github.com/"
ADVISORIES = f"{GITHUB}repos/{REPO}/security-advisories?state=published&per_page=100"
SEVERITIES = ("critical", "high", "medium", "low")
# Signed-out calls are limited per IP address, and Actions runners share theirs.
RATE_LIMIT_ATTEMPTS = 3
RATE_LIMIT_MAX_WAIT = 3700


def signed_out_request(url: str) -> urllib.request.Request:
    if not url.startswith(GITHUB):
        raise RuntimeError("refusing to read advisories from outside api.github.com")
    return urllib.request.Request(
        url,
        headers={
            "Accept": "application/vnd.github+json",
            "User-Agent": "fastmcp-advisory-records",
            "X-GitHub-Api-Version": "2022-11-28",
        },
    )


def rate_limit_wait(headers, now: float) -> float | None:
    """Seconds until a refused call can be retried, or None if it wasn't a rate limit."""
    if retry_after := headers.get("Retry-After"):
        wait = float(retry_after)
    elif headers.get("X-RateLimit-Remaining") == "0":
        wait = float(headers["X-RateLimit-Reset"]) - now
    else:
        return None
    return min(max(wait, 0) + 5, RATE_LIMIT_MAX_WAIT)


def next_page(link: str | None) -> str | None:
    match = re.search(r'<([^>]+)>;\s*rel="next"', link or "")
    return match.group(1) if match else None


def get_page(url: str) -> tuple[list[dict], str | None]:
    for attempt in range(1, RATE_LIMIT_ATTEMPTS + 1):
        try:
            with urllib.request.urlopen(signed_out_request(url), timeout=60) as resp:
                return json.load(resp), next_page(resp.headers.get("Link"))
        except urllib.error.HTTPError as exc:
            wait = (
                rate_limit_wait(exc.headers, time.time())
                if exc.code in (403, 429)
                else None
            )
            if wait is None or attempt == RATE_LIMIT_ATTEMPTS:
                raise
            print(f"rate limited; retrying in {wait:.0f}s", file=sys.stderr)
            time.sleep(wait)
    raise AssertionError("unreachable")


def published_advisories() -> list[dict]:
    out: list[dict] = []
    url: str | None = ADVISORIES
    while url:
        page, url = get_page(url)
        out += page
    if any(a.get("state") != "published" or not a.get("published_at") for a in out):
        # name nothing: this log is public
        raise RuntimeError("GitHub returned an advisory that isn't published")
    return out


def advisory_record(advisory: dict) -> dict:
    """The public facts of one advisory. Its full text stays at `url`."""
    packages = []
    for affected in advisory.get("vulnerabilities") or []:
        package = affected.get("package") or {}
        fields = {
            "ecosystem": package.get("ecosystem"),
            "name": package.get("name"),
            "vulnerableRange": affected.get("vulnerable_version_range"),
            "patchedVersions": affected.get("patched_versions"),
        }
        packages.append({k: v for k, v in fields.items() if v})
    scores = (advisory.get("cvss_severities") or {}).values()
    fields = {
        "ghsaId": advisory["ghsa_id"],
        "repo": REPO,
        "summary": advisory["summary"],
        "severity": advisory.get("severity"),
        "url": f"https://github.com/{REPO}/security/advisories/{advisory['ghsa_id']}",
        "publishedAt": advisory["published_at"],
        "updatedAt": advisory.get("updated_at"),
        "withdrawnAt": advisory.get("withdrawn_at"),
        "cveId": advisory.get("cve_id"),
        "cwes": sorted(advisory.get("cwe_ids") or []),
        "cvssVectors": sorted(s["vector_string"] for s in scores if s["vector_string"]),
        "packages": packages,
    }
    if fields["severity"] not in (None, *SEVERITIES):
        raise RuntimeError(f"unknown severity on {fields['ghsaId']}")
    return {"$type": NSID, **{k: v for k, v in fields.items() if v}}


def plan(
    advisories: list[dict], existing: dict[str, dict]
) -> tuple[list[tuple[str, dict, str | None]], list[str]]:
    """(key, record, cid it replaces) to write, and recorded advisories GitHub no longer lists."""
    wanted = {a["ghsa_id"]: advisory_record(a) for a in advisories}
    writes = [
        (key, record, existing[key]["cid"] if key in existing else None)
        for key, record in sorted(wanted.items(), key=lambda kv: kv[1]["publishedAt"])
        if key not in existing or existing[key]["value"] != record
    ]
    unlisted = sorted(
        key
        for key, record in existing.items()
        if record["value"].get("repo") == REPO and key not in wanted
    )
    return writes, unlisted


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument(
        "--write", action="store_true", help="publish (default: plan only)"
    )
    args = parser.parse_args()

    did = os.environ.get("ATPROTO_DID") or "did:plc:lw3xovv4fu42jcxe4vt7glsg"
    pds = Pds(os.environ.get("ATPROTO_PDS") or "https://pds.prefect.io", did)
    advisories = published_advisories()
    existing = {rkey_of(r["uri"]): r for r in pds.list(NSID)}
    writes, unlisted = plan(advisories, existing)

    print(f"{len(advisories)} published advisories, {len(existing)} already recorded")
    for key, _, replaces in writes:
        print(f"{'update' if replaces else 'create'} {key}")
    for key in unlisted:
        # the record is the history, so it stays; a person should look at why
        print(f"::warning::{key} is recorded but GitHub no longer lists it")
    if not args.write or not writes:
        return 0

    pds.login(
        os.environ.get("ATPROTO_HANDLE") or "prefect.io", os.environ["ATPROTO_PASSWORD"]
    )
    for key, record, replaces in writes:
        if replaces:
            pds.put(NSID, key, record, replaces)
        else:
            pds.create(NSID, record, rkey=key)
    print(f"wrote {len(writes)} records")
    return 0


if __name__ == "__main__":
    sys.exit(main())

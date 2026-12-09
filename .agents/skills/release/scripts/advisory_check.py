"""Report the repository's unpublished security advisories before a release.

Usage:
    uv run .agents/skills/release/scripts/advisory_check.py v4.2.8

Lists advisories in `triage` and `draft` state, how long each has waited, and
which drafts name a patched version that this release reaches, so they can be
published once the packages are on PyPI. Prints counts and GHSA ids only; never
paste its output anywhere public.

Unpublished advisories are visible only to repository admins and security
managers. Other tokens get an empty list rather than an error, so an empty
result from such a token proves nothing. The script exits 2 in that case; run it
again with a maintainer's credentials.
"""

from __future__ import annotations

import argparse
import datetime as dt
import json
import subprocess
import sys

from packaging.version import InvalidVersion, Version

REPO = "PrefectHQ/fastmcp"
PACKAGES = {"fastmcp", "fastmcp-slim"}


def gh(path: str) -> object:
    out = subprocess.run(
        ["gh", "api", path], check=True, capture_output=True, text=True
    ).stdout
    return json.loads(out)


def advisories(state: str) -> list[dict]:
    found: list[dict] = []
    page = 1
    while True:
        batch = gh(
            f"repos/{REPO}/security-advisories?state={state}&per_page=100&page={page}"
        )
        assert isinstance(batch, list)
        found.extend(batch)
        if len(batch) < 100:
            return found
        page += 1


def can_see_unpublished() -> bool:
    """True only when the token is known to read unpublished advisories.

    A classic token (the `gh auth login` default) lists its scopes in
    `X-OAuth-Scopes`; it sees unpublished advisories with `repo` scope and admin
    rights on the repository. GitHub App and fine-grained tokens report no
    scopes, and without the "Repository security advisories" permission they get
    an empty list, so for them an empty list can't be trusted.
    """
    raw = subprocess.run(
        ["gh", "api", "-i", f"repos/{REPO}"],
        check=True,
        capture_output=True,
        text=True,
    ).stdout
    head, _, body = (
        raw.partition("\r\n\r\n") if "\r\n\r\n" in raw else raw.partition("\n\n")
    )
    scopes: set[str] = set()
    for line in head.splitlines():
        name, _, value = line.partition(":")
        if name.strip().lower() == "x-oauth-scopes":
            scopes = {s.strip() for s in value.split(",") if s.strip()}
    is_admin = bool(json.loads(body).get("permissions", {}).get("admin"))
    return is_admin and "repo" in scopes


def patched_by(advisory: dict, release: Version) -> bool:
    """True when the advisory says this release (or an earlier one) has the fix."""
    for vuln in advisory.get("vulnerabilities") or []:
        name = ((vuln.get("package") or {}).get("name") or "").lower()
        if name not in PACKAGES:
            continue
        patched = (vuln.get("patched_versions") or "").strip()
        if not patched:
            continue
        for part in patched.split(","):
            try:
                fixed = Version(part.strip().lstrip("<>=!~ "))
            except InvalidVersion:
                continue
            # A fix on another line (say 3.4.13 for a 4.2 release) says nothing
            # about this one, so only compare within the same minor line.
            if fixed.release[:2] == release.release[:2] and release >= fixed:
                return True
    return False


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("version", help="the version being released, e.g. v4.2.8")
    args = parser.parse_args()
    release = Version(args.version.removeprefix("v"))

    waiting = advisories("triage") + advisories("draft")
    if not waiting and not can_see_unpublished():
        print(
            "This token cannot see unpublished advisories, so an empty list means "
            "nothing. Run this with a maintainer's credentials.",
            file=sys.stderr,
        )
        sys.exit(2)

    now = dt.datetime.now(dt.UTC)
    triage = [a for a in waiting if a["state"] == "triage"]
    drafts = [a for a in waiting if a["state"] == "draft"]
    ready = [a for a in drafts if patched_by(a, release)]

    def age(a: dict) -> int:
        created = dt.datetime.fromisoformat(a["created_at"].replace("Z", "+00:00"))
        return (now - created).days

    print(f"{len(triage)} reports not yet reviewed (state triage)", end="")
    if triage:
        print(f", oldest {max(age(a) for a in triage)} days")
    else:
        print()
    print(f"{len(drafts)} accepted drafts")
    for a in ready:
        print(f"  publish after {release} is on PyPI: {a['ghsa_id']} ({a['severity']})")
    for a in drafts:
        if a not in ready:
            print(f"  not fixed by {release}: {a['ghsa_id']} ({a['severity']})")


if __name__ == "__main__":
    main()

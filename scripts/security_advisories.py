"""Keep GitHub security advisories in step with releases.

A fix can reach a release while its advisory stays unpublished, and from the
outside that looks like a silent fix. This script ties advisories to releases
so publishing one is part of shipping the fix, not a separate chore.

An advisory belongs to a release when either:

- its description links the fix pull request in this repository
  (https://github.com/PrefectHQ/fastmcp/pull/N), and that PR's merge commit is
  in the release; or
- its `fastmcp` package entry names the release version in `patched_versions`.

Commands:

    preview REF VERSION   Which unpublished advisories ship in VERSION (built
                          from REF), and which fixes already shipped earlier.
    publish VERSION       After VERSION is on PyPI: for each advisory that ships
                          in it, fill in the patched version, request a CVE when
                          the severity is above low, and publish. Without
                          --apply it only reports what it would do.
    audit                 Daily check: unpublished advisories whose fix is
                          already in a release, and reports still waiting in
                          triage after TRIAGE_DAYS days.

Unpublished advisories are private, and Actions logs on a public repository are
not, so this script never prints an unpublished advisory's id or summary. The
details go to the private Slack webhook in SECURITY_SLACK_WEBHOOK; logs only
show counts. If that webhook is missing or fails while there is something to
report, the script exits non-zero so the problem stays visible.

GH_TOKEN must be allowed to read (and, for `publish --apply`, write)
repository security advisories; the default Actions token cannot.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import urllib.request
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta

REPO = "PrefectHQ/fastmcp"
PACKAGE = "fastmcp"
PACKAGES = ("fastmcp", "fastmcp-slim")
UNPUBLISHED_STATES = ("triage", "draft")
TRIAGE_DAYS = 7
FIX_PR = re.compile(rf"https://github\.com/{re.escape(REPO)}/pull/(\d+)")
STABLE_TAG = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")


@dataclass
class Advisory:
    ghsa_id: str
    state: str
    summary: str
    severity: str | None
    cve_id: str | None
    created_at: str
    html_url: str
    patched_versions: list[str] = field(default_factory=list)
    # One entry per (package, release line) range; "" where none is set yet.
    all_patched: list[str] = field(default_factory=list)
    fix_prs: list[int] = field(default_factory=list)

    @classmethod
    def from_api(cls, data: dict) -> Advisory:
        patched = [
            (vuln.get("patched_versions") or "").strip()
            for vuln in data.get("vulnerabilities") or []
            if (vuln.get("package") or {}).get("name") == PACKAGE
        ]
        all_patched = [
            (vuln.get("patched_versions") or "").strip()
            for vuln in data.get("vulnerabilities") or []
            if (vuln.get("package") or {}).get("name") in PACKAGES
        ]
        prs = sorted({int(n) for n in FIX_PR.findall(data.get("description") or "")})
        return cls(
            ghsa_id=data["ghsa_id"],
            state=data["state"],
            summary=data.get("summary") or "",
            severity=data.get("severity"),
            cve_id=data.get("cve_id"),
            created_at=data["created_at"],
            html_url=data["html_url"],
            patched_versions=[p for p in patched if p],
            all_patched=all_patched,
            fix_prs=prs,
        )


# ---- GitHub and git -------------------------------------------------------


def gh(*args: str) -> str:
    result = subprocess.run(
        ["gh", "api", *args], capture_output=True, text=True, encoding="utf-8"
    )
    if result.returncode != 0:
        # Paths and error text can name a private advisory, so log neither.
        raise SystemExit("A GitHub API call failed; details withheld from the log.")
    return result.stdout


def unpublished_advisories() -> list[Advisory]:
    advisories: list[Advisory] = []
    for state in UNPUBLISHED_STATES:
        page = 1
        while True:
            batch = json.loads(
                gh(
                    f"repos/{REPO}/security-advisories?state={state}&per_page=100&page={page}"
                )
            )
            advisories.extend(Advisory.from_api(item) for item in batch)
            if len(batch) < 100:
                break
            page += 1
    return advisories


def merge_commit(pr: int) -> str | None:
    data = json.loads(gh(f"repos/{REPO}/pulls/{pr}"))
    return data.get("merge_commit_sha") if data.get("merged_at") else None


def git(*args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(["git", *args], capture_output=True, text=True)


def is_ancestor(sha: str, ref: str) -> bool:
    return git("merge-base", "--is-ancestor", sha, ref).returncode == 0


def stable_releases_containing(sha: str) -> list[str]:
    """Stable release tags that contain `sha`, oldest version first."""
    result = git("tag", "--contains", sha, "--list", "v*")
    if result.returncode != 0:
        return []
    tags = [t for t in result.stdout.split() if STABLE_TAG.match(t)]
    return sorted(
        tags, key=lambda t: tuple(int(p) for p in STABLE_TAG.match(t).groups())
    )  # type: ignore[union-attr]


# ---- Matching advisories to releases -------------------------------------


def fix_commits(advisory: Advisory) -> list[str]:
    return [sha for pr in advisory.fix_prs if (sha := merge_commit(pr))]


def ships_in(advisory: Advisory, ref: str, version: str, commits: list[str]) -> bool:
    if version in advisory.patched_versions:
        return True
    return any(is_ancestor(sha, ref) for sha in commits)


def already_released(commits: list[str]) -> str | None:
    """The first stable release that already carries one of the fixes."""
    found = [tag for sha in commits for tag in stable_releases_containing(sha)[:1]]
    if not found:
        return None
    return min(found, key=lambda t: tuple(int(p) for p in STABLE_TAG.match(t).groups()))  # type: ignore[union-attr]


def tag_exists(tag: str) -> bool:
    return git("rev-parse", "--verify", "--quiet", f"refs/tags/{tag}").returncode == 0


def publish_blockers(advisory: Advisory) -> list[str]:
    """Why the advisory must wait, if it covers more than one release line.

    An advisory publishes only once every release line it lists has its
    patched version out; otherwise users on the unpatched line get an alert
    with no fix in their line.
    """
    if len(advisory.all_patched) <= 1:
        return []
    blockers = []
    if any(not patched for patched in advisory.all_patched):
        blockers.append("a listed release line has no patched version")
    for patched in sorted({p for p in advisory.all_patched if p}):
        if not tag_exists(f"v{patched}"):
            blockers.append(f"waiting on v{patched}")
    return blockers


def stale_in_triage(advisory: Advisory, now: datetime) -> bool:
    if advisory.state != "triage":
        return False
    created = datetime.fromisoformat(advisory.created_at.replace("Z", "+00:00"))
    return now - created > timedelta(days=TRIAGE_DAYS)


# ---- Private notification -------------------------------------------------


def line(advisory: Advisory, note: str = "") -> str:
    severity = advisory.severity or "unscored"
    suffix = f" ({note})" if note else ""
    return f"- <{advisory.html_url}|{advisory.ghsa_id}> [{severity}] {advisory.summary}{suffix}"


def notify(title: str, sections: dict[str, list[str]]) -> None:
    """Send details to the private webhook. Exit non-zero if that's impossible."""
    filled = {name: rows for name, rows in sections.items() if rows}
    if not filled:
        return
    text = f"*{title}*\n" + "\n\n".join(
        f"{name}:\n" + "\n".join(rows) for name, rows in filled.items()
    )
    webhook = os.environ.get("SECURITY_SLACK_WEBHOOK")
    if not webhook:
        raise SystemExit(
            "There are advisories to report but SECURITY_SLACK_WEBHOOK is not set."
        )
    request = urllib.request.Request(
        webhook,
        data=json.dumps({"text": text}).encode(),
        headers={"Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            response.read()
    except Exception:
        raise SystemExit("Could not deliver the advisory report to Slack.") from None


# ---- Commands -------------------------------------------------------------


def preview(ref: str, version: str) -> None:
    shipping: list[str] = []
    overdue: list[str] = []
    for advisory in unpublished_advisories():
        commits = fix_commits(advisory)
        earlier = already_released(commits)
        if earlier:
            overdue.append(line(advisory, f"fix already in {earlier}"))
        elif ships_in(advisory, ref, version, commits):
            shipping.append(line(advisory))
    print(
        f"{version}: {len(shipping)} advisories ship with it; {len(overdue)} overdue."
    )
    notify(
        f"Security advisories for {version}",
        {
            "Publish after this release reaches PyPI": shipping,
            "Fix already released, advisory still unpublished": overdue,
        },
    )


def publish(version: str, apply: bool) -> None:
    tag = f"v{version}"
    if not STABLE_TAG.match(tag):
        print(f"{version} is a prerelease; advisories wait for a stable release.")
        return
    published: list[str] = []
    planned: list[str] = []
    held: list[str] = []
    for advisory in unpublished_advisories():
        commits = fix_commits(advisory)
        if not ships_in(advisory, tag, version, commits):
            continue
        blockers = publish_blockers(advisory)
        if blockers:
            held.append(line(advisory, "; ".join(blockers)))
            continue
        patched = already_released(commits) or tag
        patched_version = patched.lstrip("v")
        wants_cve = not advisory.cve_id and (advisory.severity or "low") != "low"
        steps = [f"patched {patched_version}"] + (["CVE"] if wants_cve else [])
        if not apply:
            planned.append(line(advisory, ", ".join(steps)))
            continue
        publish_advisory(advisory, patched_version, wants_cve)
        published.append(line(advisory, ", ".join(steps)))
    if apply:
        # Published advisories are public, so naming them here is fine.
        for row in published:
            print(row)
        print(f"{version}: published {len(published)} advisories.")
    else:
        print(f"{version}: {len(planned)} advisories would be published (dry run).")
    notify(
        f"Security advisories for {version}",
        {
            "Published": published,
            "Ready to publish (automatic publishing is off)": planned,
            "Held until every release line has its fix": held,
        },
    )


def publish_advisory(advisory: Advisory, patched_version: str, wants_cve: bool) -> None:
    path = f"repos/{REPO}/security-advisories/{advisory.ghsa_id}"
    data = json.loads(gh(path))
    vulnerabilities = data.get("vulnerabilities") or []
    for vuln in vulnerabilities:
        if (vuln.get("package") or {}).get("name") == PACKAGE and not vuln.get(
            "patched_versions"
        ):
            vuln["patched_versions"] = patched_version
    body: dict = {"vulnerabilities": vulnerabilities}
    if advisory.state == "triage":
        body["state"] = "draft"
    patch(path, body)
    if wants_cve:
        gh("-X", "POST", f"{path}/cve")
    patch(path, {"state": "published"})


def patch(path: str, body: dict) -> None:
    result = subprocess.run(
        ["gh", "api", "-X", "PATCH", path, "--input", "-"],
        input=json.dumps(body),
        capture_output=True,
        text=True,
    )
    if result.returncode != 0:
        raise SystemExit("Could not update an advisory; details withheld from the log.")


def audit(now: datetime | None = None) -> None:
    now = now or datetime.now(UTC)
    overdue: list[str] = []
    stale: list[str] = []
    for advisory in unpublished_advisories():
        earlier = already_released(fix_commits(advisory))
        if earlier:
            overdue.append(line(advisory, f"fix already in {earlier}"))
        elif stale_in_triage(advisory, now):
            stale.append(line(advisory, f"in triage since {advisory.created_at[:10]}"))
    print(f"{len(overdue)} overdue advisories; {len(stale)} reports waiting in triage.")
    notify(
        "Security advisories needing attention",
        {
            "Fix already released, advisory still unpublished": overdue,
            f"Waiting in triage for more than {TRIAGE_DAYS} days": stale,
        },
    )


def main(argv: list[str] | None = None) -> None:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    sub = parser.add_subparsers(dest="command", required=True)
    p = sub.add_parser("preview")
    p.add_argument("ref")
    p.add_argument("version")
    p = sub.add_parser("publish")
    p.add_argument("version")
    p.add_argument("--apply", action="store_true")
    sub.add_parser("audit")
    args = parser.parse_args(argv)
    if args.command == "preview":
        preview(args.ref, args.version.lstrip("v"))
    elif args.command == "publish":
        publish(args.version.lstrip("v"), args.apply)
    else:
        audit()


if __name__ == "__main__":
    main(sys.argv[1:])

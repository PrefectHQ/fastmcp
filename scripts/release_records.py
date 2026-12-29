"""Publish fastmcp's releases as release.software records on atproto.

Each release of the Python, TypeScript, Go, Rust and Zig libraries becomes a
`software.release.version` that points at an immutable
`software.release.manifest` (the git commit plus every distribution file, pinned
by sha256 CID) and at a `site.standard.document` holding the GitHub release
notes. `software.release.channel` records say which version is
current: `latest` and `next` for every project, and `v3` for Python's 3.x
maintenance line. The lexicons live at https://release.software.

The script reconciles rather than appends: it reads what the publishing repo
already holds, writes only the versions that are missing, moves channels, and
brings existing release-notes documents up to date (a canonical `path` and a
`description`). Versions and manifests are never edited once written. Running
it twice in a row writes nothing the second time.

    python3 scripts/release_records.py            # print the plan, write nothing
    python3 scripts/release_records.py --write    # publish (needs ATPROTO_PASSWORD)
"""

import argparse
import base64
import hashlib
import json
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Iterator
from dataclasses import dataclass
from datetime import UTC, datetime

REPO = "PrefectHQ/fastmcp"
REPO_GIT = f"https://github.com/{REPO}.git"
OLD_TS_REPO_GIT = "https://github.com/PrefectHQ/fastmcp-ts.git"
RELEASES_URL = f"https://github.com/{REPO}/releases"
PY_PROJECTS = [
    "fastmcp",
    "fastmcp-slim",
    "fastmcp-tasks",
    "fastmcp-remote",
    "fastmcp-events",
]
TS_PROJECT = "fastmcp-ts"
TS_PACKAGE = "@prefecthq/fastmcp-ts"
NPM_TARBALLS = "https://registry.npmjs.org/@prefecthq/fastmcp-ts/-/"
GO_MODULE = "github.com/PrefectHQ/fastmcp/go"
GO_PROXY = "https://proxy.golang.org"
CRATES_API = "https://crates.io/api/v1/crates"
CRATES_FILES = "https://static.crates.io/crates"
# Python releases before 3.0.0 predate the GitHub release notes this publishes.
PY_FLOOR = (3, 0, 0)
DESCRIPTION_LIMIT = 600
USER_AGENT = "fastmcp-release-records"

P = "software.release"
DOC = "site.standard.document"
PUB = "site.standard.publication"


# --- pure helpers -----------------------------------------------------------


def cid_for_sha256(hex_digest: str) -> str:
    """CIDv1, raw codec, sha2-256, base32 lower: what httpArtifact.cid requires."""
    raw = bytes([0x01, 0x55, 0x12, 0x20]) + bytes.fromhex(hex_digest)
    return "b" + base64.b32encode(raw).decode().lower().rstrip("=")


_PEP440 = re.compile(r"^(\d+(?:\.\d+)*)(?:(a|b|rc)(\d+))?$")
_SEMVER = re.compile(r"^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$")
_PRE_RANK = {"a": 0, "b": 1, "rc": 2}


def version_key(version: str) -> tuple:
    """Order PEP 440 (4.2.0a1) and semver (1.0.0-rc.1) versions; finals sort last."""
    if m := _PEP440.match(version):
        release = tuple(int(x) for x in m.group(1).split("."))
        pre = (_PRE_RANK[m.group(2)], int(m.group(3))) if m.group(2) else (9, 0)
        return (release, pre)
    if m := _SEMVER.match(version):
        release = tuple(int(x) for x in m.group(1, 2, 3))
        if m.group(4) is None:
            return (release, (9, 0))
        parts = tuple(
            (0, int(p), "") if p.isdigit() else (1, 0, p) for p in m.group(4).split(".")
        )
        return (release, (0, parts))
    raise ValueError(f"unrecognized version {version!r}")


def is_prerelease(version: str) -> bool:
    return version_key(version)[1] != (9, 0)


def channel_targets(project: str, versions: list[str]) -> dict[str, str]:
    """Channel name -> version for a project's published versions.

    `latest` is the highest final release (never a prerelease, and never the
    newest upload: a 3.x patch can ship after 4.x). `next` is the highest
    version including prereleases, so `pip install --pre` users have a channel.
    Python projects also get `v{major}` for each older major line still shipped.
    """
    if not versions:
        return {}
    finals = [v for v in versions if not is_prerelease(v)]
    out = {"next": max(versions, key=version_key)}
    if finals:
        out["latest"] = max(finals, key=version_key)
    if project in PY_PROJECTS and finals:
        top = version_key(out["latest"])[0][0]
        for major in sorted({version_key(v)[0][0] for v in finals}):
            if major < top:
                line = [v for v in finals if version_key(v)[0][0] == major]
                out[f"v{major}"] = max(line, key=version_key)
    return out


def current_versions(
    live: list[str], listed: set[str], recorded: set[str]
) -> list[str]:
    """Versions a channel may point at.

    PyPI's JSON is cached for up to 15 minutes, so right after a release it can
    miss a version an earlier run already recorded. Such a version still counts,
    or the channels would move back to the release before it. A version PyPI
    lists but that isn't live was yanked, and stays out.
    """
    return live + sorted(recorded - listed)


_LINK = re.compile(r"\[([^\]]*)\]\([^)]*\)")


def markdown_to_text(markdown: str) -> str:
    """Plain text for site.standard.document#textContent (no markdown syntax)."""
    lines = []
    for line in markdown.replace("\r\n", "\n").split("\n"):
        line = line.rstrip()
        if line.startswith("```"):
            continue
        line = re.sub(r"^\s*#{1,6}\s+", "", line)
        line = re.sub(r"^\s*[-*]\s+", "", line)
        line = _LINK.sub(r"\1", line)
        line = line.replace("**", "").replace("`", "")
        if line.strip():
            lines.append(line.strip())
    return "\n".join(lines)


def _clip(text: str, limit: int = DESCRIPTION_LIMIT) -> str:
    text = re.sub(r"\s+", " ", text).strip()
    if len(text) <= limit:
        return text
    cut = text[:limit]
    end = max(cut.rfind(". "), cut.rfind("? "), cut.rfind("! "))
    return cut[: end + 1] if end > limit // 3 else cut.rstrip() + "…"


def describe(markdown: str) -> str | None:
    """A short plain-text summary of one release's notes.

    Python releases open with handwritten prose before the generated
    "What's Changed" list; that prose is the summary. fastmcp-ts releases are
    changesets ("### Patch Changes" + "- abc1234: text"); the summary is their
    entries, without the commit hashes.
    """
    body = markdown.replace("\r\n", "\n").strip()
    if not body:
        return None
    lead = re.split(r"^#{1,3} ", body, maxsplit=1, flags=re.M)[0].strip()
    # the contributor thank-you line says nothing about the release itself
    lead = re.sub(r"^Thanks to our .*$", "", lead, flags=re.M).strip()
    if lead:
        return _clip(markdown_to_text(lead)) or None
    entries = re.findall(r"^\s*[-*]\s+(?:[0-9a-f]{7,40}: )?(.+)$", body, flags=re.M)
    if entries:
        return _clip(" ".join(markdown_to_text(e) for e in entries)) or None
    return _clip(markdown_to_text(body)) or None


def doc_path(tag: str, repository: str) -> str | None:
    """Path under the publication url (…/releases) for this release's page.

    Only releases in PrefectHQ/fastmcp live under the publication's url; old
    fastmcp-ts releases from its former repository get no path.
    """
    if repository != REPO_GIT:
        return None
    return "/tag/" + urllib.parse.quote(tag, safe="")


def doc_title(project: str, version: str, release_name: str | None) -> str:
    if project in PY_PROJECTS:
        return release_name or f"v{version}"
    return f"{project} {version}"


@dataclass(frozen=True)
class TaggedVersion:
    """A Go, Rust or Zig release, as its git tag names it."""

    language: str
    project: str
    version: str
    tag: str
    package: str  # the Go module, the crate, or the Zig package


_SEMVER_TAG = r"v(?P<version>\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)$"
_GO_TAG = re.compile(rf"^go/(?:(?P<directory>[a-z0-9/_-]+)/)?{_SEMVER_TAG}")
_RUST_TAG = re.compile(rf"^rust/(?P<crate>[a-z0-9_-]+)-{_SEMVER_TAG}")
_ZIG_TAG = re.compile(rf"^zig/{_SEMVER_TAG}")


def parse_tag(tag: str) -> TaggedVersion | None:
    """The Go, Rust or Zig release a tag names, or None for any other tag.

    A nested Go module is its own project, named after its directory, and a
    Rust project is named after its crate.
    """
    if m := _GO_TAG.match(tag):
        parts = m["directory"].split("/") if m["directory"] else []
        project = "-".join(["fastmcp-go", *parts])
        module = "/".join([GO_MODULE, *parts])
        return TaggedVersion("go", project, m["version"], tag, module)
    if m := _RUST_TAG.match(tag):
        return TaggedVersion("rust", m["crate"], m["version"], tag, m["crate"])
    if m := _ZIG_TAG.match(tag):
        return TaggedVersion("zig", "fastmcp-zig", m["version"], tag, "fastmcp")
    return None


def go_zip_url(module: str, version: str) -> str:
    """Where the Go module proxy serves a version. It writes capitals as !lower."""
    escaped = re.sub(r"[A-Z]", lambda m: "!" + m.group().lower(), module)
    return f"{GO_PROXY}/{escaped}/@v/v{version}.zip"


# --- network ----------------------------------------------------------------


def http_json(url: str, *, headers: dict | None = None, timeout: int = 60):
    req = urllib.request.Request(
        url, headers={"User-Agent": USER_AGENT, **(headers or {})}
    )
    with urllib.request.urlopen(req, timeout=timeout) as response:
        return json.load(response)


def gh(path: str) -> list | dict:
    headers = {"Accept": "application/vnd.github+json"}
    if token := os.environ.get("GH_TOKEN"):
        headers["Authorization"] = f"Bearer {token}"
    return http_json(f"https://api.github.com/{path}", headers=headers)


def gh_all(path: str) -> list:
    out, page = [], 1
    while True:
        sep = "&" if "?" in path else "?"
        batch = gh(f"{path}{sep}per_page=100&page={page}")
        out += batch
        if len(batch) < 100:
            return out
        page += 1


def tag_commits() -> dict[str, str]:
    """Tag name -> commit sha for every tag in the repo (annotated tags peeled)."""
    out = {}
    # matching-refs returns every match in one response and ignores paging
    for ref in gh(f"repos/{REPO}/git/matching-refs/tags"):
        name = ref["ref"].removeprefix("refs/tags/")
        obj = ref["object"]
        if obj["type"] == "tag":
            obj = gh(f"repos/{REPO}/git/tags/{obj['sha']}")["object"]
        out[name] = obj["sha"]
    return out


def sha256_of(url: str) -> tuple[str, int]:
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    digest, size = hashlib.sha256(), 0
    with urllib.request.urlopen(req, timeout=120) as response:
        while chunk := response.read(1 << 20):
            digest.update(chunk)
            size += len(chunk)
    return digest.hexdigest(), size


class Pds:
    def __init__(self, pds: str, did: str):
        self.pds, self.did, self.token = pds.rstrip("/"), did, None

    def _call(self, method: str, body: dict | None = None, params: str = "") -> dict:
        req = urllib.request.Request(
            f"{self.pds}/xrpc/{method}{params}",
            data=json.dumps(body).encode() if body is not None else None,
            headers={
                "Content-Type": "application/json",
                **({"Authorization": f"Bearer {self.token}"} if self.token else {}),
            },
            method="POST" if body is not None else "GET",
        )
        for attempt in range(4):
            try:
                with urllib.request.urlopen(req, timeout=60) as response:
                    return json.loads(response.read() or b"{}")
            except urllib.error.HTTPError as exc:
                if exc.code == 429 and attempt < 3:
                    time.sleep(15 * (attempt + 1))
                    continue
                # never echo a response body: it can carry tokens
                raise RuntimeError(f"{method} failed with HTTP {exc.code}") from None
        raise AssertionError("unreachable")

    def login(self, handle: str, password: str) -> None:
        session = self._call(
            "com.atproto.server.createSession",
            {"identifier": handle, "password": password},
        )
        if session["did"] != self.did:
            raise RuntimeError(f"{handle} is {session['did']}, expected {self.did}")
        self.token = session["accessJwt"]

    def list(self, collection: str) -> list[dict]:
        out, cursor = [], None
        while True:
            params = f"?repo={self.did}&collection={collection}&limit=100"
            if cursor:
                params += f"&cursor={urllib.parse.quote(cursor)}"
            page = self._call("com.atproto.repo.listRecords", params=params)
            out += page["records"]
            cursor = page.get("cursor")
            if not cursor or not page["records"]:
                return out

    def create(self, collection: str, record: dict, rkey: str | None = None) -> dict:
        body = {"repo": self.did, "collection": collection, "record": record}
        if rkey:
            body["rkey"] = rkey
        return self._call("com.atproto.repo.createRecord", body)

    def put(self, collection: str, rkey: str, record: dict, swap: str | None) -> dict:
        body = {
            "repo": self.did,
            "collection": collection,
            "rkey": rkey,
            "record": record,
        }
        if swap:
            body["swapRecord"] = swap
        return self._call("com.atproto.repo.putRecord", body)


# --- what should exist ------------------------------------------------------


@dataclass
class Release:
    """One version of one project, as the registries and GitHub describe it."""

    project: str
    language: str  # as the status page's filters name it
    version: str
    revision: dict
    artifacts: list[dict]
    tag: str | None
    notes: dict | None  # the GitHub release, if there is one


def python_releases(
    project: str, commits: dict, notes: dict
) -> tuple[list[Release], set[str]]:
    """The project's installable releases, and every version PyPI listed."""
    data = http_json(f"https://pypi.org/pypi/{project}/json")
    out = []
    for version, files in data["releases"].items():
        files = [f for f in files if not f.get("yanked")]
        if not files or version_key(version)[0] < PY_FLOOR:
            continue
        tag = f"v{version}"
        if tag not in commits:
            print(f"skip {project} {version}: no tag {tag}", file=sys.stderr)
            continue
        artifacts = [
            {
                "$type": f"{P}.defs#httpArtifact",
                "fileName": f["filename"],
                "url": f["url"],
                "cid": cid_for_sha256(f["digests"]["sha256"]),
                "size": f["size"],
                "mimeType": "application/zip"
                if f["filename"].endswith(".whl")
                else "application/gzip",
            }
            for f in sorted(files, key=lambda f: f["packagetype"] != "bdist_wheel")
        ]
        revision = {
            "$type": f"{P}.defs#gitRevision",
            "repository": REPO_GIT,
            "commit": {"algorithm": "sha1", "digest": commits[tag]},
            "ref": f"refs/tags/{tag}",
        }
        out.append(
            Release(
                project, "python", version, revision, artifacts, tag, notes.get(tag)
            )
        )
    return out, set(data["releases"])


def ts_releases(commits: dict, notes: dict, wanted: set[str]) -> list[Release]:
    """fastmcp-ts versions not yet published. Hashing a tarball means downloading
    it, so only `wanted` versions (the missing ones) are resolved."""
    data = http_json(
        f"https://registry.npmjs.org/{urllib.parse.quote(TS_PACKAGE, safe='')}"
    )
    out = []
    for version, meta in data["versions"].items():
        if version not in wanted or meta.get("deprecated"):
            continue
        tag = f"{TS_PACKAGE}@{version}"
        if tag in commits:
            revision = {
                "$type": f"{P}.defs#gitRevision",
                "repository": REPO_GIT,
                "commit": {"algorithm": "sha1", "digest": commits[tag]},
                "ref": f"refs/tags/{tag}",
                "directory": "ts",
            }
        else:
            # releases from before fastmcp-ts moved into this repo were tagged
            # in PrefectHQ/fastmcp-ts; their records were backfilled once
            print(f"skip fastmcp-ts {version}: no tag {tag}", file=sys.stderr)
            continue
        url = meta["dist"]["tarball"]
        if not url.startswith(NPM_TARBALLS):
            print(
                f"skip fastmcp-ts {version}: tarball outside {NPM_TARBALLS}",
                file=sys.stderr,
            )
            continue
        digest, size = sha256_of(url)
        artifacts = [
            {
                "$type": f"{P}.defs#httpArtifact",
                "fileName": url.rsplit("/", 1)[-1],
                "url": url,
                "cid": cid_for_sha256(digest),
                "size": size,
                "mimeType": "application/gzip",
            }
        ]
        out.append(
            Release(
                TS_PROJECT,
                "typescript",
                version,
                revision,
                artifacts,
                tag,
                notes.get(tag),
            )
        )
    return out


def npm_versions() -> tuple[list[str], str | None]:
    data = http_json(
        f"https://registry.npmjs.org/{urllib.parse.quote(TS_PACKAGE, safe='')}"
    )
    live = [v for v, m in data["versions"].items() if not m.get("deprecated")]
    return live, data.get("dist-tags", {}).get("latest")


def tagged_file(found: TaggedVersion, notes: dict) -> dict | None:
    """The file a Go, Rust or Zig release published, or None when its registry
    doesn't have it (yet)."""
    if found.language == "go":
        url, name = go_zip_url(found.package, found.version), f"v{found.version}.zip"
    elif found.language == "rust":
        # Anyone can hold a crate name, so the crate has to say it is ours.
        crate = http_json(f"{CRATES_API}/{found.package}")["crate"]
        if (crate.get("repository") or "").removesuffix(".git") != (
            REPO_GIT.removesuffix(".git")
        ):
            return None
        name = f"{found.package}-{found.version}.crate"
        url = f"{CRATES_FILES}/{found.package}/{name}"
    else:
        # Zig has no registry: zig-release.yml attaches the package to the
        # GitHub release.
        name = f"fastmcp-zig-{found.version}.tar.gz"
        assets = (notes.get(found.tag) or {}).get("assets", [])
        url = next((a["browser_download_url"] for a in assets if a["name"] == name), "")
        if not url:
            return None
    digest, size = sha256_of(url)
    return {
        "$type": f"{P}.defs#httpArtifact",
        "fileName": name,
        "url": url,
        "cid": cid_for_sha256(digest),
        "size": size,
        "mimeType": "application/zip" if name.endswith(".zip") else "application/gzip",
    }


def is_yanked(found: TaggedVersion) -> bool:
    if found.language != "rust":
        return False
    url = f"{CRATES_API}/{found.package}/{found.version}"
    return http_json(url)["version"]["yanked"]


def tagged_releases(
    commits: dict, notes: dict, recorded: set[str]
) -> Iterator[tuple[TaggedVersion, Release | None]]:
    """Every installable Go, Rust and Zig version, with its release when it
    isn't in `recorded` yet. Their tags are the list of versions, so a new
    module or crate needs no change here."""
    for tag, commit in commits.items():
        found = parse_tag(tag)
        if found is None:
            continue
        try:
            if is_yanked(found):
                continue
            if f"{found.project}:{found.version}" in recorded:
                yield found, None
                continue
            artifact = tagged_file(found, notes)
        except urllib.error.HTTPError as exc:
            if exc.code not in (404, 410):
                raise
            artifact = None
        if artifact is None:
            print(f"skip {tag}: not published", file=sys.stderr)
            continue
        directory = tag.split("/", 1)[0]
        if found.language == "go":
            directory = found.package.removeprefix(GO_MODULE.removesuffix("go"))
        revision = {
            "$type": f"{P}.defs#gitRevision",
            "repository": REPO_GIT,
            "commit": {"algorithm": "sha1", "digest": commit},
            "ref": f"refs/tags/{tag}",
            "directory": directory,
        }
        yield (
            found,
            Release(
                found.project,
                found.language,
                found.version,
                revision,
                [artifact],
                tag,
                notes.get(tag),
            ),
        )


# --- reconcile --------------------------------------------------------------


def rkey_of(uri: str) -> str:
    return uri.rsplit("/", 1)[-1]


def document_record(publication: str, project: str, release: Release) -> dict:
    gh_release = release.notes or {}
    body = gh_release.get("body") or ""
    record = {
        "$type": DOC,
        "site": publication,
        "title": doc_title(project, release.version, gh_release.get("name")),
        "publishedAt": gh_release.get("published_at")
        or datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "tags": [
            "fastmcp" if release.language == "python" else project,
            release.language,
            "release",
        ],
        "content": {
            "$type": "at.markpub.markdown",
            "flavor": "gfm",
            "text": {"$type": "at.markpub.text", "markdown": body},
        },
        "textContent": markdown_to_text(body),
    }
    if path := doc_path(release.tag or "", release.revision["repository"]):
        record["path"] = path
    if summary := describe(body):
        record["description"] = summary
    return record


def release_tag(manifest: dict) -> str | None:
    for artifact in manifest.get("artifacts", []):
        if artifact.get("$type") == f"{P}.defs#gitRevision" and artifact.get("ref"):
            return artifact["ref"].removeprefix("refs/tags/")
    return None


def doc_fixups(
    publication: str, docs: dict, versions: dict, manifests: dict
) -> list[tuple]:
    """(rkey, new record, swap cid) for existing documents missing path/description
    or carrying an inconsistent title. Versions link documents by
    plain URI, so editing a document never breaks a version record."""
    seen, out = set(), []
    for key, version in sorted(versions.items()):
        uri = version["value"].get("changelog")
        if not uri or uri in seen or uri not in docs:
            continue
        seen.add(uri)
        project, ver = key.split(":", 1)
        doc = docs[uri]
        if doc["value"].get("site") != publication:
            continue
        manifest = manifests.get(version["value"]["manifest"]["uri"])
        revision = next(
            (
                a
                for a in (manifest or {}).get("value", {}).get("artifacts", [])
                if a.get("$type") == f"{P}.defs#gitRevision"
            ),
            None,
        )
        if revision is None:
            continue
        tag = (revision.get("ref") or "").removeprefix("refs/tags/")
        value = dict(doc["value"])
        markdown = (value.get("content") or {}).get("text", {}).get("markdown", "")
        want = {
            "title": doc_title(project, ver, value.get("title")),
            "path": doc_path(tag, revision["repository"]) if tag else None,
            "description": describe(markdown),
        }
        changed = False
        for name, wanted in want.items():
            if wanted and value.get(name) != wanted:
                value[name] = wanted
                changed = True
        if changed:
            value["updatedAt"] = datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")
            out.append((rkey_of(uri), value, doc["cid"]))
    return out


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument(
        "--write", action="store_true", help="publish (default: plan only)"
    )
    parser.add_argument("--plan-file", help="also write the plan here as JSON")
    args = parser.parse_args()

    did = os.environ.get("ATPROTO_DID", "did:plc:lw3xovv4fu42jcxe4vt7glsg")
    pds = Pds(os.environ.get("ATPROTO_PDS") or "https://pds.prefect.io", did)

    have = {
        c: pds.list(f"{P}.{c}") for c in ("project", "version", "manifest", "channel")
    }
    projects = {rkey_of(r["uri"]): r for r in have["project"]}
    versions = {rkey_of(r["uri"]): r for r in have["version"]}
    manifests = {r["uri"]: r for r in have["manifest"]}
    channels = {rkey_of(r["uri"]): r for r in have["channel"]}
    docs = {r["uri"]: r for r in pds.list(DOC)}
    publication = next(
        (r["uri"] for r in pds.list(PUB) if r["value"].get("url") == RELEASES_URL), None
    )

    commits = tag_commits()
    notes = {
        r["tag_name"]: r for r in gh_all(f"repos/{REPO}/releases") if not r["draft"]
    }

    missing: list[Release] = []
    published: dict[str, list[str]] = {}
    for project in PY_PROJECTS:
        rel, listed = python_releases(project, commits, notes)
        recorded = {k.split(":", 1)[1] for k in versions if k.startswith(f"{project}:")}
        published[project] = current_versions(
            [r.version for r in rel], listed, recorded
        )
        missing += [r for r in rel if f"{project}:{r.version}" not in versions]
    ts_live, ts_latest = npm_versions()
    ts_have = {k.split(":", 1)[1] for k in versions if k.startswith(f"{TS_PROJECT}:")}
    # only versions newer than the newest one published: older fastmcp-ts
    # history lives in its former repository and is not rebuilt from here
    ts_top = max(ts_have, key=version_key, default=None)
    ts_new = {
        v
        for v in ts_live
        if v not in ts_have and (ts_top is None or version_key(v) > version_key(ts_top))
    }
    missing += ts_releases(commits, notes, ts_new)
    published[TS_PROJECT] = [v for v in ts_live if v in ts_have] + [
        r.version for r in missing if r.project == TS_PROJECT
    ]
    for found, release in tagged_releases(commits, notes, set(versions)):
        published.setdefault(found.project, []).append(found.version)
        if release:
            missing.append(release)
    missing.sort(key=lambda r: (r.project, version_key(r.version)))

    fixups = doc_fixups(publication, docs, versions, manifests) if publication else []

    moves = {}
    for project, vers in published.items():
        targets = channel_targets(project, vers)
        if project == TS_PROJECT and ts_latest in vers:
            targets["latest"] = ts_latest  # npm's dist-tag is authoritative
        for name, version in targets.items():
            current = channels.get(f"{project}:{name}")
            at = current and rkey_of(current["value"]["version"]["uri"])
            if at != f"{project}:{version}":
                moves[f"{project}:{name}"] = version

    plan = {
        "publication": publication,
        "new_projects": [p for p in published if p not in projects],
        "new_versions": [f"{r.project}:{r.version}" for r in missing],
        "document_fixups": [
            {
                "rkey": k,
                "title": v["title"],
                "path": v.get("path"),
                "description": v.get("description"),
            }
            for k, v, _ in fixups
        ],
        "channel_moves": moves,
    }
    print(
        json.dumps(
            {k: (v if k != "document_fixups" else len(v)) for k, v in plan.items()},
            indent=1,
        )
    )
    if args.plan_file:
        with open(args.plan_file, "w") as f:
            json.dump(plan, f, indent=1)
    if not args.write:
        return 0

    if not publication:
        raise RuntimeError(f"no {PUB} with url {RELEASES_URL} in {did}")
    pds.login(
        os.environ.get("ATPROTO_HANDLE") or "prefect.io", os.environ["ATPROTO_PASSWORD"]
    )

    for project in plan["new_projects"]:
        record = {"$type": f"{P}.project", "name": project}
        if project != "fastmcp":
            record["parent"] = f"at://{did}/{P}.project/fastmcp"
        pds.create(f"{P}.project", record, rkey=project)

    for rkey, value, swap in fixups:
        pds.put(DOC, rkey, value, swap)

    # one notes document per tag, shared by every package released from it,
    # including packages whose versions an earlier run already published
    doc_for_tag: dict[str, str] = {}
    for version in versions.values():
        changelog = version["value"].get("changelog")
        manifest = manifests.get(version["value"]["manifest"]["uri"])
        tag = release_tag(manifest["value"]) if manifest else None
        if changelog and tag:
            doc_for_tag.setdefault(tag, changelog)
    for release in missing:
        project_uri = f"at://{did}/{P}.project/{release.project}"
        changelog = None
        if release.notes and release.tag:
            if release.tag not in doc_for_tag:
                doc_for_tag[release.tag] = pds.create(
                    DOC, document_record(publication, release.project, release)
                )["uri"]
            changelog = doc_for_tag[release.tag]
        manifest = pds.create(
            f"{P}.manifest",
            {
                "$type": f"{P}.manifest",
                "project": project_uri,
                "artifacts": [release.revision, *release.artifacts],
            },
        )
        version = {
            "$type": f"{P}.version",
            "project": project_uri,
            "version": release.version,
            "manifest": {"uri": manifest["uri"], "cid": manifest["cid"]},
        }
        if changelog:
            version["changelog"] = changelog
        rkey = f"{release.project}:{release.version}"
        versions[rkey] = pds.create(f"{P}.version", version, rkey=rkey) | {
            "value": version
        }
        print(f"published {rkey}")

    for rkey, version in moves.items():
        project, name = rkey.split(":", 1)
        target = versions[f"{project}:{version}"]
        record = {
            "$type": f"{P}.channel",
            "project": f"at://{did}/{P}.project/{project}",
            "name": name,
            "version": {"uri": target["uri"], "cid": target["cid"]},
        }
        current = channels.get(rkey)
        pds.put(f"{P}.channel", rkey, record, current["cid"] if current else None)
        print(f"moved {rkey} -> {version}")
    return 0


if __name__ == "__main__":
    sys.exit(main())

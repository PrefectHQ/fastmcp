import hashlib
import urllib.error

import pytest

from scripts import release_records
from scripts.release_records import (
    REPO_GIT,
    TaggedVersion,
    channel_targets,
    cid_for_sha256,
    describe,
    doc_path,
    doc_title,
    document_record,
    go_zip_url,
    markdown_to_text,
    parse_tag,
    release_tag,
    tagged_releases,
    version_key,
)

PYTHON_NOTES = """**A server started with `run()` on `127.0.0.1` now rejects foreign hosts.** See [the docs](https://gofastmcp.com).

It also adds an Authplane auth provider.

Thanks to our 32 contributors, including 18 first-time contributors.

## What's Changed
### Enhancements ✨
* Add Authplane auth provider by @zzstoatzz in https://github.com/PrefectHQ/fastmcp/pull/6729
"""

TS_NOTES = """### Minor Changes

- dfba4dd: `componentFn` can set `title` on a generated OpenAPI tool.

### Patch Changes

- 8506e75: `FastMCP.close()` no longer hangs on an HTTP server.
"""


def test_cid_is_raw_sha256_cidv1():
    empty = hashlib.sha256(b"").hexdigest()
    assert (
        cid_for_sha256(empty)
        == "bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku"
    )


@pytest.mark.parametrize(
    "lower, higher",
    [
        ("4.2.7a3", "4.2.7"),
        ("4.2.0a5", "4.2.0"),
        ("4.0.0b5", "4.0.0rc1"),
        ("4.2.9", "4.2.10"),
        ("3.4.16", "4.0.0a1"),
        ("1.0.0-rc.1", "1.0.0"),
        ("0.0.2-alpha.0", "0.0.2"),
    ],
)
def test_version_order(lower, higher):
    assert version_key(lower) < version_key(higher)


def test_channels_follow_version_order_not_upload_order():
    versions = ["4.2.9", "4.2.10", "4.3.0a1", "3.4.15", "3.4.16"]

    assert channel_targets("fastmcp", versions) == {
        "latest": "4.2.10",
        "next": "4.3.0a1",
        "v3": "3.4.16",
    }


@pytest.mark.parametrize(
    "project", ["fastmcp-ts", "fastmcp-go", "fastmcp-sdk", "fastmcp-zig"]
)
def test_only_python_gets_major_line_channels(project):
    assert channel_targets(project, ["0.1.0", "1.19.0"]) == {
        "latest": "1.19.0",
        "next": "1.19.0",
    }


def test_python_description_is_the_handwritten_lead():
    summary = describe(PYTHON_NOTES)

    assert summary == (
        "A server started with run() on 127.0.0.1 now rejects foreign hosts. "
        "See the docs. It also adds an Authplane auth provider."
    )


def test_changeset_description_drops_commit_hashes():
    assert describe(TS_NOTES) == (
        "componentFn can set title on a generated OpenAPI tool. "
        "FastMCP.close() no longer hangs on an HTTP server."
    )


def test_empty_notes_have_no_description():
    assert describe("") is None


def test_long_description_ends_on_a_sentence():
    summary = describe("A sentence that says something. " * 40)

    assert summary is not None
    assert len(summary) <= 600
    assert summary.endswith(".")


def test_text_content_has_no_markdown():
    text = markdown_to_text(TS_NOTES)

    assert text.splitlines()[0] == "Minor Changes"
    assert "`" not in text and "###" not in text


def test_doc_path_resolves_under_the_releases_page():
    repo = "https://github.com/PrefectHQ/fastmcp.git"

    assert doc_path("v4.2.9", repo) == "/tag/v4.2.9"
    assert (
        doc_path("@prefecthq/fastmcp-ts@1.19.0", repo)
        == "/tag/%40prefecthq%2Ffastmcp-ts%401.19.0"
    )
    assert doc_path("v1.18.2", "https://github.com/PrefectHQ/fastmcp-ts.git") is None


def test_titles():
    assert doc_title("fastmcp-ts", "1.18.2", "v1.18.2") == "fastmcp-ts 1.18.2"
    assert doc_title("fastmcp", "4.2.9", "v4.2.9: The Whole Nine Yards") == (
        "v4.2.9: The Whole Nine Yards"
    )


@pytest.mark.parametrize(
    "tag, expected",
    [
        ("go/v0.2.0", ("go", "fastmcp-go", "0.2.0", "github.com/PrefectHQ/fastmcp/go")),
        (
            "go/store/redis/v0.2.0-rc.1",
            (
                "go",
                "fastmcp-go-store-redis",
                "0.2.0-rc.1",
                "github.com/PrefectHQ/fastmcp/go/store/redis",
            ),
        ),
        ("rust/fastmcp-sdk-v0.1.0", ("rust", "fastmcp-sdk", "0.1.0", "fastmcp-sdk")),
        (
            "rust/fastmcp-sdk-store-redis-v0.1.0",
            (
                "rust",
                "fastmcp-sdk-store-redis",
                "0.1.0",
                "fastmcp-sdk-store-redis",
            ),
        ),
        ("zig/v0.1.0-alpha.3", ("zig", "fastmcp-zig", "0.1.0-alpha.3", "fastmcp")),
    ],
)
def test_a_tag_names_its_release(tag, expected):
    language, project, version, package = expected
    assert parse_tag(tag) == TaggedVersion(language, project, version, tag, package)


@pytest.mark.parametrize(
    "tag", ["v4.2.10", "@prefecthq/fastmcp-ts@1.19.0", "go/v1", "zig/nightly"]
)
def test_other_tags_are_left_alone(tag):
    assert parse_tag(tag) is None


def test_the_go_proxy_url_escapes_capitals():
    assert go_zip_url("github.com/PrefectHQ/fastmcp/go", "0.2.0") == (
        "https://proxy.golang.org/github.com/!prefect!h!q/fastmcp/go/@v/v0.2.0.zip"
    )


@pytest.fixture
def registries(monkeypatch):
    """crates.io and the files of every registry, without the network."""
    crates = {
        "fastmcp-sdk": {"repository": REPO_GIT.removesuffix(".git")},
        "fastmcp": {"repository": "https://example.com/someone/else"},
    }
    yanked: set[str] = set()
    gone: set[str] = set()

    def http_json(url):
        name, _, version = url.removeprefix(f"{release_records.CRATES_API}/").partition(
            "/"
        )
        if version:
            return {"version": {"yanked": f"{name}:{version}" in yanked}}
        return {"crate": crates[name]}

    def sha256_of(url):
        if any(part in url for part in gone):
            raise urllib.error.HTTPError(url, 404, "Not Found", {}, None)  # ty: ignore[invalid-argument-type]
        return hashlib.sha256(url.encode()).hexdigest(), 7

    monkeypatch.setattr(release_records, "http_json", http_json)
    monkeypatch.setattr(release_records, "sha256_of", sha256_of)
    return {"yanked": yanked, "gone": gone}


def zig_notes(version):
    name = f"fastmcp-zig-{version}.tar.gz"
    url = (
        f"https://github.com/PrefectHQ/fastmcp/releases/download/zig/v{version}/{name}"
    )
    return {
        "name": f"FastMCP for Zig {version}",
        "body": "Notes.",
        "published_at": "2027-01-01T00:00:00Z",
        "assets": [{"name": name, "browser_download_url": url}],
    }


def test_go_rust_and_zig_tags_become_releases(registries):
    commits = {
        "v4.2.10": "0" * 40,
        "go/oauth/v0.2.0": "1" * 40,
        "rust/fastmcp-sdk-v0.1.0": "2" * 40,
        "zig/v0.1.0": "3" * 40,
    }
    notes = {"zig/v0.1.0": zig_notes("0.1.0")}

    releases = {
        release.project: release
        for _, release in tagged_releases(commits, notes, set())
        if release
    }

    assert {p: r.artifacts[0]["fileName"] for p, r in releases.items()} == {
        "fastmcp-go-oauth": "v0.2.0.zip",
        "fastmcp-sdk": "fastmcp-sdk-0.1.0.crate",
        "fastmcp-zig": "fastmcp-zig-0.1.0.tar.gz",
    }
    assert {p: r.revision["directory"] for p, r in releases.items()} == {
        "fastmcp-go-oauth": "go/oauth",
        "fastmcp-sdk": "rust",
        "fastmcp-zig": "zig",
    }
    document = document_record("at://pub", "fastmcp-zig", releases["fastmcp-zig"])
    assert document["title"] == "fastmcp-zig 0.1.0"
    assert document["tags"] == ["fastmcp-zig", "zig", "release"]


def test_a_recorded_version_is_kept_without_fetching_it_again(registries):
    registries["gone"].add("fastmcp-sdk")
    found = list(
        tagged_releases(
            {"rust/fastmcp-sdk-v0.1.0": "2" * 40}, {}, {"fastmcp-sdk:0.1.0"}
        )
    )
    assert [(v.version, release) for v, release in found] == [("0.1.0", None)]


@pytest.mark.parametrize(
    "tag",
    [
        "go/v0.2.0",  # the proxy doesn't have it
        "rust/fastmcp-sdk-v0.1.0",  # yanked
        "rust/fastmcp-v0.1.0",  # someone else's crate
        "zig/v0.1.0",  # no tarball on the GitHub release
    ],
)
def test_a_tag_without_our_package_is_skipped(registries, tag):
    registries["gone"].add("proxy.golang.org")
    registries["yanked"].add("fastmcp-sdk:0.1.0")
    assert list(tagged_releases({tag: "0" * 40}, {}, set())) == []


def test_release_tag_reads_the_pinned_revision():
    manifest = {
        "artifacts": [
            {
                "$type": "software.release.defs#gitRevision",
                "repository": "https://github.com/PrefectHQ/fastmcp.git",
                "commit": {"algorithm": "sha1", "digest": "0" * 40},
                "ref": "refs/tags/v4.2.10",
            },
            {"$type": "software.release.defs#httpArtifact"},
        ]
    }

    assert release_tag(manifest) == "v4.2.10"
    assert release_tag({"artifacts": []}) is None

import hashlib

import pytest

from scripts.release_records import (
    channel_targets,
    cid_for_sha256,
    describe,
    doc_path,
    doc_title,
    markdown_to_text,
    release_tag,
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


def test_ts_gets_no_major_line_channels():
    assert channel_targets("fastmcp-ts", ["0.1.0", "1.19.0"]) == {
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


@pytest.mark.parametrize("failure", [None, 403, 404])
def test_release_with_delayed_npm_metadata_and_tarball(monkeypatch, tmp_path, failure):
    import json
    import sys
    from email.message import Message
    from urllib.error import HTTPError

    from scripts import release_records as records

    tag = f"{records.TS_PACKAGE}@1.22.0"
    url = records.NPM_TARBALLS + "fastmcp-ts-1.22.0.tgz"
    monkeypatch.setenv("TS_RELEASE_SHA", "abc")
    monkeypatch.setattr(records, "tag_commits", lambda: {tag: "abc"})
    monkeypatch.setattr(records, "gh_all", lambda path: [])
    monkeypatch.setattr(records, "PY_PROJECTS", [])
    monkeypatch.setattr(records.Pds, "list", lambda self, collection: [])
    plan = tmp_path / "plan.json"
    monkeypatch.setattr(sys, "argv", ["release_records.py", "--plan-file", str(plan)])
    sleeps = []
    monkeypatch.setattr(records.time, "sleep", sleeps.append)
    listings = 0
    downloads = 0

    def listing(url):
        nonlocal listings
        listings += 1
        if listings == 1:
            return {"versions": {}}
        return {
            "versions": {
                "1.22.0": {
                    "dist": {"tarball": records.NPM_TARBALLS + "fastmcp-ts-1.22.0.tgz"}
                }
            },
            "dist-tags": {"latest": "1.21.0" if listings == 2 else "1.22.0"},
        }

    def download(target):
        nonlocal downloads
        assert target == url
        downloads += 1
        if downloads == 1 or failure:
            raise HTTPError(url, failure or 404, "unavailable", Message(), None)
        return "ab" * 32, 42

    monkeypatch.setattr(records, "http_json", listing)
    monkeypatch.setattr(records, "sha256_of", download)
    if failure:
        with pytest.raises(HTTPError) as exc:
            records.main()
        assert exc.value.code == failure
        assert not plan.exists()
        if failure == 403:
            assert downloads == 1
        else:
            assert 2 < downloads < 30
            assert sum(sleeps) <= 600
    else:
        assert records.main() == 0
        assert downloads == 2
        assert sleeps == [30, 30, 30]
        result = json.loads(plan.read_text())
        assert result["new_versions"] == ["fastmcp-ts:1.22.0"]
        assert result["channel_moves"] == {
            "fastmcp-ts:latest": "1.22.0",
            "fastmcp-ts:next": "1.22.0",
        }


def test_only_wait_for_a_matching_release_tag(monkeypatch):
    from scripts import release_records as records

    monkeypatch.setenv("TS_RELEASE_SHA", "version-pr")
    monkeypatch.setattr(records, "http_json", lambda url: {"versions": {}})
    monkeypatch.setattr(
        records.time, "sleep", lambda seconds: pytest.fail("unexpected wait")
    )
    tags = {f"{records.TS_PACKAGE}@1.22.0": "release"}
    assert records.npm_snapshot(tags, {}, set()) == ([], [], None)

    monkeypatch.setenv("TS_RELEASE_SHA", "release")
    monkeypatch.setattr(records.time, "sleep", lambda seconds: None)
    with pytest.raises(RuntimeError, match="1.22.0"):
        records.npm_snapshot(tags, {}, set())

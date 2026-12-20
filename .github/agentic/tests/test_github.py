import io
import re
import urllib.error

import pytest

from flows import backlog, github, pr_review
from flows.github import GitHub


def gone(code: int):
    def urlopen(request, timeout):
        raise urllib.error.HTTPError(request.full_url, code, "", {}, io.BytesIO())  # type: ignore[arg-type]

    return urlopen


@pytest.mark.parametrize("code", [404, 410])
def test_reading_a_missing_or_deleted_item_finds_nothing(monkeypatch, code) -> None:
    # 11-26: a gate-closed PR named a deleted issue; its 410 failed the whole digest.
    monkeypatch.setattr(github.urllib.request, "urlopen", gone(code))
    assert GitHub("token").request("repos/PrefectHQ/fastmcp/issues/1") is None


def test_writing_to_a_deleted_item_still_raises(monkeypatch) -> None:
    monkeypatch.setattr(github.urllib.request, "urlopen", gone(410))
    with pytest.raises(urllib.error.HTTPError):
        GitHub("token").request("repos/PrefectHQ/fastmcp/issues/1", {"state": "closed"})


class Response(io.BytesIO):
    status = 200

    def __enter__(self):
        return self

    def __exit__(self, *exc) -> None:
        pass


def test_a_read_survives_a_brief_github_outage(monkeypatch) -> None:
    # 12-17: one 503 on an issue read failed the whole digest check.
    calls = []

    def urlopen(request, timeout):
        calls.append(request.full_url)
        if len(calls) == 1:
            raise urllib.error.HTTPError(request.full_url, 503, "", {}, io.BytesIO())  # type: ignore[arg-type]
        return Response(b'{"number": 1}')

    monkeypatch.setattr(github.urllib.request, "urlopen", urlopen)
    monkeypatch.setattr(github.time, "sleep", lambda seconds: None)
    assert GitHub("token").request("repos/PrefectHQ/fastmcp/issues/1") == {"number": 1}
    assert len(calls) == 2


def test_a_read_still_fails_when_the_outage_lasts(monkeypatch) -> None:
    monkeypatch.setattr(github.urllib.request, "urlopen", gone(503))
    monkeypatch.setattr(github.time, "sleep", lambda seconds: None)
    with pytest.raises(urllib.error.HTTPError):
        GitHub("token").request("repos/PrefectHQ/fastmcp/issues/1")


def test_a_write_is_not_retried(monkeypatch) -> None:
    calls = []

    def urlopen(request, timeout):
        calls.append(1)
        raise urllib.error.HTTPError(request.full_url, 503, "", {}, io.BytesIO())  # type: ignore[arg-type]

    monkeypatch.setattr(github.urllib.request, "urlopen", urlopen)
    with pytest.raises(urllib.error.HTTPError):
        GitHub("token").request("repos/PrefectHQ/fastmcp/issues/1", {"state": "closed"})
    assert calls == [1]


class ManyFiles(GitHub):
    """#7558 changed 1257 files, more than a complete listing allows."""

    def __init__(self, count: int = 1257) -> None:
        super().__init__("token")
        self.count = count
        self.calls = 0

    def request(self, path, body=None, *, method=None):
        self.calls += 1
        found = re.search(r"/files\?per_page=100&page=(\d+)$", path)
        assert found, path
        start = (int(found[1]) - 1) * 100
        return [
            {
                "filename": f"go/{n}.go",
                "status": "added",
                "additions": 1,
                "deletions": 0,
                "patch": "+x",
            }
            for n in range(start, min(start + 100, self.count))
        ]


def test_a_complete_listing_refuses_to_be_cut_short() -> None:
    with pytest.raises(ValueError, match="publication bound"):
        ManyFiles().pages("repos/PrefectHQ/fastmcp/pulls/7/files")


@pytest.mark.parametrize(("count", "found", "calls"), [(1257, 250, 3), (120, 120, 2)])
def test_a_listing_can_stop_at_the_rows_it_needs(count, found, calls) -> None:
    files = ManyFiles(count)
    rows = files.pages("repos/PrefectHQ/fastmcp/pulls/7/files", most=250)
    assert len(rows) == found
    assert files.calls == calls


def test_a_pull_request_with_over_a_thousand_files_is_reviewed() -> None:
    pull = {
        "number": 7,
        "title": "Bring Go in",
        "body": "",
        "user": {"login": "someone"},
        "head": {"sha": "a" * 40},
        "base": {"sha": "b" * 40},
    }
    assert len(pr_review.pr_context(ManyFiles(), pull)["files"]) == pr_review.MAX_FILES


def test_the_backlog_reads_a_pull_request_with_over_a_thousand_files() -> None:
    files = ManyFiles()
    root = "repos/PrefectHQ/fastmcp/pulls/7"

    def read(path: str) -> object:
        if path == root:
            return {"number": 7, "title": "Bring Go in", "changed_files": 1257}
        return files.request(path)

    def pages(path: str) -> list[dict]:
        return files.pages(path) if path.endswith("/files") else []

    evidence = backlog.pull_evidence(read, pages, 7)

    assert len(evidence["files"]) == 60
    assert evidence["files_left_out"] == 1197

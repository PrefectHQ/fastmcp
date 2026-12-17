import io
import urllib.error

import pytest

from flows import agentic_github
from flows.agentic_github import GitHub


def gone(code: int):
    def urlopen(request, timeout):
        raise urllib.error.HTTPError(request.full_url, code, "", {}, io.BytesIO())  # type: ignore[arg-type]

    return urlopen


@pytest.mark.parametrize("code", [404, 410])
def test_reading_a_missing_or_deleted_item_finds_nothing(monkeypatch, code) -> None:
    # 11-26: a gate-closed PR named a deleted issue; its 410 failed the whole digest.
    monkeypatch.setattr(agentic_github.urllib.request, "urlopen", gone(code))
    assert GitHub("token").request("repos/PrefectHQ/fastmcp/issues/1") is None


def test_writing_to_a_deleted_item_still_raises(monkeypatch) -> None:
    monkeypatch.setattr(agentic_github.urllib.request, "urlopen", gone(410))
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

    monkeypatch.setattr(agentic_github.urllib.request, "urlopen", urlopen)
    monkeypatch.setattr(agentic_github.time, "sleep", lambda seconds: None)
    assert GitHub("token").request("repos/PrefectHQ/fastmcp/issues/1") == {"number": 1}
    assert len(calls) == 2


def test_a_read_still_fails_when_the_outage_lasts(monkeypatch) -> None:
    monkeypatch.setattr(agentic_github.urllib.request, "urlopen", gone(503))
    monkeypatch.setattr(agentic_github.time, "sleep", lambda seconds: None)
    with pytest.raises(urllib.error.HTTPError):
        GitHub("token").request("repos/PrefectHQ/fastmcp/issues/1")


def test_a_write_is_not_retried(monkeypatch) -> None:
    calls = []

    def urlopen(request, timeout):
        calls.append(1)
        raise urllib.error.HTTPError(request.full_url, 503, "", {}, io.BytesIO())  # type: ignore[arg-type]

    monkeypatch.setattr(agentic_github.urllib.request, "urlopen", urlopen)
    with pytest.raises(urllib.error.HTTPError):
        GitHub("token").request("repos/PrefectHQ/fastmcp/issues/1", {"state": "closed"})
    assert calls == [1]

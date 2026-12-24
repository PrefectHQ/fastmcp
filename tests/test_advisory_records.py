import importlib
import io
import json
import sys
from email.message import Message
from pathlib import Path
from urllib.error import HTTPError

import pytest

SCRIPTS = Path(__file__).parents[1] / "scripts"
sys.path.insert(0, str(SCRIPTS))
records = importlib.import_module("advisory_records")


def advisory(ghsa: str = "GHSA-aaaa-bbbb-cccc", **changes) -> dict:
    """An advisory as GitHub returns it, including fields that must not be copied."""
    return {
        "ghsa_id": ghsa,
        "cve_id": None,
        "summary": "A session header can select another user's data",
        "description": "private-looking text",
        "severity": "high",
        "state": "published",
        "published_at": "2026-12-22T05:13:53Z",
        "updated_at": "2026-12-22T05:13:53Z",
        "withdrawn_at": None,
        "vulnerabilities": [
            {
                "package": {"ecosystem": "pip", "name": "fastmcp"},
                "vulnerable_version_range": "< 4.2.11",
                "patched_versions": "4.2.11",
            },
            {
                "package": {"ecosystem": "", "name": "FastMCP"},
                "vulnerable_version_range": "",
                "patched_versions": None,
            },
        ],
        "cvss_severities": {
            "cvss_v3": {"vector_string": "CVSS:3.1/AV:N", "score": 8.1},
            "cvss_v4": {"vector_string": None, "score": None},
        },
        "cwe_ids": ["CWE-863"],
        "collaborating_users": [{"login": "someone"}],
        "private_fork": {"full_name": "PrefectHQ/fastmcp-ghsa-aaaa-bbbb-cccc"},
        "credits": [{"login": "someone", "type": "reporter"}],
        **changes,
    }


def stored(record: dict) -> dict:
    return {"cid": "bafy-old", "value": record}


class Response(io.BytesIO):
    def __init__(self, body: list, link: str | None = None):
        super().__init__(json.dumps(body).encode())
        self.headers = {"Link": link} if link else {}


@pytest.fixture
def github(monkeypatch):
    """Queue GitHub responses; returns the requests that were sent."""
    sent, queue = [], []

    def urlopen(request, timeout):
        sent.append(request)
        response = queue.pop(0)
        if isinstance(response, Exception):
            raise response
        return response

    monkeypatch.setattr(records.urllib.request, "urlopen", urlopen)
    monkeypatch.setattr(records.time, "sleep", lambda seconds: None)
    return sent, queue


def test_only_named_public_fields_are_copied():
    assert records.advisory_record(advisory()) == {
        "$type": "io.prefect.security.advisory",
        "ghsaId": "GHSA-aaaa-bbbb-cccc",
        "repo": "PrefectHQ/fastmcp",
        "summary": "A session header can select another user's data",
        "severity": "high",
        "url": "https://github.com/PrefectHQ/fastmcp/security/advisories/GHSA-aaaa-bbbb-cccc",
        "publishedAt": "2026-12-22T05:13:53Z",
        "updatedAt": "2026-12-22T05:13:53Z",
        "cwes": ["CWE-863"],
        "cvssVectors": ["CVSS:3.1/AV:N"],
        "packages": [
            {
                "ecosystem": "pip",
                "name": "fastmcp",
                "vulnerableRange": "< 4.2.11",
                "patchedVersions": "4.2.11",
            },
            {"name": "FastMCP"},
        ],
    }


def test_the_record_fits_its_lexicon():
    record = records.advisory_record(
        advisory(cve_id="CVE-2026-1", withdrawn_at="2026-12-23T00:00:00Z")
    )
    path = SCRIPTS.joinpath("lexicons", *records.NSID.split(".")).with_suffix(".json")
    defs = json.loads(path.read_text())["defs"]
    schema = defs["main"]["record"]
    assert set(schema["required"]) <= set(record) - {"$type"}
    assert set(record) - {"$type"} == set(schema["properties"])
    assert set(record["packages"][0]) == set(defs["package"]["properties"])


def test_github_is_read_signed_out(github, monkeypatch):
    monkeypatch.setenv("GH_TOKEN", "a-token")
    monkeypatch.setenv("GITHUB_TOKEN", "a-token")
    sent, queue = github
    queue.append(Response([advisory()]))
    records.published_advisories()
    assert not sent[0].has_header("Authorization")
    assert "a-token" not in str(sent[0].header_items())


@pytest.mark.parametrize(
    "unpublished",
    [{"state": "draft"}, {"state": "triage"}, {"published_at": None}],
)
def test_an_unpublished_advisory_stops_the_run_unnamed(github, unpublished):
    _, queue = github
    queue.append(Response([advisory(), advisory("GHSA-secret", **unpublished)]))
    with pytest.raises(RuntimeError) as error:
        records.published_advisories()
    assert "GHSA-secret" not in str(error.value)


def test_every_page_is_read(github):
    sent, queue = github
    following = f"{records.ADVISORIES}&after=cursor"
    queue += [
        Response([advisory("GHSA-1")], f'<{following}>; rel="next"'),
        Response([advisory("GHSA-2")], '<https://api.github.com/x>; rel="prev"'),
    ]
    assert [a["ghsa_id"] for a in records.published_advisories()] == [
        "GHSA-1",
        "GHSA-2",
    ]
    assert sent[1].full_url == following


def refused(code: int, **headers: str) -> HTTPError:
    message = Message()
    for name, value in headers.items():
        message[name.replace("_", "-")] = value
    return HTTPError("https://api.github.com/", code, "refused", message, None)


def test_a_rate_limited_read_is_retried(github):
    _, queue = github
    queue += [
        refused(403, X_RateLimit_Remaining="0", X_RateLimit_Reset="0"),
        Response([advisory()]),
    ]
    assert len(records.published_advisories()) == 1


def test_other_failures_are_not_retried(github):
    sent, queue = github
    queue.append(refused(404))
    with pytest.raises(HTTPError):
        records.published_advisories()
    assert len(sent) == 1


def test_a_second_run_writes_nothing():
    first, _ = records.plan([advisory()], {})
    assert [(key, replaces) for key, _, replaces in first] == [
        ("GHSA-aaaa-bbbb-cccc", None)
    ]
    existing = {key: stored(record) for key, record, _ in first}
    assert records.plan([advisory()], existing) == ([], [])


def test_an_edited_advisory_replaces_its_record():
    existing = {
        "GHSA-aaaa-bbbb-cccc": stored(records.advisory_record(advisory())),
    }
    writes, _ = records.plan([advisory(cve_id="CVE-2026-1")], existing)
    [(key, record, replaces)] = writes
    assert (key, record["cveId"], replaces) == (
        "GHSA-aaaa-bbbb-cccc",
        "CVE-2026-1",
        "bafy-old",
    )


def test_an_advisory_github_stops_listing_is_reported_not_written():
    existing = {"GHSA-gone": stored(records.advisory_record(advisory("GHSA-gone")))}
    assert records.plan([], existing) == ([], ["GHSA-gone"])

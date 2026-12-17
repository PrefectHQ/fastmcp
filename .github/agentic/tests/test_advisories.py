import asyncio

import httpx
import pytest
from fastmcp import Client

from advisories import server

ADVISORY = {
    "ghsa_id": "GHSA-abcd-efgh-jkmn",
    "state": "triage",
    "severity": "high",
    "summary": "token leak",
    "description": "full report\n\n## PoC\nrun this",
    "html_url": "https://github.com/PrefectHQ/fastmcp/security/advisories/GHSA-abcd-efgh-jkmn",
    "vulnerabilities": [{"package": {"ecosystem": "pip", "name": "fastmcp"}}],
    "credits_detailed": [
        {"user": {"login": "finder"}, "type": "reporter", "state": "accepted"}
    ],
    "cwes": [{"cwe_id": "CWE-200"}],
}


@pytest.fixture
def github(monkeypatch):
    seen: list[str] = []

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append(
            request.url.path
            + ("?" + request.url.query.decode() if request.url.query else "")
        )
        path = request.url.path
        if path.endswith("/security-advisories"):
            return httpx.Response(200, json=[ADVISORY])
        if path.endswith("/comments"):
            return httpx.Response(
                200, json=[{"user": {"login": "nate"}, "body": "looking"}]
            )
        if path.endswith("/GHSA-abcd-efgh-jkmn"):
            return httpx.Response(200, json=ADVISORY)
        return httpx.Response(404, json={"message": "Not Found"})

    def client(repository: str) -> httpx.Client:
        return httpx.Client(
            base_url=f"https://api.github.com/repos/{repository}",
            transport=httpx.MockTransport(handler),
        )

    monkeypatch.setattr(server, "_client", client)
    return seen


async def _call(name: str, arguments: dict):
    async with Client(server.mcp) as client:
        return await client.call_tool(name, arguments)


def test_get_advisory_returns_full_report_and_comments(github):
    result = asyncio.run(_call("get_advisory", {"ghsa_id": "GHSA-abcd-efgh-jkmn"}))
    data = result.structured_content
    assert data["description"] == ADVISORY["description"]
    assert data["reporter"] == "finder"
    assert data["packages"] == ["pip:fastmcp"]
    assert data["comments"] == [
        {"author": "nate", "created_at": None, "body": "looking"}
    ]
    assert data["comments_error"] is None


def test_list_advisories_asks_for_the_state(github):
    result = asyncio.run(_call("list_advisories", {"state": "triage"}))
    assert result.structured_content["result"][0]["ghsa_id"] == "GHSA-abcd-efgh-jkmn"
    assert "state=triage" in github[0]


def test_rejects_other_repositories_and_bad_ids(github):
    with pytest.raises(ValueError):
        server.get_advisory("GHSA-abcd-efgh-jkmn", repository="someone/else")
    with pytest.raises(ValueError):
        server.get_advisory("../../issues/1")


def test_comment_failure_is_reported_not_hidden(monkeypatch):
    def handler(request: httpx.Request) -> httpx.Response:
        if request.url.path.endswith("/comments"):
            return httpx.Response(403, json={"message": "Resource not accessible"})
        return httpx.Response(200, json=ADVISORY)

    monkeypatch.setattr(
        server,
        "_client",
        lambda repository: httpx.Client(
            base_url="https://api.github.com/repos/x/y",
            transport=httpx.MockTransport(handler),
        ),
    )
    data = server.get_advisory("GHSA-abcd-efgh-jkmn")
    assert data["comments"] == []
    assert data["comments_error"].startswith("403")

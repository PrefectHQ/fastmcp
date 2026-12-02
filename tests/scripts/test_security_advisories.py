from datetime import UTC, datetime

import pytest

from scripts import security_advisories as sa


def advisory(**overrides):
    data = {
        "ghsa_id": "GHSA-aaaa-bbbb-cccc",
        "state": "draft",
        "summary": "Secret summary",
        "severity": "medium",
        "cve_id": None,
        "created_at": "2026-11-01T00:00:00Z",
        "html_url": "https://github.com/PrefectHQ/fastmcp/security/advisories/GHSA-aaaa-bbbb-cccc",
        "description": "Fixed by https://github.com/PrefectHQ/fastmcp/pull/6534 and "
        "https://github.com/PrefectHQ/fastmcp/pull/6534 (also see "
        "https://github.com/other/repo/pull/1).",
        "vulnerabilities": [
            {
                "package": {"ecosystem": "pip", "name": "fastmcp"},
                "patched_versions": None,
            },
            {
                "package": {"ecosystem": "pip", "name": "other"},
                "patched_versions": "9.9.9",
            },
        ],
    }
    data.update(overrides)
    return sa.Advisory.from_api(data)


def test_from_api_reads_fix_prs_and_fastmcp_patched_versions():
    adv = advisory()
    assert adv.fix_prs == [6534]
    assert adv.patched_versions == []

    pinned = advisory(
        vulnerabilities=[{"package": {"name": "fastmcp"}, "patched_versions": "4.2.8"}]
    )
    assert pinned.patched_versions == ["4.2.8"]


def test_ships_when_fix_commit_is_in_release_or_version_is_pinned(monkeypatch):
    adv = advisory()
    monkeypatch.setattr(sa, "is_ancestor", lambda sha, ref: True)
    assert sa.ships_in(adv, "v4.2.8", "4.2.8", ["abc"])
    assert not sa.ships_in(adv, "v4.2.8", "4.2.8", [])
    monkeypatch.setattr(sa, "is_ancestor", lambda sha, ref: False)
    assert not sa.ships_in(adv, "v4.2.8", "4.2.8", ["abc"])

    pinned = advisory(
        description="",
        vulnerabilities=[{"package": {"name": "fastmcp"}, "patched_versions": "4.2.8"}],
    )
    assert sa.ships_in(pinned, "v4.2.8", "4.2.8", [])


def test_already_released_picks_earliest_stable_release(monkeypatch):
    releases = {"a": ["v4.2.1", "v4.2.2"], "b": ["v4.1.9"], "c": []}
    monkeypatch.setattr(sa, "stable_releases_containing", releases.__getitem__)
    assert sa.already_released(["a", "b", "c"]) == "v4.1.9"
    assert sa.already_released(["c"]) is None


def test_stale_in_triage_only_counts_old_triage_reports():
    now = datetime(2026, 12, 1, tzinfo=UTC)
    assert sa.stale_in_triage(advisory(state="triage"), now)
    assert not sa.stale_in_triage(advisory(state="draft"), now)
    fresh = advisory(state="triage", created_at="2026-11-29T00:00:00Z")
    assert not sa.stale_in_triage(fresh, now)


@pytest.fixture
def one_fixed_advisory(monkeypatch):
    monkeypatch.setattr(sa, "unpublished_advisories", lambda: [advisory()])
    monkeypatch.setattr(sa, "merge_commit", lambda pr: "abc")
    monkeypatch.setattr(sa, "is_ancestor", lambda sha, ref: True)
    monkeypatch.setattr(sa, "stable_releases_containing", lambda sha: [])
    sent = []
    monkeypatch.setattr(sa, "notify", lambda title, sections: sent.append(sections))
    return sent


def test_publish_dry_run_reports_privately_and_logs_only_counts(
    one_fixed_advisory, capsys, monkeypatch
):
    calls = []
    monkeypatch.setattr(sa, "publish_advisory", lambda *args: calls.append(args))

    sa.publish("4.2.8", apply=False)

    out = capsys.readouterr().out
    assert "GHSA" not in out and "Secret" not in out
    assert "1 advisories would be published" in out
    assert calls == []
    (sections,) = one_fixed_advisory
    (row,) = sections["Ready to publish (automatic publishing is off)"]
    assert "GHSA-aaaa-bbbb-cccc" in row and "patched 4.2.8" in row and "CVE" in row


def test_publish_apply_publishes_with_cve_for_non_low(one_fixed_advisory, monkeypatch):
    calls = []
    monkeypatch.setattr(sa, "publish_advisory", lambda *args: calls.append(args))

    sa.publish("4.2.8", apply=True)

    ((adv, version, wants_cve),) = calls
    assert adv.ghsa_id == "GHSA-aaaa-bbbb-cccc"
    assert version == "4.2.8"
    assert wants_cve


def test_publish_skips_prereleases(one_fixed_advisory, monkeypatch):
    calls = []
    monkeypatch.setattr(sa, "publish_advisory", lambda *args: calls.append(args))
    sa.publish("4.2.8a1", apply=True)
    assert calls == []
    assert one_fixed_advisory == []


def test_audit_flags_released_fix_without_logging_details(monkeypatch, capsys):
    monkeypatch.setattr(sa, "unpublished_advisories", lambda: [advisory()])
    monkeypatch.setattr(sa, "merge_commit", lambda pr: "abc")
    monkeypatch.setattr(sa, "stable_releases_containing", lambda sha: ["v4.2.1"])
    sent = []
    monkeypatch.setattr(sa, "notify", lambda title, sections: sent.append(sections))

    sa.audit(now=datetime(2026, 12, 1, tzinfo=UTC))

    out = capsys.readouterr().out
    assert "GHSA" not in out
    assert "1 overdue" in out
    (row,) = sent[0]["Fix already released, advisory still unpublished"]
    assert "fix already in v4.2.1" in row


def test_notify_fails_loudly_without_webhook(monkeypatch):
    monkeypatch.delenv("SECURITY_SLACK_WEBHOOK", raising=False)
    sa.notify("title", {"empty": []})  # nothing to report: fine
    with pytest.raises(SystemExit):
        sa.notify("title", {"rows": ["- something"]})


def multi_line_advisory(patched: list[str | None]):
    return advisory(
        vulnerabilities=[
            {"package": {"name": "fastmcp"}, "patched_versions": p} for p in patched
        ]
        + [{"package": {"name": "fastmcp-slim"}, "patched_versions": patched[-1]}]
    )


def test_multi_line_advisory_waits_for_every_patched_release(monkeypatch):
    monkeypatch.setattr(sa, "tag_exists", lambda tag: tag in {"v4.2.1"})
    adv = multi_line_advisory(["3.4.12", "4.1.9", "4.2.1"])
    assert sa.publish_blockers(adv) == ["waiting on v3.4.12", "waiting on v4.1.9"]

    monkeypatch.setattr(sa, "tag_exists", lambda tag: True)
    assert sa.publish_blockers(adv) == []


def test_multi_line_advisory_with_unpatched_line_is_held(monkeypatch):
    monkeypatch.setattr(sa, "tag_exists", lambda tag: True)
    adv = multi_line_advisory([None, "4.2.1"])
    assert sa.publish_blockers(adv) == ["a listed release line has no patched version"]


def test_publish_holds_multi_line_advisory(monkeypatch):
    held = multi_line_advisory(["3.4.12", "4.2.1"])
    monkeypatch.setattr(sa, "unpublished_advisories", lambda: [held])
    monkeypatch.setattr(sa, "merge_commit", lambda pr: "abc")
    monkeypatch.setattr(sa, "is_ancestor", lambda sha, ref: True)
    monkeypatch.setattr(sa, "stable_releases_containing", lambda sha: [])
    monkeypatch.setattr(sa, "tag_exists", lambda tag: tag == "v4.2.1")
    calls, sent = [], []
    monkeypatch.setattr(sa, "publish_advisory", lambda *args: calls.append(args))
    monkeypatch.setattr(sa, "notify", lambda title, sections: sent.append(sections))

    sa.publish("4.2.1", apply=True)

    assert calls == []
    (row,) = sent[0]["Held until every release line has its fix"]
    assert "waiting on v3.4.12" in row

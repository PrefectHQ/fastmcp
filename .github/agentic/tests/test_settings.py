import pytest

from flows import settings
from flows.settings import BurstConfig, MemoryConfig, Settings

REVIEW = {
    "plan": {
        "flow_id": "4d4d6c4e-8cb1-4a39-9b2b-3c1f2f0a6b11",
        "version_id": "7f1c1f0e-2f0d-4a87-8a52-0f5b8f3f2c22",
    },
    "app": {"app_id": 1, "slug": "some-reviewer", "private_key_block": "key"},
}


def test_an_empty_variable_writes_nothing_and_calls_no_one():
    for raw in (None, {}, "on"):
        current = settings.read(raw)
        assert set(current.github_writes.model_dump().values()) == {"dry_run"}
        assert current.pr_review is None
        assert {current.memory.mode, current.work.mode, current.vouch.mode} == {"off"}
        assert current.reviewer == "fastmcp-triage-reviewer[bot]"


def test_a_section_with_a_mistake_runs_on_its_defaults_and_leaves_the_rest_alone():
    raw = {
        "burst": {"max_items": 100},
        "memory": {"mode": "maybe"},
        "vouch": {"mode": "on"},
        "pr_review": REVIEW,
    }
    current = settings.read(raw)
    assert current.burst == BurstConfig()
    assert current.memory == MemoryConfig()
    assert current.vouch.mode == "on"
    assert current.reviewer == "some-reviewer[bot]"


def test_github_writes_takes_one_mode_or_one_per_kind_of_write():
    assert settings.read({"github_writes": "on"}).github_writes.backlog == "on"
    each = settings.read({"github_writes": {"labels": "on", "backlog": "off"}})
    assert each.github_writes.labels == "on"
    assert each.github_writes.backlog == "off"
    assert each.github_writes.ignore == "dry_run"
    typo = settings.read({"github_writes": "sure"})
    assert typo.github_writes.labels == "dry_run"


@pytest.mark.parametrize(
    ("raw", "expected"),
    [
        ({}, set()),
        ({"github_writes": "on", "pr_review": REVIEW}, set()),
        ({"fix_batch": {"parked": {"7": "not yet"}}}, set()),
        ({"digests": {}}, {"digests"}),
        ({"backlog": {"per_runs": 2}}, {"backlog.per_runs"}),
        ({"backlog": {"per_run": 20}}, {"backlog.per_run"}),
        ({"github_writes": {"backlog": "sure"}}, {"github_writes.backlog"}),
        (
            {"pr_review": {**REVIEW, "app": {**REVIEW["app"], "app_id": 0, "x": 1}}},
            {"pr_review.app.app_id", "pr_review.app.x"},
        ),
        ("on", {settings.VARIABLE}),
    ],
)
def test_problems_name_the_setting(raw, expected):
    assert set(settings.problems(raw)) == expected


def test_problems_never_repeat_what_was_configured():
    raw = {"vouch": {"orgs": {"private-org": "friend"}}, "memory": {"mode": "secret"}}
    found = settings.problems(raw)
    assert set(found) == {"vouch.orgs", "memory.mode"}
    assert "private-org" not in str(found) and "secret" not in str(found)


def test_only_the_keys_nothing_reads_are_dropped():
    kept = {
        "github_writes": {"backlog": "on"},
        "pr_review": REVIEW,
        "vouch": {"orgs": {"an-org": "trusted"}},
        "fix_batch": {"parked": {"7": "not yet"}},
        "backlog": {"per_run": 99},
    }
    raw = {**kept, "digests": {"mode": "on"}}
    raw["github_writes"] = {"backlog": "on", "sweep": "on"}
    raw["pr_review"] = {**REVIEW, "app": {**REVIEW["app"], "x": 1}}
    assert settings.used(raw) == kept
    assert settings.used({"github_writes": "on"}) == {"github_writes": "on"}


def test_every_setting_says_what_it_does():
    assert set(settings.SECTIONS) == set(Settings.model_fields)
    for model in settings.SECTIONS.values():
        assert model.__doc__
        for name, field in model.model_fields.items():
            assert field.description or settings.model_of(field.annotation), name


def test_the_docs_page_is_current():
    assert settings.DOCS.read_text() == settings.page(), (
        "run `python -m flows.settings` to rewrite docs/settings.md"
    )

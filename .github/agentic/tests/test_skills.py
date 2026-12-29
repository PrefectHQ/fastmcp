from __future__ import annotations

import base64
import hashlib
import json
from pathlib import Path
from urllib.parse import unquote

import pytest

from flows.backlog import POLICY_FILES
from flows.instructions import load

ROOT = Path(__file__).resolve().parents[1]
MANIFEST = json.loads((ROOT / "workflows/stack-skills.json").read_text())
PATHS = sorted(
    {*MANIFEST["common"], *(p for v in MANIFEST["roles"].values() for p in v)}
)
BASE = "a" * 40
NEWER = "b" * 40


def repository(files_at: dict[str, dict[str, object]]):
    """Canned REST reads for commits whose files are `{path: text | entry}`."""

    def read(path: str) -> object:
        if path.startswith("repos/PrefectHQ/fastmcp/commits/"):
            revision = path.rsplit("/", 1)[1]
            sha = NEWER if revision == "main" else revision
            return {"sha": sha} if sha in files_at else None
        name, _, ref = path.removeprefix("repos/PrefectHQ/fastmcp/contents/").partition(
            "?ref="
        )
        value = files_at[ref].get(unquote(name))
        if value is None or isinstance(value, dict):
            return value
        encoded = base64.b64encode(str(value).encode()).decode()
        return {"type": "file", "content": encoded}

    return read


def files(**changes: object) -> dict[str, object]:
    base = {p: f"# {p}\nLiteral $(no-command), `backticks`, λ.\n" for p in PATHS}
    return {**base, **changes}


def test_loads_exact_pinned_content_and_stage_specific_skills():
    old = files()
    read = repository({BASE: old, NEWER: files(**{"AGENTS.md": "New policy\n"})})
    bundle = load(read, BASE)
    assert sorted(bundle) == [
        "assess_instructions",
        "existing_instructions",
        "fix_batch_instructions",
        "pr_review_instructions",
        "reproduce_instructions",
        "triage_review_instructions",
        "write_fix_instructions",
    ]
    for key, value in bundle.items():
        role = key.removesuffix("_instructions")
        assert value["base_sha"] == BASE and value["repository"] == "PrefectHQ/fastmcp"
        assert sorted(value["files"]) == sorted(
            {*MANIFEST["common"], *MANIFEST["roles"][role]}
        )
        for path, entry in value["files"].items():
            assert entry["content"] == old[path]
            assert entry["sha256"] == hashlib.sha256(old[path].encode()).hexdigest()


@pytest.mark.parametrize("failure", ["missing", "empty", "symlink", "oversized"])
def test_missing_or_invalid_required_skill_stops_setup(failure):
    path = ".agents/skills/triage/SKILL.md"
    broken = {
        "missing": None,
        "empty": "",
        "symlink": {"type": "symlink", "target": "../../../AGENTS.md"},
        "oversized": "x" * 100001,
    }[failure]
    read = repository({NEWER: files(**{path: broken})})
    with pytest.raises(RuntimeError, match=path):
        load(read, "main")


def test_optional_skill_missing_at_an_older_base_is_skipped():
    optional = MANIFEST["optional"]
    assert optional
    read = repository({NEWER: files(**dict.fromkeys(optional))})
    loaded = {p for value in load(read, "main").values() for p in value["files"]}
    assert not set(optional) & loaded
    assert ".agents/skills/python-tests/SKILL.md" in loaded


def test_triage_is_never_handed_the_release_skill():
    handed = {*PATHS, *POLICY_FILES.values()}
    assert not [path for path in handed if path.startswith(".agents/skills/release/")]


def test_invalid_revision_stops_before_any_read():
    def read(path: str) -> object:
        raise AssertionError(path)

    with pytest.raises(ValueError):
        load(read, "--upload-pack=bad")

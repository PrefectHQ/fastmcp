from __future__ import annotations

import hashlib
import tempfile
from pathlib import Path

from flows.agentic_stack import git as stack_git
from flows.agentic_validate_patch import apply_patch, fetch_source


def validate_reproduction_patch(outcome: dict) -> dict:
    patch = outcome.get("regression_patch", "")
    if not patch:
        return {"status": "probe_only", "reason": "No serialized test patch supplied"}
    with tempfile.TemporaryDirectory(
        prefix="fastmcp-regression-evidence-"
    ) as temporary:
        repository = Path(temporary) / "source"
        fetch_source.fn(repository, outcome["base_sha"])
        return materialize_regression(repository, outcome)


def materialize_regression(repository: Path, outcome: dict) -> dict:
    patch = outcome["regression_patch"]
    if stack_git(repository, "rev-parse", "HEAD") != outcome["base_sha"]:
        raise ValueError("Regression checkout differs from its reported baseline")
    try:
        paths = apply_patch(repository, patch)
    except (RuntimeError, ValueError) as error:
        # A test patch the reproducer garbled is weak evidence, not a broken
        # run: the reviewer sees it was rejected and judges the rest.
        return {"status": "rejected", "reason": str(error)[:2000]}
    if any(not path.startswith("tests/") for path in paths):
        return {
            "status": "rejected",
            "reason": "Reproduction evidence must change tests only",
        }
    return {
        "status": "materialized",
        "base_sha": outcome["base_sha"],
        "patch_sha256": hashlib.sha256(patch.encode()).hexdigest(),
        "paths": paths,
    }

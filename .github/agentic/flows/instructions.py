"""Load the repository skills each triage role runs with, at one commit.

`workflows/stack-skills.json` names the files: `common` for every role, `roles`
for each role's own, and `optional` for files that may not exist yet at an older
commit. Plain REST reads, so it runs wherever triage does.
"""

from __future__ import annotations

import base64
import hashlib
import json
import re
from collections.abc import Callable
from pathlib import Path
from urllib.parse import quote

REPOSITORY = "PrefectHQ/fastmcp"
MANIFEST = Path(__file__).resolve().parents[1] / "workflows/stack-skills.json"
SAFE_PATH = re.compile(r"^[a-zA-Z0-9_./-]+$")
MAX_BYTES = 100_000

Read = Callable[[str], object]


def load(read: Read, revision: str = "main", manifest: Path = MANIFEST) -> dict:
    """Each role's instructions: `{<role>_instructions: {repository, base_sha, files}}`."""
    if revision != "main" and not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise ValueError("Expected main or a full Git commit SHA")
    spec = json.loads(manifest.read_text())
    commit = read(f"repos/{REPOSITORY}/commits/{revision}")
    base_sha = commit.get("sha") if isinstance(commit, dict) else None
    if not base_sha or (revision != "main" and base_sha != revision):
        raise RuntimeError("Fetched revision does not match requested commit")
    optional = set(spec.get("optional", []))
    paths = sorted(
        {*spec["common"], *(p for files in spec["roles"].values() for p in files)}
    )
    files = {}
    for path in paths:
        if not SAFE_PATH.match(path) or path.startswith("/") or ".." in path:
            raise ValueError(f"Invalid instruction path: {path}")
        entry = read(f"repos/{REPOSITORY}/contents/{quote(path)}?ref={base_sha}")
        if entry is None and path in optional:
            continue
        if not isinstance(entry, dict) or entry.get("type") != "file":
            raise RuntimeError(
                f"Missing regular instruction file: {path} at {base_sha}"
            )
        content = base64.b64decode(entry.get("content") or "")
        if not content or len(content) > MAX_BYTES:
            raise RuntimeError(f"Instruction file is empty or exceeds 100 KB: {path}")
        files[path] = {
            "sha256": hashlib.sha256(content).hexdigest(),
            "content": content.decode(),
        }
    return {
        f"{role}_instructions": {
            "repository": REPOSITORY,
            "base_sha": base_sha,
            "files": {
                path: files[path]
                for path in sorted({*spec["common"], *role_files})
                if path in files
            },
        }
        for role, role_files in spec["roles"].items()
    }

import hashlib
import json

import pytest

from fastmcp import Client, FastMCP
from fastmcp.skills import Skill

REVIEW = Skill(
    name="review",
    description="Review changes",
    instructions="Read notes.txt.",
    files={"notes.txt": "new"},
)


def records() -> list[dict]:
    return [
        {"path": name, "size": file.size, "hash": file.digest}
        for name, file in REVIEW.manifest.files.items()
    ]


def server_with_manifest(files: list[dict]) -> tuple[FastMCP, list[str]]:
    server = FastMCP("Resource-only Skills")
    reads: list[str] = []

    @server.resource("skill://review/SKILL.md")
    def document() -> bytes:
        reads.append("SKILL.md")
        return REVIEW.files["SKILL.md"]

    @server.resource("skill://review/notes.txt")
    def notes() -> bytes:
        reads.append("notes.txt")
        return REVIEW.files["notes.txt"]

    @server.resource("skill://review/_manifest")
    def manifest() -> str:
        reads.append("_manifest")
        return json.dumps({"skill": "review", "files": files})

    return server, reads


@pytest.mark.parametrize("path", ["SKILL.md", "notes.txt"])
@pytest.mark.parametrize("conflicting", [False, True])
async def test_resource_manifest_rejects_duplicate_file_paths(
    path: str, conflicting: bool
):
    files = records()
    duplicate = next(file.copy() for file in files if file["path"] == path)
    if conflicting:
        duplicate["hash"] = "sha256:" + hashlib.sha256(b"stale").hexdigest()
    files.insert(0, duplicate)
    server, reads = server_with_manifest(files)

    async with Client(server) as client:
        with pytest.raises(ValueError, match="Invalid skill manifest") as exc_info:
            await client.read_skill("skill://review/SKILL.md")

    assert "Duplicate skill file path" in str(exc_info.value.__cause__)
    assert reads == ["_manifest"]


async def test_resource_manifest_unique_files_still_download():
    server, reads = server_with_manifest(records())
    async with Client(server) as client:
        assert await client.read_skill("skill://review/SKILL.md") == REVIEW
    assert set(reads) == {"_manifest", "SKILL.md", "notes.txt"}


async def test_resource_manifest_missing_record_fields_still_raise_value_error():
    files = records()
    del files[0]["hash"]
    server, reads = server_with_manifest(files)
    async with Client(server) as client:
        with pytest.raises(ValueError, match="Invalid skill manifest"):
            await client.read_skill("skill://review/SKILL.md")
    assert reads == ["_manifest"]

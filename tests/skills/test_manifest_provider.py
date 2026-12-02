from __future__ import annotations

import pytest
from mcp_types import TextResourceContents

from fastmcp import Client, FastMCP
from fastmcp.skills import Skill, SkillManifest, SkillsClientExtension
from fastmcp.skills.provider import (
    SkillCatalogProvider,
    SkillFileResource,
    SkillManifestProvider,
)

REVIEW = Skill(
    name="review",
    description="Review changes",
    instructions="# Review\n\nRead notes.md first.\n",
    files={"notes.md": "line one\n"},
)


class StoredSkills(SkillManifestProvider):
    def __init__(self, *skills: Skill) -> None:
        super().__init__()
        self.manifests = {skill.name: skill.manifest for skill in skills}
        self.blobs = {
            file.digest: skill.files[file_path]
            for skill in skills
            for file_path, file in skill.manifest.files.items()
        }
        self.reads: list[str] = []

    async def load_manifests(self) -> dict[str, SkillManifest]:
        return self.manifests

    async def read_file(self, resource: SkillFileResource) -> bytes:
        self.reads.append(f"{resource.skill_path}/{resource.file_path}")
        return self.blobs[resource.file.digest]


def skills_client(provider: SkillManifestProvider) -> Client:
    server = FastMCP("Skills", providers=[provider])
    return Client(server, extensions=[SkillsClientExtension()])


async def test_lists_skills_without_reading_their_files():
    store = StoredSkills(REVIEW)

    async with skills_client(store) as client:
        entries = await client.list_skills()
        await client.list_resources()

    assert entries == [REVIEW.to_mcp_skill()]
    assert store.reads == []


async def test_reads_only_the_file_a_client_reads():
    store = StoredSkills(REVIEW)

    async with skills_client(store) as client:
        (content,) = await client.read_resource("skill://review/notes.md")

    assert isinstance(content, TextResourceContents)
    assert content.text == "line one\n"
    assert store.reads == ["review/notes.md"]


async def test_read_skill_returns_the_stored_skill():
    async with skills_client(StoredSkills(REVIEW)) as client:
        skill = await client.read_skill("skill://review/SKILL.md")

    assert skill == REVIEW


def test_manifest_requires_skill_md():
    files = {
        path: file for path, file in REVIEW.manifest.files.items() if path != "SKILL.md"
    }

    with pytest.raises(ValueError, match="must contain SKILL.md"):
        SkillManifest(frontmatter=REVIEW.manifest.frontmatter, files=files)


def test_catalog_rejects_reserved_manifest_file():
    skill = Skill.from_files({**REVIEW.files, "_manifest": "notes"})

    with pytest.raises(ValueError, match="_manifest.*reserved"):
        SkillCatalogProvider([skill])


async def test_manifest_provider_rejects_reserved_manifest_file():
    skill = Skill.from_files({**REVIEW.files, "_manifest": "notes"})
    store = StoredSkills(skill)

    with pytest.raises(ValueError, match="_manifest.*reserved"):
        await store.list_resources()


async def test_nested_manifest_paths_remain_readable():
    skill = Skill(
        name="review",
        description="Review changes",
        instructions="Read the supporting files.",
        files={"refs/_manifest": "notes", "_manifest/data.json": "{}"},
    )

    async with skills_client(StoredSkills(skill)) as client:
        assert await client.list_skills() == [skill.to_mcp_skill()]
        assert await client.read_skill("skill://review/SKILL.md") == skill

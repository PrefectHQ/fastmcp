from typing import Literal

import pytest
from mcp.shared.exceptions import MCPError

from fastmcp import Client, FastMCP
from fastmcp.skills import Skill
from fastmcp.skills.provider import SkillCatalogProvider

REVIEW = Skill(
    name="review",
    description="Review changes",
    instructions="Read notes.txt.",
    files={"notes.txt": "hello"},
)


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize("prefix", ["", "team/"])
@pytest.mark.parametrize("filename", ["SKILL.md", "%53KILL.md", "SKILL%2Emd"])
async def test_resource_only_skill_reads_encoded_entry_filename(
    mode: Literal["auto", "legacy"], prefix: str, filename: str
):
    server = FastMCP(
        "Skills", providers=[SkillCatalogProvider({f"{prefix}review": REVIEW})]
    )
    uri = f"skill://{prefix}review/{filename}"
    async with Client(server, mode=mode) as client:
        assert len(await client.read_resource(uri)) == 1
        assert await client.read_skill(uri) == REVIEW


async def test_missing_encoded_skill_still_reports_its_manifest_directory():
    server = FastMCP("Skills", providers=[SkillCatalogProvider([REVIEW])])
    async with Client(server) as client:
        with pytest.raises(MCPError, match="skill://missing/_manifest"):
            await client.read_skill("skill://missing/%53KILL.md")


async def test_non_skill_filename_is_still_rejected():
    server = FastMCP("Skills", providers=[SkillCatalogProvider([REVIEW])])
    async with Client(server) as client:
        with pytest.raises(ValueError, match="SKILL.md URI"):
            await client.read_skill("skill://review/notes.txt")

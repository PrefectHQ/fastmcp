"""The 4.1 skills API was removed in 4.3; its spellings fail loudly."""

from __future__ import annotations

import importlib

import pytest
from pydantic import BaseModel, TypeAdapter, ValidationError

from fastmcp.skills import MCPSkill, Skill
from fastmcp.skills.provider import SkillCatalogProvider

REVIEW = Skill(name="review", description="Review changes", instructions="# Review\n")


@pytest.mark.parametrize(
    "module_path",
    ["fastmcp.server.providers.skills", "fastmcp.utilities.skills"],
)
def test_removed_41_modules_are_gone(module_path: str):
    with pytest.raises(ModuleNotFoundError):
        importlib.import_module(module_path)


@pytest.mark.parametrize(
    "name", ["SkillProvider", "SkillsDirectoryProvider", "ClaudeSkillsProvider"]
)
def test_removed_41_providers_are_not_exported(name: str):
    import fastmcp.server.providers as providers

    assert not hasattr(providers, name)


def test_41_wire_model_spellings_are_gone():
    entry = {
        "uri": "skill://review/SKILL.md",
        "frontmatter": {"name": "review", "description": "Review changes"},
        "resources": "dynamic",
    }
    with pytest.raises(TypeError):
        Skill(**entry)  # ty: ignore[invalid-argument-type]
    assert not hasattr(Skill, "model_validate")
    assert not hasattr(importlib.import_module("fastmcp.skills.models"), "Skill")
    assert MCPSkill.model_validate(entry).uri == entry["uri"]


def test_41_skill_pydantic_field_and_instance_checks():
    class Envelope(BaseModel):
        skill: Skill

    payload = {
        "uri": "skill://review/SKILL.md",
        "frontmatter": {"name": "review", "description": "Review changes"},
        "resources": "dynamic",
    }
    envelope = Envelope.model_validate({"skill": payload})
    assert isinstance(envelope.skill, Skill)
    assert isinstance(envelope.skill, MCPSkill)
    assert (
        Envelope.model_validate_json(envelope.model_dump_json(by_alias=True))
        == envelope
    )
    assert Envelope.model_json_schema()["properties"]["skill"]
    adapter = TypeAdapter(Skill)
    assert adapter.validate_python(payload) == envelope.skill
    assert (
        adapter.validate_json(adapter.dump_json(envelope.skill, by_alias=True))
        == envelope.skill
    )
    assert adapter.validate_python(REVIEW) is REVIEW


def test_wire_skill_is_not_an_authored_catalog_value():
    entry = REVIEW.to_mcp_skill()
    assert isinstance(entry, Skill)
    assert REVIEW != entry
    with pytest.raises(TypeError, match="Expected a Skill"):
        SkillCatalogProvider({"review": entry})
    with pytest.raises(TypeError, match="Expected a Skill"):
        SkillCatalogProvider([entry])


def test_wire_skill_does_not_satisfy_an_authoring_subclass():
    class CustomSkill(Skill):
        pass

    assert not isinstance(REVIEW.to_mcp_skill(), CustomSkill)
    assert isinstance(
        CustomSkill(name="review", description="Review", instructions=""), Skill
    )

    adapter = TypeAdapter(CustomSkill)
    custom = CustomSkill(name="review", description="Review", instructions="")
    assert adapter.validate_python(custom) is custom
    for wire in (REVIEW.to_mcp_skill(), REVIEW.to_mcp_skill().model_dump()):
        with pytest.raises(ValidationError, match="CustomSkill"):
            adapter.validate_python(wire)

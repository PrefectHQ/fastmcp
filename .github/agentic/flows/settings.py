"""Triage's settings: the `fastmcp_triage_config` variable on Prefect Cloud.

Every setting is declared here, and every run reads the variable again, so a change takes
effect without a deploy. `python -m flows.settings` writes docs/settings.md from it.

A section that doesn't validate falls back to its defaults, which write nothing, so a
mistake in one can't stop the rest of triage. `problems` names every such mistake and
every key nothing reads, and the health check reports them. A deploy removes those keys.
"""

from __future__ import annotations

import json
import sys
from collections.abc import Iterator
from pathlib import Path
from typing import Any, Literal
from uuid import UUID

from pydantic import (
    BaseModel,
    ConfigDict,
    Field,
    ValidationError,
    model_validator,
)
from pydantic_core import PydanticUndefined

VARIABLE = "fastmcp_triage_config"
DOCS = Path(__file__).resolve().parents[1] / "docs/settings.md"

Switch = Literal["off", "on"]
WriteMode = Literal["off", "dry_run", "on"]
Tier = Literal["maintainer", "mcp-spec", "mcp-host", "downstream", "other"]


class Section(BaseModel):
    # Unknown keys are reported by `problems`, not refused: a typo shouldn't turn a
    # working section off.
    model_config = ConfigDict(extra="ignore", frozen=True)


class GitHubWrites(Section):
    """What triage may change on GitHub. `dry_run` records what it would have done.

    One value for the whole section (`"github_writes": "off"`) sets all three. Reviews
    aren't covered: `pr_review` is.
    """

    labels: WriteMode = Field("dry_run", description="Labels on issues.")
    ignore: WriteMode = Field(
        "dry_run", description="Closing issues from people maintainers denounced."
    )
    backlog: WriteMode = Field(
        "dry_run",
        description="The backlog pass's closes, assignments, questions to authors and reporters, and duplicates.",
    )

    @model_validator(mode="before")
    @classmethod
    def one_for_all(cls, value: Any) -> Any:
        if isinstance(value, str):
            return dict.fromkeys(cls.model_fields, value)
        return value


class ReviewApp(Section):
    """The GitHub App triage reviews and writes as."""

    app_id: int = Field(gt=0, description="The reviewer's GitHub App.")
    slug: str = Field(pattern=r"^[a-z0-9-]{1,100}$", description="Its name in its URL.")
    private_key_block: str = Field(
        pattern=r"^[a-z0-9-]{1,100}$",
        description="The Secret block that holds its private key.",
    )


class AgentPlan(Section):
    """A published plan, pinned to one version."""

    flow_id: UUID = Field(description="The flow the reviewer's plan is published to.")
    version_id: UUID = Field(description="Its live version. The deploy sets this.")


class PrReviewConfig(Section):
    """The pull request reviewer. Without this section it reviews nothing."""

    plan: AgentPlan
    app: ReviewApp


class BacklogConfig(Section):
    """The backlog pass."""

    per_run: int = Field(
        4,
        ge=1,
        le=8,
        description="Items decided in one run while no more is open than the goals "
        "allow. It rises with how far over they are.",
    )
    revisit_days: int = Field(
        14,
        ge=1,
        description="Days before a decided item is looked at again, even if nothing "
        "about it changed. It shrinks with how far over the goals are.",
    )
    close_toward_goal: bool = Field(
        True,
        description="While more is open than the goals allow, close what nothing "
        "shows is needed now.",
    )
    reopen_pull_requests: bool = Field(
        False,
        description="Reopen closed pull requests, by assigning their author or because "
        "someone replied. Off until a maintainer turns it on; issues still reopen.",
    )


class BurstConfig(Section):
    """When one person opens so much at once that triage holds it."""

    # The search lookup returns one page of 100, so the limit must stay below it.
    max_items: int = Field(
        5, ge=1, le=99, description="Issues and pull requests triaged per person."
    )
    window_hours: int = Field(
        24, ge=1, le=168, description="The hours that limit covers."
    )


class FixBatchConfig(Section):
    """What the maintainer put on hold."""

    parked: dict[int, str] = Field(
        default_factory=dict,
        description="Issues and pull requests the maintainer said no or not yet to, with why. They "
        "are never raised again.",
    )


class MemoryConfig(Section):
    """Search over past issues, pull requests and comments."""

    mode: Switch = Field("off", description="Whether triage uses it.")
    namespace: str = Field(
        "fastmcp-triage-memory-v1", description="The turbopuffer index."
    )
    region: str = Field("aws-us-east-1", description="Where the index lives.")
    embed_model: str = Field(
        "openai/text-embedding-3-small", description="The model that embeds the text."
    )
    # On past duplicates it took top-five recall from 70% to 80% and the #1 hit from
    # 34% to 53%.
    rerank_model: str | None = Field(
        "voyage/rerank-3-lite", description="Reorders the hits. Null turns it off."
    )
    top_k: int = Field(5, ge=1, le=10, description="Hits given to the assess agent.")


class MemoryServerConfig(Section):
    """The MCP server agents reach triage memory and work claims through."""

    url: str | None = Field(None, description="Its address.")


class WorkConfig(Section):
    """Work claims, so two agents don't work on the same item."""

    mode: Switch = Field("off", description="Whether triage claims what it works on.")


class VouchConfig(Section):
    """The contributor graph: who triage trusts, and who it is careful with."""

    mode: Switch = Field("off", description="Whether triage uses it.")
    pds: str | None = Field(None, description="The server its records live on.")
    authority: str | None = Field(None, description="The DID of the account it is on.")
    handle: str | None = Field(None, description="That account's handle.")
    orgs: dict[str, Tier] = Field(
        default_factory=dict,
        description="GitHub organizations by how close they are to the project "
        "(`maintainer`, `mcp-spec`, `mcp-host`, `downstream` or `other`).",
    )
    refresh_per_run: int = Field(
        100, ge=0, le=1000, description="Affiliation lookups in one sync."
    )
    # What a record must show before triage vouches. Write access is enough on its own;
    # everyone else needs all of these.
    min_merge_weeks: int = Field(
        3, ge=1, description="Weeks with a merge before triage vouches for someone."
    )
    min_span_days: int = Field(
        30, ge=0, description="Days from their first merge to their last, as well."
    )
    burst_per_day: int = Field(
        15, ge=1, description="Items opened in one day that count as a red flag."
    )
    prebaked_minutes: int = Field(
        10,
        ge=0,
        description="A pull request this soon after the person's own issue is a red "
        "flag.",
    )
    fast_follow_hours: int = Field(
        6,
        ge=0,
        description="A pull request this soon after someone else's issue is a red flag.",
    )
    assess_per_run: int = Field(
        40, ge=0, le=500, description="People assessed in one sync."
    )
    skeptical_days: int = Field(
        180, ge=1, le=730, description="Days triage stays careful after a red flag."
    )
    burst_skeptical_days: int = Field(
        30, ge=1, le=365, description="The same after a burst."
    )


class WaitingConfig(Section):
    """The Slack message when a real person is waiting for a maintainer's answer."""

    mode: Switch = Field("off", description="Whether triage looks for them.")
    slack_block: str | None = Field(
        None, description="The Slack Webhook block it posts through."
    )
    mention: str | None = Field(
        None,
        pattern=r"^[UW][A-Z0-9]+$",
        description="The Slack member ID it notifies.",
    )

    @model_validator(mode="after")
    def can_reach_someone(self) -> WaitingConfig:
        if self.mode == "on" and not (self.slack_block and self.mention):
            raise ValueError("needs slack_block and mention")
        return self


class Settings(BaseModel):
    model_config = ConfigDict(frozen=True)

    github_writes: GitHubWrites = GitHubWrites()
    pr_review: PrReviewConfig | None = None
    backlog: BacklogConfig = BacklogConfig()
    burst: BurstConfig = BurstConfig()
    fix_batch: FixBatchConfig = FixBatchConfig()
    memory: MemoryConfig = MemoryConfig()
    memory_server: MemoryServerConfig = MemoryServerConfig()
    work: WorkConfig = WorkConfig()
    vouch: VouchConfig = VouchConfig()
    waiting: WaitingConfig = WaitingConfig()

    @property
    def reviewer(self) -> str:
        """The login the reviewer posts as."""
        slug = self.pr_review.app.slug if self.pr_review else "fastmcp-triage-reviewer"
        return f"{slug}[bot]"


def model_of(annotation: Any) -> type[BaseModel] | None:
    """The settings model behind a field's type, if it is one (`X` or `X | None`)."""
    for candidate in (annotation, *getattr(annotation, "__args__", ())):
        if isinstance(candidate, type) and issubclass(candidate, BaseModel):
            return candidate
    return None


SECTIONS: dict[str, type[BaseModel]] = {
    name: model
    for name, field in Settings.model_fields.items()
    if (model := model_of(field.annotation))
}


def read(raw: object) -> Settings:
    """The settings in `raw`, the variable's value."""
    found = {}
    for name, model in SECTIONS.items():
        value = raw.get(name) if isinstance(raw, dict) else None
        if value is None:
            continue
        try:
            found[name] = model.model_validate(value)
        except ValidationError:
            continue
    return Settings.model_construct(None, **found)


def load() -> Settings:
    from prefect.variables import Variable

    return read(Variable.get(VARIABLE, default={}))


# A renamed or removed setting, or a typo.
UNUSED = "does nothing, because triage has no setting by that name"


def problems(raw: object) -> dict[str, str]:
    """What is wrong with `raw`, by setting. It never quotes a value."""
    if not isinstance(raw, dict):
        return {VARIABLE: "isn't a JSON object, so every setting is at its default"}
    found = {}
    for name, value in raw.items():
        model = SECTIONS.get(name)
        if model is None:
            found[name] = UNUSED
            continue
        found |= dict.fromkeys(unknown(value, model, name), UNUSED)
        try:
            model.model_validate(value)
        except ValidationError as error:
            for path in {declared(e["loc"], model, name) for e in error.errors()}:
                found.setdefault(
                    path, f"is invalid, so all of {name} is at its default"
                )
    return found


def declared(loc: tuple[int | str, ...], model: type[BaseModel], path: str) -> str:
    """The setting an error is in. A key inside a mapping, like an org, isn't named."""
    if not loc or not (field := model.model_fields.get(str(loc[0]))):
        return path
    path = f"{path}.{loc[0]}"
    nested = model_of(field.annotation)
    return declared(loc[1:], nested, path) if nested else path


def unknown(value: object, model: type[BaseModel], path: str) -> Iterator[str]:
    for key, inner in value.items() if isinstance(value, dict) else ():
        field = model.model_fields.get(key)
        if field is None:
            yield f"{path}.{key}"
        elif nested := model_of(field.annotation):
            yield from unknown(inner, nested, f"{path}.{key}")


def used(value: object, model: type[BaseModel] = Settings) -> object:
    """`value` without the keys nothing reads. A key inside a mapping, like an org,
    stays."""
    if not isinstance(value, dict):
        return value
    return {
        key: used(inner, nested)
        if (nested := model_of(model.model_fields[key].annotation))
        else inner
        for key, inner in value.items()
        if key in model.model_fields
    }


def page() -> str:
    """`docs/settings.md`: every setting, its default and what it does."""
    lines = [
        "<!-- Written by `python -m flows.settings`. Edit flows/settings.py. -->",
        "",
        "# settings",
        "",
        f"Triage reads these from the `{VARIABLE}` variable on Prefect Cloud, a JSON",
        "object with one key per section. Every run reads it again, so a change needs no",
        "deploy. The health check reports a key that isn't here or a value that isn't",
        "allowed, and a section with a mistake runs on its defaults. A deploy removes the",
        "keys that aren't here.",
        "",
        "How many open issues and pull requests are okay is in",
        "[`.github/goals.json`](../../goals.json), and each job's schedule is in",
        "[jobs.toml](../jobs.toml).",
    ]
    for name, model in SECTIONS.items():
        lines += [
            "",
            f"## {name}",
            "",
            " ".join((model.__doc__ or "").split()),
            "",
            "| key | default | what it does |",
            "| --- | --- | --- |",
            *rows(model, ""),
        ]
    return "\n".join(lines) + "\n"


def rows(model: type[BaseModel], path: str) -> Iterator[str]:
    for key, field in model.model_fields.items():
        if nested := model_of(field.annotation):
            yield from rows(nested, f"{path}{key}.")
            continue
        default = field.get_default(call_default_factory=True)
        shown = "" if default is PydanticUndefined else f"`{json.dumps(default)}`"
        yield f"| `{path}{key}` | {shown} | {field.description} |"


if __name__ == "__main__":
    if sys.argv[1:] == ["used"]:
        json.dump(used(json.load(sys.stdin)), sys.stdout)
    else:
        DOCS.write_text(page())

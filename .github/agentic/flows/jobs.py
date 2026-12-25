"""The list of triage's jobs in `jobs.toml`, and the page written from it.

`python -m flows.jobs` rebuilds `docs/jobs.md`.
"""

from __future__ import annotations

import tomllib
from datetime import timedelta
from functools import cache
from pathlib import Path

from pydantic import BaseModel, ConfigDict, Field, model_validator

AGENTIC_DIR = Path(__file__).resolve().parents[1]
DOCS = AGENTIC_DIR / "docs/jobs.md"
GITHUB = "https://github.com/PrefectHQ/fastmcp"


class Job(BaseModel):
    """One job; `jobs.toml` says what each field means."""

    model_config = ConfigDict(extra="forbid", frozen=True)
    name: str
    flow: str | None = None
    workflow: str | None = None
    starts: str
    cron: tuple[str, ...] = ()
    late_after: timedelta | None = None
    does: str
    changes: str
    next: str = Field(min_length=1)

    @model_validator(mode="after")
    def runs_in_one_place(self) -> Job:
        if (self.flow is None) == (self.workflow is None):
            raise ValueError(f"{self.name} needs a flow or a workflow, not both")
        if self.late_after and not self.cron:
            raise ValueError(f"{self.name} can't be late without a schedule")
        return self

    @property
    def weekdays_only(self) -> bool:
        return bool(self.cron) and all(cron.split()[4] != "*" for cron in self.cron)


@cache
def jobs() -> dict[str, Job]:
    entries = tomllib.loads((AGENTIC_DIR / "jobs.toml").read_text())
    return {
        name: Job(
            name=name,
            late_after=timedelta(minutes=late) if late else None,
            **entry,
        )
        for name, entry in entries.items()
        for late in [entry.pop("late_after", None)]
    }


def page() -> str:
    """`docs/jobs.md`: every job, grouped by where it runs."""
    lines = [
        "<!-- Written by `python -m flows.jobs` from jobs.toml. Edit that file. -->",
        "",
        "# what runs",
        "",
        "Every job triage has, what starts it, what it may change, and who acts next. The",
        "settings in backticks are keys of the `fastmcp_triage_config` variable on Prefect",
        "Cloud, all listed in [settings](settings.md), unless the text says otherwise.",
    ]
    for title, field in (
        ("on Prefect Cloud", "flow"),
        ("on GitHub Actions", "workflow"),
    ):
        lines += ["", f"## {title}"]
        for job in jobs().values():
            runs = getattr(job, field)
            if runs is None:
                continue
            where = (
                f"[{runs}]({GITHUB}/actions/workflows/{runs})"
                if field == "workflow"
                else f"`{runs}`"
            )
            lines += [
                "",
                f"### {job.name}",
                "",
                job.does,
                "",
                f"- **runs as:** {where}",
                f"- **starts:** {job.starts}",
                f"- **changes:** {job.changes}",
                f"- **next:** {job.next}",
            ]
    return "\n".join(lines) + "\n"


if __name__ == "__main__":
    DOCS.parent.mkdir(exist_ok=True)
    DOCS.write_text(page())

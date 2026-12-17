"""A maintainer's vouch, skeptical, denounce or retract, written to the contributor graph.

Run `contributor-vouch` with the maintainer's own login as `by`. It checks that
`by` has write access to the repository and that `login` is a real GitHub
account, then appends one record. Nothing is posted anywhere public. Pass
`days` for an edge that runs out on its own, such as trust for one PR.

`contributor-reassess` runs triage's own assessment again for every merge author
in the repository, for after its rules change; only edges that come out
different are written.

This is a flow rather than a tool on the triage MCP server because triage
agents can call that server's tools, and only people decide denounces.
"""

from __future__ import annotations

from datetime import UTC, datetime, timedelta

from prefect import flow, get_run_logger
from prefect.variables import Variable

from flows.agentic_github import GitHub, can_write
from flows.agentic_labels import CONFIG_VARIABLE
from flows.agentic_stack_runtime import secret_sync
from flows.agentic_vouch import (
    PASSWORD_BLOCK,
    TRIAGE,
    VOUCH,
    Kind,
    SpaceStore,
    Store,
    vouch_config,
    vouch_record,
)


def maintainer_vouch(
    store: Store,
    read,
    login: str,
    kind: Kind,
    by: str,
    reason: str,
    evidence: list[int],
    now: datetime,
    expires: datetime | None = None,
) -> dict:
    if by.lower() == TRIAGE:
        raise ValueError("`by` must be a maintainer's login")
    if not can_write(read, by):
        raise ValueError(f"{by} has no write access to the repository")
    user = read(f"users/{login}")
    if not isinstance(user, dict) or "id" not in user:
        raise ValueError(f"No GitHub account {login}")
    record = vouch_record(
        user, kind, by, now, reason=reason, evidence=evidence, expires=expires
    )
    store.append(VOUCH, record)
    return record


@flow(name="contributor-reassess", log_prints=False)
def contributor_reassess() -> dict:
    from flows.agentic_memory import changed_since
    from flows.agentic_memory_sync import all_pages, writer
    from flows.agentic_vouch import sync_graph

    config = vouch_config(Variable.get(CONFIG_VARIABLE, default={}))
    if config.mode == "off":
        return {"skipped": "the contributor graph is off"}
    github = GitHub(secret_sync("fastmcp-triage-gh-token"))
    items = changed_since(
        lambda path: all_pages(github, path), datetime(2000, 1, 1, tzinfo=UTC)
    )
    result = sync_graph(
        SpaceStore(config, lambda: secret_sync(PASSWORD_BLOCK)),
        items,
        github.request,
        config,
        datetime.now(UTC),
        complete=True,
        maintainer=lambda login: writer(github, login),
        reassess=True,
    )
    get_run_logger().info("Contributor graph reassessed: %s", result)
    return result


@flow(name="contributor-vouch", log_prints=False)
def contributor_vouch(
    login: str,
    kind: Kind,
    by: str,
    reason: str = "",
    evidence: list[int] | None = None,
    days: float | None = None,
) -> dict:
    now = datetime.now(UTC)
    config = vouch_config(Variable.get(CONFIG_VARIABLE, default={}))
    store = SpaceStore(config, lambda: secret_sync(PASSWORD_BLOCK))
    store.ensure_space()
    github = GitHub(secret_sync("fastmcp-triage-gh-token"))
    record = maintainer_vouch(
        store,
        github.request,
        login,
        kind,
        by,
        reason,
        evidence or [],
        now,
        expires=now + timedelta(days=days) if days else None,
    )
    get_run_logger().info("%s: %s by %s", login, kind, by)
    return record

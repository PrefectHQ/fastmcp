"""Flows that keep the search index and the contributor graph current."""

from __future__ import annotations

from collections import defaultdict
from datetime import UTC, datetime

import httpx
from prefect import flow, get_run_logger
from prefect.client.orchestration import get_client
from prefect.client.schemas.filters import ArtifactFilter
from prefect.client.schemas.sorting import ArtifactSort
from prefect.variables import Variable

from flows.assessment import settled_key
from flows.github import CONFIG_VARIABLE, GitHub, can_write
from flows.memory import (
    REPOSITORY,
    SECRET_BLOCK,
    Index,
    PdsError,
    changed_since,
    lookback,
    memory_config,
    sync,
)
from flows.runtime import secret_sync
from flows.vouch import (
    PASSWORD_BLOCK,
    SpaceStore,
    sync_graph,
    vouch_config,
)

# Maintainers vouch, mark skeptical, denounce or retract on the contributor graph page
# (contributor_graph/main.py).
#
# `contributor-reassess` runs triage's own assessment again for every merge author
# in the repository, for after its rules change; only edges that come out
# different are written.


@flow(name="contributor-reassess", log_prints=False)
def contributor_reassess() -> dict:
    from flows.memory import changed_since
    from flows.vouch import sync_graph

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


# Keep the triage memory index current.
#
# `triage-memory-sync` runs every 30 minutes and re-indexes items GitHub reports
# as updated in the last two hours, so a missed run costs nothing. `backfill=True`
# indexes the whole repository (about four minutes). Both do nothing while
# `fastmcp_triage_config.memory.mode` is "off".

MAX_PAGES = 400  # 40,000 rows: all items, or all comments, with headroom


def all_pages(github: GitHub, path: str) -> list[dict]:
    result: list[dict] = []
    for page in range(1, MAX_PAGES + 1):
        separator = "&" if "?" in path else "?"
        batch = github.request(f"{path}{separator}per_page=100&page={page}")
        if not isinstance(batch, list):
            raise ValueError("Expected a GitHub collection")
        result.extend(batch)
        if len(batch) < 100:
            return result
    raise ValueError("GitHub collection exceeded the memory bound")


@flow(name="triage-memory-sync", log_prints=False)
def triage_memory_sync(lookback_hours: int = 2, backfill: bool = False) -> int:
    logger = get_run_logger()
    config = memory_config(Variable.get(CONFIG_VARIABLE, default={}))
    if config.mode == "off":
        logger.info("Triage memory is off in %s", CONFIG_VARIABLE)
        return 0
    github = GitHub(secret_sync("fastmcp-triage-gh-token"))
    index = Index(config, secret_sync(SECRET_BLOCK))
    since = datetime(2000, 1, 1, tzinfo=UTC) if backfill else lookback(lookback_hours)
    items = changed_since(lambda path: all_pages(github, path), since)
    if backfill:
        # One repository-wide listing instead of a request per item, which
        # would exhaust the token's hourly budget on a full backfill.
        threads: dict[int, list[dict]] = defaultdict(list)
        for comment in all_pages(
            github, f"repos/{REPOSITORY}/issues/comments?sort=created&direction=asc"
        ):
            threads[int(comment["issue_url"].rsplit("/", 1)[1])].append(comment)
        comments_of = threads.__getitem__
    else:

        def comments_of(number: int) -> list[dict]:
            return all_pages(github, f"repos/{REPOSITORY}/issues/{number}/comments")

    # A backfill would read one artifact per item; outcomes arrive on later syncs.
    written = sync(
        items,
        comments_of,
        index.replace,
        outcome_of=(lambda _: None) if backfill else settled_outcome,
    )
    logger.info("Indexed %d items updated since %s", written, since.isoformat())
    update_contributors(items, github, logger, complete=backfill)
    return written


def settled_outcome(number: int) -> dict | None:
    """The outcome triage last settled on for an item (flows.item.keep_settled)."""
    with get_client(sync_client=True) as client:
        found = client.read_artifacts(
            artifact_filter=ArtifactFilter(key={"any_": [settled_key(number)]}),
            sort=ArtifactSort.CREATED_DESC,
            limit=1,
        )
    data = found[0].data if found else None
    return data if isinstance(data, dict) else None


def writer(github: GitHub, login: str) -> bool:
    try:
        return can_write(github.request, login)
    except (RuntimeError, ValueError, OSError):
        return False


def update_contributors(
    items: list[dict], github: GitHub, logger, complete: bool = False
) -> None:
    """Feed the same items to the contributor graph (flows/vouch.py).

    The graph is a side job of this sync: if its space is unreachable, the
    memory index is still current and the next run catches up.
    """
    config = vouch_config(Variable.get(CONFIG_VARIABLE, default={}))
    if config.mode == "off":
        return
    try:
        store = SpaceStore(config, lambda: secret_sync(PASSWORD_BLOCK))
        result = sync_graph(
            store,
            items,
            github.request,
            config,
            datetime.now(UTC),
            complete=complete,
            maintainer=lambda login: writer(github, login),
        )
    except (PdsError, httpx.HTTPError, ValueError, OSError) as error:
        logger.warning("Contributor graph not updated: %s", type(error).__name__)
        return
    logger.info("Contributor graph: %s", result)

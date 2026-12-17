# FastMCP triage

This directory is the automation that triages FastMCP's issues and pull requests. It runs
on Prefect Cloud in the `prefect-technologies/fastmcp-oss` workspace, where every run
checks out a pinned commit of this repository.

Triage reads each new issue and outside pull request, tries to reproduce bugs, runs a
contribution's tests before and after the change, and has a second model try to refute
every conclusion before anything is posted. On GitHub it adds labels, posts comment-only
reviews, assigns authors whose fixes hold up, and closes old items only when the close
points at something anyone can check. It never merges. Anything it isn't sure about
waits for a maintainer.

## What runs

| Job | When |
|---|---|
| Intake, which assesses and reviews issues and outside PRs | an issue or ready PR changes |
| PR review, an adversarial review of maintainer PRs | each new head of a ready PR |
| Follow-through, which restarts anything that was dropped | hourly |
| Backlog pass, which brings old items to an end state | hourly |
| Health check, which reports anything that stopped | hourly |
| Digest of what waits on a maintainer | 8am Chicago, and every three hours |
| Audit of triage's own decisions | 7am Chicago |
| Sweep, which closes items a maintainer labeled `sweep:close` | Mondays, and daily |
| Memory sync of the search index | every 30 minutes |
| Usage stats for the status page | daily |

GitHub Actions do the rest. `require-issue-link.yml` closes outside PRs whose author isn't
assigned to the issue, the labelers add type and `lang:` labels, and `triage-floor-feed.yml`
publishes open work to the [triage floor](https://sites.wisp.place/prefect.io/triage-floor/).

## Where the code is

| File | What it holds |
|---|---|
| `flows/triage.py` | intake, the batch controller, and author assignment |
| `flows/assessment.py` | assessing a batch, reusing earlier outcomes, and posting reviews |
| `flows/verification.py` | running a PR's tests on its base and head |
| `flows/sandbox.py` | the unprivileged process verification runs in |
| `flows/pr_review.py` | the maintainer PR reviewer |
| `flows/followup.py` | follow-through, the health check, and the sweep |
| `flows/backlog.py`, `digest.py`, `audit.py` | the three scheduled plans |
| `flows/plans.py` | the plans and agent output models; `python -m flows.plans` rebuilds them |
| `flows/github.py` | GitHub access, labels, and what an event means |
| `flows/runtime.py` | config, secrets and plan versions from Prefect Cloud |
| `flows/memory.py` | work claims and memory search, behind `memory_server.py` |
| `flows/vouch.py`, `contributors.py` | the contributor graph |
| `flows/stats.py` | downloads and GitHub counts |

Each module's docstring explains how its part works.

## Configuration

The Prefect Variable `fastmcp_triage_config` is read on every run, so changes need no
deploy. Its `github_writes` key turns labels, assignments, sweep closes and backlog writes
on, off or to a dry run, each on its own. Reviews post whenever a reviewer app is set.

## Checks and deploys

From this directory, with no Cloud credentials:

```sh
uv sync --locked
uv run ruff check . && uv run ruff format --check . && uv run ty check
uv run pytest -q
```

Merging doesn't deploy. Run the [Deploy agentic triage](../workflows/deploy-agentic.yml)
workflow to deploy the tip of `main`, or pass an older commit as `ref` to roll back. It
registers the deployments, publishes any plan that changed, and repins both triage
automations in one go.

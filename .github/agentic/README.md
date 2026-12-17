# FastMCP triage

This directory holds the automation that triages FastMCP's issues and pull requests.
It runs on Prefect Cloud, in the `prefect-technologies/fastmcp-oss` workspace, where
each run checks out a pinned commit of this repository and runs the flows here. It's
its own Python 3.12 project, so Prefect never becomes a FastMCP dependency.

Triage reads every new issue and pull request from outside contributors. It tries to
reproduce reported bugs, runs a contribution's tests against the code before and after
the change, and has a second model try to refute each conclusion before anything is
posted. What reaches GitHub is a label, a short review from the triage app, or an
assignment. Triage closes old backlog items only when the close points at something
anyone can check, and it never merges. Everything else becomes a next step for a
maintainer, and when triage isn't sure, it holds.

## What runs

| Job | When | What it changes on GitHub |
|---|---|---|
| `cloud-triage-intake`, which hands batches to `cloud-stack-batch` | an issue changes, or a ready PR that references an issue changes, and the sender has no write access | area, `lang:` and `needs:triage` labels, a comment-only review, and assigning the author of a gate-closed PR whose fix holds up |
| `cloud-pr-review` | each new head of a ready maintainer PR into `main` or a `release/` branch | a comment-only review of that head |
| `cloud-triage-follow-through` | hourly | nothing itself; it restarts intake and reviews that were dropped |
| `fastmcp-stack-backlog` (plan) | hourly | closes and assignments that a second model upheld, at most three a run |
| `cloud-triage-health` | hourly | nothing; Slack on weekdays |
| `fastmcp-stack-digest` (plan) | 8am Chicago, and a check every three hours | nothing; Slack |
| `fastmcp-stack-audit` (plan) | 7am Chicago | nothing; Slack |
| `cloud-triage-sweep` | Mondays 8am Chicago, and daily | closes items a maintainer labeled `sweep:close` |
| `cloud-triage-memory-sync` | every 30 minutes | nothing; it keeps the search index of past issues current |
| `fastmcp-stats` | daily | nothing; it records downloads and GitHub counts for the status page |
| `contributor-vouch` | when a maintainer runs it | nothing; it records a vouch in the contributor graph |

The jobs are deployments in `prefect.yaml`, except the three marked (plan), which are
scheduled plans built from `code-plans/`. Event automations in the workspace start
intake and `cloud-pr-review`, and others post failures and finished intakes to Slack.

A few GitHub Actions do the rest. The issue-link gate (`require-issue-link.yml`) closes
outside PRs whose author isn't assigned to the issue they fix and reopens them on
assignment. Issues labeled `prs welcome` and people a maintainer vouched for are
exempt. `label-issue-type.yml` and `label-pr-type.yml` add type and `lang:` labels.
`approve-contributor-ci.yml` approves CI on fork PRs that don't touch `.github/`.
`triage-floor-feed.yml` publishes open work to the
[triage floor](https://sites.wisp.place/prefect.io/triage-floor/).
`agentic-checks.yml` tests this directory and `deploy-agentic.yml` deploys it.

## How an item moves

Intake skips events from anyone with write access, so maintainers' own activity and
their agents' don't start triage. For everyone else it collects the issue, linked PRs
and comments, then the connected triage plan (`flows/agentic_triage_plan.py`) assesses
each issue and, for bugs, tries to reproduce them. The batch runs an outside PR's
changed tests on its base and head (`flows/agentic_pr_verification.py`). Every outcome
meant for the public then goes through a reviewer that applies
`.agents/skills/adversarial-review/SKILL.md` from the pinned commit, and only what it
accepts is posted. Someone who opens more than five issues and PRs in a day gets
`needs:triage` on each instead, and follow-through works through them a few at a time.

When a reviewed fix sits behind a PR the gate closed, intake assigns its author
(`flows/agentic_assign.py` lists the checks) and the gate reopens the PR. GitHub won't
assign someone who never commented on the issue, so then intake reopens the PR with
the gate's `bypass-issue-check` label, as a maintainer would.

Most of what happens after a hand-off, like a maintainer assigning an issue or a
reporter answering, doesn't start an intake. Follow-through checks every issue labeled
`needs:triage` and every issue an outside PR says it fixes, and re-runs intake on the
ones that changed since triage last saw them. It also starts a review for any ready PR
head that has gone an hour without one. Removing `needs:triage` by hand clears the
hand-off for good.

The backlog plan (`flows/agentic_backlog_pass.py`) brings old items that stopped
changing to an end state, four an hour, longest-waiting first. One model picks a
verdict and a second applies the adversarial-review skill to refute it. Only upheld
closes of duplicates, replaced or already-fixed items and long-idle unlinked PRs, and
upheld assignments, are carried out, each re-checked against GitHub right before. It
skips bots, anything a maintainer opened or someone has claimed, security work, and
items labeled
`breaking change`, `high-priority` or `proposal`. Merges, takeovers and questions go to
a list for the maintainer.

The sweep lists inactive outside items in Slack every Monday and labels nothing. A
maintainer adds `sweep:close` to the ones that should go, and the daily run closes them
once the label has sat for 48 hours without a comment from a person.

Every assignment or close triage makes on its own is saved as a
`fastmcp-triage-decision` artifact. The morning audit follows each one to its outcome
(merged, reverted, reopened, unassigned) and rates it, so a maintainer can see when
triage gets something wrong. The hourly health check looks for anything that silently
stopped, such as a job that didn't run, a failed or degraded run, or an outside issue
with no triage record. The digest tells the maintainer what's waiting on them.

## Where every open item stands

`scripts/triage_floor_queue.py` at the repository root puts every open issue and PR in
exactly one group that says who acts next, and the triage floor shows each group with
how long its items have waited. Groups that belong to triage (needs a repair, never
assessed, no record at all, PR unreviewed) are drained by follow-through. Groups that
belong to a maintainer or contributor wait on that person, and the health check and
digest say which have waited too long.

## Configuration

The Prefect Variable `fastmcp_triage_config` is read on every run, so changing it
needs no deploy. `github_writes` gates labels, assignments, sweep closes and backlog
writes with "off", "dry_run" or "on", either once for all of them or per feature
(`labels`, `assign`, `sweep`, `backlog`); the default is "dry_run". It doesn't gate
reviews: those post whenever a reviewer app is configured. It also holds the sweep and backlog settings, the `burst`
limit, `memory` and `work` switches, the contributor graph settings under `vouch`, and
the plan and app pins for the PR reviewer and the scheduled plans. Writes go out as the
triage GitHub App.

## Claims and memory

Agents claim an issue, PR or deploy through the triage MCP server (`memory_server.py`)
before working on it, so interactive sessions and triage runs don't collide.
`claim_work` either says who holds the item or grants a 30-minute lease along with the
item's context, `report_progress` renews the lease, and `release_work` ends it with an
outcome. Claims are public atproto records on `fastmcp-triage.prefect.io`
(`flows/agentic_work.py`), and the triage floor draws them.

The same server searches an index of every past issue, PR and human comment. Triage
passes the closest matches to each assessment as leads for duplicates and earlier
decisions, never as findings on their own.

## Reviews on GitHub

Every review comes from a fresh check of the PR's current head and base and ends in
`no_findings`, `findings` or `inconclusive`. Each finding carries a stable id, so when
a new check finds the same findings with the same outcome, nothing is posted and the
earlier review stands. The reviewer loads its skills from the PR's base (from `main`
for a backport), so a PR can't change what judges it.

Contribution verification runs changed tests with the runner for their language, pytest
for Python and Vitest in `ts/` for TypeScript. Only a test that fails on the base and
passes on the head counts as proof of a fix. If any input file changes during the run,
every result is thrown out and the verdict is `evidence_needed`.

## Languages

`.github/languages.json` lists each library in the repository, with the paths it owns,
its tests and its testing skill. CI, the `lang:` labelers and triage all read it. Adding
a language means an entry there, a CI job, a testing skill and a runner in
`flows/agentic_pr_verification.py`, and the tests fail until each exists.

## Local checks

From this directory (needs `git`, `gh` and `jq`, no Cloud credentials):

```sh
uv sync --locked
uv run ruff check . && uv run ruff format --check . && uv run ty check
uv run pytest -q
```

To see what the backlog agents would read for some items, without writing anything:

```sh
uv run python -m flows.agentic_backlog_pass 6195 7283 --out /tmp/bundles
```

## Deploy

Merging doesn't deploy. Live automations run the `source_sha` pinned in their
parameters. Run the [Deploy agentic triage](../workflows/deploy-agentic.yml) workflow
from `main` to deploy its tip, or pass an older commit on `main` as `ref` to roll back.
It runs `bash scripts/agentic_stack.sh deploy`, which waits for triage runs in flight
to finish, registers the deployments, publishes the scheduled plans and repins
`source_sha` in both triage automations right away. Flows refuse to run when their
deployment version doesn't match the pin, so those steps stay back to back.

`deploy` refuses when a committed execution plan (`workflows/*.plan.json`) or
`stack-models.json` changed since the live commit. Then, from a clean checkout of the
new commit, rebuild the plans with `uv run python -m flows.agentic_stack_plans` and
`uv run python -m flows.agentic_triage_plan --output workflows/fastmcp-triage.plan.json`,
publish them, run `agentic_stack.sh register`, and update `source_sha` and the plan
versions in both automations. Rolling back across a plan change works the same way
from the older commit.

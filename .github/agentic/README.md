# Agentic maintenance

FastMCP's triage automation for Prefect Cloud. It's an isolated Python 3.12
project (Prefect is not a FastMCP dependency). Cloud workers fetch an immutable
`PrefectHQ/fastmcp` commit and run the flows here.

## What runs

| Job | Starts on | Uses a model | Writes to GitHub |
|---|---|---|---|
| `cloud-triage-intake` and `cloud-stack-batch` | an issue or ready PR event from someone without write access | yes (assess, reproduce, triage review) | area, `lang:` and `needs:triage` labels, review-app comments, assigns authors of gate-closed PRs the reviewer cleared |
| `cloud-pr-review` | each new head of a ready maintainer PR | yes | a comment-only review naming the head it judged |
| `cloud-triage-follow-through` | hourly | no | nothing; it restarts intake and reviews that were dropped |
| `cloud-triage-health` | hourly | no | nothing; Slack on weekdays |
| digest plan (`fastmcp-stack-digest`) | 8am Chicago, plus a check every three hours | yes | nothing; Slack |
| audit plan (`fastmcp-stack-audit`) | 7am Chicago | yes | nothing; Slack |
| backlog plan (`fastmcp-stack-backlog`) | hourly | yes (decide, then challenge) | under `github_writes.backlog`: closes of duplicates, replaced or already-fixed items and idle unlinked PRs, and assignments, each upheld by the challenger; everything else is recorded for a maintainer |
| `cloud-triage-sweep` | Mondays, and daily for closes | no | closes items a maintainer labeled `sweep:close` |
| `cloud-triage-memory-sync` | every 30 minutes | no | nothing; the search index |

The GitHub Actions side is separate: the issue-link gate (`require-issue-link.yml`) closes
outside PRs without an assigned issue and reopens them on assignment. When intake's reviewer
finds a gate-closed PR a sound fix and proposes assigning its author, intake assigns them
itself (`flows/agentic_assign.py` lists the checks), and the gate reopens the PR. GitHub
won't assign someone who never commented on the issue, so then intake reopens the PR with the
gate's `bypass-issue-check` label, as a maintainer would. Anything it holds stays a
maintainer's next step. A PR the gate closes counts as a change to its issue, so
follow-through triages the issue again within the hour. The type labelers label
new items, `approve-contributor-ci.yml` approves fork CI that doesn't touch `.github/`, and
`triage-floor-feed.yml` publishes the floor.

### Where every open item stands

`scripts/triage_floor_queue.py` puts every open issue and PR in exactly one group that says who
acts next, and the triage floor shows those groups with how long each item has waited. That list
is the state of triage; the jobs above exist to move items out of it. Groups owned by triage are
drained without a person: `repair` and `not-assessed` by follow-through re-running intake, `lost`
(no record at all) by follow-through's backfill, and `pr-unreviewed` by follow-through starting
the reviewer. Groups owned by a maintainer or contributor wait on that person, and the health
check and digest say which have waited too long.

Two event automations (`fastmcp-triage-on-github-issue` and `-pr`) start
`cloud-triage-intake` when an issue changes or a ready PR that references an issue
changes. Intake collects bounded GitHub evidence and hands a batch to
`cloud-stack-batch`. The connected triage plan (`flows.agentic_triage_plan`)
assesses each item and, on the reproduce branch, reproduces the report. The batch then
verifies existing contributions through `cloud-contribution-verification` itself (a
DeploymentNode in the plan can't wait on the assessment), and sends every
public-facing outcome through the Sol `triage_review` node, which loads
`.agents/skills/adversarial-review/SKILL.md` from the pinned revision.
The batch records the outcome, and accepted reviews are posted as
COMMENT reviews by the triage review app. Triage labels each assessed issue with its area
and, when the outcome waits on a person, `needs:triage` (`flows/agentic_labels.py`). It never
starts a closing clock on its own: asking the reporter for a reproduction (`needs MRE`) or
flagging a duplicate (`potential-duplicate`) is recorded as the issue's next step for the
digest, and a maintainer decides. When triage isn't sure, it holds. Nothing in this path
assigns, closes or merges.

An intake that hands an issue to a person is not the end of it. Most of what follows
doesn't look like an event the automations take: a maintainer assigns the issue, the
issue-link gate (a bot) reopens the PR, the reporter answers in a comment, a contributor
pushes. `cloud-triage-follow-through` (`flows/agentic_followup.py`, hourly, no model) looks
at every open issue labeled `needs:triage` and every open issue an outside PR says it
fixes. When one has changed since triage last saw it (`fastmcp-triage-handled-<n>`, written
by every intake), or triage never saw it, or its last run failed on older code, it starts
the same intake an issue event would, with the issue automation's pinned parameters, at
most three per pass, changes after a hand-off before issues it has never seen. The same pass
starts `cloud-pr-review` on any ready PR head, a contributor's included, that has gone an hour
without a review (a dropped event, a failed run, or a PR the issue-link gate reopened), two tries
per head. It waits while an intake for the issue is still running and stops
after three runs on the same revision; those failures already raised the intake alert. A person removing `needs:triage` clears the hand-off: triage keeps
recording the issue's next step but never puts the label back.

`cloud-triage-sweep` (`flows/agentic_sweep.py`, no model) lists inactive outside issues and PRs
in Slack every Monday and labels nothing. A maintainer adds `sweep:close` to the ones that
should go; a daily run closes them once the label has been on for 48 hours with no comment from
a person.

The audit plan (`flows/agentic_audit.py`) looks for triage's own mistakes every morning
before the digest. It gathers the closing-clock labels and closures automation applied in the
last day, every automated write a person undid since, and every open item whose clock is still
running, and the `audit` agent judges each against the issue itself. It also follows every
decision triage carried out on its own in the last 30 days (each assignment is kept as a
`fastmcp-triage-decision` artifact with its evidence) to its outcome on GitHub: merged,
reverted, abandoned, unassigned by a person, or still open. The agent rates each decision
good, bad or unclear, so a maintainer can review them and tighten the guards when triage
gets played. Its report goes to Slack and the `fastmcp-triage-audit` artifact, which keeps the
verdicts next to the outcome counts and each decision's outcome; it writes nothing to GitHub.

The backlog plan (`flows/agentic_backlog_pass.py`) works through the open backlog a few
items an hour (`backlog.per_run`, default 4), longest-waiting first, skipping bots, security
work and items someone has claimed. Intake only runs when something changes, and most of the
backlog stopped changing long ago, so this is what brings old items to an end state. For each
item `gather` collects the body, every comment and review, linked issues and PRs (closed ones
too), CI on the head, the diff, triage's last next step and leads from triage memory. The
`backlog` agent picks one verdict (merge, take over, guide, close, assign, fix, decide, defer
or wait) under the maintainer's standing rules, and the `backlog_challenge` agent applies the
adversarial-review skill and tries to refute it. `deliver` records every verdict as a
`fastmcp-triage-disposition-<n>` artifact; an item comes up again when it changes or after
`backlog.revisit_days` (default 14). Only upheld closes that point at something checkable (a
duplicate, a replacement, a merged fix, or a draft or unlinked PR idle for 14 days) and
upheld assignments (with intake's checks) are carried out, at most three a run, each checked
against GitHub again right before it happens: the item hasn't changed since the evidence was
gathered, nobody else claimed it, a maintainer or bot didn't open it, and it isn't security
work, held back by its author, or labeled `breaking change`, `high-priority` or `proposal`.
Each write is a `fastmcp-triage-decision` artifact the audit follows; a reopen counts as an
overruled decision. Merges, takeovers, fixes and questions are never carried out: they're
listed for the maintainer in the `fastmcp-triage-backlog` artifact. Writes follow
`github_writes.backlog` and default to a dry run. To see what the agents would read for some
items without writing anything:

```sh
uv run python -m flows.agentic_backlog_pass 6195 7283 --out /tmp/bundles
```

`cloud-triage-health` (`flows/agentic_health.py`, hourly, no model) checks that nothing has
silently stopped or dropped out of view: every scheduled job ran, no triage run failed or ended
degraded, the issue-link gate and labelers started, every recent outside issue is labeled
`needs:triage` or has a triage record, every hand-off has a usable next step, and no outside PR
waits on a maintainer to approve its CI. The list is saved as the `fastmcp-triage-health`
artifact each hour for the weekday triage check to work from. Slack hears about each new
problem once, by name, on weekdays 8 to 5 Chicago time (night finds wait for the morning);
cleared problems aren't posted.

`cloud-pr-review` (`flows/agentic_pr_review.py`) adversarially reviews each ready maintainer PR
into `main` or a `release/` branch at its current head, which intake skips, and posts a comment-only review from the reviewer App
whose marker names the head and base it judged. Contributor PRs keep their review from the issue
lane. The reviewer's skills load from the PR's base (from `main` for a backport), so a PR can't
change what judges it. The
`fastmcp-pr-review-on-github-pr` automation starts it; the plan and App come from
`fastmcp_triage_config.pr_review`.

`cloud-triage-memory-sync` (`flows/agentic_memory_sync.py`, no model) keeps a turbopuffer index of
every issue, PR and human comment current, every 30 minutes. While `memory.mode` is "on", each
assessment gets the closest past issues and PRs as `related` evidence: leads for duplicates, prior
fixes and earlier decisions, never findings on their own. A lookup failure leaves `related` empty and
triage carries on. The key is the `turbopuffer-api-key` Secret block; run the flow once with
`backfill=true` to index the whole repository.

Agents claim work through the triage MCP server (`memory_server.py`, on Horizon) so interactive
sessions and triage runs don't step on each other: `claim_work` takes `issue:<n>`, `pr:<n>` or a
deploy name and either refuses with who holds it or grants a fenced 30-minute lease and the item's
context; `report_progress` renews it; `release_work` ends it with `pr`, `handed_back` (with a
reason) or `abandoned`. Claims are public atproto records on fastmcp-triage.prefect.io (`flows/agentic_work.py`),
the triage floor draws them, and the `work.activity` MCP event serves the log where fastmcp has the
events extension. With `work.mode` "on", the stack controller claims each item the same way and
skips items someone else holds. The server needs `WORK_ATPROTO_PASSWORD`; without it the tools
answer that claims are off.

The Prefect Variable `fastmcp_triage_config` holds `github_writes` ("off", "dry_run" or "on",
or per feature: `{"labels": "on", "assign": "on", "sweep": "dry_run"}`; default "dry_run"), the sweep
thresholds under `sweep`, `memory` (`{"mode": "on"}`; default off), and `work` (claims, `{"mode": "on"}`; default off). All are read on every run, so changing them needs no deploy.
Writes go out as the triage GitHub App, which needs Issues: write. Under `burst`, `max_items` (default 5) and
`window_hours` (default 24) slow triage down for anyone who opens more issues and PRs than that
in the window: their issues get `needs:triage` without an assessment, the hourly follow-through
pass triages them a few at a time, and Slack gets one line when they cross the limit.

Intake skips events sent by anyone with write access to the repository, so
maintainers' own edits and their agents' activity don't start triage. If the
permission lookup fails, triage runs anyway. When a finished intake leaves issues
for a maintainer (an existing PR to review, a decision, a proposed close or missing
repro info), it emits `fastmcp.triage.outcome` and the `fastmcp-triage-outcome`
automation posts one line per issue to Slack. Intakes with nothing to decide stay
quiet; failures go through the failure alert.

Each controller run retains its results as `<batch-id>-review-bins`:

```sh
bash scripts/agentic_stack.sh results CONTROLLER_RUN_ID
```

Role instructions come from `workflows/stack-skills.json` and are loaded at the
item's base revision by `scripts/load_fastmcp_skills.sh`. Agent roles get no
GitHub write credential.

### Scheduled plans with code nodes

The digest and the audit are execution plans with no deployment behind them: a
`gather` code node collects the state, the agent node decides what to say, and a
`deliver` code node posts it. A code node runs one function from this directory
(`gather_context`, `deliver`) in Prefect's sandbox, downloading the directory at
the deployed commit first, so the logic stays here and is tested like the flows.
`flows/agentic_code_nodes.py` builds the plans into `code-plans/*.json`, with their
schedules. Code nodes get no workspace credentials of their own; they run with the
`fastmcp-triage-code-nodes` service account's key from the
`fastmcp-triage-prefect-api-key` Secret block. Each deploy publishes these plans
with the deployed commit filled in and activates them, and a schedule always runs
the version active when it fires, so there is nothing to repin.

## Local checks

From this directory (needs `git`, `gh` and `jq`, no Cloud credentials):

```sh
uv sync --locked
uv run ruff check . && uv run ruff format --check . && uv run ty check
uv run pytest -q
```

`agentic-checks.yml` runs the same checks in CI.

## Languages

The repository ships more than one library (Python at the root, TypeScript in `ts/`).
`.github/languages.json` lists each one: the paths it owns, its test files and its testing
skill. CI's change detection, the `lang:` labelers in `label-pr-type.yml` and
`label-issue-type.yml`, and triage all read it (`flows/agentic_languages.py`). The
assessor names the libraries an issue is about, triage labels the issue `lang:<key>` when
nothing else has, the skills loader gives every testing skill to the roles that run tests,
and contribution verification runs the changed tests of the PR's language. Adding a
language means an entry there, a CI job, a testing skill, and a runner in
`flows/agentic_pr_verification.py`; tests fail until each exists.

## Contribution verification

Changed author tests run on baseline and head, with the runner for their language: pytest
under uv for Python, Vitest in `ts/` for TypeScript (after `npm ci` and a build, since the
suite's global setup runs the built CLI). When a PR changes tests in more than one
language, the first language with changed tests runs and the result says the others were
left to CI. Probes are Python tests. A module that only collects on
head is retained as `baseline_collection_incompatible`, with its collection
errors and output in the review summary. Without a standalone behavior probe,
verification returns `evidence_needed`; do not retry unchanged tests as an
environment outage or count an import error as a reproduced bug.

Supply a baseline-compatible test through the item's `verification_probes` to
repair the evidence. If author-module collection blocks the combined baseline
run, the verifier runs those probes separately on both revisions, reusing their
completed setup and limiting each probe run to 60 seconds. Author head results
remain separate; only completed failure-to-pass test transitions establish
`fixed_tests`. Source/probe/configuration files, Git metadata and installed dependency
files are fingerprinted before execution and checked before/after each run and
again before returning comparisons. Added, removed or modified inputs invalidate
all transitions and produce `evidence_needed`, with bounded changed-path diagnostics.
Both environments are prepared before author tests run; each test invocation gets
a fresh HOME, temporary directory and pytest cache. Bytecode writes and user-site
packages are disabled. These checks reject persistent contamination; they do not
turn execution of contribution code into a security proof or replace contract review.
Identical verification specs reuse the retained execution.

## Public review delivery

Every public review comes from a fresh check of the PR's current head and base, and carries an
outcome: `no_findings`, `findings` or `inconclusive`. Each finding has a stable id that stays the
same while the defect does and changes when its impact or the fix it needs changes. Before
posting, delivery compares the new review with the reviewer's latest one on that PR. When nothing
changed (same findings, same outcome), it posts nothing and records the skip with the revisions
it checked; the earlier review stays the record. A new, fixed or changed finding, or a new
severity, posts a new review, even on the same head. Wording doesn't count as a change. Older
reviews without finding ids, and edited, dismissed or inconclusive reviews, never justify a skip,
and a post whose response was lost is matched afterwards by head and body.

## Deploy

Merging does not deploy. Live automations run the `source_sha` pinned in their
runtime parameters. Run the [Deploy agentic triage](../workflows/deploy-agentic.yml)
workflow from main to deploy main's tip, or pass a commit on main as `ref`. It uses the
`PREFECT_API_KEY` repo secret against `prefect-technologies/fastmcp-oss` and runs:

```sh
bash scripts/agentic_stack.sh deploy
```

`deploy` validates the role plans, waits for no triage runs to be scheduled or in
flight, registers the deployments from `prefect.yaml`, publishes the scheduled
plans in `code-plans/` (`code-plans` does only that), and immediately repins
`source_sha` in both triage automations. Flows refuse to run when their deployment
version differs from the pinned `source_sha`, so those two steps stay back to back.
It is a no-op when the commit is already live.

`deploy` refuses when the execution plans or `stack-models.json` changed since the
live commit. Then, from a clean checkout of the new commit, rebuild the plans
(`uv run python -m flows.agentic_stack_plans`), publish them with the Agentic
Workflows tooling, run `agentic_stack.sh register`, and update `source_sha` and the
plan versions in both automations right away. If the alert template changed, re-run
`agentic_stack.sh alerts`.

The connected triage plan is committed as `workflows/fastmcp-triage.plan.json`, so
the same guard covers it; a test keeps that file in step with
`flows/agentic_triage_plan.py`. When it changed, rebuild it with
`uv run python -m flows.agentic_triage_plan --output triage.plan.json` (add
`--tier` only if the live runtime uses one), diff it against the active version of
the `runtime.triage_plan` flow, validate, publish it to that flow, and update
`runtime.triage_plan.version_id` in both automations.

## Roll back

Run the deploy workflow with the previous commit as `ref`. If the plans differ between
the two commits, roll back by hand: re-register from the previous commit and point
`source_sha` and the plan versions in both automations back.

<!-- Written by `python -m flows.settings`. Edit flows/settings.py. -->

# settings

Triage reads these from the `fastmcp_triage_config` variable on Prefect Cloud, a JSON
object with one key per section. Every run reads it again, so a change needs no
deploy. The health check reports a key that isn't here or a value that isn't
allowed, and a section with a mistake runs on its defaults.

How many open issues and pull requests are okay is in
[`.github/goals.json`](../../goals.json), and each job's schedule is in
[jobs.toml](../jobs.toml).

## github_writes

What triage may change on GitHub. `dry_run` records what it would have done. One value for the whole section (`"github_writes": "off"`) sets all four. Reviews aren't covered: `pr_review` and the intake automation's `publish_reviews` are.

| key | default | what it does |
| --- | --- | --- |
| `labels` | `"dry_run"` | Labels on issues. |
| `assign` | `"dry_run"` | Assigning the author of a fix the issue-link check closed, which reopens their pull request. |
| `ignore` | `"dry_run"` | Closing issues from people maintainers denounced. |
| `backlog` | `"dry_run"` | The backlog pass's closes, assignments, guidance, questions to reporters and duplicates. |

## pr_review

The pull request reviewer. Without this section it reviews nothing.

| key | default | what it does |
| --- | --- | --- |
| `plan.flow_id` |  | The flow the reviewer's plan is published to. |
| `plan.version_id` |  | Its live version. The deploy sets this. |
| `app.app_id` |  | The reviewer's GitHub App. |
| `app.slug` |  | Its name in its URL. |
| `app.private_key_block` |  | The Secret block that holds its private key. |

## backlog

The backlog pass.

| key | default | what it does |
| --- | --- | --- |
| `per_run` | `4` | Items decided in one run while no more is open than the goals allow. It rises with how far over they are. |
| `revisit_days` | `14` | Days before a decided item is looked at again, even if nothing about it changed. It shrinks with how far over the goals are. |
| `close_toward_goal` | `false` | While more is open than the goals allow, close what nothing shows is needed now. |

## burst

When one person opens so much at once that triage holds it.

| key | default | what it does |
| --- | --- | --- |
| `max_items` | `5` | Issues and pull requests triaged per person. |
| `window_hours` | `24` | The hours that limit covers. |

## fix_batch

The daily fix batch.

| key | default | what it does |
| --- | --- | --- |
| `parked` | `{}` | Pull requests the maintainer said no or not yet to, with why. They are never raised again. |

## memory

Search over past issues, pull requests and comments.

| key | default | what it does |
| --- | --- | --- |
| `mode` | `"off"` | Whether triage uses it. |
| `namespace` | `"fastmcp-triage-memory-v1"` | The turbopuffer index. |
| `region` | `"aws-us-east-1"` | Where the index lives. |
| `embed_model` | `"openai/text-embedding-3-small"` | The model that embeds the text. |
| `rerank_model` | `"voyage/rerank-3-lite"` | Reorders the hits. Null turns it off. |
| `top_k` | `5` | Hits given to the assess agent. |

## memory_server

The MCP server agents reach triage memory and work claims through.

| key | default | what it does |
| --- | --- | --- |
| `url` | `null` | Its address. |

## work

Work claims, so two agents don't work on the same item.

| key | default | what it does |
| --- | --- | --- |
| `mode` | `"off"` | Whether triage claims what it works on. |

## vouch

The contributor graph: who triage trusts, and who it is careful with.

| key | default | what it does |
| --- | --- | --- |
| `mode` | `"off"` | Whether triage uses it. |
| `pds` | `null` | The server its records live on. |
| `authority` | `null` | The DID of the account it is on. |
| `handle` | `null` | That account's handle. |
| `orgs` | `{}` | GitHub organizations by how close they are to the project (`maintainer`, `mcp-spec`, `mcp-host`, `downstream` or `other`). |
| `refresh_per_run` | `100` | Affiliation lookups in one sync. |
| `min_merge_weeks` | `3` | Weeks with a merge before triage vouches for someone. |
| `min_span_days` | `30` | Days from their first merge to their last, as well. |
| `burst_per_day` | `15` | Items opened in one day that count as a red flag. |
| `prebaked_minutes` | `10` | A pull request this soon after the person's own issue is a red flag. |
| `fast_follow_hours` | `6` | A pull request this soon after someone else's issue is a red flag. |
| `assess_per_run` | `40` | People assessed in one sync. |
| `merge_vouch_days` | `90` | Days one clean merge vouches for its author. 0 turns that off. |
| `skeptical_days` | `180` | Days triage stays careful after a red flag. |
| `burst_skeptical_days` | `30` | The same after a burst. |

## waiting

The Slack message when a real person is waiting for a maintainer's answer.

| key | default | what it does |
| --- | --- | --- |
| `mode` | `"off"` | Whether triage looks for them. |
| `slack_block` | `null` | The Slack Webhook block it posts through. |
| `mention` | `null` | The Slack member ID it notifies. |

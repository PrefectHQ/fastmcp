# FastMCP maintenance status

As of 2026-12-16T21:02:43Z. Generated twice a day by [maintenance-status](https://github.com/PrefectHQ/fastmcp/actions/workflows/maintenance-status.yml); machine-readable as [status.json](status.json). How the project is run: [Development guide](https://github.com/PrefectHQ/fastmcp/blob/main/docs/development/contributing.mdx#maintenance-and-automation).

| automation | state | last ok | runs on | cadence |
|---|---|---|---|---|
| [issue-link gate](https://github.com/PrefectHQ/fastmcp/actions/workflows/require-issue-link.yml) | ok | 2026-12-16 | github-actions | on each external PR change and each issue assignment |
| [contributor CI approval](https://github.com/PrefectHQ/fastmcp/actions/workflows/approve-contributor-ci.yml) | ok | 2026-12-16 | github-actions | every 30 minutes |
| [labeling](https://github.com/PrefectHQ/fastmcp/actions/workflows/marvin-label-triage.yml) | off | 2026-11-18 | github-actions | on each new issue or PR |
| [PR type labels](https://github.com/PrefectHQ/fastmcp/actions/workflows/label-pr-type.yml) | ok | 2026-12-16 | github-actions | on each new or edited PR |
| [issue type labels](https://github.com/PrefectHQ/fastmcp/actions/workflows/label-issue-type.yml) | degraded | 2026-12-16 | github-actions | on each new issue |
| [duplicate detection](https://github.com/PrefectHQ/fastmcp/actions/workflows/marvin-dedupe-issues.yml) | off | 2026-11-18 | github-actions | on each new issue |
| [auto-close](https://github.com/PrefectHQ/fastmcp/actions/workflows/auto-close-duplicates.yml) | ok | 2026-12-16 | github-actions | daily |
| [CI failure analysis](https://github.com/PrefectHQ/fastmcp/actions/workflows/marvin-test-failure.yml) | off | 2026-11-18 | github-actions | after each failed PR run |
| [maintainer commands](https://github.com/PrefectHQ/fastmcp/actions/workflows/marvin-comment-on-issue.yml) | degraded | 2026-12-16 | github-actions | on a maintainer's comment |
| [upgrade checks](https://github.com/PrefectHQ/fastmcp/actions/workflows/run-upgrade-checks.yml) | degraded | 2026-12-14 | github-actions | nightly |
| [release publishing](https://github.com/PrefectHQ/fastmcp/actions/workflows/publish-fastmcp-slim.yml) | ok | 2026-12-15 | github-actions | on each release |
| [docs deploy](https://github.com/PrefectHQ/fastmcp/actions/workflows/deploy-docs.yml) | ok | 2026-12-15 | github-actions | on each docs publication |
| [contributor queue](https://github.com/PrefectHQ/fastmcp/pulls?q=is%3Apr+is%3Aopen+label%3Amissing-issue-link) | ok | 2026-12-16 | github-actions | twice daily |

**Contributor queue:** 0 PRs waiting on assignment; the oldest has waited 0 days, and 0 have waited more than a week.

**Needs a maintainer's judgment:**

- whether to assign an external contributor, which reopens their gated PR
- merging, and marking agent-opened draft PRs ready
- changes to documented behavior or compatibility, and any API addition
- cutting a release, and its title and notes
- classifying and disclosing security reports

States: `ok` last run succeeded; `idle` nothing to do in the window; `degraded` last run failed; `off` disabled.

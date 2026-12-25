# FastMCP maintenance status

As of 2026-12-25T13:03:02Z. Generated twice a day by [maintenance-status](https://github.com/PrefectHQ/fastmcp/actions/workflows/maintenance-status.yml); machine-readable as [status.json](status.json). How the project is run: [Development guide](https://github.com/PrefectHQ/fastmcp/blob/main/docs/development/contributing.mdx#maintenance-and-automation).

| automation | state | last ok | runs on | cadence |
|---|---|---|---|---|
| [issue-link gate](https://github.com/PrefectHQ/fastmcp/actions/workflows/require-issue-link.yml) | ok | 2026-12-25 | github-actions | on each external PR change and issue assignment, plus hourly |
| [contributor CI approval](https://github.com/PrefectHQ/fastmcp/actions/workflows/approve-contributor-ci.yml) | ok | 2026-12-25 | github-actions | every 30 minutes |
| [PR labels and format](https://github.com/PrefectHQ/fastmcp/actions/workflows/label-pr-type.yml) | ok | 2026-12-25 | github-actions | on each new, edited or updated PR |
| [issue labels and format](https://github.com/PrefectHQ/fastmcp/actions/workflows/label-issue-type.yml) | ok | 2026-12-25 | github-actions | on each new or edited issue |
| [unanswered issues](https://github.com/PrefectHQ/fastmcp/actions/workflows/close-unanswered-issues.yml) | ok | 2026-12-25 | github-actions | daily, and on replies to issues it closed |
| [maintainer commands](https://github.com/PrefectHQ/fastmcp/actions/workflows/minimize-resolved-reviews.yml) | ok | 2026-12-25 | github-actions | on each PR review, and on a maintainer's `/tidy` comment |
| [upgrade checks](https://github.com/PrefectHQ/fastmcp/actions/workflows/run-upgrade-checks.yml) | degraded | 2026-12-14 | github-actions | nightly |
| [release publishing](https://github.com/PrefectHQ/fastmcp/actions/workflows/publish-fastmcp-slim.yml) | ok | 2026-12-22 | github-actions | on each release |
| [docs deploy](https://github.com/PrefectHQ/fastmcp/actions/workflows/deploy-docs.yml) | ok | 2026-12-22 | github-actions | on each docs publication |
| [contributor queue](https://github.com/PrefectHQ/fastmcp/pulls?q=is%3Apr+is%3Aclosed+is%3Aunmerged+label%3Amissing-issue-link+closed%3A%3E%3D2026-12-19) | ok | 2026-12-25 | github-actions | twice daily |

**Contributor queue:** the issue-link gate closed 60 PRs in the last 7 days that are still closed.

**Needs a maintainer's judgment:**

- whether to assign an external contributor, unless triage already did because its reviewer accepted their gate-closed fix
- merging, and marking agent-opened draft PRs ready
- changes to documented behavior or compatibility, and any API addition
- cutting a release, and its title and notes
- classifying and disclosing security reports

States: `ok` last run succeeded; `idle` nothing to do in the window; `degraded` last run failed; `off` disabled.

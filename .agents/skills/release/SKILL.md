---
name: release
description: Cut a FastMCP release end to end. Use when the maintainer says "cut a release", "prep a patch", "ship 4.x.y", or asks what a release would contain. Covers the notes preview, the title pun, the docs changelog PR that must land before the tag, the tag itself, the publish fan-out, and verifying gofastmcp.com actually deployed.
---

# Cutting a release

A release is a tag on the branch that owns the line: `<branch>` below is `main` for
the current major and `release/<major>.<minor>` or `release/<major>.x` for maintenance.
Notes are generated against that branch, but every changelog entry lands on `main`,
the only lineage gofastmcp.com/docs serves. Merging that docs PR drafts the release
(`draft-release.yml`); publishing the draft makes the tag. The tag triggers `Publish fastmcp-slim to PyPI`;
its success fans out to `fastmcp-tasks`, `fastmcp-events`, `fastmcp-remote`, and `fastmcp`, and the
`fastmcp` publish job opens the `published-docs` PR for stable release-triggered
publication when the release SHA is an ancestor of the default branch. Prereleases
do not open that PR. The slim job waits in the `pypi` environment for a required
reviewer; the publish workflows have no manual dispatch, so a release is the only
way to reach PyPI. Mintlify builds `docs/`
from `published-docs` at `https://gofastmcp.com/docs`; the separate
`PrefectHQ/gofastmcp-website` repository deploys its `main` to Vercel for the landing
page and `/docs` proxy. Two hand-maintained docs files mirror every release and must be on the
tagged commit, so the docs PR always lands first. PyPI releases are immutable; a bad
one gets a follow-up patch, never a re-tag.

## Security fixes

A fix for an unpublished advisory stays in the advisory's private fork until the
release that ships it is being cut. Land it on the release branch only as part of
that release, then publish the release and the advisory the same day. A security
fix merged to a public branch with no release behind it tells everyone where the
hole is while users still have no version to upgrade to. If the private fork is
broken and the fix has to go up as a public PR, open it only once the maintainer
has agreed to the release that ships it, and cut that release right after it merges.
This applies to every library the same way, with its own registry in place of PyPI: npm
for TypeScript, crates.io for Rust, the release tag for Go and Zig.

## Approvals

Nothing is published until the maintainer says to ship this version. That word covers
the rest of the release: publish the draft, approve the `pypi` deployment, merge the
docs PRs and publish the advisories, then report what is live. Ask again only if what
ships changes after they said it. Triage agents never get this skill.

Whenever a release still needs the maintainer to act (sign off on the title and notes,
publish a draft, approve the `pypi` deployment, merge a docs PR), send them the
direct link to that exact item: the specific release, pull request, or Actions run,
never a listing page such as the releases or Actions tab. Send it the moment the
item is waiting, along with one line on what approving it does.

## Procedure

1. **Preview what's in it.**

   ```bash
   git fetch origin && git log v<prev>..origin/<branch> --format='%h %s'
   gh api -X POST repos/PrefectHQ/fastmcp/releases/generate-notes \
     -f tag_name=v<new> -f target_commitish=<branch> -f previous_tag_name=v<prev> --jq .body \
     > /tmp/generated-notes.md
   uv run scripts/release_contributor_credit.py /tmp/generated-notes.md \
     > /tmp/contributor-credit.json
   ```

   Read the two most recent releases for voice: `gh release list -L 5`, then
   `gh release view <tag>` on each.

   **Review the scan's attribution candidates.** The helper batch-fetches metadata
   only for PRs in the generated notes. It suggests shared credit for human authors
   of the PR commits and final merged commit, plus issue reporters whose issues
   are closed by a maintainer PR, even when their co-author trailer is missing. Human co-authors
   are included even when the PR has no linked issue. It excludes known
   agent identities and bots; a GitHub `User` identity alone does not prove someone
   is human. Maintainer permission checks are reused across PRs.

   Apply the suggested entries to `/tmp/generated-notes.md`, for example
   `Fix issue #123 by @jlowin and @reporter in <PR URL>`. Check the flagged exceptions:
   unknown commit identities, missing reporter co-authorship, and issue closures
   that do not represent a contribution (such as administrative duplicate closure).
   Inspect individual PRs or issues only to resolve these discrepancies, rather than
   re-reading every PR. The helper is read-only; it does not change notes or decide
   who is a new contributor. Check prior contribution history only for people
   listed in `first_time_review`: added contributors and GitHub's first-time
   candidates. Earlier co-authorship and credited issue implementations count too.
   Add verified first-time contributors to `New Contributors` with the resolving
   PR link, and keep returning contributors in the shared change entries.

   **Update both contributor counts after attribution is complete.** Count distinct
   human GitHub accounts across the release entries for the total contributor count,
   and distinct accounts in the final `New Contributors` list for the first-time
   count. Count each person once across multiple PRs or roles, and exclude agents
   and bots. The helper's `total_contributors` is the proposed total; its
   `generated_first_time_count` is only the original baseline, not the final count.
   Resolve unknown identities and opt-outs before finalizing totals. Include the
   total contributor count in the release introduction. Include the first-time
   count only when it is greater than zero. For example, write `Thanks to our 12
   contributors, including 3 first-time contributors.` or `Thanks to our 3
   contributors.` when everyone has contributed before. Keep contributor totals
   and shared attribution consistent across the GitHub release and docs changelog.
   Follow [Contributor credit](../../../docs/development/contributing.mdx#contributor-credit),
   honor opt-outs, and deduplicate entries. Save the completed generated notes to
   `/tmp/generated-notes.md`.

   **Check the security advisory inbox.** Run
   `uv run .agents/skills/release/scripts/advisory_check.py v<new>` with a
   maintainer's `gh` login. Unpublished advisories are invisible to other tokens,
   which get an empty list instead of an error; the script exits 2 when it can't
   confirm the token sees them, and a release check from such a token has not
   happened. Put its counts in the release proposal: reports still waiting for a
   first read (review them with [review-security-report](../review-security-report/SKILL.md)
   before the next release, not this one), and drafts whose patched version this
   release reaches. The maintainer's go on the release covers publishing those
   drafts in step 7. Never put advisory ids or details in public text before
   publication.

2. **Classify and smoke before proposing anything.** For every user-facing entry in the preview, take the compatibility line from its review verdict (or write one per [review-pr](../review-pr/SKILL.md) step 4) and sort the release into: fixes only, tightening, loosening, new defaults, new capabilities, dependency floor changes. Run `uv run .agents/skills/release/scripts/compat_diff.py v<prev> origin/<branch>` for what changed about the installed surface: third-party requirements each install target no longer pulls in, newly pulls in, or re-pins, and names dropped from public `__all__`s. Labels and verdicts miss these: a dependency FastMCP stops installing breaks users who imported it without declaring it, even when no FastMCP API changed. Every line gets a sentence in the handwritten notes with what to do, or a stated reason it reaches no user. For each tightening, loosening, or new default, `search` the triage memory for past reports and reverts in that area, so the notes can name the setups that broke last time. Recommend patch or minor against the versioning policy in [releases](../../../docs/development/releases.mdx) and prior releases; the maintainer decides. Every tightening, loosening, and new default gets a sentence in the handwritten notes with its opt-out or workaround.

   Then build the wheels (`uv build --all-packages`), install them into a fresh venv outside the repository, and run a smoke script against them, kept at `scripts/smoke.py` in this skill's directory so each release extends the last one instead of rewriting it: a server and client over stdio and HTTP in both protocol eras, a proxy, the OAuth proxy flow, and the CLI. Add one probe per tightening or new default and run it against both the previous release from PyPI and the new wheels, so the notes describe observed behavior. A smoke failure stops the release; a smoke pass does not settle compatibility.

3. **Propose titles.** Titles are `v<version>: <pun>`, pun on the release's main
   theme from the release preview. Check prior titles with
   `gh release list --repo PrefectHQ/fastmcp --limit 60` to avoid repeats and keep
   the options on brand: two to four words, a familiar phrase bent toward the
   theme ("Cache Me If You Can", "Trust, but Proxy", "Come Back Any Time"),
   and a running family for a major's prereleases ("Fourst Contact", "Group
   Effourt"). Offer several; the maintainer picks. Draft the handwritten notes at the
   same time: one or two sentences for a patch that only fixes bugs, a short paragraph
   per area when a patch also tightens or changes defaults, narrative prose for a point
   release. Separate paragraphs with a blank line; `changelog_entry.py` keeps them, and
   the updates card gets the first paragraph plus the closing `Thanks to our N
   contributors` line. Lead a callout paragraph with bold text rather than a GitHub
   `> [!IMPORTANT]` alert, which the docs changelog does not render.
   The notes say what changed for users and what they need to do. Leave out how the
   release was made: test or CI runs, retries, smoke results, reverts, review rounds,
   and downstream projects by name. `changelog_entry.py` refuses an intro that reads
   as process history. Get sign-off on both before anything is pushed.

4. **Write the notes file** outside the repository (a temp directory), intro only.
   The release title is the heading, so the file has none.

   The changelog entry built from it and the completed `/tmp/generated-notes.md`
   becomes the GitHub release body, so the credit added in step 1 carries over.

5. **Docs entries.** Branch `docs/changelog-<new>` from `origin/main` (for every line) and insert
   both blocks (the last argument is the branch the notes are generated against):

   ```bash
   uv run .agents/skills/release/scripts/changelog_entry.py v<new> v<prev> "<pun>" /tmp/notes.md <branch> --release-notes /tmp/generated-notes.md
   ```

   Validate, and repeat until it reports no errors; a parse error names the file
   and line:col:

   ```bash
   cd docs && npx --yes mint@latest broken-links
   ```

   (`@latest` on purpose: the hosted Mintlify build is always current.) Commit,
   push, open the PR titled `docs: add v<new> changelog entries` with base
   `main` and a one-line body, and merge it once the triage reviewer has reviewed its latest commit. Branch policy needs `--admin` on a maintainer-driven release.
   The docs PR itself appears in the GitHub notes but not in the mirror; that is
   expected.

6. **Publish the draft.** The docs PR's merge runs `Draft release`, which turns the
   new changelog block into a draft release titled `v<new>: <pun>`, targeting the
   merge commit on `main`, or the head of `release/<major>.<minor>` (else
   `release/<major>.x`) when that branch exists. A draft has no tag and publishes
   nothing. The draft is pinned to that commit, so changes merged to `<branch>`
   afterwards are simply not in the release, and the notes still match what ships.
   Re-draft only when a later change must go out in this release: delete the draft,
   delete the entry blocks from both docs files, re-run the helper (it refuses to
   insert a label that already exists), and land that as a follow-up docs PR, which
   drafts again. Settle the title before the docs PR; a retitle also means a
   follow-up docs PR.

   Refresh contributor attribution and both temporary notes files along with the
   preview when new changes enter the release. The docs-only changelog PR can appear
   in the GitHub notes without appearing in its own mirror, as described above.

   Publish it with `gh release edit v<new> --draft=false` once the maintainer has said
   to ship. Until then, leave it a draft.

   `v<prev>` is the last stable tag on that branch, passed as `previous_tag_name` in
   the notes preview. The compare link at the bottom of the draft must
   read `v<prev>...v<new>`. Verify the published contributor entries and
   `New Contributors` list against the completed notes.

7. **Watch the fan-out.** The slim run is keyed to the tag; the others are
   `workflow_run` events on the default branch, so select them by workflow name.
   The slim run appears within a minute of the tag and waits for the `pypi` deployment
   to be approved. Approve it with the maintainer's `gh` login, taking the environment
   id from the GET:

   ```bash
   gh api repos/PrefectHQ/fastmcp/actions/runs/<run id>/pending_deployments
   gh api -X POST repos/PrefectHQ/fastmcp/actions/runs/<run id>/pending_deployments \
     -F 'environment_ids[]=<id>' -f state=approved -f comment="v<new>"
   ```

   If that login can't approve it, send the maintainer the run's own page,
   `https://github.com/PrefectHQ/fastmcp/actions/runs/<run id>`. The `fastmcp` run is queued the
   moment slim succeeds, so watch slim to completion first and the newest `fastmcp`
   run is the right one.

   ```bash
   gh run watch $(gh run list --event release --branch v<new> --limit 1 --json databaseId --jq '.[0].databaseId') --exit-status
   gh run watch $(gh run list --workflow "Publish fastmcp to PyPI" --limit 1 --json databaseId --jq '.[0].databaseId') --exit-status
   ```

   Confirm each package with `curl -fsS https://pypi.org/pypi/<pkg>/<new>/json | jq .info.version`;
   the unversioned endpoint lags a few minutes.

   If step 1 found drafts this release patches, publish them as soon as every
   fixed package is on the registry; don't wait for another go. A fix that is
   public in the repository and installable is a disclosed vulnerability, so a
   delay here leaves users exposed without the advisory that tells them to
   upgrade. Before publishing, check that each advisory names only the packages of
   one language (never PyPI and npm together), that its patched version is the one
   just released, and that the CVE is requested. Then report the advisory links.
   The same applies to every library: publish its advisories once the version is
   installable, from npm for TypeScript, crates.io for Rust, and the release tag for
   Go and Zig.

8. **Publish docs** (eligible stable releases from the default-branch lineage only;
   maintenance releases leave gofastmcp.com/docs on the current major). After a
   successful eligible `fastmcp` run, its last job has opened
   `Publish FastMCP v<new> docs` against `published-docs`:

   ```bash
   gh pr list --base published-docs --state open --json number,title
   gh pr merge <n> --merge --admin
   ```

   Before merging, apply the publication checks below to the PR's exact release
   tree; a later fix on `main` does not change an existing release candidate.
   Merging pushes `published-docs`, which runs the `Deploy docs` workflow: it asks
   Mintlify's admin API for a deployment of the tip and waits for the verdict.
   That run is the signal that the site changed; the merge alone proves nothing.

   ```bash
   gh run watch $(gh run list --workflow "Deploy docs" --branch published-docs --limit 1 --json databaseId --jq '.[0].databaseId') --exit-status
   ```

   A red run prints Mintlify's summary and logs; fix the cause on `main` and
   publish again. If Mintlify's queue is backed up (status.mintlify.com), the run
   waits up to 40 minutes; re-run it with
   `gh workflow run deploy-docs.yml --ref published-docs` once their incident clears.

   Verify through the markdown endpoints, which bypass the HTML edge cache:
   `curl -fsS https://gofastmcp.com/docs/changelog.md | grep -c "<pun>"`, and the same
   for `updates.md` and any page the release touched.

9. **Check new reports against it first.** For two weeks after a release, a report that touches a dependency, symbol, or behavior named in that release's compatibility sentences (step 2) is checked against that change before anything else. A confirmed regression gets a patch, and the next release's notes say what changed back.

## Publishing docs by hand

Used when a deploy failed and was fixed on `main`, or for a docs change outside a
release. The publication commit must match `main`'s tree exactly.

Before preparing the PR, apply the publication checks below to the selected main
tree. This publishes the entire tree, not just the changed page.

```bash
git fetch origin main published-docs
git checkout -b publish-docs-<topic> origin/published-docs
git read-tree -m -u origin/main && git commit -m "docs: publish main @ $(git rev-parse --short origin/main)"
git diff --quiet HEAD origin/main && echo "tree matches main"
git push -u origin publish-docs-<topic>
gh pr create --base published-docs --title "docs: publish main to published-docs (<what>)" --body "<one line>"
gh pr merge <n> --merge --admin
```

Then watch the `Deploy docs` run and verify the endpoints as in step 8.

## Publication checks

Invoking this skill or requesting documentation alone does not authorize a merge,
package release, docs publication, or infrastructure change. Use the maintainer's
explicit scope. Follow repository review policy unless the maintainer explicitly
authorizes an available admin merge; example flags alone do not grant permission.
An agent review is not an independent human GitHub approval.

Compare `docs/docs.json` in the actual publication candidate (the release SHA for
an automatic PR, selected main SHA for a manual PR) with `published-docs`. Preserve
`logo.href = https://gofastmcp.com`,
`seo.metatags.canonical = https://gofastmcp.com/docs`, and
`seo.organization.logo = https://gofastmcp.com/docs/assets/brand/wordmark.png`.
If missing, hold publication and reconcile the source and candidate through review.
A main-only fix does not repair an already generated release tree.

After Deploy docs succeeds, verify changed pages and their `.md` forms under
`/docs`, search, assets, and version switching. For routing changes also verify
old links redirect to one `/docs` prefix with queries and browser anchors intact,
production canonicals, and root `/mcp` initialization, tools/list, and read-only
search. Ordinary publication leaves domains and Mintlify's `/docs` base path alone.
Manual dispatch or rerunning an old Deploy docs run deploys the configured tip;
it does not restore that run's historical tree.

## Template: notes file for a patch

```
`ClientGroup` now reference-counts its context the way `Client` does, so entering a
connected group from a nested block or a concurrent task reuses the existing
connections instead of raising.
```

## Gotchas

- Every package the fan-out publishes needs its PyPI trusted publisher (workflow
  file and `pypi-fanout` environment) before its first release. A missing one
  fails that package's upload, and `fastmcp` then refuses to publish because its
  pinned extra would be uninstallable, after `fastmcp-slim` is already on PyPI.
- `--generate-notes` copies PR titles verbatim; a title containing `<1`, `{`, or `}`
  breaks MDX, and `__name__` renders as bold. `scripts/changelog_entry.py` wraps
  those in backticks; the validator in step 5 catches anything else.
- Mintlify's GitHub App also deploys on its own, but it only rebuilds files
  changed since the last commit it recorded, and it records commits it failed on
  or skipped. Only the `Deploy docs` run's verdict counts; its API-triggered
  deployment is what brings a page a skipped deploy left stale back in line.
- Always pass the last stable tag as `previous_tag_name` when generating notes;
  otherwise a prerelease tag can truncate the PR list. Don't replace the draft's
  body with `--generate-notes` at publication; that discards the added credit.
- Maintenance releases publish packages and notes but never repoint `published-docs`;
  their changelog entries go on `main`, in date order with the current line. Don't
  edit the maintenance branch's own `docs/changelog.mdx`.

## Check before finishing

Each of these prints a count above zero:
`curl -fsS https://pypi.org/pypi/fastmcp/<new>/json | grep -c '"version"'`,
`curl -fsS https://gofastmcp.com/docs/changelog.md | grep -c "<pun>"`,
`curl -fsS https://gofastmcp.com/docs/updates.md | grep -c "<pun>"`.

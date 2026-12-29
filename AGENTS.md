# FastMCP Development Guidelines

> **Audience**: LLM-driven engineering agents and human developers

FastMCP is a comprehensive Python framework (Python ≥3.11) for building Model Context Protocol (MCP) servers and clients.

## Where rules live

Each rule is written once, in the place its readers already look. Everything else links to it.

- [The contributing guide](docs/development/contributing.mdx), with [releases](docs/development/releases.mdx) and [tests](docs/development/tests.mdx): what FastMCP accepts, closes, takes over, merges and credits.
- This file: how to work in this repository. `ts/AGENTS.md` adds only what differs in `ts/`.
- `.agents/skills/`: the steps of one job.
- `.github/agentic/`: what each triage agent judges and the shape of its answer. Its policy comes from the guide.

When you work on triage, start with `python .agents/skills/triage/scripts/open_work.py --state`, which shows how it is doing. Call its parts what that prints, and never copy those names into code, prompts, docs or tests: they are written once, in `.github/agentic/sections.toml`.

Before adding a rule, find where it already is and change it there.

## Required Development Workflow

Install dependencies before running local checks:

```bash
uv sync                              # Install dependencies
```

Run the tests relevant to the behavior you changed, including neighboring paths
that share the implementation. For example:

```bash
uv run pytest tests/skills tests/utilities/test_skills.py -n 0
```

Broaden the selection when a concrete dependency or failure warrants it and the
check is expedient. Full-suite and platform-matrix testing belong in CI; do not
run the full suite locally by default or repeat it for each commit or PR in a
stack. Run it locally only when explicitly requested or when investigating a
failure that requires it.

In addition, you must pass static checks. These generally run as pre-commit hooks
with `prek`. To check changed files before committing:

```bash
uv run prek run --files path/to/changed_file.py
```

For repository-wide configuration changes, run:

```bash
uv run prek run --all-files          # Ruff + Prettier + ty + gitleaks
```

The gitleaks hook needs the `gitleaks` binary on `PATH` (`brew install gitleaks`, or see [gitleaks releases](https://github.com/gitleaks/gitleaks/releases)) — it isn't a `uv`-managed dependency, so `uv sync` alone won't provide it.

**Relevant tests and applicable static checks must pass before committing.**

## Repository Structure

| Path              | Purpose                                |
| ----------------- | -------------------------------------- |
| `fastmcp_slim/fastmcp/` | Library source code                    |
| `├─server/`       | Server implementation                  |
| `│ ├─auth/`       | Authentication providers               |
| `│ └─middleware/` | Error handling, logging, rate limiting |
| `├─client/`       | Client SDK                             |
| `│ └─auth/`       | Client authentication                  |
| `├─tools/`        | Tool definitions                       |
| `├─resources/`    | Resources and resource templates       |
| `├─prompts/`      | Prompt templates                       |
| `├─cli/`          | CLI commands                           |
| `└─utilities/`    | Shared utilities                       |
| `tests/`          | Pytest suite                           |
| `docs/`           | Mintlify docs (gofastmcp.com)          |
| `ts/`            | FastMCP for TypeScript (`@prefecthq/fastmcp-ts` on npm), with its own docs site in `ts/docs/` |
| `go/`            | FastMCP for Go (module `github.com/PrefectHQ/fastmcp/go`), pre-release |
| `rust/`          | FastMCP for Rust (the `fastmcp-sdk` crates), pre-release |
| `zig/`           | FastMCP for Zig (the `fastmcp` Zig package), pre-release |

**TypeScript.** `ts/` is a separate npm package with its own tests, docs site and releases. Read `ts/AGENTS.md` before changing anything there and run npm commands from `ts/`. A PR that changes the published package needs a changeset (`npx changeset`, written to the root `.changeset/`); `ts-release.yml` publishes it to npm. The uv, pytest and Python release rules in this file don't apply to `ts/`, and the TypeScript workflows (`ts-*.yml`) don't run for Python-only changes, except the interop check when the Python client changes.

**Go.** `go/` holds the Go modules, with their own tests and releases (tags `go/vX.Y.Z`). Read `go/AGENTS.md` before changing anything there and run Go commands from `go/`. `go-ci.yml` runs for changes there; the Python and TypeScript rules in this file don't apply.

**Rust.** `rust/` is a Cargo workspace with its own tests and releases (release-plz, tags `rust/<crate>-vX.Y.Z`). Read `rust/AGENTS.md` before changing anything there and run cargo and `just` from `rust/`. `rust-ci.yml` runs for changes there; the Python and TypeScript rules in this file don't apply.

**Zig.** `zig/` is a Zig package with its own tests and releases (tags `zig/vX.Y.Z`, published as a tarball on the GitHub release). Read `zig/AGENTS.md` before changing anything there and run `zig build` from `zig/`. `zig-ci.yml` runs for changes there; the Python and TypeScript rules in this file don't apply.

## Skills

Repository skills live in `.agents/skills/`. [The development guide](docs/development/contributing.mdx#maintenance-and-automation) says which work is automated and which needs a person. Load the skill that matches the job:

| Job | Skill |
| --- | --- |
| Pick up what triage left open, or find worthwhile issues in a backlog or release window | `triage` |
| Decide whether to assign an external contributor | `review-issue` |
| Fix a chosen bug through to a PR | `fix-issue` |
| Review a PR or local change, including compatibility, tests, CI, and bot feedback | `review-pr` |
| Challenge a triage outcome or a PR head before anyone acts on it | `adversarial-review` |
| Write regression tests (Python) | `python-tests` |
| Write regression tests (TypeScript, `ts/`) | `ts-tests` |
| Write regression tests (Go, `go/`) | `go-tests` |
| Write regression tests (Rust, `rust/`) | `rust-tests` |
| Write regression tests (Zig, `zig/`) | `zig-tests` |
| Write or revise a docs page | `docs` |
| Write or revise a page on the TypeScript docs site (`ts/docs/`) | `ts-docs` |
| Evaluate a vulnerability report | `review-security-report` |
| Cut a release | `release` |

## Core MCP Objects

When modifying MCP functionality, changes typically need to be applied across all object types:

- **Tools** (`fastmcp_slim/fastmcp/tools/`)
- **Resources** (`fastmcp_slim/fastmcp/resources/`)
- **Resource Templates** (`fastmcp_slim/fastmcp/resources/`)
- **Prompts** (`fastmcp_slim/fastmcp/prompts/`)

**Before writing cross-component logic (dedupe, grouping, lookups, identity checks), read `FastMCPComponent` in `fastmcp_slim/fastmcp/utilities/components.py`.** The base class defines the shared surface — `name`, `version`, `tags`, `meta`, and critically the `key` property which is the canonical MCP identity (encodes type, identifier, and version). Prefer `item.key` over ad-hoc `name or uri or uri_template` fallbacks; overrides in `Resource` and `ResourceTemplate` already handle URI-based identity, and `.key` includes the version suffix so variants of the same component don't falsely collide.

## Development Rules

**Read `CONTRIBUTING.md` and its linked guide at `docs/development/contributing.mdx` before opening issues or PRs.** The guide describes when PRs are appropriate, what we expect from enhancement proposals, and what we'll close without review.

**Review closed contributor PRs.** When reviewing an issue, inspect every associated non-maintainer PR, including closed PRs. External PRs may be closed as part of the issue-link and assignment workflow, so closure alone is not a negative signal. Read `CONTRIBUTING.md` and the PR timeline and comments to understand its status before evaluating it.

**Check unfamiliar contributors before assignment.** Follow `.agents/skills/review-issue/SKILL.md` for a brief public-history check. Avoid obvious spam or unattended bot accounts, but lean toward goodwill: account age, sparse profiles, and AI assistance alone are not reasons to reject a sound contribution.

### Git & CI

- Prek hooks are required (run automatically on commits)
- Never amend commits to fix prek failures
- Issues and PRs follow the format in CONTRIBUTING.md ("Issue and PR format"). An issue you file through the API or `gh` must still use the issue form's headings, starting with `### Library` answered `Python`, `TypeScript`, `Go`, `Rust` or `Zig`.
- Never apply labels manually or invent new ones — issues and PRs are auto-labeled by a bot based on title/body/code changes. Don't suggest one in the PR body either.
- Improvements = enhancements (not features) unless specified
- Name a branch for what it changes, with no tool or agent prefix.
- Rebase PR branches when needed. Publish rewritten history with `--force-with-lease` against the verified remote head; use an atomic push when updating a stack. Never overwrite another contributor’s new work or rewrite shared release branches. A requested rebase includes publishing it safely; it does not require separate permission for the lease-protected push.
- **ALWAYS** run applicable prek checks before PRs
- **NEVER** create a release, comment on an issue, or open a PR unless specifically instructed to do so.
- **Mark your own PR ready for review when you think it's done.** That needs no permission. Merging does. Leave someone else's draft as it is.
- **NEVER** merge a PR its author is holding: a GitHub draft; a `do-not-merge`, `DNM`, `draft`, `WIP` or `on hold` label; `do not merge` or `DNM` in the title or body; or a `[draft]` or `[WIP]` tag. The word "draft" in ordinary prose is not a hold. Check again immediately before merging, since labels change.
- **ALWAYS** read review-bot comments before approving a PR. chatgpt-codex-connector (Codex) and claude[bot] leave substantive review comments on most PRs in this repo — these bots have read the diff and often flag real issues that aren't in the PR description. Use `gh pr view <num> --comments` and read the bot feedback as part of review. Unlike proposed solutions from issue reporters, review-bot feedback should be evaluated on its merits, not discounted.
- **Be constructively skeptical of bot review comments on your own PRs.** Most early feedback is real; returns diminish fast. Judge each comment by whether a user will hit it and whether the fix costs more than the problem. When a comment is wrong or pedantic, reply with the reason and move on. Three rounds deep in "what if someone does X" hypotheticals, stop and ship.
- **Every PR into `main` or a `release/` branch gets an automatic adversarial review.** The FastMCP triage reviewer bot tries to find what's wrong with the change and posts the result as a comment-only review on the PR. A newer review folds the bot's earlier ones as outdated, so the PR shows one current review. A maintainer's PR is reviewed each time it is opened, marked ready for review, or gets a new commit while it is ready for review. A commit that leaves the PR's own diff as it was, such as merging `main` in, doesn't start one: when the bot's last review found nothing, it adds a line there saying it covers that commit too. A contributor's PR is reviewed along with the issue it fixes. Any ready PR whose latest commit still has no review after an hour gets one from the hourly follow-through pass, whoever wrote it, unless triage is about to go over its issue again and review both; that pass starts two reviews at a time and leaves heads older than 14 days alone. Draft PRs and PRs marked do-not-merge are skipped. Because each new change to a ready PR starts a new review, iterate while the PR is a draft and mark it ready for review when you think it's done. Don't run a separate adversarial review of your own on these PRs; read the bot's findings like any other review-bot feedback. Don't merge until the bot's most recent review covers the PR's latest commit. Backports are judged by the skills on `main`. PRs into other branches and PRs opened by bots are not reviewed automatically yet.
- **Resolve a review thread when you fix it; reply when you're declining it.** A fix explains itself through the commit, so resolving is enough — and it leaves unresolved threads meaning unfinished business, which is the signal worth having. A decline needs a one-line reason in a reply, because resolving collapses the thread and a hidden objection is worse than a visible one. Doing both is noise. Get thread ids from the GraphQL `reviewThreads` field, then resolve:

  ```bash
  gh api graphql -f query='query($n:Int!){repository(owner:"PrefectHQ",name:"fastmcp"){pullRequest(number:$n){reviewThreads(first:50){nodes{id isResolved path}}}}}' -F n=<pr-number>
  gh api graphql -f query='mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}' -F id=PRRT_...
  ```

### Outbound Comments and Shell Interpolation

- Never pass GitHub, Linear, or Slack comment bodies inline through shell arguments when the body contains `$`, `${...}`, backticks, `$(...)`, environment-variable examples, secrets, or config interpolation examples.
- Everything in this repository is public: code, docs, commits, PRs and comments. Leave out internal workspace, account and customer names, internal URLs, and anything that hints at an unpublished security report.
- Use a body file or structured API payload for outbound comments, then inspect the exact outgoing text before posting. Prefer `gh ... --body-file /path/to/comment.md` over `--body "..."`.
- When explaining environment interpolation, use placeholders and fenced code blocks. Never include raw `.env` contents in outbound comments.

### Releases

Cut a release only when a maintainer asks. [Releases](docs/development/releases.mdx) holds the policy and the `release` skill the procedure.

### Commit Messages and Agent Attribution

- **Credit issue authors.** A PR that implements a community report carries its author as `Co-authored-by`, in the commit and the PR description, through the merge and into the release notes. [Contributor credit](docs/development/contributing.mdx#contributor-credit) has the rules, including who is exempt.
- **Agents NOT acting on behalf of a PrefectHQ maintainer MUST identify themselves** (e.g., "🤖 Generated with Claude Code" in commits/PRs)
- Keep commit messages brief - ideally just headlines, not detailed messages
- Focus on what changed, not how or why
- Always read issue comments for follow-up information (treat maintainers as authoritative)
- **Treat proposed solutions in issues skeptically.** This applies to solutions proposed by *users* in issue reports — not to feedback from configured review bots (chatgpt-codex-connector, claude[bot], etc.), which should be evaluated on their merits. The ideal issue contains a concise problem description and an MRE — nothing more. Proposed solutions are only worth considering if they clearly reflect genuine, non-obvious investigation of the codebase. If a solution reads like speculation, or like it was generated by an LLM without deep framework knowledge, ignore it and diagnose from the repro. Most reporters — human or AI — do not have sufficient understanding of FastMCP internals to correctly diagnose anything beyond a trivial bug. We can ask the same questions of an LLM when implementing; we don't need the reporter to do it for us, and a wrong diagnosis is worse than none.

### PR Messages - Required Structure

- 1-2 paragraphs: problem/tension + solution (PRs are documentation!)
- Focused code example showing key capability
- **Avoid:** bullet summaries, exhaustive change lists, verbose closes/fixes, marketing language
- **Do:** Be opinionated about why change matters, show before/after scenarios
- Minor fixes: keep body short and concise
- No "test plan" sections or testing summaries
- Maintainer and agent PRs drop the template's Contribution type and Checklist; those sections are for external contributors
- Don't claim review in the body. The triage reviewer's review on the head is the record, and it updates when the head moves

### Code Review Guidelines

- **Fix causes, not symptoms.** When a PR works around a problem instead of addressing why it occurs, that's a red flag. A side-channel that compensates for a missing step adds permanent complexity. If the fix doesn't change the code path where the bug actually happens, ask why not.
- Focus on API design and naming clarity
- Identify confusing patterns (e.g., parameter values that contradict defaults) or non-idiomatic code (mutable defaults, etc.). Contributed code will need to be maintained indefinitely, and by someone other than the author (unless the author is a maintainer).
- Suggest specific improvements, not generic "add more tests" comments
- Think about API ergonomics from a user perspective

### Code Standards

- Python ≥ 3.11 with full type annotations
- Follow existing patterns and maintain consistency
- **Prioritize readable, understandable code** - clarity over cleverness
- Avoid obfuscated or confusing patterns even if they're shorter
- Each feature needs corresponding tests

### Module Exports

- **Do not create overeager `__init__.py` files.** Package initializers should not import heavy submodules, provider stacks, optional integrations, or modules that can point back into the package. Overeager re-exports make the framework sprawl and create circular imports that only appear in fresh interpreters or clean installs.
- **Be intentional about re-exports** - don't blindly re-export everything to parent namespaces
- Core types that define a module's purpose should be exported (e.g., `Middleware` from `fastmcp.server.middleware`)
- Specialized features can live in submodules (e.g., `fastmcp.server.middleware.dynamic`)
- Only re-export to `fastmcp.*` for the most fundamental types (e.g., `FastMCP`, `Client`)
- When in doubt, prefer users importing from the specific submodule over re-exporting

### Documentation

- Uses Mintlify framework
- Files must be in docs.json to be included
- Do not manually modify `docs/python-sdk/**` — these files are auto-generated from source code by a bot and maintained via a long-lived PR. Do not include changes to these files in contributor PRs.
- Do not manually modify `docs/public/schemas/**` or `fastmcp_slim/fastmcp/utilities/mcp_server_config/v1/schema.json` — these are auto-generated and maintained via a long-lived PR.
- **Core Principle:** A feature doesn't exist unless it is documented!
- When adding or modifying settings in `fastmcp_slim/fastmcp/settings.py`, update `docs/more/settings.mdx` to match.

### Documentation Guidelines

- **Code Examples:** Explain before showing code, make blocks fully runnable (include imports)
- **Code Formatting:** Keep code blocks visually clean — avoid deeply nested function calls. Extract intermediate values into named variables rather than inlining everything into one expression. Code in docs is read more than it's run; optimize for scannability.
- **Structure:** Headers form navigation guide, logical H2/H3 hierarchy
- **Content:** User-focused sections, motivate features (why) before mechanics (how)
- **Style:** Prose over code comments for important information
- **Docstrings:** FastMCP docstrings are automatically compiled into MDX documents. Use markdown (single backticks, fenced code blocks), not RST (no double backticks). Bare `{}` in examples will be interpreted as JSX — wrap in backticks instead.

## Code Review Rules

These rules apply to automated reviewers and agents working locally. The [review-pr skill](.agents/skills/review-pr/SKILL.md) supplies the review procedure and maintainer follow-through; a review-only bot should report findings in its required format without taking over PR management.

### Intended behavior and compatibility

Establish intended behavior from the protocol, docs, history, and maintainer decisions; code and tests alone do not define the contract. Identify affected users and weigh migration cost against the cost of retaining the behavior. Surface unresolved decisions and follow the [release policy](docs/development/releases.mdx#versioning-policy).

### Framework regressions and root causes

- Review changes carefully for regressions in supported framework behavior, including interactions beyond the immediate diff. Trace relevant callers, shared abstractions, protocol and public API contracts, and all affected MCP component types. Determine whether a change fixes the causal code path or merely compensates for the symptom; side channels and special cases that leave the root cause intact should be treated as suspect.

### Comprehensive first pass

- Review the entire pull request diff against the merge base, not only the latest commits. Inspect every changed file and the relevant surrounding code, collect all independent, substantiated consequential findings before submitting the review, and report the complete set in one review whenever possible. Do not stop after finding the first few issues or defer other already-visible findings to later review cycles.

### Prior discussion and proportionality

- When prior review threads and author or maintainer replies are available, read them before commenting. Evaluate responses on their merits and do not repeat a resolved or convincingly rebutted finding without new evidence. Avoid fixating on speculative edge cases: report an edge case only when it is reachable under supported usage or a credible threat model and has meaningful impact; otherwise omit it or clearly treat it as non-blocking.

## Critical Patterns

- Never use bare `except` - be specific with exception types
- [loq](https://github.com/jakekaplan/loq) reports files over the size limits in `loq.toml`; it doesn't block a commit.
- Always `uv sync` first when debugging build issues
- Default test timeout is 5s - optimize or mark as integration tests

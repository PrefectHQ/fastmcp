# Contributing to FastMCP

Identifying a real problem is often the most valuable contribution you can make to FastMCP. A clear issue with a reproducible bug or a concrete use case is a contribution on its own. If it leads to a merged change implemented by a maintainer, you receive contributor credit for that change.

Read the [contributing guide](docs/development/contributing.mdx) for accepted contributions, issue assignment, development setup, tests, and review expectations. The same guide is [published on gofastmcp.com](https://gofastmcp.com/development/contributing).

Docs changes follow [What belongs in the docs](docs/development/contributing.mdx#what-belongs-in-the-docs): pages answer questions users ask while building with FastMCP, and marketing or comparison content goes on the blog.

## Issue and PR format

FastMCP holds more than one library (Python at the root, TypeScript in `ts/`), so every issue and pull request says which one it is about and what it is for.

An issue uses the bug or enhancement form. If you file it another way, such as through the API or `gh issue create`, copy the form's headings: a `### Library` section answered `Python` or `TypeScript`, then a `### What happened?` section for a bug (with `### Example Code` and `### Version Information`) or an `### Enhancement` section for a request or docs change.

A pull request from outside the maintainer team keeps the template's `## Description` section, says what the change does and why, and links its issue with a closing keyword such as `Fixes #123`. Maintainers and agents working for them write a short description of the problem and the change and drop the template's other sections.

An item missing part of this gets the `needs:format` label and a comment listing what is missing. Edit the description and both go away on their own.

Agents should also read [AGENTS.md](AGENTS.md) and use the repository skills it lists. Report vulnerabilities privately through [SECURITY.md](SECURITY.md). Participation follows our [Code of Conduct](CODE_OF_CONDUCT.md), and contributions are licensed under [Apache 2.0](LICENSE).

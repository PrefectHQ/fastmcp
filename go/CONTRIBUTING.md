# Contributing

## Setup

You need Go 1.26 or 1.27, `make`, `bash`, `curl`, and `git`. The Makefile
targets run on Linux and macOS. On Windows, use WSL.

The linters and scanners are pinned in `tools/go.mod` and run through
`go tool`, so `go` downloads and builds them the first time a target needs
them. `make spell` downloads the pinned `typos` binary into `.bin/`.
Nothing is installed outside the repository.

## Checks

`make check` runs every check that CI runs. Run it before you open a pull
request. `make help` lists each target.

| Target | What it does |
| --- | --- |
| `make fmt` | Formats Go code with gofumpt and goimports. |
| `make lint` | Runs golangci-lint with `.golangci.yml`, and fails on unformatted code. |
| `make build` | Builds and vets every package, including `examples/`. |
| `make test` | Runs the tests with `-race -shuffle=on -count=1`. |
| `make cover` | Runs the tests with coverage and fails unless every statement in the library packages is covered. |
| `make vuln` | Runs govulncheck on the code that the module's packages can reach. |
| `make tidy-check` | Fails if `go.mod`/`go.sum` or `tools/go.mod`/`tools/go.sum` are untidy. |
| `make actionlint` | Lints the GitHub Actions workflows. |
| `make spell` | Checks spelling with typos. Add a word that typos flags wrongly to `_typos.toml`. |

CI also runs the tests on Linux, macOS, and Windows with both supported Go
releases.

## Tests

- Write the failing test first, then the code that passes it.
- Test behavior through the exported API. Put tests in the `fastmcp_test`
  package unless a test needs unexported names.
- Call `t.Parallel()` at the start of each test and subtest; the
  `paralleltest` linter enforces it.
- Prefer table-driven tests with `t.Run` over loops of assertions.
- Prefer real values over mocks.
- Write a testable `Example` function for each exported entry point. Its
  `// Output:` comment is checked when the tests run, and it appears in the
  package documentation.

## Code comments

Every exported identifier needs a doc comment that begins with its name and
ends with a period; `revive` and `godot` enforce this. A comment explains
why the code does what it does, not the history of how it got there. That
belongs in the commit message.

## Commits and pull requests

Write the commit subject as one line saying what changed, then a blank line,
then a short paragraph on why. Link the issue the change closes. Add a line
under `[Unreleased]` in CHANGELOG.md for any change a user of the module
would notice.

## Dependencies

Add a dependency only when the standard library cannot do the job well.
Each dependency becomes a requirement of every program that imports this
module. Run `make tidy` after you add or remove one. Renovate opens pull
requests to update dependencies, tools, and pinned GitHub Actions.

To develop this module next to a local checkout of another module, create a
`go.work` file. It is ignored by git, so it stays on your machine.

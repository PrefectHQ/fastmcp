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

The repository holds several Go modules: the root module and the nested
modules `oauth`, `otel`, `openapi`, and `store/redis`, each with its own
`go.mod`. `go test ./...` never crosses into a nested module, so each Go
target below runs once in every module that `MODULES` in the Makefile lists,
and stops at the first that fails. Coverage is gated per module: a root
package that only a nested module's tests reach does not count toward the
root's coverage.

| Target | What it does |
| --- | --- |
| `make fmt` | Formats Go code with gofumpt and goimports. |
| `make lint` | Runs golangci-lint with `.golangci.yml`, and fails on unformatted code. |
| `make build` | Builds and vets every package, including `examples/`. |
| `make test` | Runs the tests with `-race -shuffle=on -count=1`. |
| `make cover` | Runs the tests with coverage and fails unless every statement in each module's library packages is covered. |
| `make vuln` | Runs govulncheck on the code that each module's packages can reach. |
| `make tidy-check` | Fails if any module's `go.mod`/`go.sum` or `tools/go.mod`/`tools/go.sum` are untidy. |
| `make actionlint` | Lints the GitHub Actions workflows. |
| `make spell` | Checks spelling with typos. Add a word that typos flags wrongly to `_typos.toml`. |

The `store/redis` tests need a Redis server. They use the one
`FASTMCP_TEST_REDIS_URL` names, such as `redis://127.0.0.1:6379/0`, or
start a container with docker. Without either they skip, and `make cover`
says it did not gate that module. In CI on Linux they never skip.

CI runs the tests on Linux, macOS, and Windows with both supported Go
releases. For lint, coverage, and Windows tests, CI runs the root module in
one job and the nested modules in another. `make modules-check` compares
`NESTED_MODULES` in `.github/workflows/ci.yml` with the Makefile and the
modules on disk.

CI also runs `make build-pinned`, which builds each nested module against
the root version its `go.mod` requires instead of the root in the checkout.
It skips a module that requires the root at the placeholder version
`v0.0.0-00010101000000-000000000000`, which names no release, and says so.

## Conformance and interop

Two more checks need tools outside Go and network access, so `make check`
leaves them out. CI runs each as its own job, and you should run them when
you change protocol behavior or skills.

`make conformance` runs the official
[MCP conformance suite](https://github.com/modelcontextprotocol/conformance)
against the server in `internal/conformance`, scoring only the scenarios
that protocol version 2026-07-28 requires. It needs Node.js and `npx`,
which downloads the suite at the version pinned as `CONFORMANCE_VERSION` in
the Makefile. `conformance/run.sh` starts the server on a free port and
runs the suite against it. `conformance/expected-failures.yml` lists each
scenario the server is expected to fail, with the reason. The suite fails
the run when a listed scenario passes, so when you add the API a scenario
needs, remove its entry in the same change.

`make interop` runs the tests in `interop/` and `store/redis` with the
`interop` build tag. They check that fastmcp-go and Python FastMCP read each
other's skills byte for byte, over stdio, in both directions, and each
other's stores. They need [uv](https://docs.astral.sh/uv/), which installs
the Python versions pinned in `interop/testdata/skills_python.py` and
`interop/testdata/store_python.py`, and a Redis server as above.

The OpenAPI interop test compares component listings with Python FastMCP
4.2.8. The OpenAPI tests also compare generated schemas, requests, and
results with fixtures from that release. Regenerate them from the
`openapi` directory with `uv run --script testdata/golden.py`. The Go
tests identify where they follow newer upstream behavior, including extra
JSON body properties allowed by the operation's schema (PrefectHQ/fastmcp#7216).

The store tests also read golden files that Python FastMCP's own code
writes, in the `testdata` directories of `store/file`, `store/encrypted`,
and `store/redis`. `make interop` regenerates them and fails when they
differ from the committed files. To regenerate them, run
`uv run --script interop/testdata/store_python.py golden .` from the
repository root.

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

## Docs and examples

A feature is not done until it is documented. The guide is in `docs/`, one
Markdown page per topic with `title` and `description` front matter, and
`docs/llms.txt` links every page. The tests in `internal/doctest` enforce
the rules that keep it correct:

- Every ```` ```go ```` block in `README.md`, `docs/`, and `skills/` is a
  verbatim copy of consecutive lines from an `example_*_test.go` file or a
  program in `examples/`, so it compiles, and an Example's `// Output:`
  comment is checked when the tests run. Indentation may differ by whole
  tabs. Write the code in an Example first, then copy it into the page. A
  block marked ```` ```go nocheck ```` is not checked; the test allows two.
- Every exported identifier in the root, `client`, `skills`, and
  `fastmcptest` packages has a doc comment and an Example: `ExampleName`,
  `ExampleType_Method`, or one of those with a lower-case suffix such as
  `ExampleAddTool_structured`.
- The `fastmcp-server` skill in `skills/fastmcp-server` loads with
  `skills.FromDir`, and a client reads back the files a server serves.

Each program in `examples/` builds its server in a `newServer()` function,
and its `main_test.go` tests that server through `fastmcptest`.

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

Each nested module reaches the root module in this checkout through a
`replace` directive in its `go.mod`, which stays committed; consumers ignore
it. To develop next to a local checkout of another module, create a
`go.work` file. It is ignored by git, so it stays on your machine, and the
Makefile sets `GOWORK=off`, so `make check` does not see it.

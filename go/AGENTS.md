# fastmcp-go: project context

Go implementation of [FastMCP](https://github.com/PrefectHQ/fastmcp), a
framework for building Model Context Protocol servers and clients. The
[TypeScript port](https://github.com/PrefectHQ/fastmcp/tree/main/ts) is the other
sibling. The module path is `github.com/PrefectHQ/fastmcp/go`, and the root
package is `fastmcp`.

The module is pre-release, at 0.1.0. It is built on the official MCP Go SDK
(`github.com/modelcontextprotocol/go-sdk`) and serves and speaks only MCP
protocol version 2026-07-28, statelessly. SDK types from the `mcp` package
appear in the API.

## Build, test, and check

`make check` runs every check CI runs, and it must pass before you hand work
back. Run `make help` to list the targets. The ones you will use most:

- `make fmt` formats code with gofumpt and goimports. Run it before
  `make lint`.
- `make lint` runs golangci-lint with `.golangci.yml` and fails on
  unformatted code.
- `make test` runs `go test -race -shuffle=on -count=1 ./...`.
- `make cover` fails when total statement coverage of the library packages
  is below `COVER_MIN` in the Makefile, which is 100%: every statement needs
  a test that runs it. Code in `examples/` is left out of the total.
- `make tidy-check` fails when any `go.mod` is untidy; `make tidy` fixes
  it.

The repository has several modules, which `MODULES` in the Makefile lists:
the root and the nested modules `oauth`, `otel`, `openapi`, and
`store/redis`. `./...` never crosses into a nested module, so each Go target
runs once per module, with `GOWORK=off`, and coverage is gated per module.
`make modules-check` fails when a directory with a `go.mod` is missing from
`MODULES` or, for a nested module, from `NESTED_MODULES` in `ci.yml`.

CI (`../.github/workflows/go-ci.yml`) runs the tests on Linux, macOS, and Windows
with Go 1.26 and 1.27. Lint, coverage, and Windows tests run the root and
nested modules in parallel.

## Layout

- The root directory is the `fastmcp` package, the server. `doc.go` holds
  the package comment.
- `client/`, `skills/`, and `fastmcptest/` are the other public packages:
  the client, Agent Skills as values, and the test kit.
- `internal/schema` builds JSON schemas from Go types, `internal/strargs`
  decodes string arguments, and `internal/conformance` is the server the
  conformance suite runs against. `internal/doctest` holds the docs tests
  described below.
- `examples/<name>/` holds runnable `main` packages, each with a
  `newServer()` function and a `main_test.go` that tests it through
  `fastmcptest`. `make build` builds and vets them; they have no coverage
  requirement.
- `conformance/` and `interop/` hold the conformance suite's expected
  failures and the Python skills interop tests; CONTRIBUTING.md explains
  how to run them. `conformance/agent` is the program that the
  cross-language suite in the repository's `conformance/` runs.
- `auth`, `auth/ssrf`, `tasks`, `events`, `store/file`, and
  `store/encrypted` are packages of the root module, and `oauth`,
  `oauth/providers`, `otel`, `openapi`, and `store/redis` are packages of
  nested modules, each with its own `go.mod` and a `replace` directive that
  points at the root in this checkout. Several hold only a `doc.go` until
  the work that fills them lands.
- `tools/go.mod` is a separate module that pins golangci-lint, govulncheck,
  and actionlint with `tool` directives. Run them as
  `go tool -modfile=tools/go.mod <tool>`. They live in their own module so
  their dependencies are not added to the requirements of programs that
  import this library. Do not add tools to the root `go.mod`.
- `docs/` holds the user guide, one Markdown page per topic, indexed by
  `docs/llms.txt`. `skills/fastmcp-server/` is the agent skill for building
  MCP servers, the upstream FastMCP skill with `references/go.md` added.

## Conventions

- Support the two most recent Go releases. The `go` directive names the
  older one; do not use a language feature or standard library API newer
  than it.
- Every exported identifier has a doc comment that starts with its name and
  ends with a period.
- Tests call `t.Parallel()` and use the standard `testing` package. Testify
  is not a dependency; ask before adding it or any other dependency.
- Each exported identifier gets a testable `Example` function with an
  `// Output:` comment; `internal/doctest` fails when one is missing.
- Every Go block in `README.md`, `docs/`, and `skills/` is a verbatim copy
  of code in an `example_*_test.go` file or in `examples/`;
  `internal/doctest` checks it. Change the Example first, then the page.
- A change a user would notice updates the page in `docs/` that covers it.
- A hidden, disabled or auth-hidden component answers exactly like an unknown
  one on every path: calls, gets, reads, completion, header checks,
  list-changed notifications, tasks, mounts and transforms.
- Add a line to the `[Unreleased]` section of CHANGELOG.md for any change a
  user of the module would notice.

## Releases

Releases are git tags. RELEASING.md lists the steps, and the Release
workflow (`../.github/workflows/go-release.yml`) validates each pushed tag.

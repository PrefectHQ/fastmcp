# fastmcp-go: project context

Go implementation of [FastMCP](https://github.com/PrefectHQ/fastmcp), a
framework for building Model Context Protocol servers and clients. The
[TypeScript port](https://github.com/PrefectHQ/fastmcp-ts) is the other
sibling. The module path is `github.com/prefectlabs/fastmcp-go`, and the root
package is `fastmcp`.

The module is pre-release. The server and client API is still being
designed, so the root package exports only `Version`.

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
- `make tidy-check` fails when either `go.mod` is untidy; `make tidy` fixes
  it.

CI (`.github/workflows/ci.yml`) runs each of these as its own job, and also
runs the tests on Linux, macOS, and Windows with Go 1.26 and 1.27.

## Layout

- The root directory is the `fastmcp` package. `doc.go` holds the package
  comment.
- `examples/<name>/` holds runnable `main` packages. `make build` builds
  and vets them; they have no coverage requirement.
- `tools/go.mod` is a separate module that pins golangci-lint, govulncheck,
  and actionlint with `tool` directives. Run them as
  `go tool -modfile=tools/go.mod <tool>`. They live in their own module so
  their dependencies are not added to the requirements of programs that
  import this library. Do not add tools to the root `go.mod`.
- `docs/` will hold the user documentation, and `skills/` will hold agent
  skills for building with this module. Each has a README saying so.

## Conventions

- Support the two most recent Go releases. The `go` directive names the
  older one; do not use a language feature or standard library API newer
  than it.
- Every exported identifier has a doc comment that starts with its name and
  ends with a period.
- Tests call `t.Parallel()` and use the standard `testing` package. Testify
  is not a dependency; ask before adding it or any other dependency.
- Each exported entry point gets a testable `Example` function with an
  `// Output:` comment.
- Add a line to the `[Unreleased]` section of CHANGELOG.md for any change a
  user of the module would notice.

## Releases

Releases are git tags. RELEASING.md lists the steps, and the Release
workflow (`.github/workflows/release.yml`) validates each pushed tag.

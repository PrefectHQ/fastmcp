---
name: go-tests
description: Reproduce bugs and write or run regression tests for FastMCP for Go (`go/`, module `github.com/PrefectHQ/fastmcp/go`).
---

# FastMCP for Go tests

The Go library lives in `go/` and is its own set of Go modules with its own tests and releases. Read `go/AGENTS.md` for the design of the part you are testing and `go/CONTRIBUTING.md` for the checks. The uv, pytest and Python release rules don't apply here.

## Setup

Use Go 1.26 or 1.27. Run Go commands from `go/`, or from the nested module you are testing.

`go/` holds several modules: the root and the nested modules `oauth`, `otel`, `openapi` and `store/redis`, each with its own `go.mod`. `go test ./...` never crosses into a nested module, so run a nested module's tests from its own directory. The Makefile sets `GOWORK=off`; do the same so a local `go.work` can't change what you see.

## Run tests

Tests sit next to the code as `*_test.go` files. Run the package you changed and its neighbors, not every module:

```bash
cd go
GOWORK=off go test -race -count=1 ./middleware/
GOWORK=off go test -race -count=1 -run 'TestCaching' ./middleware/
```

`make check` runs everything CI runs except conformance, interop and the pinned build, and it is slow. Coverage is gated at 100% of library statements per module, so new code needs tests that reach every line.

The `store/redis` tests need Redis (`FASTMCP_TEST_REDIS_URL`) or docker and skip without either. The `interop/` tests need uv and run only with `-tags interop`. Tests that check permission errors on files fail when run as root; that is the environment, not the code.

To check a regression against unchanged code, run the new test on the base commit: it should fail for the reported reason there and pass with the fix. A test that fails to compile on the base hasn't reproduced anything.

## Writing tests

- Extend the test file nearest the behavior. `fastmcptest/` has in-process clients and transports; `auth/authtest` has a fake identity provider.
- The port speaks only MCP 2026-07-28, statelessly. There is no older protocol era to test.
- Python FastMCP is the behavior reference (`go/PARITY.md`). When behavior should match Python, an interop test in `interop/` checks it against a real Python server or client.
- Runnable examples (`example_*_test.go`) are documentation that `go test` checks; keep their output comments exact.

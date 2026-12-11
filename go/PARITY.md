# Parity ledger: fastmcp-go

Goal: parity of this module with Python FastMCP v4.2.8 and with the MCP
2026-07-28 specification.  The port serves and speaks only that
specification, statelessly (no sessions, no SSE transport, no dual-era
support), on the official go-sdk (v1.9.1 when written).  Python is the
behavior reference (`~/src/github.com/PrefectHQ/fastmcp`, read with
`git show origin/main:<path>`; `S/` below means `fastmcp_slim/fastmcp/`).
The sibling Rust port (`fastmcp-rs`) follows this port's landed designs.  The
next release is 0.2.0 (nothing is tagged yet).

The plan has 30 workstreams.  Everything except 28 and 29 has landed.

## Status

The `git log --oneline origin/main` of this repository is the ground truth;
this table was written from main at `5f580b9`.

| # | Workstream | Status | Scope |
| --- | --- | --- | --- |
| 0 | Fixes | landed 802c9c7 | Spec violations, cross-port drift |
| 1 | Foundation | landed 72e465a | Providers, extensions, change bus, detached requests, nested-module layout |
| 2 | Client | landed 434f759 | Complete 2026-07-28 client |
| 3 | Auth, resource server | landed 1587675 | Verifiers, bearer middleware, PRM, SSRF fetcher |
| 4 | Storage | landed a3a0c98 (test fix 3456736) | `store` interface, memory, file, Redis, Fernet |
| 5 | Push polyfill | landed adb9a6b | Notifications on a request's stream (`internal/push`) |
| 6 | Middleware | landed 1101fa3 | Python's hooks and ordering |
| 7 | Dynamic registration, list-changed, subscriptions | landed 3569277 | Remove components, listen |
| 8 | Completion | landed 3569277 | Prompt arguments, template variables |
| 9 | Input requests | landed 04a2382 | Elicitation forms, URL elicitation, input responses |
| 10 | HTTP serving | landed 0f63e2a | Routes, Server Cards, limits, shutdown |
| 11 | Skills providers | landed d0afa63 | Directory providers, `resources/directory/read` |
| 12 | Authorization-server base | landed 60da306, 93ce8c1 | `oauth` module, CIMD |
| 13 | Component metadata, `AppConfig` | landed cb6bd87 | Metadata, file resources, tool timeouts |
| 14 | Composition | landed 4b42923 | `mount`, namespaces, duplicates |
| 15 | Auth checks | landed ae55c75 | Per-component checks, `AuthMiddleware` |
| 16 | Telemetry | landed ba2cedd | `otel` module |
| 17 | Built-in middleware | landed e36cae7 | `middleware` package |
| 18 | Context surface | landed 04b8dcd | Request context |
| 19 | Manifest | landed 733133f | `Server.Manifest` |
| 20a | `OAuthProxy`, `OIDCProxy` | landed b0cee08 | Token swap, refresh |
| 20b | Consent, identity assertion | landed fed9fb0 | Consent page, SEP-990, store `PutIfAbsent` |
| 21 | Transforms | landed 5f580b9 | `transform` package |
| 22 | Visibility and versioning | landed 3dc9062 | enable/disable, versions |
| 23 | Proxy | landed e15f2d7 | `NewProxy`, `NewProxyProvider` |
| 24 | Background tasks | landed 0d7e280 | `tasks` package |
| 25 | Sessions | landed ebf682a | `UserSession`, per-caller visibility |
| 26 | Named auth providers | landed ce5ce9c | `oauth/providers` |
| 27 | Events | landed 3083b04 | `events` package |
| 28 | Response caching middleware | built on branch `caching`, in security review | `middleware/caching*.go`, `changes_generation.go` |
| 29 | OpenAPI | in progress, branch `openapi` | `openapi` nested module |
| 30 | Client task results and push events | landed e13ba74 | `client/tasks.go`, `client/events.go` |

Also on main: 0d38035 (stdio cancel at shutdown, flaky-test fixes).

## Where in-progress work stands

Each in-progress branch is pushed to origin with a `HANDOFF-<branch>.md` at
its root that says where that work stopped, what is left, and the last check
results.  Read it first, and delete it when the work lands.  Commits on these
branches are `wip:` commits; `git log origin/main..origin/<branch>` shows the
progress.

| Branch | Workstream | State at handoff |
| --- | --- | --- |
| `caching` | 28 response caching | Built: `make check` at 100%, race, conformance 189/2 and interop pass.  The security review found five should-fix holes, listed in the handoff; fix them before landing. |
| `openapi` | 29 OpenAPI | Matches Python on 67 documents; coverage 86.9%.  Full checks, docs and interop left. |

## Remaining scope

### 28. Response caching middleware (branch `caching`)

Python: `S/server/middleware/caching.py`.  Built: `middleware/caching.go`,
`caching_index.go`, `caching_key.go`, a change-generation counter in
`changes_generation.go` (`server.go` hook), tests, example, docs
(`docs/middleware.md`, `docs/extending.md`), skill reference and CHANGELOG
(14 files).  It caches on the store.  What is left: the security review (an agent that did not
write it; failing tests first for each finding), then land.  Checks the
reviewer and the builder must satisfy:
- The key includes the caller's identity wherever the response depends on
  it, so auth-hidden or per-caller-visible components never come from another
  caller's entry.
- A hidden, disabled or auth-hidden component answers like an unknown one even
  when a stale entry exists; the cache never outlives a list-changed, a
  registration change or a transform change (the generation counter).
- Entries are bounded (counts, bytes); a failed store read or write fails
  closed (no stale serve) or bypasses the cache, and is tested either way;
  errors are not cached unless Python caches them.
- Python's behaviour for each cached method, TTLs and size limits is matched;
  departures are listed in the docs.
Acceptance: `make check` green at 100%, five shuffled `-race` runs, review done.

### 29. OpenAPI (branch `openapi`, nested module `openapi`)

Python: `S/server/providers/openapi/` (`provider.py`, `components.py`,
`routing.py`) and `S/utilities/openapi/` (`parser.py`, `director.py`,
`schemas.py`, `formatters.py`, `json_schema_converter.py`,
`models.py`).  Module `github.com/prefectlabs/fastmcp-go/openapi`, on
`kin-openapi`.  `FromOpenAPI(spec, client)` with route maps, exclusions,
naming, tags, parameter styles, request bodies, timeouts and upstream-error
mapping; one tool, resource or resource template per operation.  No
`from_fastapi`; document reading the OpenAPI that Go frameworks emit.
Built so far (about 157 files, mostly fixtures): `openapi/{document,
provider,routes,request,serialize,caller,json}.go`, schema conversion
(`schema_{compose,convert,input,output,refs}.go`), `testdata/docs/` (documents
extracted from Python's tests) and `testdata/calls/` (call cases compared with
Python's requests and results), `golden_test.go`, `calls_test.go`.  What is
left: read the branch's `HANDOFF-openapi.md`; then compare against Python's
route maps, parameter styles (`deepObject`, cookie, `simple`, `form`),
request-body content types, timeouts, error mapping and `$ref` handling; add
docs (`docs/openapi.md`, listed in `docs/llms.txt`), skill reference, CHANGELOG,
`Example` functions for every exported identifier (`internal/doctest`
enforces them); remove the "holds no code yet" `doc.go` text; check the
nested-module rules: `replace` to `../`, a per-module 100% coverage gate,
`go.mod` in `MODULES` and the `ci.yml` loop (`make modules-check`), and a
`GOWORK=off` build.  Python's OpenAPI tests are the checklist.  Acceptance:
`make check` green at 100% in every module.  Apply the same hidden-component
rule to generated components (an operation excluded or disabled answers like
an unknown one), bound upstream response bytes, and mask upstream error text
unless Python returns it.

## Decisions that apply to this port

Chris decided (D-numbers are from the decisions record):
- D0: stateless 2026-07-28 only.
- D1: full auth on ecosystem libraries (`golang.org/x/oauth2`, `golang-jwt`,
  `keyfunc`); no `go-oidc`.
- D2: the client is compliant, simple and complete; no browser OAuth helper,
  no `MCPConfig`, no response cache, no sampling adapters.
- D3: no CLI; `Manifest()` is library API.  D4: proxy in core, OpenAPI in
  its own nested module.  D5: no UI layer (`FastMCPApp`, Prefab); a typed
  `AppConfig` and the `ui://` check only.
- D6/D7 amendment: full parity for tasks and events, including push events,
  built on a polyfill in `internal/push` over the go-sdk transport.  No upstream PRs
  or issues; every SDK limit is worked around in the port.
- D8: OpenTelemetry equals Python's.  D9: strict input only.
- D10: `store` interface in core with an in-memory default; `store/file`,
  `store/encrypted` and nested module `store/redis`.
- `notifications/tasks` dropped (Python sends none).
- Packaging: nested modules (`oauth`, `otel`, `openapi`, `store/redis`) with
  `replace => ../`; `go.work` stays out of git; every Makefile target loops
  over `MODULES`; one 100% gate per module; releases tag the root first.
  Add `toolchain go1.27.5` to go.mod files so local builds fetch the patched
  toolchain (local 1.27.4 fails `govulncheck` with five stdlib advisories).
- Store contract: `Delete` returns true only for a live entry this call
  removed; TTL of zero or less is an error (explicit `NoExpiry`); `Collection`
  wraps non-object values as `{"items": ...}`; `PutIfAbsent` is atomic in every
  backend.  Fernet envelope and key derivation match Python; sharing a live
  OAuthProxy store with a Python server is not promised.
- Origin and Host: on a non-loopback bind with no settings, an `Origin` header
  must equal `Host` and Host is not checked; loopback Host checks apply on
  loopback binds, with allowlists, or with protection on.
- Auth audience: Python's default (no `aud` check when unset), a warning once at
  construction, the spec MUST documented.  Introspection `active` counts only
  for JSON `true`; SSRF blocks `fec0::/10`; upstream 500 bodies do not leak.
- Secure defaults over Python (reported to Chris): OAuth server refuses
  `javascript:`, `data:`, `file:` redirect URIs; revocation accepts a missing
  `client_secret` for public clients; `VerifyToken` checks the resource; the
  JWT-bearer grant is confidential-only by default; `iss` is in authorization
  redirects; `NewProxy` refuses `ConsentExternal` and `ConsentDisabled` with
  nil `AllowedClientRedirectURIs` unless `InsecureAllowAnyClientRedirectURI`;
  callback errors consume the transaction; client refreshes take the per-grant
  lock; upstream lifetimes capped at 10 years; OIDC discovery checks the issuer.
- Tasks: at most 1000 (`tasks.MaxTasks`) and 100 per caller
  (`tasks.MaxTasksPerCaller`); error -32000 naming the limit; `tasks/get` and
  `tasks/result` refuse a task whose tool the caller can no longer see.
- Events: 100 streams per authenticated caller and 10,000 total
  (`events.WithStreamLimits`); -32025 past a cap; non-JSON-RPC errors always
  masked; webhook delivery per subscription, 64 at once and 4 per principal.
- Sessions: rules deduped and capped at 256, state 1 MiB, 100 sessions per
  caller, 24 h expiry refreshed on use; a failed rules read fails the request.
- `DereferenceRefsMiddleware` is opt-in (Python default-on).  Retry defaults
  to idempotent or read-only tools.  Masking through a mount: when only the
  parent masks, the parent's name masks the child's error (Python passes the
  child's error unmasked).
- Stdio shutdown cancels in-flight handlers after `ShutdownTimeout` (30 s) from
  stdin's end, so `echo req | server` still replies; Python cancels at once.

## Open bugs and follow-ups

Result wrapping (do first): Python 4.2.8 wraps every non-object tool return,
including `-> str`, as `{"result": ...}` with `outputSchema`
`x-fastmcp-wrap-result` and `_meta.fastmcp.wrap_result`.  Go sends all
primitives raw.  Wrap primitives and strings; update the interop tests
(`interop/`).

Wire parity:
- Python sends `_meta.fastmcp.tags` (even `[]`) on every listed component; Go
  sends it only when tags exist (`wireMeta`).  Decide and align.
- Error text: an unmasked tool error lacks Python's `Error calling tool 'x': `
  prefix; a missing resource lacks `: '<uri>'`; masked text through a mount
  names the prefixed name where Python names the child's (Rust does).  The
  context log wire shape is a flat map where Python sends `{msg, extra}`.
- Transform/auth items still open from the transform reviews: see the
  checklist for 21 in the Rust ledger and verify each against `transform/`.
- Skills results lack `resultType` "complete" (the SDK adds it only for its own
  types); the Go client does not declare the skills extension capability; a
  reloading skills directory provider does not call `NotifyResourcesChanged` when
  files change; check skills providers for a panicking loader breaking all
  requests, concurrent reload ordering, a symlink swap during a scan, a
  `_manifest` name collision and deep nesting.
- Over HTTP, invalid params arrive as HTTP 400 with the go-sdk's `rejected by
  transport: Bad Request` prefix; go-sdk answers an old `MCP-Protocol-Version`
  with a plain-text 400 and omits `requested` in -32022 data (SDK behaviour, no
  upstream issues per decision).
- Methods other than POST and DELETE without a token get 401; Python and Rust
  answer 405 first.  Align (`handler.go`).
- Client reserved headers: Rust errors at connect, Go silently ignores; align
  to error.  Client: timeout spanning local handler time across input rounds,
  URL-mode elicitation declaration, roots `file://` validation, a list-changed
  stream ending silently, the bearer token re-sent on a cross-origin redirect.
- Go redaction lacks the subscription-key, functions-key and `dpop` names and
  does not treat `_` as `-` (`x-api_key` leaks); nested in-process calls share
  the caller's value map.
- Tools added through `Server.MCP()` keep go-sdk header bindings; a narrowed
  screen covers disabled ones; the header-check screen recognises only a
  top-level `*AuthMiddleware` and, if middleware renames a tool, uses the
  client's original args.  Own disabled `secret@1.0` plus a mounted
  `secret@1.0` answers unknown where Python lets the twin answer; template
  twins are not handled.
- A task-augmented call to a proxied tool creates a task that then fails;
  refuse at creation (a provider hook in `tasks.InterceptToolCall`).
- A stdio server waits up to `ShutdownTimeout` for open subscriptions after
  stdin EOF; a stdio `Run` waits forever for a stream handler that ignores its
  context after disconnect: bound it like HTTP.
- The Redis event log is not built (needs `store/redis`); do it with the Rust
  counterpart (Rust branch `events-redis` has a design that interoperates with
  Python's `RedisEventLog`).
- Azure multi-tenant discovery passes the issuer check but the default verifier
  refuses real tenant tokens: docs should say multi-tenant needs
  `NewTokenVerifier` with accepted tenants.
- `end_session` overlapping a `Set` can bring the session back, and an unreadable
  stored rules record blocks that caller until expiry (same as Python); the
  session-count cap is approximate across replicas.
- Automatic list-changed re-runs each listener's list through middleware per
  change (O(listeners x middleware)); revisit if listen counts grow.
- Windows: with a real socket, a stalled client's events stream ends by request
  cancel, not the push timeout (cause unconfirmed; the test uses a stalled
  writer).  `x/sys` GO-2026-5024 (Windows only, not called): bump.
- Provider tools skip go-sdk's `Mcp-Param-*` and input-schema validation, so
  the port validates them itself; keep a test.  `AddSkill` panics under the
  server lock if a user extension already serves `skills/list`.
- Release: `build-pinned` and the release proxy step need `GOPRIVATE` and
  credentials while the repository is internal; `release.yml` examples/version
  and `skills/README.md` wording are stale follow-ups.  Publishing is deferred.

Known flakes (make each deterministic or isolate it):
- `auth/authtest/idp.go` Slow-fault branch covered only sometimes.
- Root `TestWithAuthProtectsTheHandlerAndRun`: `http: CloseIdleConnections
  called` from a shared `DefaultTransport`; use a transport per test.
- `TestRunServesHTTPOnListenerUntilContextEnds` once under load; the
  `client.TestWithTimeoutBoundsEachRoundOnEveryTransport` 1 s connect limit under
  shuffle and race; `TestAToolTheTimeoutMiddlewareStopsFailsTheSpan` (span rename
  races a 20 ms timeout); oauth race runs take 400 to 870 s, so use
  `-timeout 30m` or speed them up; examples must not reach the network.
- golangci-lint's lock is shared across sibling worktrees: parallel `make check`
  can fail with "parallel golangci-lint is running"; rerun.

## How to work

Quality gates.  `make check` runs `modules-check lint build test cover vuln
tidy-check actionlint spell` in every module (`MODULES` in the Makefile:
`.`, `oauth`, `otel`, `openapi`, `store/redis`) and must pass at 100%
statement coverage per module (`COVER_MIN`).  Run it with
`GOTOOLCHAIN=go1.27.5`.  CI also tests Go 1.26.x and 1.27.x, so before
reporting run `GOTOOLCHAIN=go1.26.12 go test ./...` in every module.  Other
targets: `make fmt` (run before `make lint`), `make test`
(`go test -race -shuffle=on -count=1`), `make tidy`, `make build-pinned`,
`make conformance`, `make interop` (needs uv and Redis or Docker), `make help`.
For a repeated run: `go test -race -shuffle=on -count=5 ./...`.
- `make spell` runs `typos` with `_typos.toml`; add real words under
  `[default.extend-words]`, generated vectors under `extend-exclude`.  There is no
  Markdown linter.  `PARITY.md` is not read by `internal/doctest` (it checks
  `README.md`, `docs/` and `skills/`), and `CHANGELOG.md` need not list it.
- Tests: failing test first, `t.Parallel()`, standard `testing` only (no
  testify), flat and table-driven, real objects over mocks, `testing/synctest`
  for time, no sleeps or fixed ports.  Every exported identifier has a doc
  comment and an `Example` with `// Output:`; Go blocks in docs are verbatim
  copies of example code.  A user-visible change updates `docs/`, the skill
  under `skills/fastmcp-server/`, and `[Unreleased]` in `CHANGELOG.md`.
- Nested modules build with `GOWORK=off`.  Redis tests read
  `FASTMCP_TEST_REDIS_URL`.

The core visibility rule: a hidden, disabled or auth-hidden component answers
exactly like an unknown one on every path: call, get, read, completion,
`Mcp-Param-*` header checks (status and text), list-changed notifications,
in-process calls, task calls, and through mounts, namespaces and transforms.
Also: errors that are not JSON-RPC errors are always masked; bound everything
a client controls; a failed store read fails the request closed; every check
reads state as it runs; shutdown waits for every handler it started; masking
follows the server that owns the component.

Review: a security review by an agent that did not write the change, writing
failing tests first for each finding, before the change lands.

Landing: one worktree per workstream from `origin/main`
(`git worktree add .worktrees/<slug> -b <slug> origin/main`), commit with a
one-line subject and a short paragraph on why, `git fetch` and rebase onto
`origin/main`.  For any OS-specific or large change, push the branch and open a
draft PR to probe macOS and Windows CI.  Then push to `main` and confirm main CI is
green before cleaning up the worktree.  Poll CI sparingly (`--interval 60`).

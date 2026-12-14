# Parity ledger: fastmcp-rs

Goal: parity of this crate set with Python FastMCP v4.2.8 and with the MCP
2026-07-28 specification.  The port serves and speaks only that
specification, statelessly (no sessions, no SSE transport, no
dual-era support), on rmcp.  Python is the behavior reference
(`~/src/github.com/PrefectHQ/fastmcp`, read with `git show origin/main:<path>`;
`S/` below means `fastmcp_slim/fastmcp/`).  The sibling Go port
(`fastmcp-go`) has landed most workstreams first; where a workstream below
is not landed here, its Go version is a second reference.  The next release is
0.2.0 (the first release is still 0.1.0; nothing is tagged).

The plan has 30 workstreams, numbered below.  5 (push polyfill) and 30
(client task results and push) exist only in Go and do not apply here.

## Status

The `git log --oneline origin/main` of this repository is the ground truth
for what landed.

| # | Workstream | Status | Scope |
| --- | --- | --- | --- |
| 0 | Fixes | landed fbe32d3 | Spec violations, cross-port drift, MSRV 1.99, deny licences |
| 1 | Foundation | landed 738313a | Live registry, change bus, dispatch, extension seam, detached `Context` |
| 2 | Client | landed 18e4808 | Complete 2026-07-28 client, `ClientExtension` |
| 3 | Auth, resource server | landed 09dd8b2 | Verifiers, bearer layer, PRM, `AuthProvider`, SSRF fetcher |
| 4 | Storage | landed 1849efa (Windows delete fixes 416ce40, d32381a, c28b10e) | Store trait, memory, file, Redis, Fernet wrapper |
| 6 | Middleware | landed 6ee30f1 | Python's hooks and ordering |
| 7 | Dynamic registration, list-changed, subscriptions | landed 8a994e9 | Remove components, `subscriptions/listen` |
| 8 | Completion | landed 5b6433c | Prompt arguments, template variables |
| 9 | Input requests | landed b148ccb | Elicitation helpers, input requests from prompts and resources |
| 10 | HTTP serving | landed 05352d6 | Routes, body limits, Server Cards, shutdown |
| 11 | Skills providers | landed b96616b | Directory providers and reload |
| 12 | Authorization-server base | landed ec97a9c | `OAuthProvider`, ported `mcp.server.auth` handlers, CIMD |
| 13 | Component metadata, `AppConfig` | landed ba00f73 | Metadata, file resources, output wrapping including strings, automatic structured content only for objects without a schema |
| 14 | Composition | landed 2f83d51 | Providers, `mount`, namespaces |
| 15 | Auth checks | landed bfa3e96 | `require_scopes`, `require_roles`, `restrict_tag`, `AuthMiddleware` |
| 16 | Telemetry | landed dc5728a | Spans, `fastmcp-rs-otel`, usage histogram |
| 17 | Built-in middleware, tool timeout | landed 1d3383b | Logging, timing, retry, rate limit, tool timeouts |
| 18 | Context surface | landed 5adaa7b | Request context, in-process calls, redaction |
| 19 | Manifest | landed 191a305 | `Server::manifest` (inspect JSON) |
| 20a | `OAuthProxy`, `OidcProxyBuilder` | landed a09198a | Token swap, refresh, revocation |
| 20b | Consent and `Store::put_if_absent` | landed 0b083b3 | Consent page, identity assertion (SEP-990), atomic create-only store op |
| 21 | Transforms | landed c9420a4 | `add_transform`, tool transforms, search, as-tools |
| 22 | Visibility and versioning | landed 4f775ed and 63b4be6 | Local version registration, filters and server-wide visibility |
| 23 | Proxy | not started | `create_proxy`, feature `proxy` |
| 24 | Background tasks on docket-rs | landed ce398e8 | `fastmcp-rs-tasks` |
| 25 | Sessions | implemented, review findings fixed | `UserSession`, per-user visibility |
| 26 | Named auth providers | not started (wave 4b) | `fastmcp-rs-auth-providers` |
| 27 | Events extension | landed cf816e1 | `fastmcp-rs-events`, Redis log, signed webhooks |
| 28 | Response caching middleware | not started | On the store |
| 29 | OpenAPI | not started | `fastmcp-rs-openapi` |

## Remaining scope

Every workstream follows the standing rules under "How to work" and the
decisions below.  Plan "Owns/Needs" lines are omitted; the files to read
are named instead.  Go paths are on `fastmcp-go` origin/main
(`git -C ~/src/github.com/prefectlabs/fastmcp-go show origin/main:<path>`).
Python test files named are each workstream's acceptance checklist: port
their cases.  Acceptance for all: `just check` green at 100% line coverage,
conformance at or above its current pass count with its baseline OK, interop
passing, five shuffled `cargo nextest run` repeats, docs, skill reference
and CHANGELOG updated.

### 16. Telemetry (landed)

Python: `S/telemetry.py`, `S/server/telemetry.py`, `S/client/telemetry.py`,
`S/server/middleware/usage.py`.  Scope `fastmcp` with no version; modes
`FASTMCP_TELEMETRY_MODE` = `native`, `propagation_only`, `off`.  Server
span per request named for the method, renamed when the component resolves
(`tools/call {name}`, `prompts/get {name}`, `resources/read`, list methods);
INTERNAL spans for nested calls; `delegate {name}` for mounts; client spans
for list, call, read, get, `skills/*`, `tasks/*`, `events/*`.  `_meta` carries
`traceparent` and `tracestate` only, list calls do not inject.  Errors set
`error.type`, `rpc.response.status_code`, status ERROR and an exception
event.  One metric with `UsageMiddleware` only: histogram
`mcp.server.operation.duration` in seconds for `tools/call` and
`prompts/get`.  The Go version is `otel/` (a nested module) and `telemetry.go`.
The review findings are resolved: resource definitions remain lazy, the
request owns its one SERVER span, retries and concurrent attempts share it,
the usage histogram is present, and panic paths record the wire error.
`propagation_only` requires a `tracing_subscriber::Registry`-based
subscriber; `docs/telemetry.md` states that limitation. Masking follows
each span's owning server, as in Python. Set `mask_error_details(true)` on
each mounted server whose spans should hide unexpected error text. The
masked child logs the component name when its error crosses a mount.

### 20b. Consent and identity assertion

Python: `S/server/auth/oauth_proxy/consent.py`, `S/server/auth/identity_assertion.py`.
Go: `oauth/proxy_consent.go`, `oauth/proxy_consent_page.go`,
`oauth/proxy_identity.go`, `oauth/identity_assertion.go`.  Build the
`ConsentMixin` behaviour (consent binding cookie, CSRF tokens, `__Host-`
cookie names over HTTPS, `frame-ancestors`, remembered decisions bound to
client, redirect URI and scopes, `state` cookie after approval), the consent
page, and SEP-990 identity assertion (`jwt-bearer` ID-JAG with `typ`, `sub`
and `jti` replay checks).  The store needs an atomic create-only operation
(`put_if_absent`: Redis `SET NX`, file hard link or `O_EXCL`, memory map;
encrypted wrapper and collection pass through), tested by the shared store
suite, before the identity assertion uses it for `jti`.  Python checklist:
`test_oauth_consent_flow.py`, `test_oauth_consent_page.py`,
`test_oauth_consent_remembered_key.py`, the identity-assertion tests.  Bug
classes the Go review found (each needs a test here):
- With the default consent mode and no redirect patterns, `/authorize` must
  not redirect to an unchecked redirect URI (error page, no redirect).
- Refuse redirect URIs with userinfo (`https://good.example@evil.example`).
- One ID-JAG presented concurrently must be redeemed once (`jti` insert
  if absent), also on one replica.
- Cap the client `state` stored by `/authorize` (it was about 3 MiB for 15
  minutes, unauthenticated).
- Two callbacks for one transaction at once must issue one code; a panic in
  a scope-translation hook during refresh must not lose the rotated upstream
  refresh token.
- Silent consent trusts `Sec-Fetch-Site: same-site` (any sibling
  subdomain); the docs must say what is trusted.
- The binding cookie stays after a callback forwards an error; an
  unauthenticated render of `/consent` writes a CSRF record for 15 minutes;
  an ID-JAG's scopes are not limited to the valid scopes; the remembered
  decision key merges some redirect URIs on one host.
- The confused-deputy case: a callback without the binding cookie fails.
Secure default (decisions): the proxy refuses `Consent::External` and
`Consent::Disabled` when no allowed redirect patterns are
set unless an explicit insecure option is given.  Acceptance: a dedicated
security review by an agent that did not write it (passed on `consent-ready`).

### 21. Transforms

[Transforms](docs/transforms.md) apply to the whole server or one provider.
`ServerHandle::served_tool` tracks the name before transforms. Background
tasks validate the arguments the client sees and follow the served tool
through renames, namespaces, and mounts to recover its mode. A worker
checks the mode again before each call. Local spans record the original
component key, and masked tool errors use the name the client called.

`RegexSearch` and `Bm25Search` ship with the core crate. The BM25 scorer
uses Python's tokenization and NFKC normalization. Parent transforms
preserve a mounted tool's access checks even when the mount renames
other tools. The parent completes mounted prompts by their served name.
Namespaced skill files can be read at their listed resource URIs.

Python: `S/server/transforms/` (`tool_transform.py`, `prompts_as_tools.py`,
`resources_as_tools.py`, `search/{base,regex,bm25}.py`, `namespace.py`,
`catalog.py`).  Go: `transform.go`, `transform_owner.go`,
`transform_provider.go`, `transform_served.go`, `transform_server.go`,
`transform/{tools,forward,prompts,resources,search,bm25,schema_order}.go`,
`docs/transforms.md`. Checklist from the two Go reviews follows.
- `AuthMiddleware` must resolve a tool through the transform's `get_tool`
  so a search-hidden tool is callable by `call_tool` and directly.
- Regex search needs a time budget (Python: 1.0 s, returns matches so far)
  and a size limit on the pattern/program; a nested counted repetition took
  minutes on 200 tools in Go.
- Auth checks run on the transformed component too (a transform that adds a
  restricted tag must not widen access); also on the pre-transform one.
- A masked error from a renamed tool names the new (client-visible) name.
- `arguments: null` is accepted by `call_tool` and `get_prompt`; keep the
  parent's argument order; the search tool's result shape and error texts
  match Python; BM25 does NFKC normalization; a negative `MaxResults` is
  rejected; a mounted child's search sees only the child's catalog; `$defs`
  are compressed as Python does.
- Visibility: no tool handler may reach a disabled prompt or resource
  through `PromptsAsTools` or `ResourcesAsTools`; a prompt disabled under
  its transformed name is also hidden from render; a tool a transform
  disables answers like an unknown tool on the header check; per-caller
  rules still apply on a server with transforms; a transform failing for a
  one-item or empty list must not turn visibility off for renamed items;
  completion answers the new name and refuses the old one; a server-level
  transform must not hide a tool whose newest version is disabled (fall back
  to an older version); a transform serving one tool under two names hides
  both only when both are disabled.
- Input requests pass through `get_prompt`, `read_resource` and `call_tool`
  results; the manifest looks up hints by the served name.
- A task mode set for a name applies only to the tool served under it.
Departure to decide: Go makes `DereferenceRefsMiddleware` opt-in; schemars
output carries `$ref` for nested types, so decide whether it is default-on.

### 22. Visibility and versioning

[`fastmcp::versions`](docs/versions.md) provides PEP 440 ordering,
deterministic selection keys and `VersionSpec` matching and intersection.
As in Go, disjoint specs exclude all versions, even a literal
`__impossible__`. Local tools, prompts, resources and templates select a version
on listing and lookup. Python 4.2.8 lifts string pins from request metadata.
Rust also accepts range objects as Go does. Tasks pin the original version
for execution and access checks on polls. VersionFilter applies to a server's
own registrations. Visibility also follows versions through mounts and
built-in renames. Version selection through arbitrary providers and
custom renames remains open.

[Visibility](docs/visibility.md) covers server-wide enable, disable and
enable_only by name, URI, exact key, kind, tag and version. An explicit disable
on a source follows its aliases even if a transform drops its tags.
An allowlist applies to the final served name. Search leaves out app-only
tools while direct calls remain available, as in Python and Go.
Disabled local components block mounted twins. Rule changes compare
the lists each subscriber can see. Per-caller rules remain in 25.

Needs 7, 14, 15 (landed).  Python: `S/server/transforms/visibility.py`,
`S/server/transforms/version_filter.py`, `S/utilities/versions.py`,
`docs/servers/visibility.mdx`.  Go: `visibility.go`, `visibility_headers.go`,
`visibility_transforms.go`, `visibility_twins.go`, `version.go`,
`versioning.go`, `versionspec.go`, `docs/visibility.md`. The regression
tests cover these cases from the Go reviews.
- The `Mcp-Param-*` header screen must run before anything that can reveal a
  hidden tool: an escaped method name, trailing data after the JSON body, a
  case-variant `X-MCP-Header`, and a tool that becomes visible after a
  rename must not skip or alter the check; a hidden tool answers with the
  unknown-tool text and status, not a header-mismatch error.
- Adding or removing a disabled or denied version must not notify
  listeners.
- A disabled local component blocks a mounted twin in Rust. Python and Go
  allow some mounted twins to answer. See the visibility guide.
- The check and the call read the same registered copy.

### 23. Proxy (not started)

Needs 2, 14 (landed).  Python: `S/server/providers/proxy.py`,
`docs/servers/providers/proxy.mdx`.  Go: `proxy.go`, `proxy_provider.go`,
`proxy_command.go`, `proxy_forward.go`, `proxy_session.go`, `proxy_shared.go`,
`proxy_state.go`, `proxy_changes.go`, `proxy_skills.go`, `docs/proxy.md`.
Behind feature `proxy` (needs `client`; URL targets also `http-client`).
`create_proxy(target)` from a URL, a command or a client.  One backend
connection per front request for URL targets, so logs and headers
correlate (rmcp delivers backend notifications without the request they
belong to); for command targets logs forward correctly only when requests
do not overlap (document it); progress matched by token; the backend's
`requestState` passes through unchanged, skipping core's sealing; list
caching.  Interop: a Python server behind the port's proxy and the reverse.
Bug classes from the Go reviews:
- A hung command program must not block every request and shutdown; backoff
  must not block requests; shutdown must cancel a start a handler waits
  on; the front's discovery must not wait for the program to start.
- `requestState` passthrough skips the front's sealing, so a state sealed by
  one namespace must not work in another.
- Do not pass the whole environment to a command program (explicit env
  option, entries validated).
- Error masking on reads and prompts as on `tools/call`.
- Bound backend response bytes (including a non-JSON error body) and
  skills (total cap, no re-read of every file on each refresh).
- List changes go only to clients that can see the changed component.
- A task-augmented call to a proxied tool must be refused at creation, not
  create a task that then fails (needs a provider hook in the tasks crate).
- `x-mcp-header` tools cost a round trip per call (nit, accept).
- Python 4.2.8 drops log messages from stdio backends; ours need not.

### 24. Background tasks on docket-rs

The extension implements `tasks/get`, `tasks/update`, and `tasks/cancel`.
Results arrive inline on `tasks/get`. There are no separate `tasks/result`
or `tasks/list` methods. A task keeps its quota slot until its record
expires and any queued or running work ends. Retrying cancellation
delivers it to Docket even if the first request stopped after recording
the cancellation.

Polling refreshes the record but cannot extend a signed input deadline.
The worker checks when the server recorded the final answer, so time
in the queue does not invalidate it. Replicas must share the signing key.
See [Background tasks](docs/tasks.md).

An injected tool shadows a registered tool of the same name for the
current request. A worker cannot restore the injection. The server
rejects an attempt to dispatch the injected tool as a task.

Task lookup and execution apply the server's middleware to both local
and mounted tools. A worker treats a denied or direct-only tool as
unknown. A detached handler uses the server's request-state lifetime
unless its sink supplies a deadline.

On shutdown a private `memory://` worker clears its queue, task records,
and reservations. Named dockets keep their state across restarts.
Docket 0.7.1 retains the in-memory store for each URL for the life of
the process. Its public clear operation leaves stream and consumer
group metadata behind.

A missing execution after an input update gets five seconds for
submission. The next poll or cancellation after that window records
a failure. Replaying the tool could duplicate side effects. This assumes
synchronized replica clocks. Record writes and Docket submission are
separate operations.

The Python 4.2.8 HTTP probe omitted `execution.taskSupport` from
`tools/list`. Rust also omits it because rmcp 3.13's typed `Tool` has
no such field. Go advertises it. This difference remains open.

The task tests cover all 953 lines in the crate. The Python 4.2.8
client test uses stdio. The ten-scenario HTTP suite expects
`tasks-mrtr-composition` to fail because the server requests input
after task creation.

#### Acceptance criteria

Needs landed 1, 3, 4, 6, 9.  Python: `fastmcp_tasks/fastmcp_tasks/`
(`extension.py`, `handlers.py`, `keys.py`, `input_loop.py`,
`input_store.py`, `context.py`, `settings.py`, `creation.py`,
`components.py`).  Go: package `tasks/` (`config.go`, `extension.go`,
`task.go`, `forbid.go`, `advertise.go`, `validate.go`, `wire.go`,
`headers.go`, `ids.go`).  Build `TaskConfig` (`forbidden`, `optional`,
`required`, `poll_interval`), the extension through the extension seam,
`tasks/get` (result inline), `tasks/update`, `tasks/cancel`; task IDs equal in
strength to `token_urlsafe(32)`; docket key
`auth:<scope>:<id>:tool:<key>#leg<n>` (anonymous: `anon:...`) with the
current-leg pointer and sliding TTLs; input-required legs that end and
re-enter on `tasks/update`; a context snapshot restored as a detached
`Context`; the tool looked up in the live registry when each leg runs.  Use
docket-rs 0.7.1 (`memory://` by default, `redis://` for replicas;
`FASTMCP_DOCKET_*` settings): one `ToolCall` task type; the handler returns
`Ok` with a JSON envelope for success and `isError`; docket's own failure
state is kept for crashes; use `Docket::execution(key)`, `Execution::{status,
progress, result}`, `Docket::cancel(key)`; input state beside docket through
`Docket::redis()`.  The worker starts and stops in the extension lifespan.
No `notifications/tasks` (Python sends none; clients poll).  Tests: a
separate conformance `--scenario` run of the ten `tasks-*` scenarios with its
own expected-failures file (nine pass); interop with Python's
`call_tool(task=True)`.  Secure limits (match Go): at most 1000 tasks at once
(`MaxTasks`) and 100 per caller (`MaxTasksPerCaller`; a caller is client ID
and subject, and all callers without a token are one), counting every task in
the table; past a limit, JSON-RPC -32000 naming the limit.  `tasks/get` and
`tasks/result` refuse a task whose tool the caller can no longer see
(-32603 `Component not found for task`); `tasks/list` hides it.  Task
goroutines (futures) are tracked and cancelled in the extension's own stop,
and do not count as handlers in shutdown.  Bug classes from the Go reviews:
- A panic in a leg must not crash the process.
- A mounted child with its own tasks extension returns a usable, correct
  result; a mounted server's legs route with the lists as they are when the
  leg runs, not as cached at creation.
- Input answers sent 10 to 15 minutes after a task asks must not fail the
  task with default settings.
- The interceptor runs after tool lookup, authorization and argument
  checks, not before; a header mismatch (`Mcp-Param-*`) must not leave a task
  behind; a forbidding provider's tool standing in as a twin must not run as
  a task and the reverse; a required tool a mounted child hides answers
  without naming it; an in-process call of a required tool must not make an
  orphan task.
- Bound the task table and the queue of waiting legs; a client ID containing
  `|` must not collide scopes; a progress message updates `lastUpdatedAt`;
  the leg's token and Authorization header agree after an answer.
- A provider wrapping another still exposes the inner `Forbidder`; two
  advertisers returning one field do not produce duplicate JSON keys;
  advertising is not quadratic in the tool count.
- A completed task's result after its tool is hidden: Python errors; so do we.

### 25. Sessions (implemented, review findings fixed)

See [sessions](docs/sessions.md) and [storage](docs/storage.md).
Named session writes use `Store::put_if_present` across all backends.
A session expires after its last write. The review found that slow writes
could outlive their quota index and that an ended handle could be reported
as over quota. Regression tests cover both cases, storage failures and a
replacement session on a second replica. The index has no expiry during a
write and takes its TTL afterward. Ended handles return `InvalidSession`
before admission checks. Caller rules load once per request and
registry, including mounts and HTTP header checks. A nested request gets
a fresh view. Counts across replicas are approximate.

Needs 4, 15 (landed), 22.  Python: `S/server/sessions.py`.  Go:
`session.go`, `session_lookup.go`, `session_provider.go`,
`session_visibility.go`, `docs/sessions.md`.  `UserSession` keyed by
SHA-256 of the compact JSON `(client_id, issuer, subject)` triple, store key
`session:<hash>:<id>`; `get/set/delete/clear`; `SessionId` with
`create_session` and `end_session`; `InvalidSession` that does not reveal
whether an ID is unknown or someone else's; per-user visibility rules
(`ctx.enable_components()` and the rest) from 22.  Tests: the same subject
from two issuers; an ID created by another principal; an unauthenticated
`UserSession` request (`SessionAuthError`).  Secure defaults (match Go):
rules are deduped and capped (256), one session's state is capped (1 MiB),
sessions per caller are capped (100), and sessions from `create_session`
expire (24 h, refreshed on use); each is a server option where zero turns it
off.  A failed read of the rules fails the request with a masked internal
error (do not serve what the caller disabled).  Read the rules once per
request, not once per item screened; an in-process call inside a long
request sees changes from a concurrent request of the same caller; a program
serving the inner handler over its own HTTP must not let an anonymous caller
change rules for every caller; an unreadable stored rules record must not
lock the caller out beyond expiry (let the reset path clear it).  Acceptance:
security review.

### 26. Named auth providers (not started; wave 4b)

Needs 20a (landed).  `RemoteAuthProvider` group needs only 3.  Python:
`S/server/auth/providers/` (`auth0, authplane, aws, azure, clerk, descope,
discord, github, google, huggingface, keycloak, oci, propelauth, scalekit,
supabase, workos`, and their verifiers).  Go: `oauth/providers/*.go`.  Crate
`fastmcp-rs-auth-providers`.  `OIDCProxy` group: Auth0, AWSCognito, OCI.
`OAuthProxy` group: Azure (with the on-behalf-of exchange as one `jwt-bearer`
request and a cache, no Azure SDK), Clerk, Discord, GitHub, Google,
HuggingFace, WorkOS.  `RemoteAuthProvider` group: Auth0MCP, Authplane,
Descope, Keycloak, PropelAuth (with its introspection overrides), Scalekit,
Supabase, AuthKit.  Verifiers for each, plus Authplane's and Descope's
private ones.  Tests against the fake IdP with each vendor's recorded
discovery document.  From the Go review: Descope's metadata route must not
make one upstream fetch per request while discovery fails (cache the failure
briefly); Azure multi-tenant discovery passes the issuer check, but the
default verifier refuses real tenant tokens, so docs say multi-tenant needs a
verifier with accepted tenants.  Acceptance: security review.

### 27. Events extension

Needs 3, 4, 7 (landed).  Python: `fastmcp_events/fastmcp_events/` (`extension.py`,
`log.py`, `redis_log.py`, `webhooks.py`, `webhook_delivery.py`, `client.py`,
`subscription.py`, `_constants.py`).  Go: package `events/` (`extension.go`,
`poll.go`, `stream.go`, `log.go`, `source.go`, `registration.go`,
`webhooks.go`, `webhook_*.go`, `types.go`).  Build `events/list`,
`events/poll` (cursors, `truncated`, `hasMore`, `nextPollMs`), `events/stream`
push with `notifications/events/{active,event,error,terminated,heartbeat}`
tagged with the subscription ID (through the request's peer, which lands on
the POST's stream), heartbeat 1 to 60 s, batches of at most 500 events per
subscriber with a 10-second write deadline, webhooks (`events/subscribe`,
`unsubscribe`, TTL, Standard Webhooks signatures, signed challenge before
the first delivery, HTTPS only, the auth crate's SSRF fetcher with the
connection pinned to the checked address, no redirects, an authenticated
principal or -32024), error codes -32023 to -32027, an `EventLog` trait
(memory ring of 1,000 per type; Redis streams `XADD MAXLEN` / `XREAD BLOCK`
behind feature `redis`).  Tests: push interleaving; heartbeat and TTL under
paused time; webhook signature vectors from Python's `verify_webhook`; SSRF
negatives; interop with Python's `EventsClientExtension`.  Secure defaults
(match Go): at most 100 open `events/stream` requests per authenticated
caller (caller is the token's client ID, issuer and subject) and 10,000 in
total, configurable, zero or less turns one off; past a cap, -32025.
Callers without a token count only toward the total.  Non-JSON-RPC errors from
readers, logs, filters and stores are always masked ("Internal server error"
in responses, "Internal error" in stream frames); a reader's batch is cut
at the requested maximum with a gap reported; the webhook sender delivers per
subscription, at most 64 deliveries at once and 4 per principal.  Bug
classes from the Go review: filters must see the caller's context and may
refuse by caller; streams end on HTTP shutdown so an embedded handler's
documented shutdown order does not hang; clamp `maxAgeMs` and `ttlMs` before
converting to `Duration` (a huge `ttlMs` gets the longest lease); a slow
receiver must not hold the shared sender pass; a send interval of zero must
not spin; `maxAgeMs: 0` is expressible; HTTP 400 on header mismatch is
correct (Python's client retries). A busy principal keeps its subscription
and cursor. The next delivery pass retries admission when a slot is free.

### 28. Response caching middleware (not started)

Needs 4, 6 (landed).  Python: `S/server/middleware/caching.py`.  Go: branch
`caching` (see the Go ledger); read its `middleware/caching*.go` and
`changes_generation.go` for the design.  `ResponseCachingMiddleware` on the
store: the cache must not outlive a change (a list-changed or component
change invalidates), the key must include the caller's identity where the
response depends on it (auth-hidden components), and a hidden component
answers like an unknown one even when cached.  Acceptance: green at 100%;
security review (the Go version is in one).

### 29. OpenAPI (not started)

Needs 23.  Python: `S/server/providers/openapi/` (`provider.py`,
`components.py`, `routing.py`), `S/utilities/openapi/` (`parser.py`,
`director.py`, `schemas.py`, `formatters.py`, `json_schema_converter.py`).
Crate `fastmcp-rs-openapi`.  `from_openapi(spec, client)` with route maps,
exclusions, naming, tags, parameter styles, request bodies, timeouts and
upstream-error mapping.  Use `oas3` 0.22 as the one model after a pass on
`serde_json::Value` that upgrades 3.0 to 3.1 (`nullable` to a type array,
boolean `exclusiveMinimum`/`exclusiveMaximum` to numbers, `example` to
`examples`, `openapi` to `3.1.0`); the generator merges path-level
parameters, and unescapes refs and rewrites `nullable` on 3.1 too.  `oas3`
is a workspace dependency with `default-features = false`.  The spike showed
real 3.0 documents from utoipa, aide and poem-openapi work with this; the
fallback is dispatching 3.0 to `openapiv3` 2.2 as Python does.  No
`from_fastapi`; document reading the OpenAPI that Rust frameworks emit.
Tests: Python's OpenAPI test documents as fixtures (Go's `openapi/testdata/`
has them extracted, with golden call cases).  Go's branch `openapi` is the
second reference for request building and result mapping.

## Decisions that apply to this port

Chris decided (D-numbers are from the decisions record):
- D0: stateless 2026-07-28 only.
- D1: full auth (resource server, `OAuthProxy`, `OIDCProxy`, authorization-server
  base, the named providers) on ecosystem libraries (`jsonwebtoken` with
  `aws_lc_rs`, `oauth2` 5 or a small reqwest client); no `openidconnect`.
- D2: the client is compliant, simple and complete: sampling and roots handlers,
  completion, list-changed handlers, raw SDK access, bearer token and custom headers,
  SDK OAuth handler pass-through.  No browser OAuth helper, no `MCPConfig`
  multi-server client, no response cache, no sampling adapters.
- D3: no CLI binaries; `manifest()` is library API.
- D4: proxy in core behind `proxy`; OpenAPI as the separate crate `fastmcp-rs-openapi`.
- D5: no `FastMCPApp`, Prefab or generative UI; a typed `AppConfig` and the `ui://` link check only.
- D6: tasks on docket-rs.  D7/D6 amendment: events and tasks at full parity.
- D8: OpenTelemetry equivalent to Python's (same names and attributes; match Python, not more).
- D9: strict input only, no lenient mode.
- D10: key-value store in core with an in-memory default; file and Redis stores
  and the Fernet wrapper in separate crates.
- Packaging: companion crates keep the core's dependency set minimal.  No upstream
  PRs or issues; every SDK gap is worked around in the port.
- MSRV is 1.99 for the whole workspace (docket-rs requires it).  `cargo-deny`
  allows `BSL-1.0` and `MPL-2.0`.  `docket-rs` `memory` builds Lua from C; accepted.
- Redis-backed tests run on Linux CI with a Redis service container
  (`FASTMCP_TEST_REDIS_URL`); macOS and Windows skip them.
- Store contract: `delete` returns true only for a live entry this call removed
  (one deleter wins), in every backend; a TTL of zero or less is an error
  (explicit no-expiry for forever); `Collection` wraps non-object values as
  `{"items": ...}`.  Fernet envelope, key layout and KDFs match Python
  (golden files from Python); sharing a live OAuthProxy store with a Python
  server is not a promised contract.
- Origin and Host: on a non-loopback bind with no settings, an `Origin`
  header must equal `Host` and Host is not checked; loopback Host checks
  apply on loopback binds, with allowlists, or with protection on.
- Auth audience: keep Python's default (no `aud` check when unset), warn once
  at construction, document the spec MUST.
- Introspection `active` counts only for JSON boolean `true`; SSRF blocks
  `fec0::/10`; upstream failure 500 bodies do not leak upstream text;
  the Origin exemption applies only to public metadata GET/HEAD routes.
- Secure defaults over Python (all reported to Chris): OAuth server refuses
  `javascript:`, `data:` and `file:` redirect URIs at registration; revocation
  accepts a missing `client_secret` for public clients; token verification
  checks the resource; the JWT-bearer grant is confidential-only by default;
  `iss` in authorization redirects is on; the OAuth proxy callback consumes the
  transaction and re-checks the client's redirect rule, client refreshes take the
  per-grant lock, codes are bound to the issuing proxy, upstream lifetimes are
  capped at 10 years, OIDC discovery checks the issuer against the config URL
  unless skipped, and `AllowedClientRedirectURIs` also applies to CIMD clients.
- `RetryMiddleware` retries a `tools/call` by default only when the tool is
  annotated idempotent or read-only; a custom `retry_if` replaces the default;
  no retry starts while blocking work of an earlier attempt is still running;
  `Tool::timeout` and `ToolTimeoutMiddleware` answer with a tool error, not -32000.
- Masking through a mount: when only the parent masks, the child's error is
  masked with the child's own component name (as Python's, the Go port still
  names the prefixed name; Go is being aligned).
- Event, task and session limits: see 24, 25 and 27 above.
- `notifications/tasks` dropped (Python sends none).

## Open bugs and follow-ups

Wire and parity:
- A missing resource answers -32002 here; Python answers -32602.  Check
  against the spec, then align.
- `Tool::tags` can be dropped by a later `meta(..)`, as prompt tags were.
- Mounted children's skills are not forwarded to the parent's `skills/list`;
  Python's `tool_names` renaming is missing; a provider tool's `Mcp-Param`
  mismatch answers 200 (rmcp: 400); masked text should name the component.
- Diamond mounts: a listener can miss a change it may see, because the top
  sends once, judged by the first path (R3-S1); 64 or more other changes
  between a diamond's two paths cause a duplicate announce (R3-N1); a tool
  falls through to the next provider when the finding provider returns
  nothing, prompts and resources answer unknown (R3-N2).  Merge both paths'
  components before deciding.
- `ServerHandle::get_tool` finds only registered tools; the HTTP `Mcp-Param`
  header check ignores injected tools.  Notifications and `call_tool` find
  `AuthMiddleware` only at the top of the stack; skills discovery rebuilds the
  catalog once per file under `AuthMiddleware`; skill-source updates are not
  delivered under it.  An auth-hidden tool with a mismatched `Mcp-Param`
  header must answer exactly like an unknown tool (the Go port had this bug).
- `RequestError` cannot implement `std::error::Error` (blanket `From`
  overlap); attribute macros do not inject `FromContext` parameters (needs
  `#[from_context]`); an in-process call past the stopped check can still run
  while extensions stop.
- Skills: YAML 1.1 parity is deferred (`yaml_serde` cannot report scalar
  style, so `name: yes` is accepted); the MIME table has about 20 extensions
  against Python's `mimetypes`; `Skill::new` YAML quoting differs from Go
  (digests unaffected); the SKILL.md resource name is `{skill}/SKILL.md` (Python)
  while the conformance check wants the frontmatter name (listed as an
  expected failure).
- Conformance skips 5 server-stateless subscription checks.
- `docs/apps.md` says a `ui://` template alone does not advertise the apps
  extension, but `capabilities.rs` does; align doc and code with Go and Python.
- `Route` duplicates `AuthRoute` path validation; merge.
- File store: a read-only entry file makes `delete` return false and leaves it
  under a `.tmp` name (edge case, decide); the cull's compare-then-remove can
  race a concurrent put; `the_file_store_passes_the_store_checks` takes about
  57 s alone and timed out at 125 s under load: speed it up or raise its timeout.
- Skeleton crates are publishable; set `publish = false` on any that holds no
  code when releasing (release-plz is inert while `CARGO_REGISTRY_TOKEN` is unset).
- `cargo nextest run -p fastmcp-rs` without `--all-features` fails to compile
  (12 E0277 errors; the URL client needs `http-client` in tests): gate the
  tests on features and add a per-package test build to CI.
- `context/snapshot.rs` unused-self warning fails clippy only on the Windows target.
- A skills test binds a Unix socket under `TMPDIR` and fails when the path
  exceeds the `sun_path` limit (108 bytes Linux, 104 macOS): bind under a short
  directory or skip with a clear message.
- Publishing (crates.io names are held by third parties for `fastmcp`,
  `fastmcp-rs`, `fastmcp-macros`) is deferred; users install from git.
- Macros resolve the main crate path through `proc-macro-crate`, so a
  renamed dependency works.  Keep it that way.

The Linux Test and interop jobs free runner disk before compiling.  The
signal tests hold the testserver's stdin open through process exit, so
coverage of `run_http` does not depend on whether stdin EOF wins a race.

## How to work

Quality gates.  Run with `PATH=$HOME/.cargo/bin:$PATH`; the recipes are in
`justfile`, and each CI job runs one:
- `just check` runs `fmt-check lint crates test features doc deny spell
  actionlint msrv cov`.  It is the gate; it must pass at 100% line coverage
  (`coverage_min` in the justfile; do not lower it or widen `coverage_ignore`).
- `just conformance` (needs Node and network) when protocol behaviour
  changes; `just interop` (needs uv and network) when skills, manifest or
  anything with a Python peer changes; `just conformance-authorization` for
  the OAuth server.
- `just spell` runs `typos` with `_typos.toml`; add real words under
  `[default.extend-words]` and generated vectors under `extend-exclude`.
  There is no Markdown linter.  `PARITY.md` is not compiled into a doctest
  (only `docs/` pages and the README are), and `CHANGELOG.md` need not list it.
- Five repeats: `cargo nextest run` five times, shuffled.  No sleeps, no
  fixed ports; use tokio's paused time or fakes.
- `just check` builds tests with all features.  When changing feature gates,
  also compile the default-feature tests with
  `cargo test --locked -p fastmcp-rs --no-run`; tests that call URL clients
  require `http-client`.
- A change a user would notice updates the page in `docs/` (indexed by
  `docs/llms.txt`, and listed in `doc_examples.rs` for a new page),
  `skills/fastmcp-server/references/rust.md` and `CHANGELOG.md`.  Doc
  `rust` blocks are doctests.
- Tests: failing test first; flat, small, table-driven; real objects over
  mocks; outcomes, not internals.  Silence a lint with `#[expect(..., reason)]`.
  `Cargo.lock` is committed and `--locked` is used.

The core visibility rule: a hidden, disabled or auth-hidden component answers
exactly like an unknown one on every path: call, get, read, completion,
`Mcp-Param-*` header checks (status and text), list-changed notifications,
in-process calls, task calls, and through mounts, namespaces and transforms.
Also: errors that are not JSON-RPC errors are always masked; bound everything
a client controls (counts, bytes, open streams); a failed store read fails the
request closed; every check reads state as it is when it runs, with no cache
that outlives the request; shutdown waits for every handler it started;
masking follows the server that owns the component.  For each remaining
workstream, read the Go landed code and the bug classes above first, carry
every fix over from the start, and add the test that would have caught it.

Review: a security review by an agent that did not write the change, which
writes failing tests first for each finding, before the change lands.  Auth,
sessions, caching, proxy and anything that serves callers' data always get one.

Landing: one worktree per workstream, created from `origin/main`
(`git worktree add .worktrees/<slug> -b <slug> origin/main`).  Commit in the
worktree with a one-line subject and a short paragraph on why.  Before
landing, `git fetch` and rebase onto `origin/main`.  For any OS-specific or
large change (anything touching the filesystem, process handling, sockets or
TLS), push the branch and open a draft PR to probe macOS, Windows and
coverage CI; fix what it finds.  Then push to `main`, and confirm main CI is
green before cleaning up the worktree and starting the next piece.  Rust
builds go in the worktree's own `target/`; delete scratch targets afterwards
(a stray 30 GB target filled a disk once).  Poll CI sparingly (`--interval 60`).

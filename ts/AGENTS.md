# fastmcp-ts — project context

This package lives in `ts/` of the FastMCP repository. Paths below are relative to `ts/` unless they say otherwise. Run npm commands from `ts/`; `npm ci` there installs the npm workspace declared in the root `package.json`.

TypeScript/Node.js implementation of [FastMCP](https://github.com/PrefectHQ/fastmcp). Covers all three pillars: servers, clients, and apps.

## Documentation

When writing, revising, reorganizing, or reviewing anything in `docs/` (concept guides, feature pages, API references, tutorials, or docstrings that compile into the docs), follow the conventions in the `ts-docs` skill at `.agents/skills/ts-docs/SKILL.md` (repository root). The TypeScript docs site is its own Mintlify project, configured in `ts/docs/docs.json`; the Python docs in the root `docs/` are a separate site.

## Releases

Releases are automated with changesets. On every push to `main`, the TypeScript release workflow (`.github/workflows/ts-release.yml` at the repository root) opens or updates the "Release fastmcp-ts" PR from the files in the root `.changeset/`, and publishes to npm when that PR merges. No changeset file → no version bump → no release. Any PR that changes npm-visible behavior (published code under `src/`, the CLI, dependencies, build config) must include a changeset: run `npx changeset` and pick the semver level. Docs-site-only (`docs/`) and CI-only changes need none.

## Key decisions

**Runtime:** Node.js only. No browser support.

**Protocol eras:** FastMCP is dual-era. One server instance serves both the 2025 legacy revision and the modern 2026-07-28 revision — a hybrid HTTP router forks the legacy sessionful transport from the modern stateless `createMcpHandler` path — and a client negotiates which era to use per connection. This split is the backdrop for the era-gated behavior described throughout this document: server→client requests (sampling/elicitation/roots), session state, `ping`/`setLogLevel`, and resource subscriptions each behave differently per era. The library `Client` default is `{ mode: 'auto' }` — probe once, modern when offered, legacy fallback (see Client → version negotiation).

**SDK foundation:** Built on the v2 scoped MCP SDK packages (`@modelcontextprotocol/{client,core,node,server,server-legacy}`; versions in `package.json`), replacing the 1.x `@modelcontextprotocol/sdk`. `ProtocolError` / `ProtocolErrorCode` replace `McpError` / `ErrorCode`. The frozen `@modelcontextprotocol/server-legacy` carries the 2025-era transports and backs the built-in OAuth authorization server.

**Multi-round-trip (MRTR / input-required):** A handler returns `inputRequired(...)` (re-exported from `fastmcp-ts/server`, alongside `acceptedContent` / `inputResponse`) to ask the caller for more input mid-call. The caller re-invokes with `ctx.inputResponses` populated; flow state is carried across rounds via `ctx.requestState<T>()` / `ctx.mintRequestState<T>(payload)` (HMAC-signed when `FastMCPOptions.requestState` is set). Tuned through `FastMCPOptions.inputRequired`. This is the era-transparent replacement for push-style `ctx.sample()` / `ctx.elicit()`, which are deprecated and era-gated (see Context).

**HTTP request context and trusted-proxy auth:** `ctx.http` exposes the carrying HTTP request per request (`headers` as web-standard `Headers`, `method`, origin-form `url`); `undefined` on stdio. Credential headers (authorization, cookie, proxy-authorization, mcp-session-id, plus `FastMCPOptions.http.redactHeaders`) are withheld from `headers` and listed in `redactedHeaderNames` — observable, configurable (`exposeHeaders` opts out), never silent. It is context, not identity — authorization from headers goes through `FastMCPOptions.auth` with a `RequestVerifier` (`verifyRequest(request) => AccessToken`, sees the FULL wire headers), so header-established identity flows through `ctx.auth`, per-item auth checks, and CachingMiddleware's token-hash partitioning (the gate 500s on an empty `token` to protect that partitioning). `forwardableHeaders()` is the egress helper; it strips credentials, hop-by-hop, and `mcp-*` headers before forwarding.

**Remote auth and protected resource metadata:** `remoteAuth({ verifier, authorizationServers, baseUrl, ... })` (`src/server/auth/remote.ts`) wraps a `TokenVerifier` or `RequestVerifier` and attaches `protectedResource` config. `run()` reads it with `getProtectedResource` and serves the RFC 9728 document at the path-scoped URL (`/.well-known/oauth-protected-resource` + the MCP path) as a custom route, so it dispatches before auth. Every 401 carries `bearerChallenge(...)` with `resource_metadata` (and `scope` when `scopesSupported` is set). `baseUrl` is the public URL behind any proxy, without the MCP path. `oauth` takes precedence over `remoteAuth`; the built-in `oauth` mode serves the same path-scoped URL.

**Schema validation:** [Standard Schema](https://standardschema.dev/) (`@standard-schema/spec`) is the validation backbone. This is the shared interface implemented by Zod, Valibot, ArkType, and others — accepting it means callers are not locked to a specific library.

**Server API style:** Options object pattern. No decorators, no classes required. Config and handler are separate arguments — callbacks do not live inside config objects:

```typescript
mcp.tool({ name: 'add', input: z.object({ a: z.number(), b: z.number() }) }, ({ a, b }) => a + b)
```

This also gives TypeScript left-to-right generic inference: the schema type is resolved from the first argument before the handler type is checked.

**Context injection:** Ambient via `AsyncLocalStorage` — tool, resource, and prompt handlers call `mcp.getContext()` anywhere in the call tree during a request. Returns a fixed `McpContext` type (no generics):

```typescript
mcp.tool({ name: 'add', input: z.object({ a: z.number(), b: z.number() }) }, async ({ a, b }) => {
  const ctx = mcp.getContext()
  await ctx.info('adding numbers')
  return a + b
})
```

`mcp.getContext()` throws if called outside a live request handler.

**Tool return value conversion:** Magic conversion with an explicit escape hatch. The framework automatically converts return values to MCP content:

| Returned value | Conversion |
|---|---|
| `string` | Text content block |
| `number`, `boolean` | Stringified text content block |
| `undefined` / `void` | Empty result |
| Plain object | JSON text content block + `structuredContent` |
| Array | JSON text content block (no `structuredContent` — MCP spec requires it to be a plain object) |
| `Image(buffer, mimeType)` | Image content block |
| `File(buffer, name, mimeType)` | Binary blob content block |
| `ToolResult(...)` | Passed through as-is (escape hatch for full control) |

Binary types (`Buffer`, `Uint8Array`) always require an explicit wrapper — MIME type cannot be inferred. `ToolResult` is the escape hatch for returning multiple content blocks, suppressing `structuredContent`, or constructing raw MCP output.

**Tool name and description inference:** When `name` is omitted from `ToolConfig`, the handler function's `.name` property is used. When `description` is omitted, it is derived from the resolved name by converting camelCase to words (`getWeather` → `"get weather"`). Both are overridable by explicit values in config.

**Disabled tools:** A tool registered with `disabled: true` is completely inaccessible — it is hidden from `listTools` responses and rejected with `InvalidParams` on `tools/call`. Clients cannot distinguish a disabled tool from a non-existent one. This matches Python FastMCP's behavior.

**JSON Schema advertisement vs Standard Schema validation:** `ToolConfig` has two orthogonal layers for schemas:
- `input` / `output` — Standard Schema validators used for runtime validation. Works with any Standard Schema-compliant library (Zod, Valibot, ArkType, etc.) via `~standard.validate()`.
- `inputSchema` / `outputSchema` — explicit JSON Schema objects advertised to clients in `tools/list`. If omitted, FastMCP auto-generates from `input`/`output` via Zod v4's `z.toJSONSchema()`. A `warn`-level framework log (`component: 'tool'`) is emitted through `FastMCPOptions.logger` when auto-generation falls back to `{ type: 'object' }` (i.e., when the schema is not a Zod v4 schema); each intermediate strategy failure also logs at `debug`. See Framework logging below.

**Input schema validation:** When `input` is provided, the client-supplied arguments are validated before the handler runs. A validation failure returns `isError: true` with a message naming each bad field, per the MCP spec's tool error handling, so the model can correct the call. The handler is never invoked.

**Output schema validation:** When `output` is provided, the handler's raw return value is validated against it before `convertResult` runs. Validation uses `~standard.validate()`, so it works across all Standard Schema libraries. Primitives, objects, and arrays are all valid output types — the output schema describes the handler's contract, not the MCP content shape. Validation failure returns `isError: true` (a tool execution error, not a protocol error, because the client's input was valid).

**Pagination:** `tools/list`, `resources/list`, `resources/templates/list`, and `prompts/list` all support cursor-based pagination per the MCP spec. Page sizes default to 50 and are configurable via `FastMCPOptions.toolsPageSize` / `FastMCPOptions.resourcesPageSize` / `FastMCPOptions.promptsPageSize`. Cursors are base64url-encoded identifiers (tool name, resource URI, or prompt name); a stale or invalid cursor throws `McpError(InvalidParams, 'Invalid or expired cursor')`. `InvalidParams` (not `MethodNotFound`) is used for unknown identifiers — the name/URI is a parameter, not a method.

**Dynamic registration:** Tools, resources, and prompts can be registered before or after `run()` is called. Adding a component to a running server automatically sends the appropriate `list_changed` notification to connected clients.

**Resources:** Registered with `mcp.resource(config, handler)`. FastMCP auto-detects whether the URI is a static resource or a URI template by checking for `{` in the URI string — no separate method needed:

```typescript
// Static resource
mcp.resource({ uri: 'memo://readme', name: 'readme' }, () => 'Hello!')

// URI template — handler receives extracted params
mcp.resource({ uri: 'user://{id}' }, ({ id }) => `User ${id}`)
```

Static resources are served via `resources/list` + `resources/read`. Templates appear in `resources/templates/list` and are matched at read-time using RFC 6570 regex extraction. Three template parameter styles are supported: simple `{id}` (single path segment), wildcard `{path*}` (multi-segment), and query `{?q,lang}`.

**Resource return value conversion:** The `convertResourceResult()` function maps handler output to MCP `ReadResourceResult`:

| Returned value | Conversion |
|---|---|
| `string` | Text content (`mimeType` defaults to `text/plain`) |
| `Buffer` / `Uint8Array` | Base64 blob content (`mimeType` defaults to `application/octet-stream`) |
| Plain object / array | JSON-serialised text content (`mimeType` forced to `application/json`) |
| `null` / `undefined` | Empty text content |
| `ResourceResult(contents)` | Passed through as-is (escape hatch for full control) |

**Resource config fields:** `uri` (required), `name`, `title`, `description`, `mimeType`, `size` (bytes hint, static resources only), `annotations` (`audience`, `priority`, `lastModified`), `timeout` (ms), `disabled`, `tags`, `auth`, `complete`. `title`, `size`, and `annotations` are forwarded verbatim in list responses. `size` is omitted from template list responses (unknown for parameterized URIs). `complete?: Record<string, CompleteCallback>` maps a template parameter name to a completion callback (see Argument completion).

**Resource timeout:** Same `Promise.race` + `clearTimeout` pattern as tools. A timed-out handler throws an error that propagates as a JSON-RPC error to the client.

**Resource subscriptions:** `client.subscribeResource(uri, handler)` registers a `ResourceUpdateHandler = (uri: string) => void | Promise<void>` that fires when the server signals an update for that URI; `client.unsubscribeResource(uri)` removes it. Subscriptions are tracked in a `Map<uri, ResourceUpdateHandler>` on the client instance. The client is era-transparent: on a legacy connection it sends the `resources/subscribe` / `resources/unsubscribe` RPCs; on a modern connection it drives the `subscriptions/listen` bus via `_refreshResourceListenSubscription()` instead.

Server side: the legacy-era `resources/subscribe` / `resources/unsubscribe` handlers maintain a per-session subscription set (`__fastmcp_resource_subscriptions` in session state). Those RPCs are absent from the modern wire registry, so `_makeServer({ modern: true })` does not advertise `resources.subscribe`; modern connections use the `subscriptions/listen` bus. `mcp.notifyResourceUpdated(uri)` is the single public change signal across both eras — it pushes `notifications/resources/updated` to subscribed legacy sessions and publishes to the modern bus (which does its own per-stream filtering), so calling it for a URI with no subscribers is safe and cheap.

**Prompts:** Registered with `mcp.prompt(config, handler)`. Config fields: `name` (inferred from `handler.name` when omitted), `title`, `description` (inferred via camelCase→words when omitted), `arguments` (array of `{ name, description?, required?, complete? }`), `disabled`, `timeout`, `auth`. Each argument may carry a `complete?: CompleteCallback` for argument completion (see Argument completion). Required arguments are validated before the handler runs — missing a required arg returns `InvalidParams` without invoking the handler. Handler receives a `Record<string, string>` of the supplied arguments and can return:

| Returned value | Conversion |
|---|---|
| `string` | Single user text message |
| `PromptMessage` | Wrapped in a one-element array |
| `PromptMessage[]` | Used as-is (multi-turn sequence) |
| `PromptResult(messages, description?)` | Passed through as-is (escape hatch) |

Content types for `PromptMessage.content`: `text`, `image`, `audio`, `resource` (embedded), `resource_link`.

**Argument completion (server):** `completion/complete` is served from the `complete` callbacks on resource templates (`ResourceConfig.complete[param]`) and prompt arguments (`PromptArgument.complete`). A `CompleteCallback = (value, context?) => string[] | CompletionResult | Promise<...>` receives the partial value plus any resolved sibling arguments and returns suggestions; `normalizeCompletion` caps `values` at the 100-item wire limit and fills `total` / `hasMore`. The `completions` capability is advertised unconditionally in both eras (not era-forked), because `completion/complete` is in both era wire registries.

**Tool `title`:** `ToolConfig` accepts an optional `title?: string` field (MCP 2025-03-26, from `BaseMetadataSchema`). Intended for UI display; takes precedence over `name` for human-readable labels. Passed through in `tools/list` responses. Transforms can read and rewrite `title` via `ToolView.title`.

**Context (`McpContext`):** The object returned by `mcp.getContext()` during a request. Fields and methods:

| Member | Description |
|---|---|
| `auth` | `AccessToken \| undefined` — verified bearer token for the request |
| `requestId` | `string \| undefined` — MCP request ID from the incoming message |
| `log(level, message, loggerName?)` | Send a log notification to the client (RFC 5424 levels) |
| `debug/info/notice/warning/error/critical/alert/emergency(msg, loggerName?)` | Convenience log shorthands |
| `reportProgress(progress, total?, message?)` | Send `notifications/progress` — no-op when no `progressToken` in the request |
| `sample(params)` | Ask the client to perform LLM inference (`sampling/createMessage`) — throws if client lacks `sampling` capability; on legacy HTTP the request rides the in-flight call's stream (see push routing below) |
| `elicit(message, schema)` | Ask the client to collect user input via a form — throws if client lacks `elicitation` capability; on legacy HTTP the request rides the in-flight call's stream (see push routing below) |
| `listRoots()` | Fetch declared filesystem roots from the client — throws if client lacks `roots` capability; on legacy HTTP the request rides the in-flight call's stream (see push routing below) |
| `getState(key)` | Read a value from per-session state |
| `setState(key, value)` | Write a value to per-session state (survives across requests in the same session) |
| `deleteState(key)` | Remove a value from per-session state |

**Legacy-HTTP push routing:** `sample`, `elicit`, and `listRoots` raise a server→client request. On a legacy sessionful HTTP connection FastMCP tags each with the in-flight tool call's request id (`relatedRequestId = sdkCtx.mcpReq.id`), so the request rides that call's POST response stream instead of the standalone server→client stream (`_GET_stream`). This removes a startup hang: the standalone stream opens only after the client's post-`initialize` `GET`, and the sessionful SDK transport drops a request sent before that stream attaches (a fresh `GET` carries no `Last-Event-ID`, so nothing replays it). The threading is unconditional and safe on the other paths — the modern era gate throws before any wire send, and the stdio transport ignores send options (single pipe). Same pattern the SDK's own legacy `inputRequired` shim uses for its embedded legs. See `src/server/context.ts` and the discriminating regression in `tests/server/legacy-http-push-routing.test.ts` (which never opens a `GET`).

Session state is available on stdio (a single shared map for the transport's lifetime) and legacy HTTP sessions (each an isolated `Map<string, unknown>`). On a modern (2026-07-28) HTTP request there is no session store — every request runs statelessly — so `getState` / `setState` / `deleteState` each throw a pointed error (`SESSION_STATE_MODERN_HTTP_ERROR`) rather than silently reading or writing a fresh per-request map. Use `ctx.requestState()` for per-request state and `ctx.mintRequestState()` to carry state across a multi-round-trip flow (see MRTR).

**Transport / `run()` API:** Single `mcp.run()` method with optional config object. Transport and HTTP options are resolved via the priority chain: **code > env vars > defaults**. This means a deployed server needs no code changes to switch transports — only env vars.

```typescript
mcp.run()                                         // fully env-driven
mcp.run({ transport: 'http' })                    // transport fixed; port/host from env
mcp.run({ transport: 'http', port: 3000 })        // fully explicit
```

Env vars: `MCP_TRANSPORT`, `MCP_HOST`, `MCP_PORT`, `MCP_PATH`. `PORT` (no prefix) is read as a fallback for `MCP_PORT` to support platforms (Railway, Render, Heroku) that set it automatically. Defaults: stdio transport, port 3000, host `127.0.0.1` (loopback, parent-fastmcp parity — a loopback default auto-enables DNS-rebinding protection; see below), path `/mcp`.

Supported transports: `stdio`, `http` (Streamable HTTP). SSE is not supported — `SSEServerTransport` is deprecated in the MCP SDK; Streamable HTTP supersedes it.

**SSE resumability (SEP-1699):** the legacy (2025-era, sessionful) Streamable HTTP branch (`_dispatchLegacyHttp`) constructs the SDK transport with a bounded per-session `eventStore` (`src/server/legacyEventStore.ts`, `BoundedEventStore`) plus a `retryInterval`. So every `2025-11-25`+ POST SSE stream opens with a priming event — an SSE `id:` with empty `data:` (a `Last-Event-ID` resume anchor) carrying a `retry:` reconnect hint — and a client that reconnects with a `GET`+`Last-Event-ID` replays events stored after that id (an unknown/evicted id gets a hard `400`, never a silent partial replay). Note the wider wire change: `storeEvent` is not version-gated, so result events now carry an `id:` for pre-2025-11-25 clients too (spec-safe — `id` is a core SSE field); only the empty-`data` priming event is version-gated. Retention is a COUNT cap — `DEFAULT_MAX_EVENTS` (256) events per session, not a byte cap, so a burst of large tool results can retain 256 large messages. The store is freed only on GRACEFUL session close (client `DELETE` or `mcp.close()`); a client that drops TCP without a `DELETE` leaves the session + store resident until shutdown (pre-existing legacy-session retention, heavier per session now; no idle reaper). No operator option is exposed (the SDK default cadence is fine). Legacy-branch only — the modern `subscriptions/listen` stream is a separate mechanism with its own priming.

**DNS-rebinding protection:** `FastMCPOptions.dnsRebinding` guards the HTTP transport by validating `Host` / `Origin` headers (hostname-only, port-agnostic; mismatch → `403`). Default posture (option omitted): protection auto-enables only when `run()` binds to a loopback host (`127.0.0.1`, `::1`, `localhost`) — the deployment the attack targets. Because the default bind host is loopback (`127.0.0.1`), a zero-config server gets protection out of the box. A bind to a routable interface (e.g. an explicit `0.0.0.0`) is left open, and the first such serve with no `dnsRebinding` config logs a one-time warning (`_dnsRebindingWarned`, deduped per process; any explicit `dnsRebinding` — even `enabled: false` — suppresses it). Routable deployments opt in with `allowedHosts` / `allowedOrigins`. stdio is unaffected.

For HTTP, the bound address (including the OS-assigned port when `port: 0` is used) is available via `mcp.address` after `run()` resolves. Returns `null` for stdio or before `run()` is called.

The `stdio` transport accepts optional `stdin`/`stdout` stream overrides in `RunOptions` (defaults to `process.stdin`/`process.stdout`). This allows stream injection in tests without spawning a child process.

**Package entrypoints:** Pillars are exposed as subpath entrypoints — `fastmcp-ts/server` and `fastmcp-ts/client` — so consumers only pull in what they use.

**Framework logging:** `FastMCPOptions.logger` accepts any object with `debug`/`info`/`warn`/`error` methods, each `(message, meta?)`. `console` and Winston satisfy this directly; Pino needs a small adapter (see `docs/servers/logging.mdx`). `FastMCPOptions.logLevel` gates what reaches the logger. Its type is `FrameworkLogLevel` (`'debug' | 'info' | 'warn' | 'error' | 'silent'`), a separate axis from the client-facing `LogLevel` used by `ctx.log` above; the two never mix. Precedence: `logLevel`, then the `FASTMCP_LOG_LEVEL` environment variable (case-insensitive), then `info`. A malformed value in either throws at construction, for every transport. Every framework log goes to stderr, by construction; stdout carries the stdio protocol stream and must never carry a log. The built-in default logger renders a styled startup banner on a TTY (unless `NO_COLOR` is set) and plain `[fastmcp] LEVEL message {"meta":"json"}` lines otherwise. Server start, the listening URL, and session open/close are now logged (info/debug). `createProxy`/`buildProxyFromClient` also accept `logger`/`logLevel`, forwarded to the proxy's internal `FastMCP`; a proxied server's capability-probe failures now log at `warn` or `debug` instead of being swallowed. Full page: `docs/servers/logging.mdx`.

**Middleware:** Registered with `mcp.use(mw)` (fluent) or via `FastMCPOptions.middleware`. The `Middleware` interface has three hook levels:

- `setup?(server)` — called once per `Server` instance; use to register notification handlers. `use()` calls `setup` immediately on `_primaryServer` so handlers are active before `connect()`/`run()`. HTTP sessions also call `setup` via `_makeServer()`.
- `onRequest?<T,R>(ctx, next)` — coarse hook that fires for every request that has no more-specific hook on that middleware instance.
- Per-method hooks: `onCallTool`, `onListTools`, `onReadResource`, `onListResources`, `onListResourceTemplates`, `onGetPrompt`, `onListPrompts` — take precedence over `onRequest` for their specific MCP method.

**Tool error vs infrastructure error:** The try/catch that converts errors to `{isError:true}` lives *outside* the middleware chain and only catches non-`McpError`. `McpError` from any middleware (rate limiting, etc.) propagates as a protocol error, not a tool result. `ErrorNormalizationMiddleware.onCallTool` explicitly re-throws `McpError` for the same reason.

**Built-in middleware:**

| Class | Purpose |
|---|---|
| `LoggingMiddleware` | Logs method, outcome, and elapsed time. With no `emit` function (the default), writes through the server's framework logger to stderr. Pass an `emit` function to keep the pre-v-next `[fastmcp]`-prefixed-string format |
| `CachingMiddleware(ttl, keyFn?)` | TTL response cache; default key `method:authPartition:JSON(params)` partitions by identity (`anon` when unauthenticated, else SHA-256 of the bearer token — hash never raw); a custom `CacheKeyFn` **replaces** that partitioning (its owner then owns identity). Caches only the core read and call methods in `_cacheableMethods`, so never `resources/subscribe`/`unsubscribe` (mutate session state) or a method an extension added, and never `input_required` rounds (single-use flow token) |
| `RateLimitingMiddleware(limit, windowMs)` | Fixed-window token bucket; throws `ProtocolError(ProtocolErrorCode.InvalidRequest)` when exceeded |
| `SizeLimitingMiddleware(maxBytes)` | Throws `ProtocolError(ProtocolErrorCode.InternalError)` when serialised response exceeds limit |
| `ErrorNormalizationMiddleware` | `onCallTool` errors → `{isError:true}`; re-throws `ProtocolError`; `onRequest` errors → `ProtocolError(ProtocolErrorCode.InternalError)` |
| `CancellationMiddleware` | Registers `CancelledNotification` handler in `setup()`; cancels in-flight requests via `AbortController` + `Promise.race` |

---

**Transforms:** View-only projections applied to list responses. Components hidden by a transform (method returned `null`) are removed from list results but remain callable by their original name/URI. Registered with `mcp.transform(t)` (fluent) or via `FastMCPOptions.transforms`. Applied in registration order.

**View types** (read-only snapshots passed into transform methods):

| Type | Fields |
|---|---|
| `ToolView` | `name`, `title?`, `description`, `tags` |
| `ResourceView` | `uri`, `name`, `tags`, `mimeType?`, `title?` |
| `PromptView` | `name`, `description`, `tags` |

**`SynthesizedTool`:** Produced by `Transform.synthesizeTools(resourceViews, promptViews)`. Fields: `name`, `title?`, `description`, `inputSchema?`, `auth?`, `timeout?`, `handler`. After synthesis, each synthesized tool is run through the `transformTool` chain (so `NamespaceTransform` renames `list_resources` → `v1_list_resources`, `FilterTransform` can hide it, etc.). The `synthesizeTools` callback receives already-filtered (disabled + auth-checked) and already-transformed views — it will not see restricted or disabled content.

**Routing with transforms active:**

- `CallTool`: synthesized tools checked by name first → scan registered tools through `transformTool` chain for a name match → direct registry lookup fallback (enables calling hidden tools by original name)
- `GetPrompt`: scan registered prompts through `transformPrompt` chain first → direct registry lookup fallback
- `ReadResource`: direct URI lookup → direct template match → scan statics through `transformResource` for a URI match → scan templates through `transformResourceTemplate` for a template match

**Built-in transforms:**

| Export | Purpose |
|---|---|
| `renameTool(original, new)` | Renames a single tool in list responses; original name still routes at call time |
| `redescribeTool(name, desc)` | Replaces a tool's description |
| `FilterTransform({ tools?, resources?, resourceTemplates?, prompts? })` | Hides components where predicate returns `false`; `resourceTemplates` falls back to `resources` predicate when omitted |
| `NamespaceTransform(prefix)` | Prefixes all `name` fields — tools, resources, prompts. **Does not alter URIs** (prefixing a URI scheme like `v1_data://` violates RFC 3986 §3.1); clients read resources by their original URI |
| `ResourcesAsTools()` | Synthesises a `list_resources` tool listing visible, transformed resource views |
| `PromptsAsTools()` | Synthesises a `list_prompts` tool listing visible, transformed prompt views |
| `VersionFilter(tag)` | Shows only components whose `tags` array contains the given string; components with no tags are always excluded |

---

**Composition:** Two mechanisms — mounting and proxying.

**Architecture choice:** Thin wrapper over the existing registration system. Mounting copies registrations directly into the parent's internal maps (`_tools`, `_staticResources`, `_templateResources`, `_prompts`) via mirroring helpers, rather than a separate routing layer. This means transforms, middleware, and auth all work identically on mounted components — no special-case code in the request handlers.

**`parent.mount(child, prefix?): this`** — mirrors all tools, resources, and prompts from `child` into `parent`. The mirror is live: components registered on the child after `mount()` appear in the parent immediately. Mounting the same child twice is a no-op (guarded by `_mountedChildren: Set<FastMCP>`).

- **Prefix**: tool and prompt names become `${prefix}_${originalName}`; resource display names are prefixed the same way; **resource URIs are never altered** — prefixing a scheme (`v1_data://`) violates RFC 3986 §3.1, and routing already works by original URI.
- **Live updates**: `tool()`, `resource()`, and `prompt()` each fire `_toolRegisteredCallbacks` / `_resourceRegisteredCallbacks` / `_promptRegisteredCallbacks` after the map write. `mount()` pushes callbacks onto the child's arrays. Adding to the child triggers the parent's mirror, which in turn writes into the parent's maps and fires `_notify*ListChanged()` — so connected clients see the change immediately. Registering a name the child already has replaces the mirror, and `_removeTool()` / `_removeResource()` / `_removePrompt()` remove it through the matching `_*RemovedCallbacks`. Each mirror records its child in `mountedFrom`, so a name owned by anything else is still a collision.
- **Cascading**: the parent's mirror calls `this.tool(...)` / `this.resource(...)` / `this.prompt(...)`, which fire the parent's own callbacks. Grandparent chains propagate naturally.
- **Close**: `mount()` pushes a callback onto `parent._proxyCloseCallbacks` that drains `child._proxyCloseCallbacks`. When the parent closes, it drains its own proxy callbacks, which drain the child's — closing any underlying proxy SDK `Client` connections.

**`createProxy(config: ProxyTransport, name?): Promise<FastMCP>`** — returns a plain `FastMCP` instance whose handlers forward all calls to a remote MCP server. The returned value is just a `FastMCP` — `mount()` works on it identically to any in-process child.

Initial sync fetches tools, resources, resource templates, and prompts via `client.listTools()` etc. and registers forwarding handlers on the proxy instance. Passthrough uses `ToolResult(result)`, `ResourceResult(contents)`, and `PromptResult(messages, description)` so responses from the remote are returned verbatim without re-conversion.

The proxy registers `proxy._addCloseCallback(async () => client.close())` so that closing the parent (or calling `proxy.close()` directly) also closes the underlying SDK `Client` transport.

```typescript
type ProxyTransport =
  | { type: 'stdio'; command: string; args?: string[]; env?: Record<string, string>; cwd?: string }
  | { type: 'http'; url: string; requestInit?: RequestInit }
```

**OpenTelemetry:** `_makeServer` builds a `TracedServer` (`src/server/telemetry.ts`), which overrides the SDK `Server`'s `_wrapHandler` hook to open one SERVER span around every registered request handler, attributed per the MCP semantic conventions. Wrapping the handler, not the middleware chain, also traces requests rejected before the chain runs (unknown tool, auth check). In-process calls (`mcp.callTool()`) and mounted children run inside the parent's handler and get no span of their own. `@opentelemetry/api` is a required peer dependency at the SDK's own range (`^1.9.0`), so the app's copy owns the global tracer registry; a second, newer copy would ignore a provider registered by an older one. Span names, the caller-error codes that do not mark a span as an error, and `_meta` trace-context extraction follow the SDK's own tracing (typescript-sdk#3115) so spans do not change when FastMCP hands off to it. When that ships, pass `openTelemetry: false` to the SDK so each request keeps exactly one span.

---

**Extensions (`addExtension`):** `addExtension(extension)` takes any SDK `ServerExtension`. The SDK installs extensions only through `McpServer`, and we build a `Server`, so `_setupExtension` hands the extension its own `ServerExtensionContext`: `setRequestHandler` wraps each method in `contextStore` and `_middleware`, and `mcp` carries only `.server`. `setup()` runs in every `_makeServer()` (per request on modern HTTP), so extension state must live outside it. `addExtension` rebuilds `_primaryServer` at once, so a bad `setup` throws there. An async `setup` is refused because `_makeServer` is synchronous. `mount()` does not mirror extensions, as in Python's events. The SDK's `x-mcp-header` check needs an `McpServer`, so it does not run for event arguments, as it already doesn't for tools. Tests: `tests/server/extensions.test.ts`.

**Tasks (`task` on a tool):** when any registered tool sets `task`, `_makeServer` installs the SDK's `TasksExtension` through `_setupExtension` and adds a `tools/call` middleware outside `_middleware`. For a client that declares the extension, the middleware creates the task and runs `next` in the background, so user middleware, validation and auth see an ordinary call and its real result. The auth check also runs before creation, so a refused caller gets the error and no task. A task belongs to the token's client ID, issuer and subject, or to the token hash when there is no subject, because a client ID can name an app with many users (Python's `current_principal` does the same). A server on a pinned stdio connection that had no `task` tool when it was built runs later ones inline, because capabilities are fixed by then. `TaskRunner` (`src/server/tasks.ts`) holds the one `InMemoryTaskStore` per FastMCP, because modern HTTP builds a server per request. It replaces the request's `signal`, `notify` and `log`, which are dead once the response is sent, and runs the `inputRequired` loop that the client's retries would otherwise drive, renaming a repeated input key because a task may use each key once. Mounted tools keep their config, so the parent serves their tasks. Tests: `tests/server/tasks.test.ts`.

## OpenAPI generation

**`createOpenAPIServer(options)`** (`src/server/openapi/`) builds a plain `FastMCP` from an OpenAPI 3.0/3.1 spec — the TypeScript port of Python FastMCP's `FastMCP.from_openapi` / `OpenAPIProvider`. Standalone function (like `createProxy`), not a static method: no import cycle with `FastMCP.ts`, tree-shakeable, and registration goes through the ordinary `tool()`/`resource()` APIs so middleware/transforms/auth work unchanged.

**Parity contract:** generated component names, input schemas, output schemas, wrap markers, collision suffixes, and route-map semantics match the Python implementation byte for byte. The contract is pinned by snapshots in `tests/fixtures/openapi/` that are **generated by the Python implementation** (`generate_snapshots.py` documents regeneration). Any intentional divergence needs a snapshot regen plus matching changes on the Python side — do not hand-edit snapshots.

**Module layout** mirrors the Python source, one file per ported module, so parity review is file-by-file: `parser.ts` (spec → `HTTPRoute` IR; local-only `$ref` resolution — external refs throw from bodies/responses, skip the parameter otherwise), `jsonSchema.ts` (3.0 nullable → type arrays, oneOf → anyOf for all 3.x, OpenAPI keyword stripping), `schemas.ts` (flat input schema + parameter map, `name__location` collision suffixing, allOf merge, discriminator-subtype flattening, output-schema extraction with the `{result}` wrap + `x-fastmcp-wrap-result` marker — the exact marker string is load-bearing for cross-runtime clients), `naming.ts` (operationId → `names` → summary → `METHOD_path`; slugify; 56-char truncate BEFORE numeric dedup), `routing.ts` (RouteMap matching, default everything → tool), `director.ts` (flat args → HTTP request: query style/explode rules, path encoding `quote(safe="")` + `.` → `%2E`, body dispatch on FIRST declared content type), `execute.ts` (fetch + `AbortSignal.timeout`, Python-compatible error strings `HTTP error {code}: ...` / `HTTP request timed out (...)` / `Request error (...)`), `index.ts` (assembly + `componentFn`/`routeMapFn` hooks, exceptions swallowed with warnings, Python parity).

**Deliberate quirks (do not "fix" without a parity decision):** the flat input schema keeps an empty `required: []`; the `x-fastmcp-top-level-schema` marker leaks into advertised output schemas; the request-body content schema is mutated in place at parse time and the director reads the mutated version; a single body property is sent as the raw value (not JSON-wrapped) only when the content schema is a genuine primitive/array. All but the raw-value narrowing are Python behavior.

**Known divergences from Python:** inbound MCP HTTP request headers are NOT forwarded to the upstream API (TS `McpContext` exposes no inbound-header surface — follow-up); the spec is not validated (Python's pydantic models hard-fail malformed specs, TS skips malformed pieces with warnings); HTTP error detail appends raw response text where Python renders parsed objects; body-schema `required` fields are honored even when the spec says the requestBody is optional (#82), while Python leaves them optional after `required: false` or a default on the body; when the requestBody isn't marked required, names its schema requires but never defines stay in the tool's `required`, while Python drops them. Access-mode filtering shipped here first: input schemas drop `readOnly` properties and output schemas drop `writeOnly` properties, with only the removed names pruned from `required` (an untouched schema passes through byte-identical, so the empty `required: []` quirk survives; the parameter map keeps filtered names so stray arguments still route to the body). The snapshots were regenerated from Python main plus `tests/fixtures/openapi/patch_parity_venv.py`, which applies the pending Python change verbatim; regenerating from unpatched Python main will NOT reproduce them until the Python half lands, after which that script is deleted. Snapshot regeneration must run with `PYTHONHASHSEED=0`; Python main's parser builds `$defs` by iterating a set, so key order depends on the hash seed. Issue-driven divergence (an upstream Python bug faithfully ported, then deliberately fixed here): output schemas strip `format` keywords because MCP SDK v2 enforces format assertions on structured results and response data belongs to the upstream API (#84 — input schemas keep `format`).

**No runtime input validation:** generated tools register raw `inputSchema` (advertised verbatim), matching both Python and this repo's raw-schema contract — and keeping ajv out of the CLI bundle. Zero new dependencies (`yaml` was already a runtime dep).

**`list_changed` capability:** FastMCP advertises `tools: { listChanged: true }`, `resources: { listChanged: true }`, `prompts: { listChanged: true }`. `FastMCPOptions.listChanged: false` advertises all three as `false`, so the SDK closes a modern `subscriptions/listen` stream right after its acknowledgement. Without it, a serverless `fetch()` deployment holds every listen stream until the platform timeout. In tests, use `client.setNotificationHandler(ToolListChangedNotificationSchema, callback)` — the SDK `Client` constructor's `listChanged` option has a known in-process delivery issue and is unreliable in the same-process test environment.

---

## Apps

**Extension key:** `io.modelcontextprotocol/ui`, advertised under `serverCapabilities.extensions` with value `{ mimeTypes: ['text/html;profile=mcp-app'] }` (`UI_RESOURCE_MIME_TYPE`). A legacy client reads it from the `initialize` handshake; a modern (2026-07-28) client reads it from the `server/discover` document — the same advertisement, a different discovery surface. Only added when `_hasUiComponents()` returns true. `_primaryServer` is rebuilt at the start of `connect()` so registrations made after the constructor (the common case) are captured.

**`_hasUiComponents()`:** Returns true if any registered tool has a `ui` field, or if any registered resource URI starts with `ui://`. Called inside `connect()` to decide whether to include the extension in `ServerInfo`.

**`isUiCapable(clientCapabilities)`:** The per-request check for whether a client can render UI. Per SEP-1865 the client must declare `mimeTypes` (REQUIRED) as the *value* of its own `io.modelcontextprotocol/ui` capability entry; `isUiCapable` returns true only when that array includes `text/html;profile=mcp-app` — a bare presence of the extension key is insufficient.

**`shouldServeUi(clientCapabilities)`:** The gate request handlers call. It gates `tools/list`, `tools/call`, `resources/list` and `resources/read`. It returns `isUiCapable(clientCapabilities)`, and it also returns true when `getClientCapabilities()` is `undefined`. In normal operation that happens on the stateless 2025-era HTTP path (`fetch()`, or `run()` with `stateless: true`), where each request runs on a fresh server instance and only `initialize` carries capabilities. A stdio or in-memory client that sends a request before `initialize`, which the protocol forbids, also gets an open gate; sessionful HTTP rejects such a request with 400. The `initialize` response already advertised the extension, so closing the gate there would make the advertisement false (issue #113). Known capabilities that lack the app profile keep the gate closed.

**`ToolConfig.ui`:** Optional `UiToolMeta` field on tool config:

```typescript
interface UiToolMeta {
  visibility?: Visibility[]   // ['model'] | ['app'] | ['model','app']
  resourceUri?: string        // defaults to `ui://${name}` when omitted
}
```

`listTools` filters out tools where `visibility` does not include `'model'`. For UI-capable clients, each tool response includes `_meta.ui` with `resourceUri` and `visibility`. Tools without a `ui` field are always included in `listTools` normally.

**Graceful degradation:** When a tool with a `ui` config is called and the gate is closed (`shouldServeUi` is false), the MCP layer removes `structuredContent` and returns the rest of the result unchanged. The text `content` from `convertResult` or from the author's `ToolResult` reaches the client, and a component-tree return keeps its JSON text in `content`, the same text a UI host receives. Exception: a tool with `output` or `outputSchema` keeps `structuredContent`, because the spec and the SDK client require it when an output schema is advertised. The framework never substitutes placeholder text.

**`ResourceConfig.ui`:** Optional `ResourceUiMeta` field:

```typescript
interface ResourceUiMeta {
  csp?: CspPolicy
  permissions?: BrowserPermissions
  domain?: string
  prefersBorder?: boolean
}
interface CspPolicy {
  connectDomains?: string[]
  resourceDomains?: string[]
  frameDomains?: string[]
  baseUriDomains?: string[]
}
interface BrowserPermissions {
  camera?: Record<string, never>
  microphone?: Record<string, never>
  geolocation?: Record<string, never>
  clipboardWrite?: Record<string, never>
}
```

These are forwarded as `_meta.ui` in `resources/list` and `resources/read` responses for UI-capable clients. `CspPolicy` uses per-directive domain arrays rather than a flat string (spec-aligned). `BrowserPermissions` is a keyed object (presence of a key grants that permission) rather than a string array.

**`McpContext.resolveToolName(name)`:** Added to the `McpContext` interface. Default implementation in `createContext()` is `(name) => name` (identity). `_mirrorTool` in `FastMCP` overrides it in the child's `McpContext` to `(name) => \`${prefix}_${name}\`` so that handlers inside a mounted child resolve the prefixed name when generating action strings.

**`actionRef(name)`:** Standalone helper exported from `src/server/apps/actionRef.ts`. Reads `contextStore.getStore()?.resolveToolName(name) ?? name`. Called at handler execution time (not at registration time), so the correct prefix is resolved from `AsyncLocalStorage` context. Used by provider Button components to generate mount-prefix–aware action strings.

**`FastMCPApp`:** Thin wrapper around `FastMCP`. Provides:
- `entrypoint(config, handler)` — registers a tool with `visibility: ['model', 'app']` and automatically registers a stub `text/html;profile=mcp-app` resource at `ui://${name}` so `resources/read` doesn't 404 before the real UI bundle is wired in.
- `backendTool(config, handler)` — registers a tool with `visibility: ['app']` by default; pass `visibility: ['model', 'app']` to expose it to the LLM as well.
- `toolRef(name)` — calls `contextStore.getStore()?.resolveToolName(name) ?? name`; same as `actionRef` but instance-scoped.
- `server` — the underlying `FastMCP` instance; pass to `parent.addProvider(app)` or `parent.mount(app.server)`.

**`addProvider(provider)`:** Added to `FastMCP`. Accepts `FastMCPApp | FastMCP` and calls `this.mount()` on the underlying server. Convenience method so callers don't need to unwrap `.server`.

**Built-in providers** (all in `src/server/apps/providers/`):

| Provider | Tools registered | Notes |
|---|---|---|
| `Approval` | `${name}`, `${name}_confirm`, `${name}_deny` | Confirm/deny are `visibility: ['app']`; uses `actionRef` for button actions |
| `Choice` | `${name}`, `${name}_select` | Each option button carries `args: { option }` on the Button node; `_select` is `visibility: ['app']` |
| `FileUpload` | `file_upload_open`, `file_upload_submit`, `file_upload_delete` (+ `ui://files/{handle}` resource) | `submit` stores bytes via `FileStorageAdapter` and returns a server-minted `FileHandle` id; cleanup is TTL-based (default in-memory adapter, `FileUploadOptions.ttlMs`, 30 min) with best-effort `ctx.onClose` release on sessionful transports only — no session-state handle list |
| `FormInput` | `${name}`, `${name}_submit` | Uses shared `toJsonSchema` from `tool.ts` (supports Zod v4, Valibot, ArkType); renders fields from JSON Schema `properties`; `_submit` validates via `schema['~standard'].validate` |

**`GenerativeUI`:** Creates an internal `FastMCP` with `name: 'generative-ui'` and registers two tools:
- `search_components` — returns `COMPONENT_CATALOG` as JSON text in `content[0].text` (not `structuredContent` — the MCP SDK rejects arrays there); no `ui` config.
- `generate_ui` — runs the caller-supplied JS expression in QuickJS/WebAssembly (`apps/sandbox.ts`), with a 2 s timeout and a 32 MB memory limit; only JSON strings cross the boundary. Never pass host objects or functions into a `node:vm` context to run caller code: their constructors reach the host process. No `ui` config.

**Component model:** Pure JSON-serializable trees. All builders return plain objects `{ type, props?, children? }`. `If` is the only exception: `.elif()` and `.else()` chaining methods are attached via `Object.defineProperty` with `enumerable: false` so Vitest's `toEqual` ignores them and only compares the data fields (`type`, `branches`, `fallback?`).

```typescript
// If/elif/else chaining
If({ condition: 'x > 0' }, Text('positive'))
  .elif({ condition: 'x < 0' }, Text('negative'))
  .else(Text('zero'))
// → { type: 'if', branches: [...], fallback: { type: 'text', ... } }
```

**`toJsonSchema` in `FormInput`:** Rather than hand-rolling Zod v4 extraction (which diverged: `_def.type` not `_def.typeName`, shape as plain object not function), `FormInput` uses the shared `toJsonSchema(schema, label)` helper from `tool.ts`. This handles Zod v4, Valibot, ArkType, and anything else Standard Schema supports via the same code path as tool input schema advertisement.

---

## Client

**Design:** A flat `Client` class that implements three segregated interfaces — `IToolsClient`, `IResourcesClient`, `IPromptsClient` — plus the lifecycle members defined in `IClient`. Consumers can type parameters as a specific interface when they only need a subset of the API:

```typescript
async function callSomeTool(client: IToolsClient) { ... }
```

**Package entrypoint:** `fastmcp-ts/client`. All public types and the `Client` class are exported from `src/client/index.ts`.

**Lifecycle:** Ref-counted `connect()`/`close()` — multiple callers can share one connection. The ref count increments on each `connect()` call and decrements on each `close()`; the underlying SDK connection is only established on the first connect and only torn down when the count reaches zero. `isConnected()` returns whether the underlying SDK client is live. `[Symbol.asyncDispose]()` delegates to `close()` so `await using` works automatically.

```typescript
// Static factory — most common path
const client = await Client.connect(mcp)
await using _ = client  // closes on scope exit

// Manual ref-counted use
const client = new Client(mcp)
await client.connect()   // refCount → 1
await client.connect()   // refCount → 2
await client.close()     // refCount → 1, still open
await client.close()     // refCount → 0, SDK closed
```

**Version negotiation:** `ClientOptions.versionNegotiation` selects the protocol era at connect(). Default is `{ mode: 'auto' }` — one `server/discover` probe at connect; definitive modern evidence selects the modern (2026-07-28) era, anything else (method-not-found, silence on a local stdio pipe, a probe child that exits) falls back to the plain legacy `initialize` handshake. The SDK keeps the probe stall-safe: on stdio it runs against a short-lived sibling process and a timeout falls back to legacy; on HTTP a probe timeout rejects with a typed error. `{ mode: 'legacy' }` is the explicit opt-out — no probe, the 2025 sequence byte-identical to prior behavior. `{ mode: { pin: '2026-07-28' } }` requires modern outright. `getProtocolEra()` reads the negotiated era after connect (`undefined` before). The CLI applies the same auto default on every transport (`src/cli/utils/connect.ts`); its `--legacy` flag maps to `{ mode: 'legacy' }`. A cached era verdict from a prior connection to the same server can skip the probe entirely. Note the in-process caveat: a `McpServerLike` input routes through `InMemoryTransport` (a 2025-era wire) unless the modern era is pinned, so `'auto'` lands legacy in process.

**Client identity:** `ClientOptions.clientInfo` and `MultiServerOptions.clientInfo` set the MCP `Implementation` advertised to servers. Both default to `{ name: 'fastmcp-ts', version: <installed package version> }`; `package.json` is the version source. Embedded applications should supply their own stable product identity.

**Connection introspection:** `getServerInfo()` (the `serverInfo` Implementation: name, version, optional title/websiteUrl/icons), `getInstructions()`, and `getServerCapabilities()` surface the SDK client's post-connect state; all return `undefined` before `connect()`. On a modern-era connection the SDK populates all three from the `server/discover` result — FastMCP servers advertise `serverInfo` there, but an anonymous modern server (no `serverInfo` in the discover `_meta`) leaves `getServerInfo()` `undefined`.

**Era-aware operations:** Several members fork on the negotiated era. `subscribeResource` / `unsubscribeResource` use the legacy RPCs on legacy and the `subscriptions/listen` bus on modern (see Resource subscriptions). `ping()` sends the `ping` RPC on legacy; on modern — where `ping` is not a wire method — it uses the SDK-native `discover()`. `setLogLevel()` sends `logging/setLevel` on legacy; on modern (deprecated, absent from the registry) it records the level and threads it into `_meta['io.modelcontextprotocol/logLevel']` on every subsequent request via `_metaParams()`.

**Transport resolution** (`resolveTransport`, internal — not re-exported): Accepts a `ClientTransportInput` union and returns `{ transport, beforeConnect? }`. The `beforeConnect` hook is required for in-process transports: the server must call `connect(serverSide)` before the SDK client connects to the client side.

| Input type | Resolved transport |
|---|---|
| `StdioTransport` instance | `StdioClientTransport` wrapping the subprocess |
| String URL | `StreamableHTTPClientTransport`. SSE is explicit opt-in via `ClientOptions.legacySSE` (default `false`); an `/sse` URL throws pointing at Streamable HTTP and the flag, and only connects `SSEClientTransport` when `legacySSE: true` |
| SDK `Transport` duck-type (has `.start`) | Passed through as-is |
| `McpConfig` (has `.mcpServers`) | First entry resolved via `resolveEntryTransport()`; single-entry configs go through the same helper as multi-server |
| `McpServerLike` (has `.connect`) | `InMemoryTransport` pair; `beforeConnect` connects the server side |

`McpServerLike` is a structural interface — it matches `FastMCP` without importing from the server module, avoiding a circular dependency.

`McpServerValue = McpServerEntry | McpServerLike` — the values in `mcpServers` accept either a config object (`{ url }` or `{ command }`) or a live in-process server instance. `resolveEntryTransport(entry, auth?)` is the shared helper used by both `resolveTransport` (single-server McpConfig path) and `MultiServerClient` (per-server connections).

**Auth injection:** `BearerAuth` injects a static `Authorization: Bearer <token>` header into `requestInit.headers` (and `eventSourceInit.headers` for SSE). `OAuth` wraps the transport's `fetch` with an async function that resolves the current token and refreshes it when it is within `refreshBufferSeconds` of expiry. Concurrent refresh calls are coalesced to a single HTTP request.

**Post-connect step-up (`Client._reauthRetry`):** every `Client` request method routes its one SDK call through `_reauthRetry`, with one exception — `notifyRootsChanged` sends a notification, not a request, and calls the SDK directly (no response to retry against). When a *post-connect* request rejects with the SDK's `UnauthorizedError` under the interactive `OAuth` provider — the SDK transport handles the scope selection itself (`extractWWWAuthenticateParams` + `computeScopeUnion`, and `StreamableHTTPClientTransport._stepUpAuthorize` for a `403 insufficient_scope`), issuing the scope-honoring authorization request and re-throwing — the wrapper completes a `waitForCallback`→`finishAuth` round (the same machinery `_doConnect` uses; the live transport is captured in `_transport`) and retries the request. Each round is single-flight (`_reauthPromise`): concurrent 401s share it. Rounds are bounded per request by `_MAX_REAUTH_ROUNDS` (2). This is **identical to Task 20 on the happy path** (a request that recovers in one round behaves exactly as before); the change is on the **failure path**, which now runs a bounded second round (SEP-2352 authorization-server migration support) plus a per-round `invalidateCredentials('discovery')` after every round including successful ones. One round covers an ordinary scope step-up; the second covers migration, where the first authenticated request flips the server to a new authorization server and the next 401 must re-discover, re-register (DCR), and re-authorize there. The per-round discovery invalidation forces the next authorization leg to re-discover the Protected Resource Metadata from scratch (the SDK's `auth()` otherwise pins to the authorization server it first cached and never notices the migration); re-discovery is idempotent when the server has not migrated, so ordinary step-up and refresh rounds are unaffected beyond one extra metadata fetch. Beyond the bound a further `UnauthorizedError` propagates, so there is no unbounded loop. Under `BrowserOAuth` popup mode a failure-path second round runs outside the original user gesture and hits the documented gesture block — surfacing as that error rather than a second popup; deferred mode instead surfaces `AuthorizationRequiredError` for the app to handle. Non-interactive auth (`BearerAuth`, the async token providers, custom headers) is never re-authorized: the error propagates unchanged. `MultiServerClient` configures no interactive OAuth, so the path is inert there.

`OAuth` also supports Client ID Metadata Documents (CIMD, SEP-991) via `OAuthOptions.clientMetadataUrl` — an HTTPS URL the client presents as its identity in place of Dynamic Client Registration, validated eagerly so a malformed URL fails fast. The authorization-code callback validates the RFC 9207 `iss` parameter and keys credentials per issuer (SEP-2352, a "last issuer seen for this server" pointer); pass the callback `URLSearchParams` (including `code` and any `iss`) to `finishAuth()`. `ClientCredentials` fetches a token with `grant_type=client_credentials` and supports three token-endpoint authentication methods: `client_secret_post` (default — `client_id` + `client_secret` in the POST body), `client_secret_basic` (`authMethod: 'client_secret_basic'` — RFC 6749 §2.3.1 Basic header), and `private_key_jwt` (supply `privateKey` + `algorithm` + a required `audience` instead of `clientSecret` — a signed RFC 7523 `client_assertion`, signed via the SDK's `createPrivateKeyJwtAuth`; `audience` is required because the provider does no discovery, RFC 7523 §3 recommends the AS issuer). Secret-based and key-based configs are mutually exclusive.

**`BrowserOAuth` callback:** `handleOAuthCallback()` relays the callback's raw query string (`{ type: 'fastmcp:oauth', search }`) to `window.opener` and also broadcasts it on the same-origin `BroadcastChannel` `fastmcp:oauth`, because a provider consent page served with `Cross-Origin-Opener-Policy` severs `window.opener` for the rest of the popup's life. Every tab on the origin hears the broadcast, so `BrowserOAuth` issues a random `state` per authorization request, refuses an authorization URL without one, and accepts only the reply that echoes it. `mode: 'deferred'` arms the same listeners but opens nothing: `redirectToAuthorization` throws `AuthorizationRequiredError` (`url`, `openPopup()`), which is not the SDK's `UnauthorizedError`, so `Client` neither waits nor re-authorizes and the error reaches the app from `connect()` or the request. The app opens the popup from a user gesture, awaits `completeAuthorization(serverUrl)` (`waitForCallback` plus the SDK's `auth()` code exchange, with plain `fetch`), then reconnects or retries.

**Non-interactive token providers** all implement `AsyncHeaderAuth` (`kind` + async `getHeaders()`) and share one `TokenCache` (store read → expiry check → single-flight fetch → normalize → persist); the transport routes any `kind`-carrying provider through the per-request custom-fetch injection (`isAsyncAuth`). Besides `ClientCredentials`: `JwtBearerAuth` presents a pre-issued signed JWT under `grant_type=urn:ietf:params:oauth:grant-type:jwt-bearer` (RFC 7523 §2.1, SEP-1933 workload identity — public client by default; `assertion` is a string or an async factory; wired via the SDK's `exchangeJwtAuthGrant`). `EnterpriseManagedAuth` runs the SEP-990 two-hop flow: RFC 8693 token exchange at the IdP (ID token → ID-JAG, via the SDK's `requestJwtAuthorizationGrant`, keyed by `audience` = the AS and `resource` = the MCP server) then an RFC 7523 JWT-bearer grant at the authorization server (via `exchangeJwtAuthGrant`, `client_secret_basic`). Both reuse the SDK's wire helpers rather than hand-rolling the grants, and cache/refresh through the shared `TokenCache`. `TokenCache`'s store key is `${tokenEndpoint}/<suffix>` with no client identity in it, so a persistent `store` is one-per-credential-identity: sharing it across two instances of the same provider class against the same `tokenEndpoint` but different `clientId`/`assertion`/`idToken` lets them read each other's cached tokens (an identity-keyed redesign is a recorded follow-up, not yet implemented).

**`ToolCallError`:** Thrown by `callTool()` when the server returns `isError: true`. Has a `content: ContentBlock[]` field containing the error blocks. `callToolRaw()` never throws — it returns the full result including `isError`.

**`toResult<T, E>()`:** Standalone utility (not on the `Client` object) that wraps a promise or async function into a `Result<T, E>` discriminated union `{ ok: true; value: T } | { ok: false; error: E }`, providing an error-as-value alternative to try/catch.

**Default options:** `ClientOptions.defaultOptions` accepts per-scope timeout defaults (`tool.timeout`, `resource.timeout`, `prompt.timeout`, and a global `timeout` fallback). All timeout values are in **seconds** in the public API; they are converted to milliseconds before being passed to the SDK. Per-request `RequestOptions.timeout` takes precedence over the scoped default.

**Handlers:**

| Option | Type | Behaviour |
|---|---|---|
| `handlers.log` | `LogHandler` | Called for every `notifications/message` from the server; receives `{ level, logger?, data }` |
| `handlers.progress` | `ProgressHandler` | Global default; overridden per-call via `CallToolOptions.onProgress` |
| `handlers.sampling` | `SamplingHandler` | Called when the server sends `sampling/createMessage`; client must also advertise `sampling` capability |
| `handlers.elicitation` | `ElicitationHandler` | Called when the server sends `elicitation/create`; client must advertise `elicitation` capability |
| `handlers.onToolsListChanged` | `ListChangedHandler<Tool>` | Called when the server sends `notifications/tools/list_changed`; `autoRefresh: true` (default) re-fetches the list before invoking `onChanged`; `debounceMs: 300` (default, set to `0` in tests for instant delivery) |
| `handlers.onResourcesListChanged` | `ListChangedHandler<Resource>` | Same pattern for `notifications/resources/list_changed` |
| `handlers.onPromptsListChanged` | `ListChangedHandler<Prompt>` | Same pattern for `notifications/prompts/list_changed` |

The SDK client capabilities are included only when the corresponding handler or option is provided:

| Handler / option | Advertised capability |
|---|---|
| `handlers.sampling` | `{ sampling: { tools: {} } }` — `tools: {}` is required so the server knows the client supports tool-call round-trips in sampling |
| `handlers.elicitation` | `{ elicitation: {} }` |
| `roots` | `{ roots: { listChanged: false } }` |

**Roots:** `ClientOptions.roots` accepts `string[]` (plain URIs), `Root[]` (objects with `uri` and optional `name`), or an async callback `() => string[] | Root[] | Promise<...>` for dynamic roots. URIs without a `file://` scheme are normalised automatically. `client.notifyRootsChanged()` sends `notifications/roots/list_changed` to the server. The advertised capability includes `listChanged: true` only when a callback is provided (static roots never change).

**`autoInitialize` option:** Stored in `ClientOptions` but currently has no effect — the underlying SDK's `connect()` always performs the MCP initialize handshake. Kept in the API for a future SDK path that supports deferred initialization.

**Argument completion:** `client.complete(ref, argument, context?, options?)` sends `completion/complete` and returns a `CompletionResult`. `ref` is either `{ type: 'ref/prompt'; name: string }` or `{ type: 'ref/resource'; uri: string }`. `argument` is `{ name: string; value: string }`. Optional `context.arguments` passes previously resolved argument values for multi-argument completion.

**Skills (SEP-2640):** `client.listSkills()`, `getSkill(uri)`, and `readSkill(uri)` wrap the SDK's `SkillsClient` (`@modelcontextprotocol/client/ext/skills`), which owns paging, entry validation, and per-file size/digest/frontmatter verification. They stay on `Client` because the SDK client underneath is private. Each SDK call runs through `_reauthRetry` and the resource-scoped timeout. Opt-in is the caller's `capabilities.extensions[SKILLS_EXTENSION_ID]`, not an inferred capability. `_skills()` throws unless `supportsSkills()` holds: modern era (servers bind `skills/*` to 2026-07-28 only), client opted in, and the SDK's `SkillsClient.supported`. `readSkill` reads every file in the entry concurrently and returns `{ skill, files: SkillFile[] }`; it rejects `'dynamic'` entries, which list no files. Unlike Python's `read_skill`, there is no `_manifest` fallback (the SEP calls it non-conforming). `MultiServerClient` has no skills methods.

**Tasks:** when the caller opts in with `capabilities.extensions[TASKS_EXTENSION_ID]`, `Client` and `MultiServerClient` install the SDK's `TasksClientExtension` on each connection, and `callToolRaw` goes through that connection's `TaskCaller` (`src/client/tasks.ts`). It hides the task: it polls to the end, answers input with the client's own handlers and `inputRequired` options, throws a failed task's error as a `ProtocolError`, and treats `timeout` as a limit on the whole call. The caller never gets a task ID, so giving up (abort, timeout, or a failed answer) sends `tasks/cancel` without waiting for it, except after an `UnauthorizedError`, when the cancel would only start another sign-in. `close()` ends waiting calls and gives their cancels up to a second before the connection closes. Polls start 20 ms apart and slow down to the server's interval, and a poll lost in transit is retried. On `Client`, each poll and answer runs through `_reauthRetry` by itself, so its round limit applies per request. Without the opt-in, nothing about `tools/call` changes. Tests: `tests/client/tasks.test.ts`.

**Events (SEP-3415):** `client.listEvents()` and `subscribeEvents(options)` wrap the SDK's `EventsClientExtension` (`@modelcontextprotocol/client/ext/events`), which owns paging, delivery-mode selection (push, then poll; webhook is not configured), the poll loop, cursor tracking, deduplication, gap reporting, and error recovery. Opt-in is the caller's `capabilities.extensions[EVENTS_EXTENSION_ID]`, as for Skills, but the SDK refuses an installed extension's id in `capabilities.extensions`, so the constructor removes that entry and `_doConnect` installs a fresh `EventsClientExtension` on each SDK client (one client per instance). `supportsEvents()` is the SDK's `supported` (modern era and server advertisement). `listEvents()` and the initial `subscribe()` run through `_reauthRetry`; once subscribed, the SDK's own loop handles failures, and an auth failure ends the subscription rather than re-authorizing. `listEvents()` takes no `RequestOptions` and so ignores `defaultOptions` timeouts: the SDK's public `list()` does not forward request options. The SDK marks Events experimental, and the three methods carry `@experimental`. `MultiServerClient` has no events methods.

**Log level control:** `client.setLogLevel(level, options?)` sets the log level; `level` is one of the RFC 5424 severity strings (`'debug' | 'info' | 'notice' | 'warning' | 'error' | 'critical' | 'alert' | 'emergency'`). On a legacy connection it sends `logging/setLevel` and the server filters forwarded notifications by it; on a modern connection the RPC is deprecated, so the level rides in per-request `_meta` instead (see Era-aware operations).

---

**Sampling adapters:** Built-in `SamplingHandler` implementations for the three major providers. All adapters live in `src/client/sampling/` and are exported from `fastmcp-ts/client`.

**Core types:**

| Type | Description |
|---|---|
| `AnySamplingResult` | `CreateMessageResult \| CreateMessageResultWithTools` — a text-only or tool-use response |
| `SamplingAdapter` | Interface with one method: `asHandler(): SamplingHandler` |
| `ModelSelector` | `string \| ((prefs: ModelPreferences \| undefined) => string)` — static model name or a function |
| `OnTokenCallback` | `(token: string) => void` — fires for each text delta during streaming |
| `SamplingAdapterOptions` | `{ modelSelector?, onToken? }` — shared base options for all adapters |

**`GenericSamplingAdapter`** — wraps any async `GenericCompletionFn`. Handles model resolution and `maxTokens` defaulting (1024) but does no message format conversion — for provider-agnostic or custom integrations.

**`AnthropicSamplingAdapter`** — uses `client.messages.stream()` + `stream.on('text', cb)` + `stream.finalMessage()`. Key translations:
- `inputSchema` → `input_schema` (field rename required by Anthropic SDK)
- `toolChoice: 'required'` → `{ type: 'any' }`
- `end_turn` / `tool_use` / `max_tokens` / `stop_sequence` → `endTurn` / `toolUse` / `maxTokens` / `stopSequence`
- Default model: `claude-opus-5-6`, used only when neither the client nor the server picks one. It rejects `temperature` and `tool_choice: any`, so on that path the adapter drops the temperature, asks for a tool call in the system prompt, and sends `effort: low`. A chosen model gets the request unchanged

**`OpenAISamplingAdapter`** — uses `client.chat.completions.stream()` + `stream.on('content', cb)` + `stream.finalChatCompletion()`. Key translations:
- **Critical:** `maxTokens` → `max_completion_tokens` (NOT `max_tokens`) — the older field is silently ignored by recent OpenAI models
- `systemPrompt` injected as first message `{ role: 'system', content: ... }`
- Image content → `{ type: 'image_url', image_url: { url: 'data:<mimeType>;base64,<data>' } }`
- `tool_use` in messages → `tool_calls` array on the assistant message
- `finish_reason: 'tool_calls'` → `stopReason: 'toolUse'` with `ToolUseContent[]`
- Default model: `gpt-5.5`, used only when neither the client nor the server picks one. On that path the adapter sends `reasoning_effort: none`, which `temperature` needs and tools accept, and drops `stop`, which the model rejects. A chosen model gets the request unchanged

**`GoogleSamplingAdapter`** — uses `client.models.generateContentStream({ model, contents, config })`. Key translations:
- All Gemini-specific options go inside `config`: `maxOutputTokens`, `temperature`, `stopSequences`, `systemInstruction`, `tools`, `toolConfig`
- **`pruneTitle()`** strips all `title` fields from tool `inputSchema` recursively — Gemini rejects schemas with `title` fields with a `MALFORMED_FUNCTION_CALL` error
- MCP role `'assistant'` → Gemini role `'model'`
- `tool_result` messages require a name lookup via `buildToolNameMap()` (maps `toolUseId` → tool name from prior `tool_use` messages)
- `toolChoice: 'required'` → `{ functionCallingConfig: { mode: 'ANY' } }`; `'none'` → omits `tools` entirely
- `functionCalls` in response → `stopReason: 'toolUse'` with `ToolUseContent[]`
- `finishReason: 'MAX_TOKENS'` → `stopReason: 'maxTokens'`
- Replayed `tool_use` blocks send the `skip_thought_signature_validator` placeholder as `thoughtSignature` — Gemini 3 rejects `functionCall` parts without one
- Default model: `gemini-3.8-flash`

Provider SDKs are optional peer dependencies (`@anthropic-ai/sdk >=0.39`, `openai >=4`, `@google/genai >=0.7`). Adapters import their SDK types with `import type` so no runtime error occurs if a peer is absent.

---

## MultiServerClient

**Design:** Implements `IClient` by holding a `Map<serverName, SdkClient>` — one underlying SDK client per named server in the `McpConfig`. Parallel connect and parallel close. All list operations aggregate across every server; all routed operations dispatch to exactly one server.

**DX entry point:** `Client.connect(config)` is overloaded — when given a `McpConfig` with more than one entry it returns a `MultiServerClient` directly. Single-entry configs continue to return a `Client`. Users import only `Client` for either case:

```typescript
const multi = await Client.connect({
  mcpServers: {
    github: { url: 'https://github-mcp.example.com' },
    jira:   { command: 'npx', args: ['jira-mcp'] },
  },
})
// TypeScript infers: MultiServerClient
const tools = await multi.listTools()  // ['github_list_repos', 'jira_create_issue', ...]
await multi.callTool('github_list_repos', { org: 'PrefectHQ' })
```

**Namespacing rules:**
- Tools: `${serverName}_${toolName}` — e.g. `github_search`
- Prompts: `${serverName}_${promptName}`
- Resources: display `name` prefixed the same way; **URIs are never altered** (same reasoning as `NamespaceTransform` — prefixing a scheme violates RFC 3986 §3.1)

**Resource routing:** `listResources()` and `listResourceTemplates()` populate an internal `Map<uri, serverName>`. `readResource(uri)` looks up that map for an O(1) dispatch. If the map is empty (i.e. `listResources()` was never called), it falls back to trying each server in order and returning the first success. Throws with a clear message if the URI is not found on any server.

**Tool/prompt routing:** `callTool(namespacedName, ...)` and `getPrompt(namespacedName, ...)` dispatch to the server whose name prefixes the item. When several do (`team` and `team_docs`), `_routeName` uses the routes recorded by the list calls, or lists from the matching servers until one has the item. If two servers produce the same name, the longest server name owns it, and `_mergeListings` leaves the other item out of the listing with a warning. Throws if no server name prefixes the item.

**Per-server auth:** `McpServerEntry` accepts an `auth?` field (`BearerAuth | OAuth | AsyncHeaderAuth | string`, where `AsyncHeaderAuth` covers `ClientCredentials`, `JwtBearerAuth`, and `EnterpriseManagedAuth`). `resolveEntryTransport` resolves per-entry auth first, falling back to any auth passed at the `MultiServerClient` level. `BearerAuth` and the async token providers work per server; there is no interactive-OAuth (authorization-code) flow at the multi-server level.

**Version negotiation:** `MultiServerOptions.versionNegotiation` requests the same mode of every sub-client (same shape and same `{ mode: 'auto' }` default as `ClientOptions.versionNegotiation` on the single-server `Client`), applied per connection — each sub-client probes and negotiates its own era independently. `getProtocolEra(serverName)` reads the negotiated era for one named sub-client. Era-aware operations (`ping`, `setLogLevel`, resource subscriptions) resolve per sub-client from its own negotiated era.

**Shared handlers:** `handlers.log`, `handlers.sampling`, and `handlers.elicitation` are registered on every sub-client so messages from any server reach the same handler. The sampling capability is advertised to all servers when the handler is provided.

**Connect failure semantics:** If any server fails `connect()`, all connections that succeeded are closed and the error is re-thrown. No partial-connected state is observable.

**`resolveEntryTransport(entry, auth?)`:** Exported from `transports.ts`. Handles all three entry types — `McpServerLike` (in-process via `InMemoryTransport` pair), `{ url }` (HTTP/SSE), and `{ command }` (stdio subprocess). Both `resolveTransport` (single-server McpConfig path) and `MultiServerClient._doConnect()` call it.

---

## ClientGroup

**Design:** `ClientGroup` (`src/client/client-group.ts`) is the TypeScript port of Python's `ClientGroup`. It takes `Client`s the caller built, so each keeps its own handlers, auth, and protocol era, and it implements `IToolsClient` over them. It covers tools and skills only, as in Python.

**Routing:** `listTools()` names tools `{server}_{tool}`, throws on a duplicate name, and replaces the route map. Calls route from that map, never by splitting the name. An unknown name triggers discovery only while no catalog is loaded. That discovery uses the call's own timeout and signal, so concurrent first calls each list rather than share one. `resolveTool(name, options?)` returns `{ serverName, client, upstreamName }`. An explicit `listTools()` defaults to `cacheMode: 'refresh'`, because it is how a caller picks up changed tools; the automatic discovery passes `'use'`. This matches Python. `cacheMode` is a `Client` option on every cacheable call.

**Lifecycle:** Each group `connect()` takes one hold on every client and each `close()` releases one, so `Client`'s ref-counting keeps a client open while its caller holds it. The group counts its own connects so that an unmatched `close()` releases nothing. A `close()` while `connect()` is running makes that `connect()` release its clients and reject, as `Client` does. If any client fails to connect, the others are released and an `AggregateError` names every server that failed and holds the original errors. Routes survive the last `close()`, because calling a known tool needs only that tool's client.

---

## CLI

**Bundle:** The CLI is built as a self-contained CJS bundle (`dist/cli/index.cjs`) via tsup with `noExternal: /.*/`. This means all dependencies — including the v2 MCP SDK packages — are inlined, so users don't need to install anything beyond the package itself. The shebang (`#!/usr/bin/env node`) and compile-time constants `__FASTMCP_VERSION__` / `__MCP_SDK_VERSION__` are injected by tsup at build time; `__MCP_SDK_VERSION__` is read from `@modelcontextprotocol/server` (the v2 packages share one version). The v2 packages ship well-formed `exports` maps, so esbuild resolves their subpaths natively — the old custom `.js`-appending esbuild plugin (needed for the 1.x `@modelcontextprotocol/sdk` subpath imports) is gone.

**Framework:** `citty` for command parsing. Commands are lazy-loaded via dynamic `import()` in `subCommands`, keeping startup time minimal. Global `--quiet` and `--json` flags are set once in the root `setup()` hook and stored in module-level state (`output.ts` / `format.ts`).

**stdout / stderr discipline:** Human-readable output (tables, spinners, section headers, key-value pairs, status messages) goes to **stderr** via `log.*`. Machine-readable output (raw tool results, resource content, JSON mode) goes to **stdout** via `log.raw()` or `output()`. This keeps the CLI composable in pipelines — `fastmcp call ... | jq` works correctly.

**UI modules (`src/cli/ui/`):**
- `theme.ts` — chalk-based palette: primary (bold cyan), success (green), warning (yellow), error (red), muted (dim gray), value (white), label (bold), url (cyan underline), code (dim white)
- `symbols.ts` — Unicode/ASCII fallback symbols based on `TERM !== 'dumb' && !CI`
- `output.ts` — `log` object; all methods write to stderr except `log.raw` (stdout); respects `quiet` flag
- `format.ts` — `output<T>(data, renderFn)` dispatcher: JSON.stringify to stdout in JSON mode, renderFn otherwise
- `spinner.ts` — `withSpinner(label, fn)` wraps async ops with `@clack/prompts` spinner; no-op when quiet
- `table.ts` — `renderTable(headers, rows)` via `cli-table3`; writes to stderr
- `schema.ts` — `renderSchema(jsonSchema, json)` pretty-prints JSON Schema properties with type, required/optional, and description

**Utils (`src/cli/utils/`):**
- `connect.ts` — `connectClient(mode, auth?)`: three modes: `url` (HTTP), `stdio` (subprocess), `inprocess` (spawns file through `resolveEntrypointCommand` with `MCP_TRANSPORT=stdio`)
- `file-spec.ts` — `parseFileSpec("server.ts:app")`: splits on last colon (skips Windows drive letters via `colonIdx > 1`), resolves absolute path, checks existence, detects TypeScript by extension; **note: `exportName` is parsed but not yet used by any command**
- `config-paths.ts` — `getConfigPaths()`: platform-aware paths for all six install targets; `readConfig`/`writeConfig` branch on `json` vs `yaml` format; Goose config uses YAML
- `auth.ts` — `resolveAuth(flag)`: parses `--auth` string into `BearerAuth`; OAuth not available in CLI
- `error.ts` — `cliError(message, opts)`: writes to stderr and exits; `formatError(err)`: normalises ECONNREFUSED/401/404 to friendly messages; exit codes: OK=0, USER=1, CONNECTION=2, SERVER=3
- `fuzzy.ts` — `closestMatch(query, candidates)` using `fastest-levenshtein`; threshold 4; used by `call` for name suggestions

**Command notes:**

**Era flags:** the connecting commands (`list`, `call`, `inspect`) accept `--legacy` and `--pin <revision>` era selectors, resolved by `resolveVersionNegotiation` (`src/cli/utils/connect.ts`): every transport defaults to `{ mode: 'auto' }` (matching the library `Client` default), `--legacy` opts a connection out with `{ mode: 'legacy' }` (no probe), and `--pin` forces a pinned modern era (the strongest request — it wins over `--legacy`). `--modern` is still accepted as a deprecated no-op. `run` takes no era flags (it starts a server, which serves both eras).

`run` — Spawns the entrypoint bootstrap through `resolveEntrypointCommand` (`node` with the tsx loader for TypeScript, `npx` only when tsx isn't installed) with `MCP_TRANSPORT` / `MCP_PORT` env vars. Detects server start from "listening/started/running" keywords in stderr; for HTTP servers this fires reliably. On a TTY (and not `--quiet`), shows a startup spinner while it waits for that sniff word, then stops it with a "Server started" line; `--quiet` suppresses that line too. On SIGINT/SIGTERM it stops the server and waits for it to exit. `--reload` uses `chokidar` to stop the server and respawn it on file change. The `exportName` from `server.ts:app` file spec syntax is parsed but not passed to the subprocess — only the file path is used.

`inspect` — Spawns the server file via `inprocess` mode (`StdioTransport`), lists tools/resources/prompts in parallel, renders tables. Does not paginate beyond the first page. `--format fastmcp` (implies JSON mode) instead emits the snake_case manifest the Python FastMCP CLI produces for `--format fastmcp` — built by `src/cli/utils/manifest.ts` from the wire lists plus `Client.getServerInfo()` / `getInstructions()` / `getServerCapabilities()`; also fetches resource templates. Server-side-only Python fields (`tags`, template `parameters`) are `null`; `server.generation` is `2` for `--file`, `null` for `--url`/`--command`. The default `--json` output is unchanged.

`list` — Connects via URL or `--command`. The `--command` value is passed as a single string to `StdioTransport(command, [])` — **multi-word commands like `npx tsx server.ts` will fail** because Node tries to exec the whole string as a binary name; users must pass the command as the binary and use separate args.

`call` — Parses `key=value` positional args with `JSON.parse` fallback for non-string values. Filters out non-kv args from `rawArgs` by exclusion (fragile; use `--input-json` for complex inputs). Fuzzy match threshold is 4 Levenshtein distance. Same `--command` splitting issue as `list`.

`discover` — Reads all six config files silently (skips on read error). Handles both standard `mcpServers` shape and Goose's `extensions` shape. Source key for project-local `mcp.json` is `mcp-json` (not `project`).

`install` — Six subcommands, all sharing `installServer()` from `shared.ts`. Uses Listr2 for the 4-step task display: resolve path → check duplicate (interactive `@clack/prompts` confirm) → write → verify. The `--args` flag is comma-separated (values with commas are unsupported). The `--env` flag is comma-separated `KEY=VALUE`; values containing `=` are silently truncated (should split on first `=` only). `install goose` writes to the `extensions` key with Goose's expected shape: `{ cmd, args?, env?, enabled: true, type: 'stdio' }`.

`dev inspector` — Has a fundamental bug: the command spawns `serverProcess` (subprocess with piped stdio), then passes `node <file>` to `npx @modelcontextprotocol/inspector` which creates its *own* separate server process. The `serverProcess` is orphaned — the file watcher restarts it but nothing is connected to it. The `--server-port` arg is defined but not used. TypeScript files are incorrectly invoked as `node <file>` instead of `npx tsx <file>`.

---

**Foundation:** Built on the v2 scoped MCP SDK packages — `@modelcontextprotocol/{client,core,node,server,server-legacy}` (versions in `package.json`) — replacing the 1.x `@modelcontextprotocol/sdk`.

**Module format:** ESM throughout (`"type": "module"`).

**Tests:** Vitest. Test files live in `tests/` (not colocated with source).

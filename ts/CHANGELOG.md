# @prefecthq/fastmcp-ts

## 1.22.1

### Patch Changes

- 6612963: Update the task runner used by `fastmcp install` to Listr2 11.
- 6905e1f: Prevent an older ClientGroup tool listing from overwriting routes from a newer successful listing.
- f6f3ecd: Preserve `outputSchema` and `annotations` on proxied tools, refresh them when the backend updates tool metadata, and project non-object structured tool outputs across protocol revisions.
- c200e30: OpenAPI tools now send dictionary request bodies directly, without wrapping them in the tool argument name.

## 1.22.0

**OpenAPI migration.** Read YAML, XML types ending in `+xml`, JavaScript and NDJSON resource bodies from `.text` instead of base64-decoding `.blob`. SVG and bodies that cannot be decoded still use `.blob`.

On Windows, `fastmcp run`, `inspect`, `list` and `call` can load TypeScript servers without a local `tsx` installation. This release also adds `ClientGroup`, cache refresh controls and experimental support for tasks and events.

### Minor Changes

- 10fadc1: Add `ClientGroup`, which combines `Client`s you configured yourself. Each client keeps its own handlers and protocol era, tools are listed as `{server}_{tool}`, and each call goes to the client that listed the tool. Two tools with the same final name are an error. `resolveTool()` returns the client that owns a tool, and `listSkills()`, `getSkill()`, and `readSkill()` work across servers.

  Add `cacheMode` to `Client`'s `listTools()`, `listResources()`, `listResourceTemplates()`, `listPrompts()`, and `readResource()`. `'refresh'` asks the server even when a cached result is still fresh.
- 499f15b: Let the client opt in to MCP tasks with `TASKS_EXTENSION_ID`. `callTool()` then waits for a tool that the server runs in the background and returns its result. Experimental.
- 957d937: OpenAPI resources that return YAML, XML types such as Atom (`+xml`), JavaScript or NDJSON now arrive as text, matching the Python library. **This changes where clients find the body:** code that base64-decodes `.blob` for these types must read `.text` instead.

  The body is decoded with its declared charset, UTF-8 by default. SVG and anything that doesn't decode still arrive in `.blob`.
- ae7a4b1: Add `server.addExtension()`, which serves MCP protocol extensions, and export `EventsExtension` so a server can publish events that clients subscribe to. Both are experimental.
- 5566c58: Add `task: true` for tools that run in the background while a client polls for the result, and `ctx.signal`, which aborts when the client cancels. Tasks are experimental.

### Patch Changes

- 82167bd: `CachingMiddleware` now drops expired responses from memory when it stores a new one, instead of keeping every response for the life of the server.
- 54bf476: `AnthropicSamplingAdapter` now preserves text alongside tool calls and joins all text blocks in responses.
- aaff1da: When an OpenAPI operation declares only a `text/plain` string response, FastMCP now omits the generated `outputSchema`. The tool returns plain text like `1.10` unchanged in `content`, even after `listTools()`. JSON objects and arrays still appear in `structuredContent.result`, including with `validateOutput: false`.
- 193e1d9: Fix buttons in nested apps so they call the backend tool with its full mount prefix.
- a86a551: OpenAPI query and header parameters declared with JSON content are now sent as one JSON value. Before, an object in a header was sent as `[object Object]`, and an object in a query parameter was split into separate parameters. A string value now has JSON quotes. Thanks to [manideepreddytippana](https://github.com/PrefectHQ/fastmcp/pull/7905) and [zuraiz-anjum](https://github.com/PrefectHQ/fastmcp/issues/7761).
- 57dcdd6: Preserve prompt arguments such as `id=9007199254740993` and `active=false` as strings in `fastmcp call`.
- adaefba: `OpenAISamplingAdapter` and `AnthropicSamplingAdapter` now default to `gpt-5.5` and `claude-opus-5-6`, because `gpt-4o` shuts down on January 14, 2027 and `claude-opus-4-5` on January 22, 2027. With the new defaults, the Anthropic adapter ignores the server's `temperature` and the OpenAI adapter ignores its stop sequences, since the models reject them. Set `defaultModel` to choose another model; a model you choose gets the request unchanged. Thanks to [leninworld](https://github.com/PrefectHQ/fastmcp/issues/8064) and [bdprk](https://github.com/PrefectHQ/fastmcp/pull/8070).
- 0f90704: `GoogleSamplingAdapter` now returns the text and tool calls from every streamed chunk instead of only the last one.
- 028b3b3: Fix `fastmcp install goose` and `fastmcp discover` on Windows to use the config file Goose reads, `%APPDATA%\Block\goose\config\config.yaml`.
- f57bb1c: Fix `Client.connect()` leaking references when concurrent calls fail so a single successful retry needs only one `close()`.
- ac1a6c9: Keep a parent server in sync with its mounted servers: adding, replacing, or removing a component on a mounted proxy or child now updates the parent's tools, resources, and prompts.
- adb7768: Read an OpenAPI resource that answers `204 No Content` with a JSON content type as empty text instead of failing with `Unexpected end of JSON input`.
- d98f5b8: Resolve OpenAPI `$ref` pointers that use JSON Pointer escapes (`~1`, `~0`) or percent-encoding, such as `#/paths/~1pets~1%7BpetId%7D/...`, instead of dropping the referenced body or response schema.
- 6920e84: OpenAPI tools now send object-valued headers in simple style. A value like `{role: "admin"}` becomes `role,admin` by default or `role=admin` with `explode: true`. Previously it was sent as `[object Object]`.
- ecae7ea: Rewrite the sibling `$ref`s of an OpenAPI property named `$ref` to `#/$defs/...`, so tool schemas no longer keep dangling `#/components/schemas/...` references, matching the Python library.
- e7148c1: Fix `MultiServerClient` sending calls to the wrong server when one server name starts with another, such as `team` and `team_docs`. If both servers produce the same tool or prompt name, it is now listed once.
- 8cda45b: Fix sign-in through `oauthProxy`. The server promised clients an `iss` parameter that the upstream provider never sends, so clients that check it, including FastMCP's own, refused the login.
- 658bbe6: Fix `Client` staying connected when `close()` is called while `connect()` is still running. The pending `connect()` now rejects.
- 62ddce0: `callTool()` now throws a `TypeError` when an argument contains `NaN` or `Infinity`. Before, the server received `null` in its place. The error names the argument. Pass `null` explicitly if that is what the server expects.
- a41a400: Match resource templates that write their query as literal text, such as `search://items?q={q}`, including a following `{&...}` continuation.
- e077c4e: Fix `fastmcp run` replacing some non-ASCII characters with `�` in large stdio messages.
- bab5f55: `server.tool()` now takes the tool's `name` and `description` from the handler function when the config leaves them out, as the docs describe and as `server.prompt()` already does.
- bd002b3: Refresh resource and template metadata when a proxied server changes a definition at the same URI.
- 34d4604: Fix `fastmcp run`, `inspect`, `list` and `call` on Windows for TypeScript server files without a local `tsx` installation.
- 263c52d: The proxy now refreshes a prompt's arguments and description even when the prompt name stays the same.

## 1.21.0

### Minor Changes

- d37548b: Tool arguments that fail the `input` schema now return an `isError` result that names each bad field, so the model can see what to fix and retry. Before, the call failed with a JSON-RPC `-32602` error that didn't say which field was wrong. Code that catches that `ProtocolError` from `client.callTool()` now gets a `ToolCallError`, the same as for any other failed tool call.
  
  Three more places see the change:
  
  - `client.callToolRaw()` returns a result with `isError: true` instead of throwing, so check `isError`.
  - Server middleware that catches the error in `onCallTool` gets a plain `Error` without a `code`. For a mounted server's tool, the parent's `next()` returns the `isError` result.
  - OpenTelemetry marks the span as an error with `error.type` set to `tool_error` and records the validation message, which can quote the argument's value with some schema libraries, such as Valibot.

### Patch Changes

- d3e23f7: A 401 for a rejected bearer token now says `error="invalid_token"` in `WWW-Authenticate` with every token verifier, not only with `remoteAuth`. Clients can tell a bad token from a missing one.
- b109c2a: `OpenAISamplingAdapter` now keeps all assistant text blocks when sending conversation history and preserves text alongside tool calls in both requests and responses.
- 2a011ba: `@prefecthq/fastmcp-ts/server` and `/client` now load in projects without `"type": "module"`, so `fastmcp run server.ts` no longer fails with `ERR_PACKAGE_PATH_NOT_EXPORTED` there.
- 996bba0: `fastmcp run server.ts` now stops the server when the CLI gets SIGTERM or SIGINT, and waits for it to finish shutting down. Before, the server could keep running and hold its port. `--reload` also waits for the old server to exit before starting the new one. There is no time limit on that wait: a server that ignores SIGTERM keeps the CLI running until something kills it. If a `.js` or `.mjs` server crashes by signal, such as when it runs out of memory, the CLI now exits with 128 plus the signal number instead of 0, as it already did for TypeScript servers.
- fb68992: Type checking no longer needs `@anthropic-ai/sdk`, `openai` and `@google/genai` installed. The client types imported all three, so `tsc` failed without them unless `skipLibCheck` was on.
  
  Passing an `openai` 4 client to `OpenAISamplingAdapter` is now a type error. It never worked: the adapter calls `chat.completions.stream()`, which `openai` added in version 5.

## 1.20.1

### Patch Changes

- 1086c69: `AnthropicSamplingAdapter` now keeps the tools and sends `tool_choice: { type: "none" }` when a sampling request asks for `toolChoice: { mode: "none" }`. It used to drop `tools`, so a follow-up after a tool loop, with tool_use and tool_result blocks in its messages, was rejected by Anthropic with a 400.
- dd0b64e: `CachingMiddleware` now leaves `_meta.progressToken` out of its default cache key, so identical calls from a client with a progress handler (including the FastMCP `Client`) are served from the cache instead of always missing.
- e9e0261: Fix URI fragment (#...) leaking into the last path parameter captured by resource template matching. The fragment is now stripped before regex matching, so only the path portion is captured. A percent-encoded '#' (%23) is preserved correctly as a literal character.
- 3627c10: `MultiServerClient.connect()` now closes a server whose connection completes after another server's connection has already failed, instead of leaving it open after `close()`.
- 512240d: `fromOpenAPI` tools now call the right URL for a path whose first segment contains a colon, such as `/{job}:cancel` or `/things:batchGet`. The segment was read as a URL scheme, so the request lost its base URL.
- 063d3d4: OpenAPI tools send only the parameters an operation declares, check object query values against their schema, and keep configured cookies.
- 6a4e589: Preserve the JSON type passed to `fastmcp call --input-json` when a tool parameter accepts both that type and a string. This also keeps numeric-looking strings such as `"007"` intact.
- 660ae0b: Allow tools with an output schema to return `inputRequired(...)` without failing output validation before the client answers.
- 7c29c99: Resource templates with a `{&...}` query continuation, such as `data://{id}{?x}{&y}`, now match. The `{&...}` block was read as a path parameter, so reads failed with "Unknown resource" and its value never reached the handler.
- 660ae0b: Preserve structured content for tools with scalar and array output schemas so calls succeed after `listTools()`.
- 8d3aa45: A tool's generated `inputSchema` now describes what the client sends. Zod fields with a `.default()` are no longer listed as required, and a `.transform()` no longer makes the whole schema fall back to `{ type: 'object' }`.

## 1.20.0

### Minor Changes

- 9c298d4: `Client` supports the MCP Events extension (SEP-3415). Opt in with `capabilities.extensions[EVENTS_EXTENSION_ID]`, then call `listEvents()` to see a server's event types and `subscribeEvents()` to receive their events. The subscription picks push or poll delivery, tracks the cursor, drops repeated events, and recovers from transient failures. The MCP SDK marks Events experimental, so these methods may change in a minor release. The MCP SDK packages now require 2.6.0 or later.

## 1.19.1

### Patch Changes

- 8ebf135: `introspectionVerifier`'s `timeoutMs` now bounds the response body read as well as the request, even when the body stream ignores the abort signal.

## 1.19.0

### Minor Changes

- dfba4dd: `componentFn` can set `title` on a generated OpenAPI tool, and `tools/list` advertises it.
- 72e605a: `FastMCP` takes optional `title`, `description`, `websiteUrl`, and `icons` options and serves them in `serverInfo`, so clients and server directories can show a display name, summary, website, and icon for the server.

### Patch Changes

- 0888911: `GenerativeUI` now evaluates `generate_ui` expressions in QuickJS compiled to WebAssembly instead of a `node:vm` context, so the code shares no objects with the server process. Expressions must be synchronous: one that returns a promise now fails with an error.
- 8506e75: `FastMCP.close()` no longer hangs on an HTTP server when a client has not read the end of a response the server already finished, such as a proxy's idle event stream.
- 7558d38: `OAuth` and `BrowserOAuth` accept an `issuer` for pre-registered clients. When it is set, `clientId` and `clientSecret` are only sent to that authorization server, and the flow fails if the MCP server advertises a different one. Set it whenever you pass a `clientSecret`; `OAuth` now warns if you don't.
- 366af53: On Windows, `OAuth` opens the authorization URL through the system URL handler instead of `cmd /c start`, so a URL with `&` or `%` reaches the browser unchanged.
- c6cfad9: `createOpenAPIServer` now rejects path parameter values that contain slashes or `.` and `..` segments, encoded or not, because they could reach an endpoint the spec doesn't declare. If your API needs slashes in path values, pass `allowPathSlashes: true`.
- 30609b7: FastMCP for TypeScript now lives in the `ts/` folder of [PrefectHQ/fastmcp](https://github.com/PrefectHQ/fastmcp). The package's repository, issue tracker and homepage links point there. Nothing about the package's code or API changes.
- 9c7254c: `staticTokenVerifier` accepts only the tokens listed in its map.

## 1.18.2

### Patch Changes

- 3cfd3ca: `GoogleSamplingAdapter` now defaults to `gemini-3.8-flash`, since `gemini-2.0-flash` was shut down on June 1, 2026. Replayed tool calls also carry a placeholder `thoughtSignature`, which Gemini 3 models require.

## 1.18.1

### Patch Changes

- 2e67cb2: Preserve auto-generated input and output JSON schemas on tools mirrored by `mount()`. Mounted tools now advertise the same schemas as the child server, while validation stays delegated to the child.

## 1.18.0

### Minor Changes

- b81e5a7: Require Node.js 22.22 or later (was 22.0). The runtime dependency chokidar 6 needs Node 22.22, so `engines` in `package.json` now says `>=22.22`.
  
  Bump dependencies. The runtime dependency chokidar moves from 5.0.0 to 6.0.0 (#196); `fastmcp run --reload` uses it to watch files. The type-only dependency `@types/node` moves from 22.20.7 to 26.6.11 (#193).
  
  Version 1.17.1 already included these bumps, but its changelog did not list them: the runtime dependency chalk 5.6.2 -> 6.0.1 (#195), and the dev and type-only dependencies `@anthropic-ai/sdk` 0.91.1 -> 1.14.0 (#189), `@google/genai` 1.50.1 -> 3.6.1 (#191), `@types/url-template` 2.0.31 -> 3.0.0 (#194), and `@types/node` 22.19.17 -> 22.20.7 (#187). The `@anthropic-ai/sdk` and `@google/genai` peer dependency ranges are unchanged and already include the new versions.

## 1.17.1

### Patch Changes

- f05abc7: OpenAPI tools with an `application/json` or `application/*+json` request body whose schema is a string now send the value JSON-encoded, instead of the bare unquoted string that fails to parse as JSON. The declared content type, including parameters such as `charset`, is preserved, and non-JSON scalar bodies such as `text/plain` are unchanged.
- 84eae5d: OpenAPI tools called without a path argument (omitted or null) now return the tool error `Missing required arguments: <name>` and send no request, instead of sending the literal `{name}` placeholder to the API. Request building also rejects any unfilled path template placeholder.
- bd2ade6: OpenAPI query parameters with `style: spaceDelimited` or `style: pipeDelimited` now honor the OpenAPI `explode` default of `false` when the field is omitted, joining array values with the style's delimiter instead of repeating the query key. This matches the Python FastMCP request director.
- 10ddd64: OpenAPI resources whose upstream API answers with a vendor JSON media type now return that body as JSON text instead of a base64 blob. `application/vnd.api+json`, `application/problem+json` and every other RFC 6839 `+json` type were only matched by the literal `application/json` check, so the structured body fell through to the binary branch. The response media type is reported back as the content type, matching Python FastMCP.

## 1.17.0

### Minor Changes

- 5a6b237: Trace every MCP request with OpenTelemetry. Each request a server handles becomes one SERVER span, named and attributed per the OpenTelemetry MCP semantic conventions, including the tool and the caller's `enduser.id`. Spans go to the application's registered tracer provider and cost nothing without one. `@opentelemetry/api` (`^1.9.0`) is now a peer dependency. See the new Telemetry page for what each span records.

## 1.16.0

### Minor Changes

- dc9b91a: Add `FastMCPOptions.listChanged`. Set it to `false` for a server whose tools, resources, and prompts are fixed at startup, such as one served from a serverless function through `fetch()`. The server then advertises `listChanged: false`, so a modern client's `subscriptions/listen` request is acknowledged and closed at once instead of holding the function open until its platform timeout.

## 1.15.0

### Minor Changes

- f41e685: `BrowserOAuth` adds `mode: 'deferred'`, which opens no popup on its own: the connection or request fails with the new `AuthorizationRequiredError`, the app opens the popup with the error's `openPopup()` from a click, and `completeAuthorization(serverUrl)` exchanges the code for tokens before the app reconnects. This lets apps connect on page load. `handleOAuthCallback()` now relays the callback query string and also broadcasts it on a same-origin `BroadcastChannel`, so authorization completes when the provider's consent page sets `Cross-Origin-Opener-Policy` and severs `window.opener`. Each authorization request carries a random `state`, and `BrowserOAuth` ignores replies for any other request.

## 1.14.0

### Minor Changes

- 4a11cf4: Carry Skills discovery through mounted servers and opt-in proxies, preserving namespaced manifests, resource access policy, and healthy sources when another source fails.
- 442181b: Read verified skills through resource-mode manifest fallback, preflight extension limits, and add reusable snapshots, staged downloads, and synchronization. Verify interoperability with Python FastMCP in both directions and through gateways.

## 1.13.0

### Minor Changes

- eec70ac: Publish immutable Skill snapshots and per-request catalogs through the MCP Skills extension, with ordinary resource reads, manifests, and caller-scoped access checks.

## 1.12.2

### Patch Changes

- 7d36cbc: Require `express` `^5.3.0`.
- 7d36cbc: Require `@modelcontextprotocol/node` `^2.1.2`, which accepts `@hono/node-server` 2.x.

## 1.12.1

### Patch Changes

- 4bd7cc6: `OAuth` and `BrowserOAuth` now throw from `redirectToAuthorization` when the authorization URL's scheme is not `http:` or `https:`, before they start the callback server or open a browser, popup, or tab.
- 8c76663: The `jose` dependency is now `^6.2.17` instead of exactly `6.2.2`, so installs pick up later 6.2.x releases. The `yaml` dependency now requires 2.9.1 or later.

## 1.12.0

### Minor Changes

- 572d4cc: `ctx.clientCapabilities` exposes the capabilities the client declared, so a handler can check for support, such as URL-mode elicitation, before it asks. This matches Python FastMCP's `ctx.session.client_capabilities`.
  
  MCP Apps metadata is now gated correctly on stdio 2026-07-28 connections. Before, a client there that did not declare the UI extension still received UI metadata.

## 1.11.0

### Minor Changes

- a3e349e: `componentFn` can set `annotations` on generated OpenAPI tools, and the server advertises them in `tools/list`, matching Python FastMCP's `mcp_component_fn`.

## 1.10.1

### Patch Changes

- 679861d: OpenAPI tools now send an explicit `null` for a JSON body property whose schema allows `null`, so a tool call can clear a field. Other `null` arguments are still omitted, matching Python FastMCP.

## 1.10.0

### Minor Changes

- 877d795: Add a `FastMCPOptions.instructions` option. The server returns it on the 2025-era `initialize` result and the 2026-07-28 `server/discover` result, matching Python FastMCP's `instructions` parameter.

## 1.9.1

### Patch Changes

- a056f5e: Distinguish unavailable token verification from invalid credentials.

## 1.9.0

### Minor Changes

- a17dfbd: Add client support for the MCP Skills extension (SEP-2640). Opt in by adding `SKILLS_EXTENSION_ID` to `capabilities.extensions`, then call `listSkills()`, `getSkill(uri)`, and `readSkill(uri)` on a modern (2026-07-28) connection. `readSkill()` checks every file against the skill's entry. `supportsSkills()` reports whether the connection can use the extension. Built on the SDK's `SkillsClient`.

### Patch Changes

- b66f82c: Bump dependencies. The published CLI inlines its dependency tree, so it now ships `@modelcontextprotocol/node` 2.0.0 -> 2.1.0 (#134), qs 6.16.0 -> 6.17.0 (#135), body-parser 2.3.0 -> 2.4.0 (#137), zod 4.3.6 -> 4.6.7 (#138), and ip-address 10.7.2 -> 10.7.5 (#139).
  
  Also bumps undici 7.30.0 -> 7.30.1 (#136). It is dev-only and does not affect the published package.
- a317917: Bump the MCP SDK packages (`client`, `core`, `server`, `server-legacy`) from 2.3.1 to 2.4.0.

## 1.8.1

### Patch Changes

- 79fdac9: Security update: require `@modelcontextprotocol/server`, `@modelcontextprotocol/server-legacy`, and `@modelcontextprotocol/client` 2.3.1 or later. The previous range (`^2.0.0`) allowed versions with these advisories:
  
  - GHSA-jm63-cq47-j5jp (high, server): shared transport or server instances delivered one HTTP client's messages to another.
  - GHSA-46jr-4wx8-v453 (high, server): one HTTP request within the default size limit could exhaust server memory during validation.
  - GHSA-rvq5-wwqv-78pq (medium, server and server-legacy): server bearer authentication accepted tokens issued for another service.
  - GHSA-6prh-2h8m-c8cw (medium, client): HTTP client transports and OAuth requests followed cross-origin redirects and re-sent custom headers and request bodies.
  
  The published CLI inlines its dependency tree, so it now ships the patched SDK: server and server-legacy 2.0.0 -> 2.3.1 (#126, #128), client 2.2.0 -> 2.3.1.
  
  Also bumps launch-editor 2.14.1 -> 2.14.2 (#124), vite 8.3.0 -> 8.3.4 (#125), and markdown-it 14.3.2 -> 14.3.3 (#127) for security fixes. These are dev-only and do not affect the published package.

## 1.8.0

### Minor Changes

- e2cb1d1: Servers that verify tokens from an external authorization server can now publish RFC 9728 protected resource metadata (#114). Wrap a token or request verifier with `remoteAuth({ verifier, authorizationServers, baseUrl })` and pass it to `auth`: the HTTP server serves the document at the path-scoped well-known URL (`/.well-known/oauth-protected-resource/mcp` for `/mcp`) and every 401 challenge names it in `resource_metadata`. The built-in `oauth` mode now serves its protected resource metadata at the same path-scoped URL and names it in its 401 challenges. The root URL `/.well-known/oauth-protected-resource` no longer serves it. `oauthProvider()` now answers an unknown or expired token with 401 `invalid_token` instead of 500.

### Patch Changes

- d5cb7a5: Fix MCP Apps on the stateless 2025-era HTTP path (#113). `fetch()` and `run({ transport: 'http', stateless: true })` serve each request on a fresh server instance, so only `initialize` sees the client's capabilities. FastMCP treated every later request as coming from a client without UI support: it removed `_meta.ui` from `tools/list`, `resources/list` and `resources/read`, and replaced UI tool results with a placeholder. When the client's capabilities are unknown, FastMCP now serves the UI metadata and the real tool result. Clients known to lack UI support still get no UI metadata. For those clients a UI tool now keeps its text `content` and drops only `structuredContent`, instead of returning `[UI not available in this client]`. A UI tool that declares an output schema keeps its `structuredContent`.

## 1.7.3

### Patch Changes

- 1c26cc3: Update bundled dependencies. The published CLI inlines its dependency tree, so these bumps change the shipped artifact:
  
  - @hono/node-server 1.19.14 -> 1.19.17 (#108)
  - ip-address 10.4.0 -> 10.7.2 (#106)
  
  Also bumps undici 7.29.0 -> 7.30.0 (#109), markdown-it 14.2.0 -> 14.3.2 (#107), and brace-expansion 5.0.7 -> 5.0.12 (#110), which are dev-only and do not affect the published package.

## 1.7.2

### Patch Changes

- ca462e8: Update bundled dependencies. The published CLI inlines its dependency tree, so these bumps change the shipped artifact:
  
  - hono 4.13.0 -> 4.13.7 (#102)
  - qs 6.15.2 -> 6.16.0 (#99)
  
  Also bumps vitest 4.1.8 -> 4.1.11 (#103), which is dev-only and does not affect the published package.

## 1.7.1

### Patch Changes

- 0d9c5c7: Validate URL string transport inputs against http/https schemes. A string passed to `Client` (or a `url` entry in an `mcpServers` config) that is not a valid `http:` or `https:` URL now fails fast with a clear error that points at `StdioTransport` for local scripts, instead of a bare `Invalid URL` TypeError or a doomed fetch against a non-HTTP scheme. Hardens the client against the transport-inference pitfall found in upstream python fastmcp, where a script path string could be silently executed; fastmcp-ts never executed strings, and now rejects them explicitly.

## 1.7.0

### Minor Changes

- 6342119: Add configurable CORS for the HTTP listener via `http.cors` — restrict origins (string, list, or predicate), enable credentialed requests, extend the allowed/exposed header lists, replace the methods list, set a preflight max-age, or disable CORS entirely with `cors: false`. The OAuth serve path now applies the same CORS handling as the plain path (it previously had none), and responses now expose `Mcp-Session-Id` by default so cross-origin browser clients can read their session id. Defaults are otherwise unchanged (`Access-Control-Allow-Origin: *`). Non-preflight responses no longer include `Access-Control-Allow-Methods`/`Access-Control-Allow-Headers`; browsers read those only from preflight answers.
- 1b458b9: Framework logs are now configurable. `FastMCPOptions.logger` accepts any object with `debug`/`info`/`warn`/`error` methods (console and Winston work directly; Pino needs a four-line adapter, see the logging docs), and `FastMCPOptions.logLevel` (or `FASTMCP_LOG_LEVEL`, default `info`, `silent` to disable) gates what reaches it. The built-in default logger writes styled output with a startup banner when stderr is a TTY and plain `[fastmcp] LEVEL message` lines otherwise, always to stderr. Server lifecycle events (start, listening URL, session open and close) are now logged, previously swallowed failures (proxied-server capability probes, schema-generation strategy failures) are now visible at warn or debug, and `LoggingMiddleware` constructed without an emit function now writes through the framework logger to stderr instead of `console.log`; that last change moves its output off stdout, which previously corrupted the JSON-RPC stream on the stdio transport. Anything parsing LoggingMiddleware output from stdout must read stderr instead. `createProxy` and `buildProxyFromClient` also accept `logger` and `logLevel` options, forwarded to the internal FastMCP instance that backs the proxy. The `run` CLI command now shows a startup spinner while it waits for the server to report listening, on a TTY; the `--quiet` flag also suppresses the "Server started" confirmation line that follows it.

## 1.6.0

### Minor Changes

- 7e37ebc: Allow embedded applications to customize the MCP client identity with `ClientOptions.clientInfo` and `MultiServerOptions.clientInfo`. The default identity now reports the installed FastMCP package version instead of a hard-coded version.

## 1.5.2

### Patch Changes

- ba8ed39: Fix modern-era (2026-07-28) resource subscriptions (#88). FastMCP servers now advertise the `resources.subscribe` capability on modern connections, so `subscriptions/listen` `resourceSubscriptions` filters are honored instead of being silently pruned, and `notifyResourceUpdated()` reaches modern subscribers on both HTTP and stdio (stdio delivery is routed through the SDK's listen router). Stateless legacy HTTP still withdraws the capability. `Client.subscribeResource()` on a modern connection now rejects with a clear error when the server does not honor the subscription, instead of registering a handler that can never fire.

## 1.5.1

### Patch Changes

- 30c54ec: `createOpenAPIServer` fixes for three generation bugs:
  
  - Body fields listed in the body schema's `required` are now marked required in the tool input schema even when the requestBody itself is optional (#82).
  - A single body field is now JSON-wrapped (`{"body": "..."}` instead of the bare value) when the body schema is object-like, e.g. an `allOf` composition without an explicit `type: object` (#83).
  - Generated output schemas no longer carry `format` keywords, so structured results are not rejected when the upstream API returns values like `""` for an unset `format: uri` field (#84).

## 1.5.0

### Minor Changes

- 6edacfe: `run()` can now serve a configurable health endpoint on the HTTP transport (`health: true` or `health: { path, status, body }`, default `GET /healthz` returning `200 ok`), and the new `customRoute()` method registers arbitrary HTTP routes (for example Kubernetes probe or metrics endpoints) on the listener `run()` starts. Route handlers receive a web-standard `Request`, return a `Response`, and own the whole exchange: no MCP auth, no DNS-rebinding guards, and no CORS headers run in front of them.
- 344dcf6: `createOpenAPIServer` now omits `readOnly` properties from tool input schemas and `writeOnly` properties from tool output schemas, following OpenAPI access-mode semantics. Removed names are also pruned from the corresponding `required` lists.
- 50d6111: `ToolConfig` now accepts an optional `annotations` field (`ToolAnnotations`: `title`, `readOnlyHint`, `destructiveHint`, `idempotentHint`, `openWorldHint`, MCP 2025-03-26). Annotations are forwarded verbatim in `tools/list`, mirroring how resource annotations are already handled. Closes #76.

## 1.4.0

### Minor Changes

- 7e3f88d: Add a fetch-native `FastMCP.fetch()` HTTP entrypoint for stateless legacy and modern MCP requests.

## 1.3.0

### Minor Changes

- 09abbc1: Expose the HTTP request carrying each MCP message as per-request context: `ctx.http` gives handlers and middleware the request's headers (web-standard `Headers`), method, and origin-form URL on HTTP transports (`undefined` on stdio). Credential headers (authorization, cookie, proxy-authorization, mcp-session-id) are withheld by default; `ctx.http.redactedHeaderNames` lists what was withheld and `FastMCPOptions.http` (`redactHeaders`/`exposeHeaders`) adjusts the set. Add `RequestVerifier` as an alternative to `TokenVerifier` in `FastMCPOptions.auth`, so trusted-proxy deployments can authenticate from verified request headers (the verifier sees the full wire) while identity keeps flowing through `ctx.auth`, per-tool auth checks, and response-cache partitioning. Add `forwardableHeaders()` for safely forwarding inbound headers to upstream services (strips credentials, hop-by-hop, framing, and `mcp-*` headers). Note: `McpContext` gained a required `http` field; if you construct `McpContext` objects by hand (for example middleware test mocks), add `http: undefined`.
- 258bdd0: Add `createOpenAPIServer()`: generate a complete MCP server from any OpenAPI 3.0/3.1 specification (#60). Every operation becomes a tool (or resource/resource template via `routeMaps`) whose input schema merges path/query/header/cookie parameters with the request body, and whose handler calls the described HTTP endpoint. Generation is contract-compatible with Python FastMCP's `FastMCP.from_openapi`: component names, schemas, wrap markers, and route-map semantics match, pinned by Python-generated parity snapshots in the test suite. Supports YAML or JSON spec input, custom HTTP client configuration (base URL, default headers, async auth headers, custom fetch, timeout), `routeMapFn`/`componentFn` customization hooks, `names` overrides, global tags, and `validateOutput: false` for permissive output schemas. Zero new dependencies; generated servers run with `npx fastmcp run server.ts`.

### Patch Changes

- 992d4a3: Attach `_meta.ui` (CSP, permissions, domain, prefersBorder) to every `resources/read` content item for UI-capable clients, matching `resources/list`. SEP-1865 hosts build the sandboxed iframe's CSP from the read response, so the metadata must be present there; previously it appeared only on list entries (#61). `ResourceResult` content items now accept an optional `_meta` field; a handler-provided `_meta.ui` overrides the resource's declared `ui` config for that item.

## 1.2.1

### Patch Changes

- f8b0c1d: Preserve metadata and extension fields in client tool call results.

## 1.2.0

### Minor Changes

- a9ba088: Allow clients to advertise custom capabilities and extensions alongside FastMCP-inferred capabilities.

## 1.1.0

### Minor Changes

- 738fd3b: Add `--format fastmcp` to `fastmcp inspect`. The flag emits a snake_case manifest with the same field set the Python FastMCP CLI produces for its `--format fastmcp`, so cross-language consumers (Horizon) can parse one manifest shape from both stacks. The default `--json` output is unchanged.

### Patch Changes

- e826045: Version negotiation now defaults to `{ mode: 'auto' }` everywhere — the client probes once with `server/discover` at connect, uses the modern (2026-07-28) era when the server offers it, and falls back to the plain legacy `initialize` handshake otherwise. This applies to `Client`, `MultiServerClient`, and every connecting CLI command. Pass `versionNegotiation: { mode: 'legacy' }` (or the new CLI `--legacy` flag) for the old probe-free legacy behavior; the CLI `--modern` flag is now a deprecated no-op. `{ pin }` is unchanged.

## 1.0.0

### Major Changes

- f74ddff: `ClientCredentialsOptions` is now a discriminated union.

  The `ClientCredentials` options changed from a single interface to a discriminated union with two members. One member takes a `clientSecret`, with an optional `authMethod` of `client_secret_post` (the default, unchanged) or `client_secret_basic`. The other member takes a `privateKey` and an `algorithm` for `private_key_jwt` (RFC 7523), and it requires an `audience`. The two members are mutually exclusive at compile time.

  This is a breaking type change. Code that added fields to the old interface through declaration merging no longer compiles. Build the options as one of the two union members instead. Existing `clientSecret` configurations keep working, because the shared-secret member matches the old shape.

- f74ddff: FastMCP 1.0 — the 2026-07-28 modern protocol era on version 2 of the MCP TypeScript SDK.

  FastMCP now speaks two protocol eras from one codebase. A server serves both the 2025 legacy era and the 2026-07-28 modern era at the same time. It needs no configuration to do so. A client speaks the legacy era by default, so your 0.x code keeps working. You opt into the modern era per connection when you are ready.

  This release moves the library onto version 2 of the official MCP TypeScript SDK — the scoped `@modelcontextprotocol/server` and `@modelcontextprotocol/client` packages. FastMCP wraps the SDK, so the change reaches your code only where you imported the SDK directly. The package name and the entry points do not change. You still install `@prefecthq/fastmcp-ts` and import from `@prefecthq/fastmcp-ts/server` and `@prefecthq/fastmcp-ts/client`.

  **Headline features**

  - **Era negotiation.** A client selects the era per connection with `versionNegotiation`. `{ mode: 'auto' }` probes the server with `server/discover` and uses the modern era when the server offers it. `{ mode: { pin: '2026-07-28' } }` requires the modern era. `getProtocolEra()` reports the negotiated era after connect.
  - **Return-value interactivity (`inputRequired`).** A tool asks the caller for input by returning `inputRequired(...)`. The client answers and retries the same call. One handler serves both eras, because a legacy shim turns the return value into a server-to-client request for 2025 clients. This replaces the deprecated `ctx.sample`, `ctx.elicit`, and `ctx.listRoots`.
  - **Server discovery (`server/discover`).** A client reads a server's supported eras and capabilities before it connects.
  - **Resource subscriptions on both eras.** `server.notifyResourceUpdated(uri)` pushes one change signal. The legacy era backs it with `resources/subscribe` and `resources/unsubscribe`. The modern era backs it with a `subscriptions/listen` stream.
  - **Argument completion.** A `complete` callback supplies suggestions for prompt arguments and resource-template variables.
  - **DNS-rebinding protection.** The server validates the `Host` and `Origin` headers on a loopback bind. Configure `dnsRebinding` to protect a routable bind and to silence the warning on an exposed bind.
  - **Loopback default bind.** An HTTP server now binds `127.0.0.1` by default, not `0.0.0.0`. This matches the FastMCP Python project and turns the DNS-rebinding guard on out of the box.
  - **Client auth family.** OAuth adds client-ID metadata documents (`clientMetadataUrl`, CIMD) and RFC 9207 `iss` validation. New strategies ship: `JwtBearerAuth` (RFC 7523), `EnterpriseManagedAuth` (SEP-990), and `AsyncHeaderAuth`. Step-up authorization answers a `401` raised after connect.
  - **SSE resumability.** The legacy HTTP transport replays missed events after a dropped connection (SEP-1699).
  - **CLI era flags.** The `fastmcp` CLI gains `--modern` and `--pin <version>` to select the era. An HTTP `--url` negotiates automatically.

  **Request-scoped state and handles**

  `ctx.mintRequestState` and `ctx.requestState` carry signed state across one input-required flow. A modern HTTP request has no session, so the session accessors `ctx.getState`, `ctx.setState`, and `ctx.deleteState` throw a pointed error there and name the request-scoped replacements.

  **Breaking changes**

  The upgrade keeps most 0.x code running. The breaks fall into two groups. A small group applies the moment you upgrade. A larger group applies only when you opt a client into the modern era. The categories are:

  - Error classes and one error code. `McpError` and `ErrorCode` become `ProtocolError` and `ProtocolErrorCode`. Resource-not-found moves from `-32002` to `-32602`.
  - SSE becomes an explicit `legacySSE: true` opt-in. A plain URL connects over Streamable HTTP only.
  - The loopback default bind and the DNS-rebinding guard, as described above.
  - The `CachingMiddleware` default key gains an auth-identity partition, so one caller's cached result no longer reaches another identity.
  - Modern-era changes to session state and to server-initiated requests (`ctx.sample`, `ctx.elicit`, `ctx.listRoots`).

  Read the authoritative, ordered upgrade guide before you upgrade: [Migrating from 0.x](https://github.com/PrefectHQ/fastmcp-ts/blob/main/docs/migration.mdx).

  **0.x enters maintenance**

  The 0.x line enters maintenance with this release. It receives critical fixes only. Plan your move to 1.0 with the migration guide above.

  **Pre-release**

  This is a release-candidate line (`1.0.0-rc.*`), published while the MCP TypeScript SDK is in beta. The SDK dependencies are pinned to an exact beta build. A stable `1.0.0` follows once the SDK reaches general availability.

- f74ddff: Legacy SSE transport: wire-format changes.

  The legacy HTTP+SSE transport changes what it sends on the wire (SEP-1699). Every result event on the legacy HTTP+SSE transport now carries an `id:` field. The server sends priming events when a stream opens. A `GET` request replays the events after the last acknowledged `id`, so a client resumes after a dropped connection. The server answers `400` when the requested anchor is no longer in the replay buffer. The buffer holds a bounded number of recent events per session.

  Code that uses the transport through the FastMCP client needs no change. The client handles the new framing and the replay. Code that parses the raw SSE stream must account for the `id:` field, the priming events, and the `400` on an evicted anchor.

### Minor Changes

- f74ddff: Client auth: step-up authorization now runs after connect.

  A server can raise a `401` after the client connects — for example, when a tool needs a scope that the first token does not carry. The client now answers this challenge with a step-up authorization request. With an interactive OAuth flow configured, the client can open a browser to complete the authorization. In 0.x the client failed fast on a post-connect `401` instead.

  The client retries at most twice, and concurrent calls share one authorization request. A client that must stay non-interactive — a headless or automated client — must configure a non-interactive auth strategy, so a post-connect challenge does not try to open a browser.

- 70a179e: Add stateless legacy-era HTTP. Set `RunOptions.stateless` or
  `FASTMCP_STATELESS_HTTP` and the server serves each legacy HTTP request from a
  fresh server and transport: no session registry, incoming `mcp-session-id`
  ignored, and no session id issued. Use it behind a load balancer or on
  serverless compute, where consecutive requests reach different instances and a
  sessionful server answers 404 "Session not found".

  Two things to check before you upgrade, not just before you opt in:

  - `FASTMCP_STATELESS_HTTP` is a new variable, but if a deployment already
    happens to export it, this release is not a no-op for that deployment. The
    variable was inert before this release; it is now load-bearing, and the
    server flips to stateless mode on upgrade with no code change.
  - The variable is read on every transport, including stdio. An unrecognized
    value now aborts startup rather than falling back silently, so a server that
    starts today can fail to start after upgrading, even if it never turns
    stateless mode on.

  Stateless mode gives up what a session provides, and says so rather than failing
  quietly:

  - `ctx.getState`, `ctx.setState`, and `ctx.deleteState` throw a pointed error.
  - `ctx.elicit`, `ctx.sample`, and `ctx.listRoots` throw a pointed error. Client
    capabilities are negotiated once at `initialize` and the client replies on a
    separate request, and neither survives per-request serving.
  - `inputRequired({ inputRequests })` throws for the same reason. Only
    `inputRequired({ requestState })`, with no `inputRequests`, still works — but
    not because the client retries anything. The SDK re-enters your handler
    itself, in-process, inside the same HTTP request, pacing each round with a
    short sleep (about 250ms). That holds the request open longer for every
    round, and it gives up after a bounded number of rounds (8 by default) — so
    it suits a handler that can finish on its own schedule, not one waiting on
    an external event.
  - `resources.subscribe` is not advertised, and both subscribe methods are
    rejected.
  - `GET` and `DELETE` return 405, and SSE resumability is off.
  - `ctx.onClose` never fires.

  Sessionful mode is unchanged and remains the default, and the modern
  (2026-07-28) era was already stateless.

### Patch Changes

- f74ddff: `client_secret_basic`: credentials use RFC 6749 §2.3.1 encoding.

  The `client_secret_basic` method percent-encodes the client id and the client secret before it builds the HTTP Basic `Authorization` header, as RFC 6749 §2.3.1 requires. A space becomes `%20`. Many clients in the ecosystem instead Base64-encode the raw values. The two agree for a secret that holds only unreserved characters. They differ for a secret that holds reserved or special characters, sent to an authorization server that does not form-decode the header.

  If your secret holds special characters and the authorization server rejects the request, confirm that the server decodes the Basic header per RFC 6749 §2.3.1.

- f74ddff: Legacy-HTTP sampling, elicitation, and roots requests now ride the in-flight request's stream.

  On a legacy sessionful HTTP connection, `ctx.sample()`, `ctx.elicit()`, and `ctx.listRoots()` raise a server-to-client request. Before this change, the server sent that request on the standalone server-to-client stream. A client opens that stream after `initialize`. The server dropped the request when the stream was not yet open. A client that called a sampling or elicitation tool as its first operation could then wait for its timeout.

  FastMCP now tags each such request with the in-flight tool call's request id. The server sends the request on that tool call's own response stream, which the client already reads. This removes the startup hang window. The stdio and modern paths are unchanged.

- f74ddff: Fix: a modern stdio server no longer advertises `resources.subscribe`.

  A server on stdio in the modern era advertised the `resources.subscribe` capability by mistake. The modern era carries resource change signals over the `subscriptions/listen` stream, not over `resources/subscribe`, so the advertisement was wrong. The server now reports the correct capabilities for the negotiated era. A modern client no longer sees a subscribe capability that the modern era does not use.

## 1.0.0-rc.1

### Minor Changes

- 70a179e: Add stateless legacy-era HTTP. Set `RunOptions.stateless` or
  `FASTMCP_STATELESS_HTTP` and the server serves each legacy HTTP request from a
  fresh server and transport: no session registry, incoming `mcp-session-id`
  ignored, and no session id issued. Use it behind a load balancer or on
  serverless compute, where consecutive requests reach different instances and a
  sessionful server answers 404 "Session not found".

  Two things to check before you upgrade, not just before you opt in:

  - `FASTMCP_STATELESS_HTTP` is a new variable, but if a deployment already
    happens to export it, this release is not a no-op for that deployment. The
    variable was inert before this release; it is now load-bearing, and the
    server flips to stateless mode on upgrade with no code change.
  - The variable is read on every transport, including stdio. An unrecognized
    value now aborts startup rather than falling back silently, so a server that
    starts today can fail to start after upgrading, even if it never turns
    stateless mode on.

  Stateless mode gives up what a session provides, and says so rather than failing
  quietly:

  - `ctx.getState`, `ctx.setState`, and `ctx.deleteState` throw a pointed error.
  - `ctx.elicit`, `ctx.sample`, and `ctx.listRoots` throw a pointed error. Client
    capabilities are negotiated once at `initialize` and the client replies on a
    separate request, and neither survives per-request serving.
  - `inputRequired({ inputRequests })` throws for the same reason. Only
    `inputRequired({ requestState })`, with no `inputRequests`, still works — but
    not because the client retries anything. The SDK re-enters your handler
    itself, in-process, inside the same HTTP request, pacing each round with a
    short sleep (about 250ms). That holds the request open longer for every
    round, and it gives up after a bounded number of rounds (8 by default) — so
    it suits a handler that can finish on its own schedule, not one waiting on
    an external event.
  - `resources.subscribe` is not advertised, and both subscribe methods are
    rejected.
  - `GET` and `DELETE` return 405, and SSE resumability is off.
  - `ctx.onClose` never fires.

  Sessionful mode is unchanged and remains the default, and the modern
  (2026-07-28) era was already stateless.

## 1.0.0-rc.0

### Major Changes

- f74ddff: `ClientCredentialsOptions` is now a discriminated union.

  The `ClientCredentials` options changed from a single interface to a discriminated union with two members. One member takes a `clientSecret`, with an optional `authMethod` of `client_secret_post` (the default, unchanged) or `client_secret_basic`. The other member takes a `privateKey` and an `algorithm` for `private_key_jwt` (RFC 7523), and it requires an `audience`. The two members are mutually exclusive at compile time.

  This is a breaking type change. Code that added fields to the old interface through declaration merging no longer compiles. Build the options as one of the two union members instead. Existing `clientSecret` configurations keep working, because the shared-secret member matches the old shape.

- f74ddff: FastMCP 1.0 — the 2026-07-28 modern protocol era on version 2 of the MCP TypeScript SDK.

  FastMCP now speaks two protocol eras from one codebase. A server serves both the 2025 legacy era and the 2026-07-28 modern era at the same time. It needs no configuration to do so. A client speaks the legacy era by default, so your 0.x code keeps working. You opt into the modern era per connection when you are ready.

  This release moves the library onto version 2 of the official MCP TypeScript SDK — the scoped `@modelcontextprotocol/server` and `@modelcontextprotocol/client` packages. FastMCP wraps the SDK, so the change reaches your code only where you imported the SDK directly. The package name and the entry points do not change. You still install `@prefecthq/fastmcp-ts` and import from `@prefecthq/fastmcp-ts/server` and `@prefecthq/fastmcp-ts/client`.

  **Headline features**

  - **Era negotiation.** A client selects the era per connection with `versionNegotiation`. `{ mode: 'auto' }` probes the server with `server/discover` and uses the modern era when the server offers it. `{ mode: { pin: '2026-07-28' } }` requires the modern era. `getProtocolEra()` reports the negotiated era after connect.
  - **Return-value interactivity (`inputRequired`).** A tool asks the caller for input by returning `inputRequired(...)`. The client answers and retries the same call. One handler serves both eras, because a legacy shim turns the return value into a server-to-client request for 2025 clients. This replaces the deprecated `ctx.sample`, `ctx.elicit`, and `ctx.listRoots`.
  - **Server discovery (`server/discover`).** A client reads a server's supported eras and capabilities before it connects.
  - **Resource subscriptions on both eras.** `server.notifyResourceUpdated(uri)` pushes one change signal. The legacy era backs it with `resources/subscribe` and `resources/unsubscribe`. The modern era backs it with a `subscriptions/listen` stream.
  - **Argument completion.** A `complete` callback supplies suggestions for prompt arguments and resource-template variables.
  - **DNS-rebinding protection.** The server validates the `Host` and `Origin` headers on a loopback bind. Configure `dnsRebinding` to protect a routable bind and to silence the warning on an exposed bind.
  - **Loopback default bind.** An HTTP server now binds `127.0.0.1` by default, not `0.0.0.0`. This matches the FastMCP Python project and turns the DNS-rebinding guard on out of the box.
  - **Client auth family.** OAuth adds client-ID metadata documents (`clientMetadataUrl`, CIMD) and RFC 9207 `iss` validation. New strategies ship: `JwtBearerAuth` (RFC 7523), `EnterpriseManagedAuth` (SEP-990), and `AsyncHeaderAuth`. Step-up authorization answers a `401` raised after connect.
  - **SSE resumability.** The legacy HTTP transport replays missed events after a dropped connection (SEP-1699).
  - **CLI era flags.** The `fastmcp` CLI gains `--modern` and `--pin <version>` to select the era. An HTTP `--url` negotiates automatically.

  **Request-scoped state and handles**

  `ctx.mintRequestState` and `ctx.requestState` carry signed state across one input-required flow. A modern HTTP request has no session, so the session accessors `ctx.getState`, `ctx.setState`, and `ctx.deleteState` throw a pointed error there and name the request-scoped replacements.

  **Breaking changes**

  The upgrade keeps most 0.x code running. The breaks fall into two groups. A small group applies the moment you upgrade. A larger group applies only when you opt a client into the modern era. The categories are:

  - Error classes and one error code. `McpError` and `ErrorCode` become `ProtocolError` and `ProtocolErrorCode`. Resource-not-found moves from `-32002` to `-32602`.
  - SSE becomes an explicit `legacySSE: true` opt-in. A plain URL connects over Streamable HTTP only.
  - The loopback default bind and the DNS-rebinding guard, as described above.
  - The `CachingMiddleware` default key gains an auth-identity partition, so one caller's cached result no longer reaches another identity.
  - Modern-era changes to session state and to server-initiated requests (`ctx.sample`, `ctx.elicit`, `ctx.listRoots`).

  Read the authoritative, ordered upgrade guide before you upgrade: [Migrating from 0.x](https://github.com/PrefectHQ/fastmcp-ts/blob/main/docs/migration.mdx).

  **0.x enters maintenance**

  The 0.x line enters maintenance with this release. It receives critical fixes only. Plan your move to 1.0 with the migration guide above.

  **Pre-release**

  This is a release-candidate line (`1.0.0-rc.*`), published while the MCP TypeScript SDK is in beta. The SDK dependencies are pinned to an exact beta build. A stable `1.0.0` follows once the SDK reaches general availability.

- f74ddff: Legacy SSE transport: wire-format changes.

  The legacy HTTP+SSE transport changes what it sends on the wire (SEP-1699). Every result event on the legacy HTTP+SSE transport now carries an `id:` field. The server sends priming events when a stream opens. A `GET` request replays the events after the last acknowledged `id`, so a client resumes after a dropped connection. The server answers `400` when the requested anchor is no longer in the replay buffer. The buffer holds a bounded number of recent events per session.

  Code that uses the transport through the FastMCP client needs no change. The client handles the new framing and the replay. Code that parses the raw SSE stream must account for the `id:` field, the priming events, and the `400` on an evicted anchor.

### Minor Changes

- f74ddff: Client auth: step-up authorization now runs after connect.

  A server can raise a `401` after the client connects — for example, when a tool needs a scope that the first token does not carry. The client now answers this challenge with a step-up authorization request. With an interactive OAuth flow configured, the client can open a browser to complete the authorization. In 0.x the client failed fast on a post-connect `401` instead.

  The client retries at most twice, and concurrent calls share one authorization request. A client that must stay non-interactive — a headless or automated client — must configure a non-interactive auth strategy, so a post-connect challenge does not try to open a browser.

### Patch Changes

- f74ddff: `client_secret_basic`: credentials use RFC 6749 §2.3.1 encoding.

  The `client_secret_basic` method percent-encodes the client id and the client secret before it builds the HTTP Basic `Authorization` header, as RFC 6749 §2.3.1 requires. A space becomes `%20`. Many clients in the ecosystem instead Base64-encode the raw values. The two agree for a secret that holds only unreserved characters. They differ for a secret that holds reserved or special characters, sent to an authorization server that does not form-decode the header.

  If your secret holds special characters and the authorization server rejects the request, confirm that the server decodes the Basic header per RFC 6749 §2.3.1.

- f74ddff: Legacy-HTTP sampling, elicitation, and roots requests now ride the in-flight request's stream.

  On a legacy sessionful HTTP connection, `ctx.sample()`, `ctx.elicit()`, and `ctx.listRoots()` raise a server-to-client request. Before this change, the server sent that request on the standalone server-to-client stream. A client opens that stream after `initialize`. The server dropped the request when the stream was not yet open. A client that called a sampling or elicitation tool as its first operation could then wait for its timeout.

  FastMCP now tags each such request with the in-flight tool call's request id. The server sends the request on that tool call's own response stream, which the client already reads. This removes the startup hang window. The stdio and modern paths are unchanged.

- f74ddff: Fix: a modern stdio server no longer advertises `resources.subscribe`.

  A server on stdio in the modern era advertised the `resources.subscribe` capability by mistake. The modern era carries resource change signals over the `subscriptions/listen` stream, not over `resources/subscribe`, so the advertisement was wrong. The server now reports the correct capabilities for the negotiated era. A modern client no longer sees a subscribe capability that the modern era does not use.

## 0.1.0

### Minor Changes

- 7d0a3ce: Add entrypoint-export support to the CLI. `fastmcp run <file>:<export>` and `--file`/`--export` on `inspect`, `list`, and `call` now resolve a named export (or a sync/async factory function returning one) and start or introspect it directly, instead of requiring the file to call `.run()` itself. When no export is given, `default`, `mcp`, `server`, and `app` are auto-detected in that order, mirroring Python FastMCP's entrypoint convention. Files that already start their own server continue to work unchanged.

  Adds `FastMCP.isRunning`, a read-only getter reporting whether `run()`/`connect()` has been called on the instance.

  `fastmcp run` also gains `--host` and `--path` flags (alongside the existing `--transport` and `--port`), setting `MCP_HOST`/`MCP_PATH` for the spawned server the same way `--transport`/`--port` already set `MCP_TRANSPORT`/`MCP_PORT`.

## 0.0.6

### Patch Changes

- 9cbddac: Fix MCP SDK subpath imports used by createProxy transports.
- 9cbddac: Fix MCP SDK subpath imports used by FastMCP run transports.

## 0.0.5

### Patch Changes

- 703bff6: Set up automated release pipeline (Changesets + GitHub Actions + npm Trusted Publishing). No runtime changes.

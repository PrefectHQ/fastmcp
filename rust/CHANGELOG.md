# Changelog

All notable changes to fastmcp-sdk are recorded here.  The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).  release-plz
writes the entry for each release from the commit history; see
[RELEASING.md](RELEASING.md).

## [0.1.0] - Unreleased

The first release.  fastmcp-sdk builds MCP servers and clients on rmcp 3.13
and serves and speaks only MCP 2026-07-28, statelessly;
[docs/protocol.md](docs/protocol.md) describes what older clients and
servers see.  The minimum supported Rust version is 1.99.  Its direct
dependencies are rmcp, tokio, tokio-util, schemars, serde, serde_json,
thiserror, futures, tracing, sha2, hmac, base64, yaml_serde, regex, unicode-normalization,
rand, stacker, and uuid,
with axum, http, http-body-util, bytes, and tower-service for the
`http-server` feature, http for the `http-client` feature, reqwest for
the `client-auth` feature, and governor for the `rate-limit` feature.

### Fixed

- Integer tool arguments accept whole floats such as `3.0` when the
  value fits the Rust type and lies strictly between −2⁶³ and 2⁶³.

- Disabling the newest version of a renamed tool, prompt, resource or local
  template leaves older versions available. Custom providers can list all versions
  and use the default lookups to select the newest visible one.

- Tool lookups and HTTP `Mcp-Param-*` checks use an injected tool's
  definition when it shadows a registered tool. Subscribers receive
  updates to skill files they can read through middleware.

- Shutdown waits for in-process calls before stopping extensions.
  A handler can stop its own server without waiting on itself.

- Mounted skill listings and access checks use the same catalog throughout
  a request, even when a live source changes between pages.

- A list change through multiple mount paths reaches each listener
  once when the listener can see the changed component on any path.

### Added

- [Runnable examples](examples/README.md) pair FastMCP for Python examples
  with client tests, including tools, search, background tasks and authentication.

- [Response caching](docs/builtin-middleware.md#cache-responses) stores
  successful tool calls, resource reads, rendered prompts and lists by caller
  and version. Registry changes and notifications invalidate cached results.

- [OpenAPI](docs/openapi.md) exposes operations from OpenAPI 3.0 and 3.1
  documents as tools, resources and templates with the `fastmcp-sdk-openapi`
  companion crate.

- [Microsoft Entra ID and Azure AD B2C](docs/remote-providers.md#microsoft-entra-id-and-azure-ad-b2c)
  support proxy and direct verification. Entra applications can request
  delegated API access with `AzureProvider::on_behalf_of`.

- [Sessions](docs/sessions.md) persist JSON state for an authenticated user
  or a named session. Add `SessionProvider` to expose creation and deletion.
  Callers can have their own visibility rules, and servers can limit state
  size, session count, lifetime and rule count.

- `fastmcp-sdk-auth-providers` configures token verification and resource
  metadata for Auth0 MCP, AuthKit, Authplane, Descope, Keycloak, PropelAuth,
  Scalekit and Supabase. `JwtVerifier` supports permission claims and
  audience checks that follow the mounted resource URL.
  [OIDC proxies](docs/remote-providers.md#oidc-proxies) support registered
  Auth0, AWS Cognito and OCI applications. `OAuthProxyBuilder::map_verifier`
  lets a provider add claim checks after discovery.
  [OAuth profiles](docs/remote-providers.md#oauth-proxies) configure GitHub,
  Google, Discord, Hugging Face, Clerk and WorkOS. GitHub and Google can
  cache successful checks with `fastmcp_auth::TokenCache`.

- [Versioned components](docs/versions.md) let a server register multiple
  versions of a tool, prompt, resource or template. Clients can request one
  version or a range. Lists show the newest usable version and the versions
  each caller can access. Background tasks keep the original version.

- [Proxy](docs/proxy.md) serves a backend over a connected client, a stdio
  program or a URL. Enable `proxy` for `create_proxy` and `ProxyProvider`,
  and `http-client` for URLs.

- [Component version helpers](docs/versions.md) compare and select versions
  in Python FastMCP order. `VersionSpec` matches exact versions and ranges
  and combines constraints with `intersect`.

- [Visibility rules](docs/visibility.md) let servers enable or disable
  components by name, URI, key, tag, kind or version while serving requests.

- Tools returning `String` or `&'static str` now list a wrapped output schema
  and send `{"result": value}` with `_meta.fastmcp.wrap_result`. Without an
  output schema, only objects get automatic structured content, matching
  Python FastMCP.
- The experimental `fastmcp-sdk-events` package supports typed events,
  polling, push streams, and signed webhooks. Replicas can share event
  history and source leases with the `redis` feature. See
  [docs/events.md](docs/events.md).
- [Background tasks](docs/tasks.md) on docket-rs. The `fastmcp-sdk-tasks`
  extension runs tools marked with `#[tool(task)]` and handles `tasks/get`,
  `tasks/update`, and `tasks/cancel`.
- Transforms, Python FastMCP's `add_transform`, in `fastmcp::transforms`:
  `FastMCP::add_transform` and `ServerHandle::add_transform` apply a
  `Transform` to every component a server serves, and `Transformed` gives
  one provider transforms of its own.  `providers::Namespace` is a
  transform, and the module has `ToolTransform`, `PromptsAsTools`,
  `ResourcesAsTools`, `RegexSearch`, and `Bm25Search`.  Auth checks judge a
  component as the transforms leave it as well as before, so a component
  the caller may not use answers as an unknown one under every name.
  `ServerHandle::served_tool` maps a name through the transforms to the
  tool it reaches and the name it has below them.  The `Mcp-Param-*` header
  check, completions, and `AuthMiddleware` look components up through the
  transforms, and an unknown-tool error or a masked failure names the tool
  as the client called it.  See [docs/transforms.md](docs/transforms.md).
- Python FastMCP's built-in middleware, in `fastmcp::middleware`:
  `LoggingMiddleware` and `StructuredLoggingMiddleware`, `TimingMiddleware`
  and `DetailedTimingMiddleware`, `ErrorHandlingMiddleware`,
  `RetryMiddleware`, `ResponseLimitingMiddleware`, `ToolTimeoutMiddleware`,
  `ToolInjectionMiddleware`, `UsageMiddleware` with its `UsageRecorder`, and
  `DereferenceRefsMiddleware`, which is opt-in because `schemars` already
  inlines the schemas this crate builds.  With the new `rate-limit`
  feature, which adds `governor`, `RateLimitingMiddleware` and
  `SlidingWindowRateLimitingMiddleware`.  The built-ins write an error's
  text as far as the server's `mask_error_details` lets the client see it.
  A tool timeout is a tool error, and `RetryMiddleware` does not retry it
  by default.  `Tool::timeout` gives one tool a deadline; it cancels an
  async handler, and for a `blocking` tool it makes `ctx.is_cancelled()`
  true while the function keeps running, and no retry starts while it does.
  Unlike Python, `RetryMiddleware` retries a tool call by default only when
  the tool is `idempotent` or `read_only`.  An injected tool runs at the end
  of the chain, so middleware after `ToolInjectionMiddleware` handles it.  See
  [docs/builtin-middleware.md](docs/builtin-middleware.md).
- `FastMCP::title`, `description`, `website_url`, and `icons`, sent in
  `serverInfo`.  `icons` on tools, resources, templates, and prompts, as a
  builder method and as `icons = [..]` in each attribute; `Tool::annotations`,
  which sets the annotations' `title` too; `Tool::output_schema` and
  `#[tool(output_schema = ..)]`, which replace the schema from the return
  type and must describe an object by Python's `is_object_schema` rule;
  `annotations` and `size` on resources; and `meta` on prompts.  A tool's
  or prompt's tags stay in `_meta.fastmcp.tags` whatever `meta` sets.
  Local tools, prompts, resources and templates list `[]` there when
  neither the component nor its metadata supplies tags.
- Cache hints per resource with `Resource::cache(ttl, scope)`, and per read
  with `ResourceResult::ttl` and `ResourceResult::cache_scope`.  Each field
  comes from the read, else the resource, else `FastMCP::cache`, where
  before the server's hint replaced every read's.
- A typed `apps::AppConfig` for `_meta.ui`, set with `Tool::app` and
  `Resource::app`: `csp`, `permissions`, `domain`, and `prefers_border`.
  `Tool::visibility` declares who calls a tool, and `apps::model_visible`
  reads it.  A tool's page must be a `ui://` URI: `#[tool(ui = ..)]` with
  another scheme does not compile, and `Tool::ui` with one fails
  registration with `Error::InvalidTool`.  `FastMCP::unserved_app_links`
  lists tools whose page nothing serves.
- `Resource::file` and `Resource::directory`, the Python library's
  `FileResource` and `DirectoryResource`, with a `DirectoryListing` that
  lists recursively and filters by a glob pattern, `**` included, and never
  follows a link to a directory; and
  `tools::feedback_tool`, its `create_feedback_tool`, with
  `FeedbackReport::new` for testing a handler.
- The `#[tool]` arguments `auth = ..` and `timeout = ..`, and `auth = ..`
  on `#[resource]` and `#[prompt]`, which call the builder method of the
  same name.  `complete(name = ..)` on `#[resource]` and `#[prompt]`, and
  `argument_titles(name = "..")` on `#[prompt]`, which call
  `complete` and `argument_title` once for each name; a name that is not
  a template variable or prompt argument is a compile error.

- Composition, Python's `mount`, `add_provider`, and `Namespace`:
  `FastMCP::mount(&child, namespace)` and `ServerHandle::mount` serve a
  live child's components through the parent, with the child's
  middleware running inside the parent's, the child's masking applied
  before its errors leave it, the child's list changes forwarded to the
  parent's listeners, and the child's lifespan held while the parent's
  runs.  A mounted server's skills are served by the parent's skills
  extension.  `mount_with_tool_names` renames a mounted server's tools,
  as Python's `tool_names` does.  A mount that loops fails with
  `Error::MountLoop`, and a parent fails to serve with the error its
  mounted server would refuse to serve with.  The `Provider` trait serves
  components from anywhere, added with `add_provider(provider,
  namespace)`, and found by its `get_tool`, `get_prompt`,
  `get_resource`, and `get_resource_template` lookups; a provider whose
  lookup fails is logged and skipped, and its tools get the
  `Mcp-Param-*` header check, with HTTP 400, that rmcp gives the
  server's own.  Auth checks apply to mounted components as Python
  applies them: the child's own checks and `AuthMiddleware`, then the
  parent's `AuthMiddleware` under the parent's names, on lists, calls,
  reads, gets, completion, and list-change notifications.  The parent's
  completer completes a mounted prompt's or template's arguments.
  `Namespace` names `ns_name` and `scheme://ns/rest`, as Python does, and
  an empty namespace is none.  A change that reaches a server by two
  paths is announced once.
- `FastMCP::on_duplicate(OnDuplicate)`: `Warn` (the default, as in
  Python), `Replace`, `Ignore`, or `Error`, under which the `add_*`
  methods return `Error::DuplicateComponent` and a builder's duplicate
  stops the server from serving.
- `FastMCP::manifest`, the content of Python FastMCP's `fastmcp inspect
  --format fastmcp` for a server: its identity and every tool, prompt,
  resource, and template, with tags, icons, annotations, and `_meta`, as a
  caller with no token sees them through the middleware.  `Manifest` is
  typed, prints with `to_json`, and reads back from Python's output; an
  interop test checks that it equals Python 4.2.8's output for the same
  server.  `mark_mounted` and `ManifestListing` let a provider that lists a
  child's components show them as Python does.
  `resources/list` lists a server's skill files among its providers' resources
  in the order the skills and providers were added, as Python does.
- `FastMCP`, a server with a name, instructions, and a version, shared
  `State<T>` values that handlers take as parameters, error masking with
  `mask_error_details`, list pagination with `list_page_size`, cache hints
  with `cache(ttl, scope)`, and request-state keys with
  `request_state_key`, `request_state_keys` for rotation, and
  `request_state_ttl`.  A server that registers a component needing a
  `State<T>` it was never given fails with `Error::MissingState` before it
  serves a request.  The server declares the `logging` capability, because
  any handler can send log messages, and puts its name and version in the
  `_meta` of every result, under `io.modelcontextprotocol/serverInfo`.
- Custom HTTP routes with `FastMCP::route(Route::new(path, handler))`,
  Python's `custom_route`: served at their exact paths from the root by
  `run_http` and `serve_http`, merged into an application with
  `custom_routes(&config)`, with no bearer token and the endpoint's Host and
  Origin checks, or Python's alone for reading a `Route::public`.  Serving
  fails with `Error::InvalidRoute` for a path the router would read as a
  pattern or one that two routes, an auth route, or the endpoint share.
- A request body limit, `HttpConfig::max_request_body_bytes`, 4 MiB by
  default, which answers 413 at the endpoint and applies to custom routes
  that read the body with an axum extractor.  `HttpConfig::shutdown_timeout`,
  30 seconds by default, ends `serve_http`'s wait for handlers that ignore
  cancellation, cuts the open connections, and drops the handlers.
- Server Cards (SEP-2127) with `FastMCP::server_card(ServerCardConfig::new(
  name, description))`, served at `<endpoint>/server-card` with CORS, an
  `ETag` and `If-None-Match`, `Cache-Control`, and `application/mcp-server-card+json`,
  without a bearer token, built on each request from the values
  `server/discover` reports.  The types `ServerCard`, `Remote`, and the rest
  in `fastmcp::transport::card` follow the extension's `schema.ts`, and
  `ServerCard::validate` checks its `schema.json`; [docs/server-cards.md](docs/server-cards.md)
  documents the JSON shape.
- Argument completion: `Prompt::complete(argument, completer)` and
  `Resource::complete(variable, completer)` complete one prompt argument or
  template variable, and `FastMCP::completion(completer)` answers the
  requests that none of them does, as Python FastMCP's `@mcp.completion`
  does.  A completer gets the request's `Context` and a `CompletionRequest`
  with the reference, the argument, the value typed so far, and the values
  already chosen, and returns a `Vec` of strings or a `Completion` with
  `total` and `has_more`.  A response holds at most 100 values.  The server
  declares the `completions` capability once something completes and
  keeps declaring it, and a reference that names no prompt or template is invalid params,
  without running a completer.  `Prompt::argument_title` sets an argument's
  `title`.  The `completion-complete` conformance scenario passes.
- Client notifications over HTTP run through the middleware's `on_message`
  and `on_notification`, as Python runs them, before rmcp answers 202.
- `FASTMCP_MASK_ERROR_DETAILS` sets the initial `mask_error_details` of a
  new server, read as Python reads a boolean setting; a value that is not a
  boolean makes serving fail with `Error::Settings`.
- Tools from functions with `#[tool]` or from closures with `Tool::new`,
  registered with `tools![..]`.  The input schema comes from the parameter
  types through schemars, with descriptions from doc comments, defaults,
  optional parameters, and enums.  An input schema that does not say
  which other properties it allows, as a struct's does not, gets
  `additionalProperties: false`.  Arguments are checked before the handler
  runs, and a bad argument is reported by name, such as
  `invalid arguments: "a" must be an integer, not a string`, or
  `invalid arguments: "extra" is not in the schema` for an argument the
  schema does not name.  A parameter marked
  `#[schemars(extend("x-mcp-header" = "Region"))]` makes the HTTP transport
  require a matching `Mcp-Param-Region` header on each call, and answer a
  missing or mismatched one with HTTP 400.  The property must be a string,
  integer, or boolean, and the name a unique HTTP token, or the server
  fails to start with `Error::InvalidTool`.
  `#[tool(blocking)]` runs a function on tokio's blocking thread pool.
- Tool results: a `String` is text, a number or a bool is structured
  content, `Json<T>` sends `T` as structured content with an output schema,
  and a value that is not an object is sent as `{"result": value}` with
  `_meta.fastmcp.wrap_result`, as Python sends it, which
  `ToolCallResult::data` unwraps.
  `Image`, `Audio`, and `File` build content blocks, and `ToolResult` builds
  any result by hand.  Tools have titles, the four annotation hints, meta,
  and tags, sent in `_meta.fastmcp.tags` as Python FastMCP sends them.
- Errors: `ToolError::new` for a message the model always sees, any other
  error through `?` as an unexpected error, which `mask_error_details`
  hides behind Python's text naming the component, as in `Error calling
  tool 'search'`, and `ProtocolError` for a JSON-RPC error, which converts with `?`
  into every component's error type and is never masked.  A panic in any
  handler, including a `#[tool(blocking)]` function, becomes a masked
  error instead of stopping the server.
- Resources and resource templates with `#[resource]` or `Resource::new`,
  with `{name}` and `{name*}` variables bound to typed parameters.  The
  attribute checks the template against the parameters at compile time.
  Templates match in time linear in the URI's length and are at most 8 KiB.
  Each template value is screened after percent-decoding for `..` that
  climbs out, absolute paths, NUL bytes, and `/` in a `{name}` value, as
  Python FastMCP screens them, unless `allow_traversal` exempts the
  variable.  Results can be text, bytes, or JSON.  A handler reports a
  missing resource with `ResourceError::not_found`, and a URI that no
  resource matches gets a not-found error with the URI in its data.
- Prompts with `#[prompt]` or `Prompt::new`, with typed arguments and
  string, message list, or `PromptResult` returns.
- Agent Skills with `Skill::new`, `Skill::from_files`, and
  `Skill::from_directory`, with Python FastMCP's name, description, and
  size limits.  The server serves each file byte for byte at
  `skill://<name>/<path>`, answers `skills/list` sorted by URI and
  `skills/get` under the `io.modelcontextprotocol/skills` extension, and
  sends other `skill://` reads to the server's own resources.
- Skills from sources: `FastMCP::skill_source` takes a `SkillSource`, and
  `SkillsDirectoryProvider` serves every skill folder below root
  directories at its path under the root, with `reload()` and
  `reload_on_request()`, Python FastMCP's folder rules, and no file outside
  a skill's folder.  `SkillCatalogProvider` serves what an async loader
  returns on each request.  `skills::vendor` has the providers for Claude,
  Cursor, VS Code, Copilot, Codex, Gemini, Goose, and OpenCode at Python's
  paths, which skip a folder that is not a valid skill.  The skills
  extension declares `directoryRead` and serves `resources/directory/read`,
  and `Client::read_directory` reads it.
  The first skill at a path wins as a whole, and a source that fails is
  logged and its skills are left out, and a read nothing else serves fails
  with its error.  A source that panics is treated as one that fails.  Scans
  never overlap, a burst of requests shares them, and a skill folder is read
  through handles that cannot leave it.  A skill cannot have a top-level
  file named `_manifest`.
- `Context`, injected into handlers: `debug`, `info`, `warning`, `error`,
  and `log` with a `LogLevel`; `report_progress` with an optional message;
  the request ID and
  protocol version; cancellation, which `is_cancelled` and `cancelled`
  also report when an HTTP server shuts down; request-scoped values with
  `insert` and `get`; `http_headers`, which leaves out `authorization`,
  `cookie`, `proxy-authorization`, and the other headers that Python
  FastMCP's `get_http_headers` strips, and `all_http_headers`, which
  returns every header; and `client_capabilities`.
- Elicitation from tools with `ctx.elicit`, over the 2026-07-28
  input-required round trip, and `InputRequired` for other input
  requests.  The form comes from the answer type's schema: its fields can
  be strings, numbers, booleans, or enums of strings, including enums whose
  variants have doc comments, with no `#[schemars(inline)]`.  A type with a
  field a form cannot hold fails the call with an error that names the
  type and the field.
  Earlier answers and the handler's own values from `set_request_state`
  travel in a `requestState` sealed to the server, tool, arguments, and an
  expiry, with a key from `FASTMCP_REQUEST_STATE_KEY` or from code.  Asking
  a client for input it did not declare a capability for fails with the
  JSON-RPC error -32021, which names the missing capability.  The check
  covers the elicitation mode: a URL request needs `elicitation.url`, and
  a form needs `elicitation.form` or an empty `elicitation` object.
- Input requests from resources, resource templates, and prompts, with the
  same methods as a tool.  `PromptError` and `ResourceError` convert from
  the tool error that `ctx.elicit` returns, and have `input_required`.
  A sealed `requestState` opens only for the prompt or resource it was
  sealed for.  A sealed `requestState` is also bound to the caller, by a
  digest of the access token's client id, issuer, and subject, and only the
  answers a handler read go into it.  A bad answer to a prompt or resource
  is an invalid-params error.
- Richer forms: titled enums (`#[schemars(title = "..")]` on each variant),
  multi-select fields (a `Vec` of an enum), and string formats, lengths,
  ranges, and item counts from schemars attributes.  A form with a
  `format` other than `email`, `uri`, `date`, or `date-time`, or with a
  minimum above its maximum, fails when it is built, because a client
  rejects it.  The server checks each accepted answer against the form,
  including the `email`, `uri`, `date`, and `date-time` formats, before the
  handler sees it.
- `ctx.elicit_value`, `ctx.elicit_choice` and `ctx.elicit_choices` with
  `Choice`, and `ctx.elicit_url`, which refuses a URL that is not `http` or
  `https` or that has credentials.  `ctx.input_response::<R>(key)` reads
  the client's answer to any input request, including the sampling and
  roots requests that `InputRequired::new` sends.
- MCP Apps, low level: a tool's `ui` link to a `ui://` resource, the
  `text/html;profile=mcp-app` MIME type as the default for `ui://`
  resources, and the `io.modelcontextprotocol/ui` extension.
- `run()`, which serves stdio or Streamable HTTP as the `FASTMCP_*`
  environment variables choose, `run_stdio`, `serve_io` for any reader and
  writer, `run_http`, `serve_http` with a listener and a shutdown future,
  and `http_service()` for mounting in an axum or other tower application.
  Over stdio, a client that closes the input before it sends a valid
  request ends the connection normally, and `run` returns `Ok(())`.  Over
  HTTP, `run` stops on Ctrl-C or, on Unix, SIGTERM.  At shutdown the
  handlers of calls in flight see cancellation, each call still gets its
  handler's result, and both `run` and `serve_http` return once every
  call has it.  The server checks `Host` and `Origin`
  against DNS rebinding with Python FastMCP's rules.  On a loopback bind or
  with an allowlist, the checks follow the address each connection arrives
  on, so a loopback connection to a server bound to `0.0.0.0` is checked;
  `LocalAddress` gives a mounted `HttpService` the same view.  A
  non-loopback bind with no setting installs no `Host` check, as in Python
  FastMCP, so a same-host proxy that forwards the public `Host` is served.
  A request whose `Origin` no other rule covers must name its own `Host`,
  by host and port, or get 403.  That follows the spec's MUST to validate
  `Origin` rather than Python FastMCP, which checks nothing there.  Over
  HTTP/2, which has no `Host` header, the URI's authority stands in for
  it.  `FASTMCP_HTTP_HOST_ORIGIN_PROTECTION=off` turns every check off.
- `client::Client`, which connects in memory, to a program over stdio with
  a tokio or std `Command`, or to a URL with the opt-in `http-client`
  feature.  It lists and calls tools, with `data::<T>()` to decode a result
  and `call_tool_raw` for the raw one, `ClientError::Tool` with the failed
  tool's name from `ToolCallError::tool` and every text block of the error
  in `message`, reads resources, gets prompts, and
  lists, gets, and reads skills, checking each file's size and digest.
  `Client::builder()` adds handlers for elicitation, progress, and logs,
  request and connect timeouts, and where a program's standard error goes.
  The client returns `ClientError::UnsupportedProtocol` for a server that
  does not speak 2026-07-28.
- Client handlers and settings: `on_sampling` and `on_sampling_with_tools`
  answer a server's sampling requests; `roots`, `Client::add_roots`, and
  `Client::remove_roots` offer roots, with no list-changed capability,
  because 2026-07-28 removed that notification;
  `on_tool_list_changed`, `on_prompt_list_changed`,
  `on_resource_list_changed`, `on_resource_updated`, `Client::subscribe`,
  and `Client::unsubscribe` receive notifications over `subscriptions/listen`
  streams, and `subscribe` fails with `ClientError::Subscribe` for a server
  that does not declare `resources.subscribe`; `Client::complete` asks for
  argument completions; `Client::peer` returns rmcp's peer for raw access;
  and `ClientExtension` declares an extension and adds its `_meta` to
  requests.  Over HTTP, `bearer_token` and `header` go only to the server's
  origin and `header` refuses `Accept`, `Content-Type`, and `Mcp-` headers
  with `ClientError::Config`; `http_config` takes rmcp's transport
  configuration; and the `client-auth` feature adds `oauth`, which passes
  rmcp's OAuth client through, with the client sending requests only to the
  server's origin.  The handlers run concurrently.  `on_url_elicitation`
  answers URL elicitation requests, and the client declares
  `elicitation.form` and `elicitation.url` for the handlers it has.  The
  `timeout` counts each round trip to the server and not the time
  elicitation and sampling handlers take.  A list-changed stream that the
  server acknowledges with less than the client asked for fails `connect`,
  and a stream the server ends later is reopened with a bounded backoff.
  Roots must be `file://` URIs, and `Client::add_roots` returns a `Result`.
  One credential only: `bearer_token`, an `Authorization` header, an
  `auth_header` in `http_config`, and `oauth` conflict.
- `Skill::write_dir`, which writes a skill to a new directory that
  `Skill::from_directory` reads back, and whose errors name the path.
- An interop test of the client against a Python FastMCP 4.2.8 server that
  requires a bearer token and asks for sampling, elicitation, and roots,
  run by `just interop`.
- A live registry: a clone of a `FastMCP` is the same server, sharing its
  components and options with every clone and every transport serving one.
  `FastMCP::handle()` returns a `ServerHandle`, whose `add_tool`,
  `add_resource`, and `add_prompt` change a server while it serves, with
  the same header and state checks as serving, and whose `subscribe`
  returns `Changes`, a receiver of `Changed` values.  Once a server serves,
  its builder methods run the same checks and log what they refuse.
  Every list is sorted by key, and its cursor names the last key of the
  page before, so a client paging while the server changes repeats
  nothing.
- Dynamic components and change notifications.  `ServerHandle` gains
  `remove_tool`, `remove_resource`, and `remove_prompt`, which return
  whether a component was removed and announce the change only then, and
  `notify_tools_changed`, `notify_prompts_changed`,
  `notify_resources_changed`, and `notify_resource_updated(uri)`.  The
  server answers `subscriptions/listen` over the change bus, so every add,
  remove, and notify reaches the streams that asked for it with
  `notifications/*/list_changed` and `notifications/resources/updated`, and
  the server advertises `listChanged` for tools, resources, and prompts and
  `subscribe` for resources.  A server now advertises the `tools`,
  `resources`, and `prompts` capabilities even when a list is empty,
  because components can arrive later.  Removing a resource at a skill
  file's URI removes nothing and leaves the skill served.  The conformance
  An embedded `HttpService` ends its listen streams when the application
  calls `HttpService::shutdown()` from its graceful-shutdown future.  The
  conformance server's two trigger tools make the five `server-stateless` listen
  checks pass, and `scripts/conformance.sh` fails when any of them is
  skipped.
- Server extensions (`fastmcp::extension`), the port of Python FastMCP's
  `ServerExtension`: `FastMCP::extension` registers a `ServerExtension`
  that advertises settings under `capabilities.extensions`, serves request
  methods by name with `Method::new`, including `tasks/get`,
  `tasks/update`, and `tasks/cancel`, wraps each `tools/call` with
  `intercept_tool_call` and `ToolCallNext`, and starts and stops with the
  server.  `FastMCP::start` returns a `Running` for an application that
  serves `http_service()` itself; `start` and `Running::stop` are
  cancel-safe, and a server whose extensions never started logs a warning
  on its first request.  Extensions are fixed once the server serves.
  Skills are served through the seam, and `resources/directory/read`
  reaches the extension that serves it.  A panic while answering a request
  gets the client an internal error.
  `Error::InvalidExtension` and `Error::ExtensionStart` report an
  extension that cannot be served or fails to start.
- The rest of Python FastMCP's `Context` that a stateless server can
  serve: `client_id`, `client_extension`, `client_supports_extension`,
  `transport` (a `TransportKind`: stdio, streamable HTTP, or memory),
  public `mask_error_details`, `log_extra` and `log_data` for structured log data,
  `logger(name)` for a named logger, log messages in Python's
  `{"msg", "extra"}` shape, and `FromContext` with
  `Context::extract`.  A handler can call its own server through the
  middleware with `list_tools`, `list_resources`,
  `list_resource_templates`, `list_prompts`, `read_resource`, and
  `get_prompt`; these keep the request's caller, nest at most 32 deep,
  fail once the server's lifespan has stopped, even from a detached context,
  mask unexpected errors as the server masks, and store values in a layer
  over the caller's.
  Printing a `RequestSnapshot` or an `AccessToken` with `Debug` redacts
  every credential header, such as `x-api-key`, and any claim that holds
  the bearer token, and `all_http_headers` marks credential headers
  sensitive.  `ContextSink::log_named` receives a named logger's messages,
  and `RequestSnapshot` gains `transport`.
- `ServerHandle::call_tool`, which runs a tool the way a `tools/call` ends,
  for work that outlives the request, and `Context::detached`, which
  restores a request from a `RequestSnapshot` taken with `ctx.snapshot()`
  and sends its log messages and progress to a `ContextSink`.  `Context`
  also gains `method`, `kind` (a `RequestKind`), `server`, `meta`, `peer`,
  and `access_token` (an `AccessToken` that an HTTP authentication layer
  puts in the request's extensions).
- Middleware (`fastmcp::middleware`, [docs/middleware.md](docs/middleware.md)),
  the port of Python FastMCP's middleware: `FastMCP::middleware` adds a
  `Middleware`, whose hooks run around every request and notification,
  the first added outermost.  The hooks are `on_message`, `on_request`,
  and `on_notification`, which see a `Message`, and `on_discover`,
  `on_call_tool`, `check_resource_access`, `on_read_resource`,
  `on_get_prompt`, `on_complete`, and the four list hooks, which see the
  request's params and the whole list before paging.  Hooks return a
  `RequestError`, which keeps the handler's error as its `cause()`; the
  server masks errors once, after the outermost middleware.  A panic in a
  hook fails only its request.  `ServerHandle::get_tool`, `get_resource`,
  `get_resource_template`, and `get_prompt` look up one definition with no
  middleware.  `intercept_tool_call`, `ToolCallNext::run`, and
  `ServerHandle::call_tool` return a `RequestError`, and a tool that fails
  comes back from them as `Err`, not as `Ok` with a result whose `isError`
  is true; the server turns it into that result after the outermost
  middleware.  `RequestError::into_tool_response(&ctx)` makes the same
  result, masked as the server masks it, for an extension that runs a
  call outside the request.  `ToolError`, `PromptError`, and
  `ResourceError` convert from a `RequestError`, so a handler that calls
  `ServerHandle::call_tool` passes its failure on with `?`.  `server/discover`
  runs through the same dispatch as every request, so it gets a request
  span and the server's identity in `_meta`.
- Bearer token authentication over HTTP, the resource-server side of MCP
  authorization ([docs/auth.md](docs/auth.md)).  `FastMCP::auth` takes an
  `fastmcp::auth::AuthProvider`, and the HTTP transport then answers a
  request without a bearer token with 401 and a `WWW-Authenticate`
  challenge naming the scopes and the protected resource metadata URL, a
  refused token with 401 `invalid_token`, a token without a required
  scope with 403 `insufficient_scope`, and a provider that cannot tell
  with 500, each byte for byte as Python FastMCP answers.  Scopes in the
  challenge are written as quoted strings with `"` and `\` escaped.  The
  provider's routes are served from the root; reads of a route made with
  `AuthRoute::public`, such as the metadata, skip the check that an
  `Origin` names the `Host`, and every other request to a provider route
  gets the endpoint's checks.  `FastMCP::auth_routes(&config)` serves the
  routes, behind the same checks, for an application that mounts
  `http_service_with(&config)`; two routes at one path, or a path axum
  would read as a pattern, are `Error::InvalidAuthRoute`.  Methods other
  than POST and DELETE on the endpoint get 405 before the token check, as
  in Python.  `AccessToken` gains
  `subject` and `original_client_id`.
- Auth checks, Python FastMCP's component authorization
  ([docs/auth-checks.md](docs/auth-checks.md)): `require_scopes`,
  `require_roles`, `restrict_tag`, `AuthCheck::new`, and
  `run_auth_checks` in `fastmcp::auth`.  `Tool::auth`, `Resource::auth`,
  and `Prompt::auth` hide a component from a caller who fails its checks,
  so lists leave it out and a call, read, or get answers as for an unknown
  one, and a read falls through to the next resource or template the
  caller may read.  `AuthMiddleware` applies checks to every component,
  refuses with `InsufficientScopeError`'s message, naming the scopes of
  every later layer up to one with a check that is not about scopes, when
  only scopes are missing, with "not found or not authorized" otherwise,
  and refuses a completion of a denied prompt or template as one for an
  unknown reference.  A list-changed notification for an added, replaced,
  or removed component, and a resource-updated notification, reach only
  listeners who may see the component, and the HTTP transport checks `Mcp-Param-*` headers only
  for a caller who may see the tool.  Inside a request, the
  `ServerHandle` lookups and `call_tool` check the request's caller, and
  `call_tool` checks the tool it runs.  A completion for a prompt or
  template hidden by its own checks is refused as an unknown reference,
  and
  skills discovery leaves out a skill with a file the middleware refuses.
  A tool that `ToolInjectionMiddleware` injects passes its own checks and
  every `AuthMiddleware`, wherever that middleware sits.
  Over stdio, served by `run_stdio`, every check passes; `serve_io`
  checks its peer as a caller with no token.  The `auth` module no
  longer needs the `http-server` feature; its providers still do.
- The `fastmcp-sdk-auth` crate (`fastmcp_auth`), the port of Python
  FastMCP's resource-server providers: `JwtVerifier` on `jsonwebtoken`
  with its own key set cache (one-hour TTL, a refetch on an unknown `kid`
  at most every 30 seconds, one fetch at a time that a client hanging up
  does not cancel and that every waiting token shares), verification
  with `aws-lc-rs` that leaves `jsonwebtoken`'s process provider to the
  application, and a `timeout` on every key set, metadata, and
  introspection fetch whatever the client,
  `IntrospectionTokenVerifier` with an optional cache,
  `RemoteAuthProvider` with RFC 9728 metadata and optional forwarding of
  RFC 8414 authorization server metadata, `MultiAuth` with Python's source
  IDs and qualified client IDs, and `StaticTokenVerifier` and
  `DebugTokenVerifier`.  A verifier without an audience accepts any
  audience, as in Python, and logs a warning when it is built, because the
  MCP spec requires the check.  `fastmcp_auth::ssrf` fetches URLs from
  untrusted input: https only, every resolved address checked again at
  connect time, no redirects or proxies, and caps on the body, the header
  count, and time.  A `ConnectGate` given to `Fetcher::connect_gate` sees
  the checked addresses before each fetch connects and can refuse the
  fetch with `ssrf::Error::Limited`.  The `testing` feature adds `RsaKeyPair` and
  `FakeIdp`, a fake identity provider with key rotation, introspection,
  and faults.  The tests replay about 180 JWT, 46 introspection, 9
  `MultiAuth`, and 33 HTTP cases that Python FastMCP 4.2.8 judged, written
  by `interop/jwt_vectors.py`.  ES512 and Ed448 are not supported.  Where
  Python accepts more, this crate refuses on purpose: introspection
  counts `active` only when it is `true`, the SSRF fetcher refuses
  `fec0::/10`, a list or object client ID is refused, and a failed
  metadata forward answers 500 without the upstream error.
- The `fastmcp-sdk-oauth` crate (`fastmcp_oauth`), an OAuth 2.1
  authorization server that the MCP server serves itself
  ([docs/authorization-server.md](docs/authorization-server.md)), the
  port of Python FastMCP's `OAuthProvider` and the MCP SDK's handlers.
  `AuthorizationServer` serves RFC 8414 metadata, `/authorize`, `/token`
  with the authorization code, refresh token, and SEP-990 identity
  assertion grants, RFC 7591 `/register`, RFC 7009 `/revoke`, and RFC 9728
  protected resource metadata, over an `OAuthProvider` that stores
  clients, codes, and tokens; `InMemoryOAuthProvider` is one for tests.
  The endpoints require PKCE S256 and compare the verifier and client
  secrets in constant time, bind a code to its client and redirect URI,
  and authenticate clients with `client_secret_basic`,
  `client_secret_post`, or `none`.  Options add the RFC 9207 `iss`
  parameter to redirects and the page for an unknown client ID that
  Python FastMCP's OAuth proxy serves.  `cimd(CimdClientManager)` resolves
  client ID metadata documents through the SSRF fetcher and accepts their
  clients' `private_key_jwt` assertions, with single-flight fetches
  capped at 128 at once (32 of them kept for refreshes of cached
  documents), 4 per registrable domain, and 32 per resolved address,
  counted together with `jwks_uri` key set fetches,
  failures cached for 30 seconds, a stale document served for up to an
  hour (`max_staleness`) when its refresh is refused or fails, key sets
  cached by URL alone and fetched only while a request waits for them, a
  `jti` record capped per client and shared through a `Store`, and
  document scopes narrowed to the registration's valid scopes, or else
  the required scopes.  A document stays fresh for at most an hour, one
  registrable domain holds at most a sixteenth of the cache, and a full
  cache evicts from the domain that holds the most, stale documents
  first, then the least recently used.
  Redirect URIs have at most 2048 characters, and a redirect URI pattern
  with more than 8 runs of `*` matches nothing.  `fastmcp_oauth::redirect` holds
  Python's redirect URI checks, and `fastmcp_oauth::keys` derives the
  signing and storage keys as Python's OAuth proxy does.  The tests replay
  151 HTTP requests and the redirect, URL, and key decisions of Python
  FastMCP 4.2.8, written by `interop/oauth_vectors.py`, and the MCP
  conformance suite's `authorization-server-metadata-endpoint` and
  `authorization-code-grant` scenarios pass.  Where Python accepts more,
  this crate refuses on purpose: a cross-origin request to `/token`,
  `/register`, or `/revoke` is refused by the server's Origin check;
  registration refuses redirect URIs the client's `application_type` may
  not use, such as `javascript:`, stores no `jwks` or `jwks_uri`, and
  reads at most 64 KiB; an authorization request for another RFC 8707
  resource gets `invalid_target`, and an access token not issued for this
  server's MCP endpoint is refused; and the
  identity assertion grant is for confidential clients unless
  `identity_assertion_public_clients` allows public ones; and a document
  client ID with a user, a password, a fragment, or a dot segment is not
  resolved.  `iss` is in
  redirects by default, `/revoke` requires a `client_secret` member only
  from a `client_secret_post` client, `InMemoryOAuthProvider` keeps the
  SHA-256 hash of a client's secret in `ClientInfo::client_secret_sha256`
  (serialized as `fastmcp_client_secret_sha256` and left out of the
  registration response), an expired access token in
  `InMemoryOAuthProvider` leaves its refresh token, and a replayed code or
  rotated refresh token revokes the tokens that came from the same code.
- Telemetry: each request a server answers runs in a `tracing` span with
  Python FastMCP's name and attributes, renamed after its component, as
  `tools/call forecast`, and ended as an error with the text the client
  receives; a request sent through another server's middleware records an
  internal span, masked as that server masks errors. Concurrent attempts
  of a request share its server span. A mounted server's
  component runs in a `delegate` span. When it masks an unexpected error,
  its warning names the component. A request records
  `network.transport` `tcp` over HTTP and `pipe` over stdio; and the client
  records a span for each request it sends.  `fastmcp::telemetry::Telemetry` is the
  hook trait a bridge implements, registered with `FastMCP::telemetry` and
  `ClientBuilder::telemetry`; `FastMCP::on_request_span` registers a hook
  that sees only each request's span.  [docs/telemetry.md](docs/telemetry.md)
  lists the attributes and where they differ from Python's.
- `fastmcp-sdk-otel`, whose `Telemetry` exports these spans to
  OpenTelemetry through `tracing-opentelemetry`, continues the trace in a
  request's `_meta` `traceparent` and `tracestate`, links a different
  current span with `fastmcp.link.kind=http_ambient` over HTTP, adds an
  `exception` event to a failure, and sends the client span's trace context
  with each call, read, and get, including each `skills/get` and each page of
  `skills/list`. It reads `FASTMCP_TELEMETRY_MODE`
  (`native`, `propagation_only`, or `off`) with `Telemetry::from_env`, which
  returns `ModeError` for any other value.  Its `UsageRecorder` records
  what `UsageMiddleware` reports on the `mcp.server.operation.duration`
  histogram, with the request's `network.*` attributes, as Python's
  `UsageMiddleware` does. A dropped operation records its duration with
  `error.type=cancelled`. Its layer leaves out fastmcp's and rmcp's log
  events, which write error text a masking server does not send.  An
  interop test compares its spans with Python FastMCP 4.2.8's, mounted
  servers included.
- `fastmcp::protocol`, the rmcp protocol types this API uses,
  `fastmcp::http`, the `http` crate, and `fastmcp::CancellationToken`.
- `Store::put_if_present` and `Collection::put_if_present` replace a live
  entry atomically. A late session update cannot recreate a deleted key.
  Custom stores must implement the new method.
- `fastmcp::store`, the key-value store a server keeps its own state in:
  the `Store` trait, with `get`, `put` with a `Ttl`, `delete`, which
  returns `true` to at most one caller and only for a value that had not
  expired, and `put_if_absent`, which stores a value only when no live one
  is there and returns `true` to at most one caller, in every store
  (Python's stores have no such operation); `MemoryStore`; `AnyStore`,
  which holds any store behind one type; `Collection<T>`, which stores one
  serde type and wraps a type whose schema is not an object as
  `{"items": ...}`, as Python's `PydanticAdapter` does; and `ManualClock`, which expires entries in tests
  without waiting.  A `Ttl::After` of zero is `StoreError::InvalidTtl`.
  The `testing` feature adds `store::testing::check_store`, the checks
  every store in the repository passes.
- `fastmcp-sdk-store-file`, whose `FileStore` keeps entries in the file tree
  and the sanitized file names that Python FastMCP's file store writes, and
  opens every path relative to its root with cap-std, so no symbolic link
  or junction leads it outside;
  `fastmcp-sdk-store-redis`, whose `RedisStore` keeps them under the Redis
  keys and with the expiry that Python's Redis store writes, and needs
  Redis 6.2 for `GETDEL`; and `fastmcp-sdk-store-encrypted`, whose
  `EncryptedStore` encrypts each value in Python's Fernet envelope, with
  `key_from_secret` and `key_from_passphrase` deriving keys as Python's
  OAuth proxy does.  Golden files that Python writes, and interop tests in
  which Python reads what Rust wrote, check each format.
- `fastmcp_oauth::OAuthProxy` ([docs/oauth-proxy.md](docs/oauth-proxy.md)),
  the port of Python FastMCP's `OAuthProxy`: an authorization server for
  MCP clients in front of a provider without dynamic client
  registration, which signs users in with one upstream OAuth app, issues
  its own HS256 JWTs, and swaps them for the upstream tokens on each
  request, refreshing those when they expire.  It keeps its records in
  Python's collections and format, so a Rust proxy and a Python proxy
  can share a store; an interop test finishes on Rust a flow that a
  client registered for on Python, and Python verifies the token.
  `OidcProxyBuilder` configures one from an OIDC discovery document, as
  Python's `OIDCProxy` does, and `ProxyHooks` holds the overrides of
  Python's provider classes.  `Consent::Required` shows a consent page;
  `Consent::Remember` can reuse a browser's decision for the same client,
  redirect URI, and scopes.  SEP-990 identity assertions can issue tokens
  without an upstream sign-in, with replay prevented across replicas.
  Without a consent page, a proxy needs `allowed_client_redirect_uris`
  unless `insecure_allow_any_client_redirect_uri(true)` is set.
  Stricter than Python: unchecked `/authorize` errors never redirect;
  redirect URIs with userinfo are refused; a templated OIDC issuer needs
  an explicit verifier; the patterns apply to document clients whatever
  the document manager allows; a provider error at the callback ends
  the transaction, and both callback paths check the client's redirect
  URI again; codes name the issuing proxy and MCP endpoint; a grant's
  refreshes run one at a time;
  a token whose grant ended while a refresh failed is refused; lifetimes
  from the provider are held between 0 and 10 years; a client's `state`
  has at most 4096 bytes; only one callback per transaction issues a
  code; a refresh stores the provider's tokens before any hook runs, and
  a hook that fails or panics fails its step; and the OIDC document must name the issuer it was fetched
  from, in the discovery, RFC 8414, or templated form, unless
  `skip_issuer_check(true)`.
- The user guide in `docs/`, with every Rust example compiled and run as a
  doctest.  [docs/running.md](docs/running.md) suggests the `tracing`
  filter `info,rmcp=error`, which keeps rmcp's three `info` lines per
  request and its warning for each error reply out of a server's log.
  The repository also has the `fastmcp-server` agent skill with a Rust
  reference, and the `kitchen_sink` and `unit_converter` examples.

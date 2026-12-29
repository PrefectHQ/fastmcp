# Changelog

This file records notable changes to this module. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html). Each release
tag must have a section here; RELEASING.md describes the steps.

## [Unreleased]

The first release, 0.1.0. It serves and speaks MCP protocol version
2026-07-28 only, and needs Go 1.26.11 or later.

### Security

- Printing a `RequestSnapshot` redacts headers containing `subscription-key`,
  `functions-key`, or `dpop` and treats underscores as hyphens. Printing a
  `VerifiedToken` also redacts credentials in nested claims.

- `ProxyProvider.Skills` isolates cached skill lists and files by the
  caller's transport, verified token, and headers eligible for forwarding.

### Fixed

- A polled event subscription closed while its last event waits for the
  reader keeps its cursor before that event, so resuming delivers it.

- A slice in a tool's arguments, or in an event type's, is listed as an
  `array`, not as `["null", "array"]`, and null is refused for it, as in
  Python. A pointer to a slice still takes null.

- Skill discovery and file reads now walk deeply nested folders without
  growing the call stack at each level.

- Aliases of local components and components on nested or transformed
  mounts each list and serve their newest visible version. Local
  completions follow that version too.

- Calls renamed by middleware to tools registered through `Server.MCP()`
  check the target tool's `Mcp-Param-*` headers against the original arguments.

- `client.WithTimeout` excludes local input handlers on custom transports
  and gives the server another full interval after they finish.

- HTTP requests naming an older protocol version now receive JSON-RPC
  error -32022 with the requested version, whether the client sent it in
  the header or in an `initialize` request.

- A mounted template with the same URI pattern and version can answer
  reads and receive updates in place of a disabled template. Completion
  uses the visible local version's function.

- Disabling one alias of a transformed component leaves the other aliases
  available. Prompt and template aliases keep their argument completers.

- Middleware and providers in an in-process call can no longer read or
  overwrite the calling handler's `SetState` values.

- A session continues to count toward `WithMaxCallerSessions` when a
  change extends its lifetime or its initial write takes time.

- An update can no longer recreate an ended or expired session. Custom
  stores must implement the new atomic `store.Store.PutIfPresent` method.
  File stores require a local filesystem with file locking and atomic rename.

- `Logger` and `LoggerNamed` send the message in `data.msg` and attributes
  in `data.extra`, matching Python FastMCP. With no attributes, `extra` is
  null. An attribute named `msg` no longer replaces the message.

- Plain tool errors name the tool, including tools backed by OpenAPI.
  OpenAPI read failures name the resource. A missing resource reports its
  URI in both the message and `data.uri`. Mounted servers that mask handler
  errors use their own component names, as Python FastMCP does.

- When a renamed tool takes another tool's name, listings show the tool
  that answers calls. Set its task mode under the name before the server's
  transforms. Manifest hints follow the listed version through renames.
  Removing the renamed tool restores calls to the tool it shadowed.

- When a custom extension already serves a skills method, `AddSkill`,
  `AddSkillsProvider`, and `Mount` of a server with skills panic without
  leaving the server locked or installing any skills methods.

### Added

- [Runnable examples](examples/README.md) pair FastMCP for Python examples
  with client tests, including tools, search, background tasks and authentication.

- `redis.NewEventLog` shares events, cursors, source positions and leases
  across replicas, including Python FastMCP servers using `RedisEventLog`.

- FastMCP and OpenAPI listings include `_meta.fastmcp.tags` even when a
  component has no tags. Clients receive an empty array in that case.

- Tool returns with a non-object data type now advertise an object output
  schema and send the value under `structuredContent.result`, with the
  FastMCP wrap markers. `client.CallToolAs` unwraps marked results.

- Serve an OpenAPI 3 document as MCP tools, resources, and resource templates
  with the new `openapi` module.

- `middleware.ResponseCachingMiddleware` caches tool calls, resource reads,
  prompts, and component lists in a `store.Store`. Entries are scoped to a
  server instance and caller, with limits on response size, entry count,
  and TTL. Authorization checks and live skill files run on every request.
  `fastmcp.ChangeGeneration` tracks local server changes, including
  middleware registration and resource updates.
- Session state, Python FastMCP's: `UserSession` returns the caller's own
  session, keyed by its token's client ID, issuer, and subject, and
  `SessionProvider` serves `create_session` and `end_session`, whose IDs a
  tool takes as a `SessionID` argument and resolves with `GetSession`. An ID
  another caller created answers as an unknown one, with
  `ErrInvalidSession`. `EnableComponents`, `DisableComponents`, and
  `ResetVisibility` change what one caller sees. `WithSessionStore` keeps
  both in a `store.Store`, in the keys and layout Python FastMCP uses.
  Unlike Python, sessions from `create_session` expire after a day, a
  session holds at most 1 MiB, and a caller has at most 100 live sessions
  and 256 rules, which `WithSessionTTL`, `WithMaxSessionSize`,
  `WithMaxCallerSessions`, and `WithMaxCallerRules` change.
- `Server.Disable`, `Server.Enable`, and `Server.EnableOnly`, Python
  FastMCP's `disable`, `enable`, and `enable(only=True)`, select components
  with a `Match` by name or URI, key, version, tag, and kind. A disabled
  component is served as if it were not registered, on every path that
  auth checks hide a component on. `ComponentKey` builds a key.
- `Versioned` registers several versions of a tool, resource, template, or
  prompt under one name. Lists show the newest version the caller may use
  with `_meta.fastmcp.versions`, and a request reaches it or the version it
  names in `_meta.fastmcp.version`. `VersionSpec` and `CompareVersions`
  order versions as Python FastMCP does, `ComponentVersion` reads a
  version, `Server.RemoveToolVersion` removes one, and
  `Server.AddVersionFilter` with a `VersionFilter` limits the versions
  served.
- A tool call over HTTP whose `Mcp-Param-*` headers do not match a tool
  that auth checks hide from the caller, or that is disabled, gets the
  unknown-tool error, not a header mismatch that showed the tool exists.
  The server's own tools are registered with go-sdk without their header
  bindings, and the routing checks the headers once it knows the caller
  may see the tool, with go-sdk's messages, which a provider's tool now
  gets too. The check compares the headers with the arguments the client
  sent, whatever middleware does with the call, and the `x-mcp-header`
  keyword binds a header only when spelled exactly, as go-sdk reads it.
- `NewProxy` and `NewProxyProvider`, Python FastMCP's `create_proxy` and
  `ProxyProvider`: a server or provider that serves another MCP server's
  tools, resources, templates, and prompts. `ProxyURL` connects once per
  request and forwards the caller's headers, with `Authorization` only
  when the proxy verified no token (`WithBackendHeader`,
  `WithBackendHTTPClient`, `WithoutForwardedHeaders`), and accepts
  messages of up to 1 MiB. `ProxyCommand` shares one stdio process that
  gets only the environment variables Python's MCP SDK passes
  (`WithCommandEnv`, `WithCommandDir`), is killed when it does not start
  in time (`WithCommandStartTimeout`), when the server shuts down while
  it starts, or when it outlives the shutdown's deadline, and restarts
  with a growing delay, during which requests fail at once.
  `ProxyTransport` takes any transport. Progress is matched by token; logs, list changes, and
  requests for input pass through, with the backend's `requestState`
  sealed by the front server for the caller; lookups use the backend's
  lists, of at most 250 pages, for `WithProxyCacheTTL` (5 minutes);
  errors follow Python FastMCP's server; discovery waits at most 5 seconds
  for the backend's instructions; and `WithProxySkills` serves the
  backend's skills, at most 1,000 and 64 MiB, reading again only those
  that changed.
- Transforms, as Python FastMCP's `add_transform`: `Server.AddTransform`,
  `WithTransforms` for one provider or mounted server, and the
  `fastmcp.Transform` interface with `BaseTransform`. The `transform`
  package has `Tools` (Python's `ToolTransform` and `ArgTransform`, with
  `Forward` for `forward()`), `PromptsAsTools`, `ResourcesAsTools`,
  `RegexSearch`, and `BM25Search`. `NewTool` builds a tool a transform
  serves, and `CallTool` calls a tool of the same server from a handler.
  `LookupTool` finds a tool a search transform leaves out of the list, so
  `AuthMiddleware`, usage, and telemetry see it.
- Visibility rules, the server's and the caller's, judge tools,
  resources, templates, and prompts as the server's transforms serve
  them, on every path, a handler's own calls included, so a renamed
  component is enabled or disabled under its new name and key, and is
  completed under the name the transforms list it by. A
  tools/call over HTTP has its `Mcp-Param-*` headers checked once,
  against the tool the client called, and a handler's `CallTool` is not
  checked against the client's headers.
- `ToolProvider` and `Server.MountedTool` follow a tool through the
  server's transforms and those of a provider or mounted server, so a
  renamed tool maps to its provider and that provider's name for it.
  `Server.ToolNameBeforeTransforms` returns a tool's name below the
  server's transforms, and a `tasks.Tool` mode follows its tool through a
  rename, in the tools list and on a call.
- A handler's `CallTool` never makes a task: an optional tool runs at
  once and a required one refuses the call with a tool error, as in
  Python FastMCP. `CalledInProcess(ctx)` reports whether a tools/call is
  one that a handler made.
- `ReadResource` and `GetPrompt` from a handler pass a component's input
  requests on to the client as a `NeedInput` error, in place of an error
  that no client could answer.
- `Server.Manifest`, the JSON that Python FastMCP's `fastmcp inspect
  --format fastmcp` prints for a server: its identity and every tool,
  prompt, resource, and template, with tags, icons, annotations, and
  `_meta`, as a caller with no token sees them. `Name` names a resource or
  template, and `ReadOnlyHint` and `IdempotentHint` set a tool hint that
  `Manifest` shows as false when it is.
- Server `WithTitle`, `WithDescription`, `WithWebsiteURL`, and `WithIcons`;
  `Icons` on tools, resources, templates, and prompts; `ResourceAnnotations`,
  `Size`, and `CacheHint` on resources.
- A typed `AppConfig` for `_meta.ui`, set with `App`: `CSP`, `Permissions`,
  `Domain`, `PrefersBorder`, and `Visibility`. Registering checks that a
  tool's page is a `ui://` URI, `Server.CheckAppLinks` finds links to pages
  nobody serves, and `ModelVisible` reads visibility.
- `ComponentTags` and `HasTag` read a component's tags from `_meta`, whether
  it was registered here or decoded from JSON.
- `Timeout(d)`, a per-tool time limit that cancels the handler's context and
  answers the call at the limit with Python FastMCP's message, and drops
  what a late handler returns, sends, or panics with. The error matches
  `ErrToolTimeout` and not `context.DeadlineExceeded`.
- `AddFileResource` and `AddDirectoryResource`, and `AddFeedbackTool`.
- A cache hint set on a resource's own result is no longer replaced by
  `WithCache`.

- A server, `fastmcp.New`, with a name, version, and instructions.
- Tools from typed Go functions with `fastmcp.AddTool`. The input schema
  comes from the argument struct's `json`, `jsonschema`, `default`, and
  `enum` tags, and arguments are validated before the handler runs. A
  struct result gets an output schema and is sent as `structuredContent`.
  `Text`, `Image`, `Audio`, and `File` build content blocks.
- Fixed resources with `fastmcp.AddResource`, and resource templates with
  `{name}` and `{name*}` variables and a path traversal check with
  `fastmcp.AddResourceTemplate`. Templates match in registration order,
  ignore a URI's query and fragment, accept hyphens in variable names, and
  screen fields that decode from JSON, such as a `[]string`, after
  decoding.
- Prompts with typed arguments with `fastmcp.AddPrompt`.
- Argument errors that name the argument and the problem, such as
  `invalid arguments: "count" must be an integer, not a string`, for tool
  arguments that fail validation and for prompt arguments and template
  values that do not decode.
- Agent Skills: the `skills` package, and `Server.AddSkill`, which serves a
  skill's files as `skill://` resources and answers `skills/list` and
  `skills/get` under the `io.modelcontextprotocol/skills` extension, as
  Python FastMCP does, with `resultType` and cache fields on both results.
- Skills from directories and other sources: `NewSkillsDirectoryProvider`
  serves every skill folder below its roots, at the path of each folder
  (`skill://ops/deploy/SKILL.md`), with `SkillsReloadOnRequest` and
  `Reload` to follow edits and `skills.Scan` doing the reading as Python
  FastMCP's `SkillsDirectoryProvider` does. `ClaudeSkillsProvider` and the
  providers for Cursor, VS Code, Copilot, Codex, Gemini, Goose, and OpenCode
  read each assistant's skills directory. `NewSkillCatalogProvider` serves
  the skills a function returns on each request. `Server.AddSkillsProvider`
  adds one and registers the skills extension.
- `resources/directory/read`, which the skills extension now declares with
  `directoryRead`: it lists the direct children of any directory in the
  skill namespace, with `inode/directory` for subdirectories, and is
  -32602 for a file or an unknown directory. `skills.ReadDirectory`
  computes the listing. The conformance scenario `sep-2640-skills-directory`
  now passes its checks instead of skipping them.
- Errors: `fastmcp.Error` and `fastmcp.Errorf` for messages the client
  always sees, `WithMaskErrorDetails` to hide the rest with Python
  FastMCP's text, such as `Error calling tool 'name'`, and
  `fastmcp.ErrNotFound` for resources. An error that wraps a
  `*jsonrpc.Error` is masked like any other. A panic in a handler becomes a
  masked error, and the server logs it with its stack, so one bad request
  does not end the process.
- Request context: `Logger`, `Progress`, `RequestID`, `Headers`, and
  `ClientCapabilities`. `Headers` returns a copy without `Authorization`,
  `Cookie`, `Proxy-Authorization`, and the other credential and hop-by-hop
  headers that Python FastMCP's `get_http_headers` removes.
- Elicitation by input-required result with `fastmcp.Elicit` and
  `fastmcp.NeedInput`, with round state that `SetState` and `State` carry
  between rounds, sealed with a key from `WithStateKey` or
  `FASTMCP_REQUEST_STATE_KEY`. `WithStateKey` panics on a secret shorter
  than 32 bytes, an empty one included. The server refuses to send an input
  request that needs a client capability the client did not declare, with
  the protocol's missing-capability error (-32021), and refuses
  `NeedInput` with no requests. An elicitation request in URL mode needs the
  client's `elicitation.url`, and one in form mode needs `elicitation.form`
  or an empty `elicitation` object, as the spec requires.
- Richer elicitation forms. `Elicit` forms take `enum` with `enumtitles`
  (titled choices), `enum` on a `[]string` (multi-select, with `minitems`
  and `maxitems`), `format`, `minlength`, `maxlength`, `minimum`, and
  `maximum`; the same tags work on tool arguments. `ElicitValue` asks for
  one scalar, `ElicitChoice` and `ElicitChoices` ask for one or several of a
  list of `Choice` values built at run time, and `ElicitURL` sends the user
  to a URL. `InputResponse[R]` returns the client's answer to any input
  request, such as a sampling or roots request that `NeedInput` sent, in the
  round that has it or a later one.
- MCP Apps, low level: `fastmcp.UI` and `fastmcp.MIMETypeApp`. A resource or
  template at a `ui://` URI is served as `text/html;profile=mcp-app` unless
  `MIMEType` says otherwise.
- `Server.Run` over stdio or Streamable HTTP, chosen by option or by the
  `FASTMCP_TRANSPORT`, `FASTMCP_HOST`, `FASTMCP_PORT`, and
  `FASTMCP_STREAMABLE_HTTP_PATH` environment variables, and
  `Server.Handler` for an existing mux. HTTP is stateless. `WithHandlerOptions`
  passes handler options to `Run`. `Run`
  does not return while a handler still runs. Over stdio, when the client
  closes its end, `Run` first answers every request it read before then,
  which the Go SDK alone does not, for as long as `ShutdownTimeout` allows.
  It then ends the contexts of the handlers still running, as it does when
  its context ends, so a client that exits mid-request no longer holds
  `Run` forever.
- Host and Origin checks on HTTP, with the rules of Python FastMCP and
  fastmcp-sdk, so a web page cannot reach a local server through DNS
  rebinding. On a loopback bind, with a list, or with `auto`, the address
  each connection arrived at decides, so such a server bound to `0.0.0.0`
  still checks the connections that arrive on loopback. A non-loopback bind
  with no setting checks no Host, as Python does, so a same-host proxy or
  sidecar that connects over `127.0.0.1` keeps working, and `Run` logs a
  warning. `AllowedHosts`, `AllowedOrigins`, and `HostOriginProtection` configure
  them, with `*` patterns for hosts and origins. `Run` also reads
  `FASTMCP_HTTP_ALLOWED_HOSTS` and `FASTMCP_HTTP_ALLOWED_ORIGINS` as JSON
  arrays of strings and `FASTMCP_HTTP_HOST_ORIGIN_PROTECTION` as `true`,
  `false`, or `auto`, and returns an error for a value it cannot read. A
  request whose Host is not allowed gets 421, and one whose Origin is not
  allowed gets 403. Python's rules let a loopback origin reach a loopback
  server on any port, so a page served from `http://localhost:6274` needs
  no listing, unlike with the removed `TrustedOrigins`. Where Python skips
  the Origin check, on a connection that is not loopback with no list, this
  server follows the spec's requirement to validate Origin on every
  connection: an Origin must have the same host and port as the Host header,
  in any case and with a missing port read as the scheme's default, or the
  request gets 403. `HostOriginProtection(false)` turns every check
  off. Behind a proxy that terminates TLS, list your own https origin with
  `AllowedOrigins`.
- HTTP routes beside the MCP endpoint with `Server.HandleFunc` and
  `Server.Handle`, as Python FastMCP's `custom_route`. A route needs no
  bearer token and gets the endpoint's Host and Origin checks;
  `PublicRoute` lets pages on other origins read it. Paths match exactly,
  and a pattern-like path, a second route at one path, or a route at the
  endpoint's, the Server Card's, or an auth route's path is an error.
  Mounted servers' routes are served, with the parent's winning.
  `Server.Routes` serves them on your own mux.
- Server Cards (SEP-2127) with `WithServerCard`: `Run` serves the card at
  the endpoint's path plus `/server-card`, with CORS, an ETag, and
  `Cache-Control`, and without a bearer token. `ServerCard.Validate` checks
  the extension's schema constraints.
- `MaxRequestBodyBytes`, a limit on request bodies at the endpoint and on
  routes, 4 MiB by default; a larger body at the endpoint gets 413.
- `FASTMCP_MASK_ERROR_DETAILS`, read by `New` as Python FastMCP reads it.
  A value that is not true or false, or an empty one, makes `New` panic.
- Over HTTP, the notifications a client POSTs reach middleware's
  `OnNotification` after the endpoint's checks and its 202. Methods other
  than POST get 405 with `Allow: POST`, all but DELETE before the bearer
  check, and a header that does not match a mounted or provided tool's
  `Mcp-Param-*` value gets 400 unless middleware answers the call
  otherwise.
- `Run` and `Shutdown` wait for the handlers of routes, as for the MCP
  endpoint's.
- `ShutdownTimeout` defaults to 30 seconds, and `Run` ends open
  `subscriptions/listen` streams when shutdown starts, so a listening
  client no longer holds shutdown for the whole timeout.
- Bearer token authorization on HTTP, the resource server side of MCP
  authorization, as Python FastMCP's: `WithAuth` gives a server an
  `AuthProvider`, the `Auth` handler option sets one for a single handler,
  `AccessToken` returns the verified token in a handler, and `MCPPath` and
  `AuthRoutes` serve the provider's routes beside an endpoint in your own
  mux. `Run` checks a GET, HEAD, or OPTIONS request for the provider's
  metadata with Python's Host and Origin rules alone, so a browser on
  another origin can read the protected resource metadata of a public
  server, and checks the provider's other routes as it checks the endpoint.
  A request without a token gets 401
  with a `WWW-Authenticate` challenge that names the scopes and the
  protected resource metadata, and one without a required scope gets 403,
  with the bodies Python sends. The `auth` package holds `JWTVerifier`
  (static key or JWKS, with Python's rules for algorithm, expiry, issuer,
  audience, and scopes, and a logged warning when no audience is set, as
  the MCP spec requires one), `IntrospectionTokenVerifier` (RFC 7662, with
  an optional cache, and a token active only when `active` is `true`),
  `RemoteAuthProvider` (RFC 9728 metadata, and on
  request the authorization server's RFC 8414 metadata, forwarded and
  cached as Python does),
  `MultiAuth`, `StaticTokenVerifier`, and `DebugTokenVerifier`. Its tests
  replay tokens, introspection responses, and HTTP requests that Python
  FastMCP judged. The `auth/authtest` package runs a fake identity
  provider for tests, with key rotation, token introspection, and faults
  on demand. The `auth/ssrf` package fetches a URL from untrusted
  input, such as a JWKS URI, without reaching a private, loopback, or
  site-local address, and caps the response's headers and body. Its
  `Fetcher.Admit` hook sees each address a fetch dials, so a caller can
  limit the connections to one address.
- The `mcpheader` struct tag, which sets `x-mcp-header` on a tool argument
  so that Streamable HTTP clients send it in an `Mcp-Param-*` header and the
  server validates that header. It refuses a property that is not a string,
  integer, or boolean, a name that is not an HTTP field name, a name
  another property repeats, and a property inside a slice or map.
- `AllHeaders`, which returns every header of the request, credentials
  included.
- `ToolCallError`, which `Client.CallTool` and `CallToolAs` return for a
  result with `isError` set. Its `Message` joins every text block, one per
  line.
- The `client` package: `client.Connect` over memory, a command's stdio, or
  Streamable HTTP; every list, read, and get method; `CallToolAs`; the
  skills methods; and handlers for elicitation, logging, and progress. The
  client declares the skills extension, keeps capabilities an option sets,
  and passes a command's standard error through to its own.
- Client handlers and calls beyond elicitation: `WithSamplingHandler` and
  `WithSamplingToolsHandler`, `WithRoots` with `AddRoots` and `RemoveRoots`,
  `WithToolListChanged`, `WithPromptListChanged`,
  `WithResourceListChanged`, and `WithResourceUpdated` with `Subscribe`
  and `Unsubscribe`, `Complete`, `Instructions`, and `Capabilities`.
  `WithCapabilities` and `WithClientOptions` set what no other option does.
- Client HTTP options: `WithHeader`, `WithBearerToken`, `WithOAuth`, which
  passes an SDK `auth.OAuthHandler` to the transport, and `WithTransport`.
  `HTTPOption` is now a function of an unexported configuration, so a
  custom one is made with `WithTransport`, and `Option` is now made with
  `WithClientOptions`.
- Client extensions, as Python FastMCP's `ClientExtension`: the
  `client.Extension` interface, `BaseExtension` to embed, and
  `WithExtension`, which declare the extension and let it register custom
  methods and middleware on the SDK client, and `WithMiddleware`.
- Client details: `WithHeader` and `WithBearerToken` send only to the
  server's origin, and `Connect` returns `ErrReservedHeader` when
  `WithHeader` names `Accept`, `Content-Type`, `Last-Event-ID`, or an `Mcp-` header;
  the roots capability has no list-changed flag, because 2026-07-28 has no
  such notification; `Subscribe` returns `ErrSubscribeUnsupported` when the
  server does not advertise `resources.subscribe`; and a handler option
  declares its capability only where `WithCapabilities` leaves it unset.
- Client handler options named and shaped as Python FastMCP's callbacks:
  `WithElicitationHandler(ctx, message, params)`,
  `WithSamplingHandler(ctx, messages, params)`,
  `WithSamplingToolsHandler`, `WithLogHandler(ctx, message)`, and
  `WithProgressHandler(ctx, progress, total, message)`. The elicitation
  capability declares form and URL modes.
- Client background tasks (the `io.modelcontextprotocol/tasks`
  extension): `CallTool` follows a task to its result, answering its input
  requests with the elicitation handler, and `CallToolTask` returns a
  `ToolTask` with `ID`, `Status`, `Wait`, `Result`, and `Cancel`, as
  Python FastMCP's `call_tool_task` does. `Wait` returns a task that ended
  before the status asked for, and gives up after 300 seconds.
  `ErrNotATask` and `ErrRawUnsupported`.
- Server background tasks in the `tasks` package (the
  `io.modelcontextprotocol/tasks` extension), as Python FastMCP's
  `fastmcp-tasks` serves them in memory: `tasks.New` with `Tool` and a
  `Mode` of `Forbidden`, `Optional`, or `Required` runs a tool's calls as
  tasks, served with `tasks/get`, `tasks/update`, and `tasks/cancel`.
  What the tool asks with `Elicit` or `NeedInput` becomes the task's input
  requests, and `Progress` its status message. `TTL`, `Concurrency`, and
  `PollInterval` default to Python's 15 minutes, 10, and 5 seconds, and
  `MaxTasks` and `MaxTasksPerCaller`, which Python lacks, refuse a task
  past 1000 on the server or 100 for one caller. A missing or hidden
  tool, and bad arguments, get the call's own error at once. A mounted
  server's tools run as tasks of the parent's extension, by the mounted
  server's modes. A provider that implements `tasks.Forbidder` forbids
  tasks for its tools, which then run at once; `ProxyProvider` forbids
  them for every proxied tool, as Python's proxy does. `Server.Shutdown` cancels
  running tasks and waits for them.
- `Mounted(ctx)` reports whether a request is one a parent server passed
  on to a mounted one, `RequestSink.StateTTL` sets how long the request
  state of a detached handler's input round lasts, and `Server.Logger`
  returns the logger `WithLogger` sets. `ToolProvider(ctx, name)` returns
  the provider that serves a tool, through namespaces, renames, and
  mounted servers, and the provider's own name for the tool.
  `Server.MountedTool` returns the mounted server that serves a tool, and
  `Server.Extension` an extension by identifier. An extension that
  implements `ToolAdvertiser` adds fields to the tools a client lists. A
  provider that wraps another implements `ToolOwner` so that
  `ToolProvider` looks through it, and `CheckToolCallHeaders` checks a
  call's Mcp-Param headers before an extension answers it. A task whose tool panics is logged
  with its stack, as a call in the foreground is.
- Client event subscriptions (the `io.modelcontextprotocol/events`
  extension), opted into with `WithEventsExtension` as in Python FastMCP:
  `SubscribeEvents` returns an `EventSubscription` whose `Events` channel
  delivers each `Event`, with `Done`, `Cursor`, `Truncated`, `Err`, and
  `Close`, or `ErrEventsNotNegotiated`. As Python FastMCP does, the client
  gives a stream 90 seconds to start and three heartbeats of silence,
  reopens a dead or cut-off stream from its cursor up to four times with
  backoff, drops replayed events by ID, and logs error frames. A reader
  1024 events behind ends the subscription with `ErrEventBacklogFull`,
  and a transport error ends it. `ListEvents` returns each `EventType`;
  `SubscribeEvents` polls with `events/poll` a type that offers no push
  delivery, or whose stream the server refuses as Unsupported. Over HTTP,
  event requests carry `Mcp-Name` and the `Mcp-Param-*` headers of the
  type's `x-mcp-header` arguments, encoded as Python FastMCP encodes them,
  and list the event types again after a header mismatch. `Client.Close`
  ends open subscriptions and task polls first, with an error that wraps
  `mcp.ErrConnectionClosed`.
- The `events` package serves the `io.modelcontextprotocol/events`
  extension, as Python FastMCP's `fastmcp-events` does, and its methods
  `events/list`, `events/poll`, `events/stream`, `events/subscribe`, and
  `events/unsubscribe`. `events.Define` and `events.DefineFiltered` add an
  event type with a payload struct and, for the second, arguments that a
  filter checks each event against, with the caller's context so it can
  keep each caller to its own events; `Type.Emit` records an event, and
  `Type.SetReader` reads a type's events from an upstream instead. Events
  live in a `Log`, by default a `MemoryLog` of the newest 1000 per type,
  which processes can share. `Extension.Source` runs a background loop that
  emits events and saves its position, under a lease in the log, and
  `RunSources` runs the sources in a worker instead. A stream reads at most
  500 events at a time, sends a heartbeat at the interval the client asks
  for between 1 and 60 seconds, and ends with -32000 when the server shuts
  down, so clients reopen it from their cursor. A server holds at most 100
  streams per caller and 10,000 in all (`WithStreamLimits`), and errors
  that are not JSON-RPC errors reach clients masked. `WithWebhooks` adds webhook
  delivery: signed Standard Webhooks POSTs to a verified HTTPS callback,
  with retries, SSRF checks, per-client and per-host limits, and state in a
  `store.Store` that replicas share, under Python FastMCP's keys.
  `VerifyWebhook` and `NewWebhookSecret` serve receivers.
- `Stopping`, a channel closed when the server starts to shut down, so a
  handler that holds its request open, such as an event stream, returns
  and `Shutdown` does not wait for it. Under `Handler`, it also closes
  when the `http.Server` begins its `Shutdown`, which ends open streams
  and `subscriptions/listen` requests.
- `CheckRequestHeaders`, which checks a custom method's `Mcp-Name` and
  `Mcp-Param-*` headers against its params as go-sdk checks a
  `tools/call`'s, and refuses a mismatch with -32020 and HTTP status 400.
- `client.WithTimeout`, which bounds each response, each round of a call
  that asks for input on its own, and a call that runs as a background
  task as a whole, elicitation included, and fails with `ErrTimeout`.
- `client.WithListenEnded` reports the end of the `subscriptions/listen`
  stream, `ReopenListChanged` opens the list-changed stream again, and
  `Subscribe` resubscribes a resource whose stream ended.
- Roots must be `file://` URIs: `Connect` with `WithRoots`, and
  `AddRoots`, return `ErrRootNotFile` for any other, so `AddRoots` now
  returns an error.
- `Server.InMemory` returns an `*InMemoryTransport`, whose connections the
  client package reads to see the notifications a handler sends with
  `SendNotification`.
- The `fastmcptest` package: `Connect`, `Transports`, and `Recorder`.
- Server extensions (SEP-2133), as Python FastMCP's `ServerExtension`:
  the `Extension` interface, `BaseExtension`, and `WithExtension`. An
  extension advertises settings under `capabilities.extensions`, serves
  custom methods built with `CustomMethod`, intercepts `tools/call` after
  the middleware and before the tool, and has a lifespan. `Server.Start`
  and `Server.Shutdown` run the lifespans of extensions and providers;
  `Run` calls both. `Shutdown` stops waiting for handlers when its context
  ends. Skills are served by such an extension, and `AddSkill` panics when
  another extension has its identifier.
- Providers: the `Provider` interface, `BaseProvider`, and
  `Server.AddProvider`, which serve components from outside the server's
  own registry, with `Start` and `Stop` for a lifespan. The server's own
  components, including those added through `MCP()`, come before every
  provider's, in lists and in calls alike. The list methods merge them,
  keep the first of each name or URI, sort by it, and page the merged list
  with `WithPageSize`. A provider can be added while the server is
  serving. Before it calls a provider's tool, the server checks the
  arguments against the tool's input schema and the `Mcp-Param-*` headers
  against the arguments, as it does for its own tools.
- Composition, as Python FastMCP's `mount`: `Server.Mount` serves another
  server's tools, resources, templates, prompts, and skills live, through
  the mounted server's middleware, inside the parent's. `WithNamespace`
  and the `Namespace` type prefix names (`weather_forecast`) and URIs
  (`data://weather/cities`) and rewrite resource links in results, and
  `WithToolNames` renames tools; `AddProvider` takes both options. Changes
  to a mounted server reach the clients listening to every server above
  it. Its lifespan runs from the first of its holders to start, its
  parents and its own `Start`, to the last to stop. Its skills reach the
  parent through its `skills/list` middleware, and a skill that would nest
  inside another source's skill is left out.
- `WithOnDuplicate`, as Python FastMCP's `on_duplicate`: a component
  added under a taken name or URI replaces the earlier one and logs a
  warning by default, and `DuplicateReplace`, `DuplicateIgnore`, and
  `DuplicateError` replace it silently, keep the earlier one, or panic.
- A skills directory provider whose `Reload` finds different skills sends
  `notifications/resources/list_changed`. Reloads run one at a time, and
  requests under `SkillsReloadOnRequest` share a reload that is running.
  `skills.Scan` and `skills.FromDir` read each skill folder through an
  `os.Root` at the folder, so a file swapped for a link while it is read is
  refused.
- A `SkillLoader` that panics leaves its provider's skills out, with a
  warning, instead of failing every skills request.
- A skill file named `_manifest` is an error, because the server answers
  that URI with the skill's manifest.
- Middleware, as Python FastMCP's `Middleware`: the `Middleware` interface
  with the hooks `OnMessage`, `OnRequest`, `OnNotification`,
  `OnDiscover`, `OnCallTool`, `OnReadResource`, `OnGetPrompt`,
  `OnListTools`, `OnListResources`, `OnListResourceTemplates`,
  `OnListPrompts`, `OnComplete`, and `CheckResourceAccess`;
  `BaseMiddleware` to embed; `CallNext`; and `WithMiddleware` and
  `Server.AddMiddleware`. The middleware added first runs first, and list
  hooks see the whole list before the server pages it. `OnCallTool`
  returns an `mcp.Result`, so an extension's own result, such as a task's,
  passes through. A tool, resource, or prompt that fails or panics reaches
  middleware as an error that wraps the handler's own, and the server
  turns it into the tool error or JSON-RPC error after the middleware,
  masking it there.
- Errors from middleware, providers, and custom methods reach the client
  as Python FastMCP sends them: an `*Error` on `tools/call` is a tool
  error, `ErrNotFound` on `resources/read` is the protocol's
  resource-not-found error, and a panic is an internal error that the
  server logs with its stack. `WithMaskErrorDetails` now also hides the
  message of such an error unless it wraps an `*Error`, showing
  `Internal server error`; an error that wraps a `*jsonrpc.Error`, such as
  the SDK's -32602 for a prompt's missing argument, keeps its code.
- The `middleware` package, with the middleware Python FastMCP ships:
  `LoggingMiddleware` and `StructuredLoggingMiddleware`,
  `TimingMiddleware` and `DetailedTimingMiddleware`,
  `ErrorHandlingMiddleware`, `RetryMiddleware`, `RateLimitingMiddleware`
  and `SlidingWindowRateLimitingMiddleware`, `ResponseLimitingMiddleware`,
  `ToolInjectionMiddleware`, `ToolTimeoutMiddleware` (a default or
  by-name timeout; the `Timeout` tool option is Python's per-tool
  `timeout`), `DereferenceRefsMiddleware` (which Python adds by default and
  Go does not), and `UsageMiddleware`, which reports to a `UsageRecorder`.
  Each takes an options struct whose zero value is Python's defaults. They
  see errors before `WithMaskErrorDetails` masks them, so when the server
  masks (`MasksErrorDetails`) they write an error's text only when the
  client could see it, unless the options set `ErrorDetails`.
  `ToolInjectionMiddleware` is a `ToolInjector`, with `InjectedTool.Auth` for
  a tool's own checks, and `ToolTimeoutMiddleware` runs the code of the
  `Timeout` option. `IsTransient` retries only timeouts and dropped or
  refused connections, never an `ErrToolTimeout`.
- `CallToolWithTimeout`, which a middleware uses to end a tool call at a
  limit as the `Timeout` option does: the same message and tool error, an
  error that matches `ErrToolTimeout`, and late progress and log records
  dropped.
- `LookupTool`, `LookupPrompt`, `LookupResource`, and
  `LookupResourceTemplate`, which return the component a request resolves
  to, with its tags, from a middleware hook, a handler, or anywhere else
  in a request.
- `New` panics when `WithPageSize` is given a negative size.
- Auth checks, as Python FastMCP's authorization checks: `AuthCheck`,
  `AuthCheckFunc`, and `AuthContext`; `RequireScopes`, `RestrictTag`, and
  `RequireRoles`; `RunAuthChecks`; `AuthorizationError` and
  `InsufficientScopeError`. `Authorize` gives a tool, resource, template,
  or prompt checks, as Python's `auth=`; a caller that fails them sees the
  server as if the component were not registered, in lists, lookups,
  calls, reads, gets, completion, and skills. `NewAuthMiddleware` applies
  checks to every component, as Python's `AuthMiddleware`, and refuses a
  call, read, or get with an error the client sees even when errors are
  masked: one that names the scopes the token lacks, across the chain's
  `AuthMiddleware` layers, or "not found or not authorized". Over stdio
  every check passes. A read skips the server's own hidden resources and
  templates, and refuses a URI that only a hidden one matches, so no
  provider answers it. `NotifyResourceUpdated` skips the subscribers that
  may not read the resource, and the list-changed notifications the server
  sends for an added or removed component reach only the listeners whose
  lists changed. A mounted server's components keep their checks, and the
  parent's `AuthMiddleware` applies to them. Middleware that injects
  tools implements `ToolInjector` and checks them with `CheckToolAccess`,
  so the same checks apply to them.
- Sealed request state is bound to the caller: a retry with another
  token's client ID, issuer, or subject, or with a token where the first
  round had none, is refused as `Invalid or expired requestState`, as the
  Python SDK refuses it.
- Dynamic registration and notifications: `RemoveTool`, `RemovePrompt`,
  `RemoveResource`, and `RemoveResourceTemplate` on the server, which
  report whether the component existed, and `NotifyToolsChanged`,
  `NotifyPromptsChanged`, `NotifyResourcesChanged`, and
  `NotifyResourceUpdated`, as Python FastMCP's `notify_*` methods. The
  server sends list-changed notifications on its own when a component or
  provider is added or removed, through the SDK's `subscriptions/listen`
  streams, and advertises `resources.subscribe`.
- Argument completion, as Python FastMCP's `@mcp.completion`:
  `WithCompletion` for a server-wide `CompletionHandler`, and
  `Complete(arg, fn)` as an option of `AddPrompt` and `AddResourceTemplate`
  for one argument. A response holds at most 100 values, and the server
  advertises the `completions` capability only when something completes.
- `Snapshot`, `Detach`, `RequestSnapshot`, and `RequestSink`, which let
  work that runs after its request has ended, such as a background task,
  read the request's ID, method, `_meta`, headers, client capabilities, and
  access token, and send its log records and progress somewhere of its
  choosing. Printing a snapshot or a `VerifiedToken`, with any `fmt` verb
  or as a `slog` attribute, replaces the credential headers and the bearer
  token with `<redacted>`; JSON encoding keeps them.
- The rest of Python FastMCP's `Context` that a stateless server can
  serve: `RequestMeta`, `ClientID`, `ProtocolVersion`, `Transport`,
  `ClientExtension`, `ClientSupportsExtension`, `LoggerNamed`,
  `ServerFrom`, `Session`, `MasksErrorDetails`, and `SendNotification`, and calls on the
  server's own components through its middleware chain, `ReadResource`,
  `GetPrompt`, `ListTools`, `ListResources`, `ListResourceTemplates`, and
  `ListPrompts`, which fail with `ErrNoRequest` outside a request and `ErrShutdown` once
  `Shutdown` has begun, and with an error past 32 nested calls.
- A warning, logged once, when `Handler` or `InMemory` serves a server
  that has extensions and whose `Start` never ran.
- A panic in a completer or completion handler is logged with its method
  and the prompt or template it was completing.
- The context functions, such as `Headers` and `RequestID`, also work in
  custom methods and in `tools/call` interceptors.
- `WithPushTimeout`, which bounds how long a notification pushed on a
  request's own stream, such as an `events/stream` event, may wait for
  the stream and take to write. The default is 10 seconds, and it never
  extends an HTTP server's `WriteTimeout`.
- Package skeletons for `auth`, `auth/ssrf`, `tasks`, `events`,
  `store/file`, and `store/encrypted`, and the nested modules `oauth`,
  `otel`, `openapi`, and `store/redis`, each released under its own
  `<dir>/vX.Y.Z` tag.
- Server-side storage: the `store` package with the `store.Store`
  interface (`Get`; `Put` with a positive time to live, or
  `store.NoExpiry`; and a `Delete` that reports whether this call removed
  a value that had not expired, so that at most one deleter wins, and only
  for a live entry, in every store; and `PutIfAbsent`, which stores only
  over no live value, so that at most one of several callers at once
  stores, which Python's stores lack), the in-memory `store.NewMemory`, the
  typed `store.Collection`, which stores a value that is not a JSON object
  as `{"items": value}` as Python's `PydanticAdapter` does, and
  `store/storetest`, which checks any implementation, including expiry.
  `store/file` keeps entries in a directory tree, with `Cull` for expired
  files, and its `Delete` reports false for an expired entry whose file is
  still there, where Python's file store reports true;
  `store/redis` keeps them in Redis; and `store/encrypted` encrypts each
  value with Fernet, with key rotation and `KeyFromSecret` and
  `KeyFromPassphrase` for FastMCP's key derivations. The entry documents,
  Redis keys and expiry seconds, file names, collection layout, encryption
  envelope, and key derivations match
  Python FastMCP 4.2.8, checked against golden files Python writes and by
  Python reading what Go wrote.
- An authorization server of your own in the `oauth` module, Python
  FastMCP's `OAuthProvider` with the MCP Python SDK's handlers:
  `oauth.NewProvider` over an `oauth.Backend`, `oauth.NewStoreBackend`
  over any `store.Store`, and `oauth.NewInMemoryProvider`. It serves
  RFC 8414 metadata, `/authorize`, `/token` (authorization code with S256
  PKCE, refresh token rotation, and the SEP-990 JWT bearer grant),
  `/register` (RFC 7591), `/revoke` (RFC 7009), and the protected resource
  metadata, with `iss` on client redirects (RFC 9207) and an
  unregistered-client page. Client authentication covers
  `client_secret_basic`, `client_secret_post`, `none`, and
  `private_key_jwt` for clients that use client ID metadata documents,
  which `oauth.CIMDManager` fetches through `auth/ssrf` and caches.
  `oauth.DeriveSigningKey` and `oauth.DeriveStorageKey` derive Python
  FastMCP's OAuth keys. Codes and refresh tokens are single use across
  replicas through the store's `Delete`. The responses match Python's,
  checked against vectors Python generates, and the conformance suite's
  authorization server scenarios pass. Where Python is unsafe, it departs
  on purpose: it refuses unsafe redirect URIs at registration, checks a
  token's `resource`, keeps hashed client secrets, revokes the tokens of a
  reused code or refresh token, caps document fetches and the assertion
  replay cache, and allows the JWT bearer grant only for confidential
  clients; `docs/design/oauth.md` lists every departure.
- The `oauth` authorization server refuses a `redirect_uri` longer than
  2048 bytes and matches redirect patterns in time proportional to their
  length; fetches of a client document's `jwks_uri` count against the
  document fetch limits; with neither `ValidScopes` set, a document
  client's scopes are narrowed to `RequiredScopes` (none when that is
  empty), as in Python; and up to 64 connections may be open to one
  address.
- A `JWTVerifier` that fetches its JWKS, and a `RemoteAuthProvider` that
  forwards authorization server metadata, stop waiting for the fetch when
  the request's context ends, both for the request that started it and
  for those queued behind it. The fetch finishes on its own, within 30
  seconds for a JWKS and 5 seconds for each metadata URL, and fills the
  cache for the next request.
- `auth.MultiAuth.Routes` builds each verifier's routes for the MCP path
  too, as Python's `set_mcp_path` reaches every verifier, so an
  `oauth.Proxy` used as a verifier verifies its tokens, and a provider
  that binds its audience to the resource URL binds it to the real path.
- Named identity providers in `oauth/providers`, Python FastMCP's
  `fastmcp.server.auth.providers`, with Python's endpoints, scopes, and
  claims. Proxies: `NewGitHub`, `NewGoogle`, `NewDiscord`, `NewAzure` and
  `NewAzureB2C`, `NewWorkOS`, `NewClerk`, and `NewHuggingFace`, each with
  its token verifier, and `Azure.OBOToken` for Entra's on-behalf-of
  exchange, one `jwt-bearer` request with a cache. OpenID Connect proxies:
  `NewAuth0`, `NewAWSCognito`, and `NewOCI`. Resource servers: `NewKeycloak`,
  `NewSupabase`, `NewAuthKit`, `NewAuth0MCP`, `NewDescope`, `NewScalekit`,
  `NewPropelAuth`, and `NewAuthplane`. A multi-tenant Azure app names the
  tenants it accepts, and a verifier whose provider API fails answers 500
  instead of refusing the token. `docs/providers.md` lists where they
  depart from Python.
- OAuth proxies in the `oauth` module, Python FastMCP's `OAuthProxy` and
  `OIDCProxy`: `oauth.NewProxy` puts an authorization server for MCP
  clients in front of a provider without dynamic registration, and
  `oauth.NewOIDCProxy` configures one from an OpenID Connect discovery
  document. The proxy runs the upstream login with its own PKCE, issues
  its own HS256 tokens that name the grant, swaps them for the upstream
  access token on each request, refreshes that token when it expires, and
  rotates refresh tokens with reuse detection. Its records match Python's,
  so a Go proxy and a Python proxy can share a store. By default it shows
  its own consent page, Python's `ConsentMixin`, which names the client
  and the redirect URI its code goes to, protects the form with CSRF
  tokens and the page from framing, and binds the flow to the browser
  that approved, so a link cannot hand a user's code to an attacker;
  `ConsentRemember` remembers decisions in signed cookies. Without the
  page it requires `AllowedClientRedirectURIs` unless
  `InsecureAllowAnyClientRedirectURI` is set. `ProxyOptions.IdentityAssertion`
  accepts SEP-990 identity assertions (ID-JAGs) with the JWT bearer
  grant. The proxy departs from Python in a few more places to close
  security gaps, which `docs/oauth.md` lists. `NewOIDCProxy` refuses a
  multi-tenant issuer, such as Azure's `/common`, unless a verifier that
  names the accepted tenants is supplied. Without redirect patterns, `/authorize` answers errors
  with 400 instead of redirecting; redirect URIs with userinfo are
  refused; `state` is capped at 4096 bytes; and only one callback per
  transaction issues a code. `auth/authtest`'s
  fake identity provider gains an authorization code flow, refresh,
  revocation, and a discovery document.
- OpenTelemetry in the `otel` module, with the span names and attributes
  Python FastMCP records: `fastmcp.WithTelemetry(otel.NewTelemetry())`
  records a SERVER span for each request, renamed for the component it
  reaches, or for the tool a call that `ToolTimeoutMiddleware` timed out
  was on its way to, with `delegate` and INTERNAL spans for mounted servers and
  calls inside a request; `otel.ClientMiddleware` records CLIENT spans and
  sends their trace context in `_meta`; `otel.NewUsageRecorder` records
  the `mcp.server.operation.duration` histogram for `UsageMiddleware`.
  Each span records an error as its server shows it to a client, so a
  server that masks errors keeps their details out of its spans. The root
  package adds the `Telemetry` interface behind `WithTelemetry`, and
  `Server.Name`, `Server.ErrorResponse`, and `HTTPVersion` for it. `FASTMCP_TELEMETRY_MODE`, `otel.WithMode`, and
  `otel.Suppress` select Python's `native`, `propagation_only`, and `off`
  modes. Interop tests check that a Go and a Python server record the same
  spans for the same requests.
- Docs in `docs/`, the `fastmcp-server` agent skill with a Go reference,
  and the `kitchen-sink` and `unit-converter` examples. The examples and
  the quickstart's `main` stop on SIGTERM as well as an interrupt, so `Run`
  shuts down cleanly when a container runtime stops the process.

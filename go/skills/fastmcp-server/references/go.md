# Go: FastMCP for Go

The module is `github.com/PrefectHQ/fastmcp/go`, built on the official MCP
Go SDK (`github.com/modelcontextprotocol/go-sdk`). The server is the root
package, imported as `fastmcp "github.com/PrefectHQ/fastmcp/go"`.
`client`, `skills`, and `fastmcptest` are subpackages at
`github.com/PrefectHQ/fastmcp/go/client` and so on. Results and handler
arguments are SDK types from `github.com/modelcontextprotocol/go-sdk/mcp`,
and a schema you write yourself is a `jsonschema.Schema` from
`github.com/google/jsonschema-go/jsonschema`.

## Version and docs

Check the version with `go list -m github.com/PrefectHQ/fastmcp/go` in the
project. The docs ship inside the module, so they always match the version
the project builds with: `go list -m -f '{{.Dir}}'
github.com/PrefectHQ/fastmcp/go` prints the module's directory, and
`docs/llms.txt` there lists every page. Read only the pages the task needs.
`go doc github.com/PrefectHQ/fastmcp/go` and its subpackages give the API
reference, with an example for each exported name.

## Schemas

`fastmcp.AddTool` builds the input schema from the fields of the handler's
argument struct. The `json` tag names a property, and `omitempty` makes it
optional. The `jsonschema` tag is the description, `enum` lists the allowed
values, `default` gives a default and makes the property optional, and
`mcpheader:"Region"` also sends the property in an `Mcp-Param-Region` HTTP
header that the server checks (string, integer, or boolean properties
only):

```go
type ConvertArgs struct {
	Value float64 `json:"value" jsonschema:"The length to convert"`
	From  string  `json:"from" jsonschema:"The unit of value" enum:"mm,cm,m,km,in,ft,mi"`
	To    string  `json:"to" jsonschema:"The unit to convert to" enum:"mm,cm,m,km,in,ft,mi"`
}
```

The tool name is the second argument and the description is an option:

```go
fastmcp.AddTool(s, "convert_length", convertLength,
	fastmcp.Description("Convert a length from one unit to another."),
	fastmcp.ReadOnly())
```

A struct result gets an output schema and goes to the client as
`structuredContent`; a string result is text plus a wrapped structured result.
Unknown properties
are refused, and arguments are validated before the handler runs.
Registration panics when a type cannot become a schema, so a bad tag fails
at startup, not on the first call.

## Request headers

`fastmcp.Headers(ctx)` returns a copy of the request's HTTP headers without
`Authorization`, `Cookie`, `Proxy-Authorization`, and the other credential,
hop-by-hop, and connection headers, so a handler can forward it. Use
`fastmcp.AllHeaders(ctx)` when the handler must read a credential. A
resource or template at a `ui://` URI is served as
`text/html;profile=mcp-app` unless `fastmcp.MIMEType` says otherwise.

## Request context

From a handler's `ctx`: `fastmcp.RequestMeta(ctx)` is a copy of the
request's `_meta`; `ClientID`, `ProtocolVersion`, `Transport`
(`"stdio"`, `"streamable-http"`, `"memory"`), `ClientCapabilities`,
`ClientExtension(ctx, id)`, and `ClientSupportsExtension(ctx, id)` read what
the client sent; `AccessToken` is the verified bearer token; `ServerFrom`
and `Session` give the server and the SDK session; `SendNotification`
writes on the request's stream; `LoggerNamed(ctx, name)` is `Logger` with a
logger name. `ReadResource(ctx, uri)`, `GetPrompt(ctx, name, args)`, and
`ListTools`, `ListResources`, `ListResourceTemplates`, and `ListPrompts`
call the server's own components through its middleware chain, as a client
would; an unknown name wraps `fastmcp.ErrNotFound`. Outside a request the
readers return zero values, and the calls return `fastmcp.ErrNoRequest`.
Printing a `RequestSnapshot` or `VerifiedToken` redacts credentials, including
nested token claims and headers such as `X-Functions-Key`, `DPoP`, and
`Ocp-Apim-Subscription-Key`. Header matching treats `_` as `-`. Protect stored
JSON snapshots because they retain the original credentials.

## Errors

An error a tool handler returns becomes a result with `isError: true`, and
its message is the result's text. With `fastmcp.WithMaskErrorDetails()`, the
client sees only `Error calling tool '<name>'`, as from Python FastMCP,
unless the error wraps a `*fastmcp.Error`; build those with
`fastmcp.Errorf` for messages written for the caller, and keep backend
details out of them. An error that wraps a `*jsonrpc.Error`, such as one
from another MCP server, is masked like any other. A panic in a handler is
a masked error too, and the server logs its stack. A resource handler
returns an error that wraps `fastmcp.ErrNotFound` for a resource that does
not exist.

## Protocol

The module serves and speaks only MCP 2026-07-28, statelessly: there is no
`initialize` handshake and no session. Ask the user for input with
`fastmcp.Elicit`, which ends the round with an input-required result and
returns the answer when the client calls again; the handler runs from the
top each round, and `fastmcp.SetState` carries values between rounds. The
server refuses to ask a client for input it did not declare a capability
for, with error -32021; check `fastmcp.ClientCapabilities(ctx)` before
asking when the tool can do without the answer. A URL-mode request needs
`elicitation.url`, and a form-mode request needs `elicitation.form` or an
empty `elicitation` object. Forms take `enum` and `enumtitles` (titled
choice), `enum` on a `[]string` (multi-select), `format`, `minlength`,
`maxlength`, `minimum`, `maximum`, `minitems`, and `maxitems` tags.
`fastmcp.ElicitValue[V]` asks for one scalar, `ElicitChoice` and
`ElicitChoices` for one or several `fastmcp.Choice` values built at run
time, and `ElicitURL` sends the user to a URL, which needs
`elicitation.url`. For a sampling or roots request, return
`fastmcp.NeedInput` and read the answer next round with
`fastmcp.InputResponse[*mcp.CreateMessageResult]` or
`InputResponse[*mcp.ListRootsResult]`.
`client.Connect` returns an error that wraps `client.ErrUnsupportedProtocol`
for a server that does not speak 2026-07-28. Read `docs/protocol.md` before
relying on server-to-client requests.

To call a server from Go, `client.Connect` takes an `mcp.Transport` and
options: `WithElicitationHandler`, `WithSamplingHandler`,
`WithLogHandler`, `WithProgressHandler` (Python FastMCP's callback names
and arguments), `WithRoots` (`file://` URIs only), the list-changed
handlers with `WithListenEnded`, `WithTimeout` (per response, per round
of an input request), `WithExtension`, and `WithMiddleware`. Even on
custom transports the timeout excludes local input handlers. Retries
without handlers share the limit when the transport hides raw messages.
`client.HTTP(url, ...)` takes `WithBearerToken`, `WithHeader` (an
`Mcp-`, `Accept`, or `Content-Type` header is an `ErrReservedHeader`),
and `WithOAuth` (an SDK `auth.OAuthHandler`; the package runs no OAuth
flow). `c.CallTool` follows a background task of the tasks extension to
its result, `c.CallToolTask` returns the task, and `c.SubscribeEvents`
subscribes to the events extension's events once `WithEventsExtension`
opts in, by push or by polls as the event type offers, reconnecting from
the cursor as Python FastMCP does; `c.ListEvents` lists the event types.
`c.Session()` is the SDK
session for anything else. Read `docs/client.md`.

## Testing

`fastmcptest.Connect` connects a real client to a server in memory and
closes it when the test ends. Build the server in a `newServer()` function
that both `main` and the tests call:

```go
func TestSearchNotesRejectsEmptyQuery(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())

	_, err := c.CallTool(t.Context(), "search_notes", map[string]any{"query": ""})

	var toolErr *client.ToolCallError
	if !errors.As(err, &toolErr) || toolErr.Message != "query must not be empty" {
		t.Fatalf("got %v", err)
	}
}
```

`fastmcptest.Transports()` runs the same test over memory, stdio, and HTTP.
See `docs/testing.md`.

## Component metadata and apps

Server identity is `WithTitle`, `WithDescription`, `WithWebsiteURL`, and
`WithIcons`. `Icons` works on every component; `ResourceAnnotations`,
`Size`, and `CacheHint` on resources. `App(fastmcp.AppConfig{...})` sets the
typed `_meta.ui` (`CSP`, `Permissions`, `Domain`, `PrefersBorder`,
`Visibility`); a tool's page must be a `ui://` URI, and `s.CheckAppLinks()`
finds pages nobody serves. FastMCP lists `_meta.fastmcp.tags` as `[]` for
untagged components. Read a component's tags with
`fastmcp.ComponentTags(meta)` or `fastmcp.HasTag(meta, tag)`, never by
asserting `[]string`, because tags decoded from JSON are a `[]any`.
`Timeout(d)` limits a tool call: it answers at the limit and cancels the
handler's context, and a handler that ignores `ctx` keeps running unseen. Match the failure
with `errors.Is(err, fastmcp.ErrToolTimeout)`. `AddFileResource`, `AddDirectoryResource`, and `AddFeedbackTool` cover
files, directory listings, and agent feedback. Read `docs/apps.md`,
`docs/resources.md`, and `docs/tools.md`.

## Skills

Build a skill with `skills.FromFS` over an `embed.FS`, or with `skills.New`
or `skills.FromDir`, and serve it with `s.AddSkill` before the server starts
serving. `AddSkill` panics after the first call of `Handler`, `Run`,
`InMemory`, or `MCP`. `Skill.Files` returns an `iter.Seq2` of path and
bytes in path order, not a map. To serve skills from disk, add
`fastmcp.NewSkillsDirectoryProvider(roots)` (or `ClaudeSkillsProvider()` and
its siblings) with `s.AddSkillsProvider`, not `AddProvider`, so the skills
extension lists them; a skill is served at its folder's path, such as
`skill://ops/deploy/`. The server answers `resources/directory/read` for
every skill directory. Reserve `skills/list`, `skills/get`, and
`resources/directory/read` for the skills extension. If another extension
serves one, registering skills panics and leaves the server unchanged.
Read `docs/skills.md`.

## Completion, removal, and notifications

`fastmcp.Complete("arg", fn)` is an option of `AddPrompt` and
`AddResourceTemplate` that completes one argument; `fn` receives the typed
value and the other chosen arguments and returns at most 100 candidates.
`fastmcp.WithCompletion` sets a server-wide handler for the rest. The
server advertises `completions` only when one exists, so `Complete` panics
when it would add the capability after serving starts. `s.RemoveTool`,
`RemovePrompt`, `RemoveResource`, and `RemoveResourceTemplate` remove what
this package added, and the server sends list-changed on its own.
`s.NotifyToolsChanged`, `NotifyPromptsChanged`, `NotifyResourcesChanged`,
and `NotifyResourceUpdated(ctx, uri)` cover changes the server cannot see,
such as a provider's upstream. Read `docs/prompts.md` and
`docs/extending.md`.

## Visibility and versions

`s.Disable(fastmcp.Match{Tags: []string{"admin"}})` hides components as
if they were not registered, on every path; `s.Enable` overrides an
earlier rule and `s.EnableOnly` is Python's `enable(only=True)`. A `Match`
selects by `Names`, `Keys` (`fastmcp.ComponentKey`), `Version`, `Tags`,
and `Components`, and its criteria narrow each other.
`fastmcp.Versioned("2.0")` registers one version of a component; lists
show the newest the caller may use, and a request names another in
`_meta.fastmcp.version`. `s.AddVersionFilter(fastmcp.VersionFilter{LT:
"2.0"})` limits the versions served. Read `docs/visibility.md`.

## Sessions

MCP 2026-07-28 keeps nothing between requests, so state that lasts across
calls goes in session state. `fastmcp.UserSession(ctx)` returns the
caller's own session, keyed by the token's client ID, issuer, and subject;
without a token it returns `fastmcp.ErrSessionAuth`. For several sessions
per user, add `s.AddProvider(fastmcp.SessionProvider())`, which serves
`create_session` and `end_session`, take a `fastmcp.SessionID` field in
the tool's arguments, and resolve it with `fastmcp.GetSession(ctx, id)`,
which returns `fastmcp.ErrInvalidSession` for an ID the caller did not
create. A `*fastmcp.SessionState` has `Set`, `Get`, `Delete`, `Clear`, and
`End`; `fastmcp.SessionValue[T]` decodes a value.
`fastmcp.EnableComponents(ctx, m)`, `DisableComponents`, and
`ResetVisibility` change what the caller alone sees. `fastmcp.WithSessionStore`
picks the store, in Python FastMCP's layout. `WithSessionTTL` (24h),
`WithMaxSessionSize` (1 MiB), `WithMaxCallerSessions` (100), and
`WithMaxCallerRules` (256) limit sessions
and rules; zero turns one off. Read `docs/sessions.md`.

## Composition and duplicates

`parent.Mount(child, fastmcp.WithNamespace("weather"))` serves `child`'s
components live through `parent`, as `weather_forecast` and
`data://weather/cities`; the child's middleware runs inside the parent's,
and its handlers see the client's request. `WithToolNames` renames tools
before the namespace. `AddProvider` takes the same options, and the
server checks a provider tool's arguments and `Mcp-Param-*` headers as it
checks its own. Middleware that renames a call to an SDK tool keeps the
target tool's header checks against the original arguments. Each alias
serves its newest visible version through nested and transformed mounts.
A component added under a taken name replaces the earlier
one and logs a warning; `fastmcp.WithOnDuplicate(fastmcp.DuplicateError)`
panics instead, as Python's `on_duplicate="error"` raises.
`fastmcp.Mounted(ctx)` reports whether a request reached a mounted
server through its parent, `fastmcp.CalledInProcess(ctx)` whether a
tools/call is a handler's `CallTool` rather than the client's, and `fastmcp.ToolProvider(ctx, name)`
returns the provider that serves a tool and its own name for it;
`s.MountedTool` and `s.Extension(id)` reach a mounted server's
extensions, and a `fastmcp.ToolAdvertiser` extension adds fields to
listed tools. A provider that wraps another implements
`fastmcp.ToolOwner` so `ToolProvider` sees through it. Read
`docs/extending.md` and `docs/running.md`.

## Proxy

`fastmcp.NewProxy(name, target)` is Python's `create_proxy`: a server that
serves another MCP server's components. The target is
`fastmcp.ProxyURL(url)`, which connects once per request and forwards the
caller's headers (`Authorization` only when the proxy verified no token),
`fastmcp.ProxyCommand(program, args, opts...)`, one shared stdio process
that gets only a few environment variables (`WithCommandEnv`,
`WithCommandDir`, `WithCommandStartTimeout`), or
`fastmcp.ProxyTransport(t)`. `fastmcp.NewProxyProvider(target)` is
`ProxyProvider`, for `AddProvider` with a namespace, or for
`AddSkillsProvider` with `WithProxySkills()`. The provider caches one
caller's skill list and files. It reads both again when the transport,
verified token, or headers eligible for forwarding change.

Progress, logs, list changes, and requests for input pass through.
The front server seals the backend's `requestState` for the caller, masks
backend errors on calls as Python does, and applies its auth checks. Read
`docs/proxy.md`.

## Events

The `events` package serves the events extension: `x := events.New()`,
then `fastmcp.WithExtension(x)`. `events.Define[T](x, "deploy.finished")`
adds an event type whose payload is the struct `T`, and its `Emit(ctx,
payload)` records an event; `events.DefineFiltered` adds arguments that a
filter, given the caller's context, checks each event against. Clients poll or stream every type unless
`events.WithoutPush` turns streams off. `SetReader` reads a type's events
from an upstream instead of the log, and `x.Source(name, fn)` runs a
background loop that emits events and saves its position. Processes that
share a log through `events.WithLog` serve the same cursors and run each
source once. `events.WithWebhooks` adds webhook delivery, which needs an
auth provider. A custom method that holds its request open selects on
`fastmcp.Stopping(ctx)`, and one that names what it acts on calls
`fastmcp.CheckRequestHeaders`. Read `docs/events.md` and
`docs/extending.md`.

## Background tasks

The `tasks` package runs tool calls as background tasks under the
`io.modelcontextprotocol/tasks` extension, as Python FastMCP's
`fastmcp-tasks` does. Register `fastmcp.WithExtension(tasks.New(
tasks.Tool("report", tasks.Optional)))`; the mode is `tasks.Forbidden`,
`Optional` (a task when the client declares the extension), or `Required`
(error -32021 when it does not). The tool's code does not change:
`fastmcp.Elicit` and `NeedInput` become the task's input requests,
answered with `tasks/update`, and `fastmcp.Progress` becomes its status
message. A tool error completes the task with `isError`; a `*jsonrpc.Error`
fails it. `tasks.TTL`, `Concurrency`, and the tool option `PollInterval`
default to 15 minutes, 10, and 5 seconds; `MaxTasks` (1000) and
`MaxTasksPerCaller` (100) refuse more with error -32000. A missing or
hidden tool, or bad arguments, get the call's error at once. A tool
whose provider implements `tasks.Forbidder`, as `ProxyProvider` does,
runs at once. tools/list shows `execution.taskSupport` for Optional and
Required tools. A mounted
server's `tasks.Tool` modes apply under its own tool names, and the
parent's extension holds those tasks. Call `Server.Start` (or `Run`)
before serving tasks; `Shutdown` cancels them and waits. Tasks live in
memory, so one process serves them. Read `docs/tasks.md`.

## Transforms

`s.AddTransform(t)` changes what the server serves, and
`fastmcp.WithTransforms(t)` on `Mount` or `AddProvider` changes one
child, before its namespace. The `transform` package has Python's
transforms: `transform.Tools(map[string]transform.ToolConfig{...})` for
`ToolTransform` and `ArgTransform` (with `ToolConfig.Fn` and
`transform.Forward` for `forward()`), `transform.PromptsAsTools()`,
`transform.ResourcesAsTools()`, `transform.RegexSearch(opts)`, and
`transform.BM25Search(opts)`. A custom transform implements
`fastmcp.Transform`, embedding `fastmcp.BaseTransform`; `fastmcp.NewTool`
builds a tool it serves itself, and `fastmcp.CallTool(ctx, name, args)`
calls another tool of the same server. Read `docs/transforms.md`.

## Storage

Server-side state, such as OAuth registrations and tokens, goes in a
`store.Store`: `store.NewMemory()` by default, `file.New(dir)` from
`store/file` for one server, or `redis.New(client)` from the separate module
`github.com/PrefectHQ/fastmcp/go/store/redis` for replicas. Wrap any of
them with `encrypted.New(inner, key)` from `store/encrypted` to encrypt
tokens at rest. Values are JSON objects; `store.NewCollection[T]` reads and
writes a Go type, wrapping a slice or other non-object as `{"items": ...}`.
A time to live must be positive; pass `store.NoExpiry` for a value that
stays until deleted. `Delete` reports whether this call removed a value
that had not expired, so use it, not `Get`, to consume a single-use value.
`PutIfAbsent` stores only when no live value is there and reports
whether it did, so use it, not `Get` then `Put`, to claim a key once.
A `store.Store` you write yourself needs it too.
The formats match Python FastMCP's, so either can read the other's store.
Read `docs/storage.md`.

## Running

`s.Run(ctx)` serves stdio, or HTTP when `FASTMCP_TRANSPORT=http`. It does
not return while a handler still runs. Pass it a context from
`signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)`, so a container
runtime's SIGTERM shuts the server down cleanly too. Give every replica the same random
secret of at least 32 bytes with `FASTMCP_REQUEST_STATE_KEY` or
`fastmcp.WithStateKey`; an empty secret given to `WithStateKey` panics.
HTTP checks the `Host` and `Origin` headers as Python FastMCP does, per
connection address, and also requires an `Origin` to match the `Host` when
no origins are listed, as the spec says. A non-loopback bind such as
`0.0.0.0` with no setting checks only that `Origin` rule, so a same-host
proxy keeps working; set `auto` or a list to check `Host` too. Behind a TLS-terminating proxy,
list your own https origin. Add to what
is allowed with `fastmcp.AllowedHosts`, `fastmcp.AllowedOrigins` (both take
`*` patterns), and `fastmcp.HostOriginProtection`, passed through
`fastmcp.WithHandlerOptions`, or with the `FASTMCP_HTTP_ALLOWED_HOSTS` and
`FASTMCP_HTTP_ALLOWED_ORIGINS` JSON arrays and
`FASTMCP_HTTP_HOST_ORIGIN_PROTECTION` (`true`, `false`, `auto`). To call a server by hand, run
`uvx fastmcp list <url>` (Python FastMCP 4.2.8 or later); the MCP Inspector
2.18.0 speaks only 2025 revisions, and the server refuses it. Add HTTP
routes such as a health check with `s.HandleFunc(path, fn)`; they need no
bearer token, match exactly, and `fastmcp.PublicRoute()` lets other origins
read them. `fastmcp.MaxRequestBodyBytes` limits bodies (4 MiB by default),
`FASTMCP_MASK_ERROR_DETAILS=true` masks errors without code changes, and
`fastmcp.WithServerCard` publishes a Server Card at `<endpoint>/server-card`.
`s.Manifest(ctx)` returns the JSON that `fastmcp inspect --format fastmcp`
prints for the same server: identity, tools, prompts, resources, templates,
tags, icons, annotations, and `_meta`, as an anonymous caller sees them. Read
`docs/running.md` and `docs/server-cards.md`.

## Middleware

Write middleware as a type that embeds `fastmcp.BaseMiddleware` and
overrides only the hooks it needs, such as `OnCallTool` or `OnListTools`,
and add it with `fastmcp.WithMiddleware` or `s.AddMiddleware`. The first
added runs first, as in Python. `OnCallTool` returns an `mcp.Result`, not
an `*mcp.CallToolResult`, because an extension may answer with its own
result type; check the type before reading it. List hooks see the whole
list before the server pages it, and the server pages a copy, so a hook
that caches a list can return it each time. A failed or panicking tool,
resource, or prompt reaches middleware as an error, before masking, and
`errors.Is` reaches the handler's own error, so middleware can retry it.
Anywhere in a request, `fastmcp.LookupTool(ctx, name)` and its siblings
return the component a request resolves to, with its tags in
`_meta.fastmcp.tags`.
Return a `fastmcp.Errorf` error from `OnCallTool` to send a tool error.
Before you write middleware, check the `middleware` package, which has
Python's built-ins: logging, structured logging, timing, error handling,
retries, rate limiting, response caching (`NewResponseCachingMiddleware`,
keyed by caller and `fastmcp.ChangeGeneration`), response size limits, tool injection, per-tool
timeouts, usage reports, and `$ref` inlining for clients that do not
follow references (`NewDereferenceRefsMiddleware()`, which Python adds
by default and Go does not). Most are `middleware.New...(Options{})`, and
the zero value is Python's defaults. For one tool's timeout, use the
`Timeout` tool option rather than `ToolTimeoutMiddleware`; both run the same
code, and a middleware of your own can call `fastmcp.CallToolWithTimeout`.
`ToolInjectionMiddleware` is a `fastmcp.ToolInjector`: give an injected tool
`Auth` checks and `AuthMiddleware` applies to it anywhere in the chain.
Middleware sees errors before `WithMaskErrorDetails` masks them, so when
`fastmcp.MasksErrorDetails(ctx)` is true the built-ins write an error's text
only when the client could see it, unless the options set `ErrorDetails`.
Read `docs/middleware.md`.

## Telemetry

OpenTelemetry lives in the separate module
`github.com/PrefectHQ/fastmcp/go/otel`, so add it with `go get` first.
Python instruments every server once OpenTelemetry is installed; in Go,
give the server `fastmcp.WithTelemetry(otel.NewTelemetry())`, and a client
`client.WithMiddleware(otel.ClientMiddleware())`, first in the list. Both
use the global providers unless `otel.WithTracerProvider` says otherwise,
and record Python's span names and attributes. For Python's duration
histogram, give `middleware.NewUsageMiddleware` the recorder that
`otel.NewUsageRecorder()` returns. Read `docs/telemetry.md`.

## Authorization

Protect an HTTP server with `fastmcp.WithAuth(provider)` in `New`, as
Python's `FastMCP(auth=...)`, or per handler with the `fastmcp.Auth`
handler option, and read the verified token in a handler with
`fastmcp.AccessToken(ctx)`. The providers are in the
`auth` package: `auth.NewJWTVerifier` for JWTs with a JWKS or a PEM key,
`auth.NewIntrospectionTokenVerifier` for opaque tokens,
`auth.NewRemoteAuthProvider` to serve the RFC 9728 protected resource
metadata that a client needs to find the authorization server, and
`auth.NewMultiAuth` for several token sources. They follow Python FastMCP's
rules. Set the JWT verifier's `Audience` to the server's resource URL so a
token for another service is refused; the MCP spec requires that check,
and `NewJWTVerifier` logs a warning without it. A custom provider embeds
`fastmcp.BaseAuthProvider` and returns an error wrapping
`fastmcp.ErrInvalidToken` to refuse a token; any other error answers 500.
When the MCP endpoint is not at `/mcp`, pass `fastmcp.MCPPath`, and with
your own mux serve the provider's routes with `fastmcp.AuthRoutes`; `Run`
serves them itself. Test against `auth/authtest`, a fake identity
provider with key rotation, introspection, an authorization code flow,
and faults. Read `docs/auth.md`.

Per-component checks are `fastmcp.Authorize(checks...)`, an option of
`AddTool`, `AddResource`, `AddResourceTemplate`, and `AddPrompt`, as
Python's `auth=`; a caller that fails them gets the same answers as if the
component did not exist. Server-wide checks are
`fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(checks...))`. The checks
are `fastmcp.RequireScopes`, `fastmcp.RestrictTag(tag, scopes...)`, and
`fastmcp.RequireRoles(extract, roles...)`, where `extract` reads the roles
from the token's claims; write your own with `fastmcp.AuthCheckFunc` and
return a `*fastmcp.AuthorizationError` to deny with a message. Middleware
that serves tools of its own implements `fastmcp.ToolInjector` and calls
`fastmcp.CheckToolAccess` in its list and call hooks. Over stdio every
check passes. With checks, use `WithCache(ttl, "private")`, not
`"public"`. Read `docs/auth-checks.md`.

## Authorization server

For a server that registers clients and issues its own tokens, use the
separate module `github.com/PrefectHQ/fastmcp/go/oauth`.
`oauth.NewInMemoryProvider(oauth.Options{BaseURL: ...})` is Python's
`InMemoryOAuthProvider`; pass it to `fastmcp.WithAuth`. `Options` turns on
dynamic registration (`ClientRegistration`), revocation, and client ID
metadata documents (`CIMD`, from `oauth.NewCIMDManager`); `iss` is on
redirects unless `OmitIssuerFromRedirects` is set. Registration refuses
redirect URIs that are not loopback http, https, or a native app's own
scheme. For state that survives restarts or is
shared by replicas, use `oauth.NewProvider(oauth.NewStoreBackend(store,
oauth.StoreBackendOptions{}), opts)` with a file or Redis store. A custom
`oauth.Backend` decides what an authorization request leads to; embed
`oauth.BaseBackend` and return `*oauth.AuthorizeError` to refuse. The
handlers check clients, redirect URIs, PKCE (S256 only), scopes, and
credentials before the backend sees a request. A browser-based client on
another origin needs `fastmcp.AllowedOrigins` for the token and
registration endpoints. For a provider without dynamic registration,
such as GitHub or Google, `oauth.NewProxy(oauth.ProxyOptions{...})` is
Python's `OAuthProxy` and `oauth.NewOIDCProxy` its `OIDCProxy`; both
need a `Store`. The proxy shows its own consent page by default
(`Consent` left at `ConsentRequired`), which a production proxy needs: it
shows the user where a client's code goes and binds the flow to the
browser that approved. `AllowedClientRedirectURIs`, such as
`[]string{"http://localhost:*"}`, narrows the redirect URIs further, and
is required with `ConsentExternal` or `ConsentDisabled`. A multi-tenant
OIDC issuer needs `NewTokenVerifier` naming the accepted tenants'
issuers. `ProxyOptions.IdentityAssertion` accepts SEP-990 ID-JAGs. Read
`docs/oauth.md`.

For a named identity provider, use `oauth/providers`, which fills in
Python's endpoints, scopes, and verifier: `providers.NewGitHub`,
`NewGoogle`, `NewDiscord`, `NewWorkOS`, `NewClerk`, and `NewHuggingFace`
return an `*oauth.Proxy` from `providers.XxxOptions{Proxy:
oauth.ProxyOptions{...}}`, and `NewAzure` an `*providers.Azure` that embeds
one; `NewAuth0`, `NewAWSCognito`, and `NewOCI` take a
context and return an `*oauth.OIDCProxy`; `NewKeycloak`, `NewSupabase`,
`NewAuthKit`, `NewAuth0MCP`, `NewDescope`, `NewScalekit`, `NewPropelAuth`,
and `NewAuthplane` are resource servers for providers that register
clients themselves. A multi-tenant Azure app needs `AllowedTenants`. A
tool calls another API as the user with `azure.OBOToken(ctx, scopes...)`.
Read `docs/providers.md`.

To serve an HTTP API, pass its OpenAPI 3 JSON document and an explicit
`openapi.WithBaseURL` to `openapi.New`. To mount the operations in an
existing server, use `openapi.NewProvider` and `server.AddProvider`.
Each operation becomes a tool by default. `openapi.WithRouteMaps` can
exclude operations or expose them as resources and resource templates.
Read `docs/openapi.md`.

# guide

what fastmcp derives from your types, and what each option of
`fastmcp.Server` does. the [examples](../examples) show most of this
running; the doc comments in `src/` are the reference for every field.

## tools

a tool is a method. it takes, in any order and each optional, the app
(`*App`), the context (`*fastmcp.Context`) and one argument struct, which
reads best declared beside the method with a name of its own. the struct is
the tool's `inputSchema`: a field is required unless it is
optional or has a default, defaults are advertised, and a
`pub const json_schema` on the struct describes fields and bounds them. as
in FastMCP, a number or boolean a model sends as a string (`"3"`) is read as
one before the schema check; `.strict_input_validation = true` takes
arguments only as sent.

the return type is the result. any value that serializes is
`structuredContent` with a derived `outputSchema` (a value that is not an
object is wrapped as `{"result": ...}`, as FastMCP does) and text content
beside it: a string as itself, anything else as JSON.
`schema.CallToolResult` and `schema.Outcome(...)` pass through untouched.

errors are results. `return ctx.fail("no space for {s}", .{key})` gives the
model an `isError` result with that message, and any other error gives one
like `Error calling tool 'save': DiskFull`. out of memory and `ctx.reject`
stay JSON-RPC errors. `.mask_error_details = true` keeps error names from
clients; what `ctx.fail` says still gets through.

a tool's `.timeout_ms` stops it and fails the call. `.task = .optional` or
`.required` lets a client run it in the background (SEP-2663) and collect
the result later; `ctx.progress` reports how far along it is either way.

## memory

a request's own data goes in `ctx.arena`: results, text formatted for an
answer, lists built along the way. it is freed when the request ends, so
nothing in it is freed by hand. what outlives a request, the app's own
state, goes in an allocator the app holds. the examples take `init.gpa` from
`std.process.Init`: the process's general purpose allocator, which checks
for leaks in debug builds and is safe from several threads, as it must be
since requests run concurrently. `Server.run` uses the same one for its own
bookkeeping. what lives as long as the process and is never freed can go in
`init.arena`.

## resources and prompts

`.resources = .{ .readme = .{ .uri = "x://readme" } }` serves a method as a
resource. a URI with `{var}` is a template, and its variables fill the
method's argument struct.

prompt arguments are strings (`?[]const u8` when optional). a prompt returns
a string, which is one user message, or `[]const schema.PromptMessage`.

`.completion` names the method that suggests values for prompt arguments and
template variables.

## the context

`ctx.arena` lives for the request. `ctx.header(name)` reads an HTTP request
header, such as an identity a gateway injects. `ctx.auth()` is the verified
caller, `ctx.cancelled()` says whether the client gave up, and `ctx.print`
formats into the arena.

`ctx.elicit("card", Card, "Your library card?")` asks the user for a `Card`
and returns `.accept`, `.decline` or `.cancel`. with no answer yet the tool
stops, the client gets an `input_required` result whose form is `Card`'s
schema, and the tool runs again from the top once the user answers (the
2026-07-28 multi round-trip). earlier answers ride along in sealed request
state, so a tool asks one thing after another as straight-line code.

## change notifications

`subscriptions/listen` is served unless `.subscriptions = false`.
`ctx.notifyResourceUpdated(uri)` reaches the clients subscribed to `uri`, and
`notifyToolsChanged`, `notifyResourcesChanged` and `notifyPromptsChanged`
reach those watching a list, on this server and on any it is mounted on. the
server has the same four for use outside a request.

## servers made of servers

`.mount = .{ .weather = .{ .server = Weather.Server, .namespace = "w" } }`
serves what the field `weather` offers under `w_…` names and `scheme://w/…`
URIs, through that server's own middleware. `.tool_names` renames single
tools, and `server.mount(&other, .{ .namespace = "w" })` mounts at run time.

a field with `listTools` (or `listResources`, `listTemplates`,
`listPrompts`) is a `fastmcp.Provider` of components made up at run time,
and mounts the same way. a provider that fails is logged and left out. a
`fastmcp.Registry` is a provider that components are added to and removed
from while the server runs; a tool whose schema is only known then reads its
arguments with `ctx.checkArguments`.

tools, resources and prompts of one name may have several `.version`s. lists
show the highest, and a request may ask for another in its
`_meta.fastmcp.version`.

## showing and hiding

give a component `.tags`, then hide or show by tag, name, key, version or
kind with `.visibility` rules, or while serving with `server.disable`,
`enable` and `enableOnly`. the last rule that matches wins, and what is
hidden is neither listed nor found.

`fastmcp.Transform` is the general form: it changes what any provider
shows, as `Namespace`, `Rename` and `VersionFilter` do.
`fastmcp.transforms.ToolChanges` renames and redescribes someone else's
tools and their arguments, gives arguments defaults or hides them, and can
run your own code around the call. give either to a mount (`.transforms`) or
to `server.addTransform`.

## middleware

`.middleware = .{ "timing", "limits" }` names fields of the app, outermost
first, whose hooks run around every message: `onMessage`, `onRequest`,
`onCallTool` and the rest of FastMCP's. a hook can change what it passes on,
change or replace the answer, or refuse. `fastmcp.middleware` has FastMCP's
own: `Timing`, `Logging`, `ErrorHandling`, `Retry`, `RateLimit`,
`SlidingWindow`, `ResponseLimit` and `ResponseCache`.
`.client_of = fastmcp.middleware.perToken` limits each token apart.

`ResponseCache` answers a repeated call, read, prompt or list from the first
answer, for the same caller only, and forgets when a tool is hidden, removed
or announced as changed. leave out tools that do something
(`.except_tools`). `.shared` keeps the answers in a `fastmcp.Store`, for
replicas; `fastmcp.MemoryStore` is one, and `fastmcp.testing.checkStore`
checks your own.

## who may call, and what

`RunOptions.auth` takes a verifier. `fastmcp.auth.Jwt` checks signed tokens
against a key or the key set at a URL, `auth.Introspection` asks the
authorization server, and `auth.StaticTokens` is for development. a signed
token must name this server as its audience unless `.audience` says
otherwise.

tokens are issued for the URL clients reach `/mcp` at, `.auth.resource`.
left out, it is the address the server listens on, which is right on your
own machine. behind a proxy or on a hosting platform the public URL is not
the listen address, so give it there; a server listening on every
interface refuses to start without it rather than guess.

`.auth` on a tool, resource or prompt lists checks on the caller:
`.{ .scopes = &.{"write"} }`, `.{ .roles = ... }` or `.{ .call = myCheck }`.
to anyone who fails one, the component does not exist.
`middleware.Authorize` puts the same checks on a whole server, and tells a
caller which scopes are missing. clients on stdio have no token and pass.

`.routes` adds plain HTTP endpoints beside `/mcp`, health checks and the
like, mounted servers' included. a route is not behind the endpoint's
authorization.

## skills

a `fastmcp.Skill` is a skill's exact bytes plus where it is served.
`Skill.fromFiles("lore", .{ .@"SKILL.md" = @embedFile(...) })` takes bytes
you have, `Skill.define(.{ .name, .description, .instructions })` writes one
in code (a bad name is a compile error), and `.at("team/x")` and
`.unlisted()` place it. `.skill_dirs = &.{"skills"}` reads a folder of them
at startup, and `.load_skills` names an app method that adds each request's
skills (from a database, or the caller's own) to a copy of the fixed ones.

they are served over the skills extension (SEP-2640): `skills/list`,
`skills/get` and `skill://` resources with digests, those of mounted servers
too, each only to callers who may read all of it. directory reads are opt-in
(`.skill_options = .{ .directory_read = true }`). `fastmcp.skills.Catalog`,
the storage behind it, works on a bare `mcp.Server` too.

## events

`.events = .{ .@"ci.build_finished" = .{ .payload = Finished, .read = "readFinished" } }`
serves an event type over the events extension (SEP-3415). the reader turns
a client's cursor into the events after it, so the server keeps no state per
subscriber. a `pub fn forSubscription(event, args) ?T` on the payload gives
the subscription's arguments their schema and decides what each subscriber
receives. `fastmcp.events.Client` and `Subscription` are the client side:
the cursor, the ids already delivered, and the wait between polls.

## extensions

`.extensions = .{ .@"com.example/catalog" = .{ .settings = .{ .version = 2 }, .methods = .{ .@"catalog/search" = "search" } } }`
advertises an extension and serves each method it adds with an app method,
typed like a tool. `.{}` only advertises.

## running

`Server.run(&app, init, .{})` serves streamable HTTP at `/mcp` on
`--port`/`$PORT` (8000 by default), or stdio with `--stdio`. it binds
`0.0.0.0` when `$PORT` is set, as on a hosting platform, and loopback
otherwise; `$ALLOWED_HOSTS` extends the DNS-rebinding allowlist.
`.list_page_size` pages every list.

everything `mcp` does is still there: `Server.Mcp` is the `mcp.Server` type,
and `Server.init` builds one in place for a transport of your own.

## testing

`fastmcp.testing.Harness(Server)` connects the real client to the server in
memory: `callText`, `readText`, `promptText`, `complete` and `toolNames` are
one line each, and `HarnessWith(Server, Input)` answers elicitations with
`testing.accept` and `testing.decline`. `fastmcp.testing.Http(Server)`
serves on a loopback port for what only HTTP carries: bearer tokens, routes
and per-token limits.

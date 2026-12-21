# fastmcp

the ergonomic layer over [mcp](https://tangled.org/zzstoatzz.io/mcp), in the
spirit of python's FastMCP. tools, resources and prompts are plain methods on
your own struct. their JSON schemas come from the parameter and return types,
at compile time.

```zig
const std = @import("std");
const fastmcp = @import("fastmcp");

const Notes = struct {
    gpa: std.mem.Allocator,
    notes: std.ArrayList([]const u8) = .empty,

    pub fn add(_: *Notes, args: struct { a: i64, b: i64 }) i64 {
        return args.a + args.b;
    }

    pub fn remember(app: *Notes, ctx: *fastmcp.Context, args: struct {
        text: []const u8,

        pub const json_schema = .{ .fields = .{ .text = .{ .description = "what to remember, verbatim" } } };
    }) !struct { count: usize } {
        if (args.text.len == 0) return ctx.fail("nothing to remember", .{});
        try app.notes.append(app.gpa, try app.gpa.dupe(u8, args.text));
        return .{ .count = app.notes.items.len };
    }
};

const Server = fastmcp.Server(Notes, .{
    .name = "notes",
    .version = "0.1.0",
    .tools = .{
        .add = .{ .description = "Add two integers.", .annotations = .{ .readOnlyHint = true } },
        .remember = .{ .description = "Keep a note." },
    },
});

pub fn main(init: std.process.Init) !void {
    var notes: Notes = .{ .gpa = init.gpa };
    try Server.run(&notes, init, .{});
}
```

## what you write, what you get

- **a method per tool.** it takes, in any order and each optional, the app
  (`*App`), the context (`*fastmcp.Context`) and one argument struct. the
  struct is the tool's `inputSchema`: fields are required unless optional or
  defaulted, defaults are advertised, `pub const json_schema` describes fields.
  as in FastMCP, a number or boolean a model sends as a string (`"3"`) is
  read as one before the schema check; `.strict_input_validation = true`
  takes arguments only as sent.
- **the return type is the result.** any serializable value is
  `structuredContent` with a derived `outputSchema` (non-objects wrapped as
  `{"result": ...}`, as FastMCP does) and text content beside it: a string
  as itself, anything else as JSON.
  `schema.CallToolResult` and `schema.Outcome(...)` (multi round-trip) pass
  through untouched.
- **errors are results.** `return ctx.fail("no space for {s}", .{key})`
  gives the model an `isError` result with that message; any other error
  gives one like `Error calling tool 'save': DiskFull`. out of memory and `ctx.reject` stay
  JSON-RPC errors.
- **resources and templates.** `.resources = .{ .readme = .{ .uri = "x://readme" } }`;
  a URI with `{var}` is a template whose variables fill the argument struct.
- **change notifications.** `subscriptions/listen` is served by default, as
  FastMCP does: `ctx.notifyResourceUpdated(uri)` reaches clients subscribed
  to `uri`, `ctx.notifyToolsChanged()`, `notifyResourcesChanged` and
  `notifyPromptsChanged` those watching a list, on this server and on any it
  is mounted on (the server has all four for use outside a request).
  `.subscriptions = false` turns it off.
- **prompts.** argument fields are strings (`?[]const u8` for optional);
  return a string (one user message) or `[]const schema.PromptMessage`.
- **skills.** a `fastmcp.Skill` is a skill's exact bytes plus where it is
  served; loaders build it. `Skill.fromFiles("lore", .{ .@"SKILL.md" = @embedFile(...) })`
  for bytes you have, `Skill.define(.{ .name, .description, .instructions })`
  to write one in code (a bad name is a compile error), `.at("team/x")` and
  `.unlisted()` to place it, and `.skill_dirs = &.{"skills"}` for a folder
  of them read at startup. `.load_skills = "loadSkills"` names an app
  method that adds each request's skills (a database, the caller's own) to
  a copy of the fixed ones. served over the Skills extension (SEP-2640):
  `skills/list`, `skills/get`, `skill://` resources with digests,
  those of mounted servers too, each only to callers who may read all of it; directory
  reads are opt-in (`.skill_options = .{ .directory_read = true }`). the
  storage behind it, `fastmcp.skills.Catalog` (validation, manifests,
  folders on disk, per-request copies), works on a bare `mcp.Server` too;
  `mcp` itself only binds a catalog's handlers, like the python SDK.
- **extensions.** `.extensions = .{ .@"com.example/catalog" = .{ .settings = .{ .version = 2 }, .methods = .{ .@"catalog/search" = "search" } } }`
  advertises an extension and serves each method it adds with an app
  method, typed like a tool: params decode into its argument struct, the
  returned struct is the result. `.{}` only advertises.
- **servers made of servers.** `.mount = .{ .weather = .{ .server = Weather.Server, .namespace = "w" } }`
  serves everything the field `weather` has under `w_…` names and
  `scheme://w/…` URIs, through that server's own middleware. `.tool_names`
  renames single tools. `server.mount(&other, .{ .namespace = "w" })` does it
  at run time.
- **components made up at run time.** a field with `listTools` (and
  `listResources`, `listTemplates`, `listPrompts`) is a `fastmcp.Provider`:
  mount it the same way. one that fails is logged and left out.
  `listTools(self, ctx, only)` gives every version of every tool, and may
  leave out those that do not answer to `only`.
- **versions.** tools, resources and prompts of one name with different
  `.version`s: lists show the highest, and a request may ask for another in
  its `_meta.fastmcp.version`.
- **showing and hiding.** `.tags` on a component, then `.visibility` rules or
  `server.disable(io, .{ .tags = &.{"internal"} })`, `enable` and
  `enableOnly` while serving. rules pick by name, key, tag, version or kind,
  and the last that matches wins. what is hidden is neither listed nor
  found. `fastmcp.Transform` is the general form: it changes what any
  provider shows, as `Namespace`, `Rename` and `VersionFilter` do. give it
  `changeTool(self, ctx, tool) !?Tool`; what a tool is listed as is what
  finds it.
- **someone else's tool, changed.** `fastmcp.transforms.ToolChanges` renames
  and describes tools and their arguments, gives arguments defaults or hides
  them, and can run your own code around the call. give it to a mount
  (`.transforms`) or to `server.addTransform`.
- **tools that come and go.** a `fastmcp.Registry` is a provider that
  components are added to and removed from while the server runs:
  `try app.added.add(io, .tool, other.component(.tool, "plus"))`. a tool whose
  schema is only known then reads its arguments with `ctx.checkArguments`.
- **completions, time limits, routes.** `.completion` names the method that
  suggests values for prompt arguments and template variables. a tool's
  `.timeout_ms` stops it and fails the call. `.routes` adds plain HTTP
  endpoints beside `/mcp`, health checks and the like, mounted servers'
  included.
- **small print.** `.list_page_size = 50` pages every list;
  `.mask_error_details = true` keeps error names from clients (what
  `ctx.fail` says still gets through).
- **middleware.** `.middleware = .{ "timing", "limits" }` names fields of
  the app, outermost first, whose hooks run around every message:
  `onMessage`, `onRequest`, `onCallTool` and the rest of FastMCP's. a hook
  can change what it passes on, change or replace the answer, or refuse.
  `fastmcp.middleware` has FastMCP's own: `Timing`, `Logging`,
  `ErrorHandling`, `Retry`, `RateLimit`, `SlidingWindow`, `ResponseLimit`,
  `ResponseCache`.
- **cached answers.** `ResponseCache.init(gpa, .{})` answers a repeated call,
  read, prompt or list from the first answer, for the same caller only, and
  forgets when a tool is hidden, removed or announced as changed. leave out
  tools that do something (`.except_tools`). `.shared` keeps the answers in a
  `fastmcp.Store`, for replicas. `fastmcp.MemoryStore` is one;
  `fastmcp.testing.checkStore` checks your own.
- **asking the user.** `ctx.elicit("when", struct { date: []const u8 }, "When?")`
  returns `.accept`/`.decline`/`.cancel`; with no answer yet the tool stops,
  the client gets an `input_required` result whose form is `T`'s schema, and
  the tool runs again from the top once the user answers (multi round-trip,
  2026-07-28). earlier answers ride along in sealed request state, so a tool
  asks one thing after another as straight-line code. tools only.
- **the context.** `ctx.arena` (lives for the request), `ctx.header(name)`
  (HTTP request headers, e.g. an identity a gateway injects), `ctx.auth()`,
  `ctx.progress(...)`, `ctx.cancelled()`, `ctx.print(...)`.
- **who may call.** `RunOptions.auth` takes a verifier. `fastmcp.auth.Jwt`
  checks signed tokens against a key or the key set at a URL,
  `auth.Introspection` asks the authorization server, `auth.StaticTokens`
  is for development. a signed token must name this server as its audience,
  unless `.audience` says otherwise. `ctx.auth()` is the verified caller.
- **who may use what.** `.auth` on a tool, resource or prompt lists checks on
  the caller: `.{ .scopes = &.{"write"} }`, `.{ .roles = ... }`, or
  `.{ .call = myCheck }`. to anyone who fails one, the component does not
  exist. `middleware.Authorize` puts the same checks on a whole server, and
  tells a caller which scopes are missing. clients on stdio have no token and
  pass.
- **one way to run.** `Server.run(&app, init, .{})` serves streamable HTTP
  at `/mcp` on `--port`/`$PORT` (default 8000), or stdio with `--stdio`.
  binds `0.0.0.0` when `$PORT` is set (a platform runs it), loopback
  otherwise; `$ALLOWED_HOSTS` extends the DNS-rebinding allowlist. that is
  the binary contract Horizon and container platforms expect.
- **tests without sockets.** `fastmcp.testing.Harness(Server)` connects the
  real client to the server in memory.

everything the slim layer can do is still there: `Server.Mcp` is the
`mcp.Server` type, `Server.init` builds one in place for your own transport (`deinit` after).

## install

each release attaches a tarball of this package to a GitHub release tagged
`zig/vX.Y.Z` (none yet):

```sh
zig fetch --save=fastmcp https://github.com/PrefectHQ/fastmcp/releases/download/zig/vX.Y.Z/fastmcp-zig-X.Y.Z.tar.gz
```

then, in `build.zig`, `b.dependency("fastmcp", .{}).module("fastmcp")`.

## development

```sh
zig build test --summary all
zig build example -- --stdio
```

zig `0.17.1`. `mcp` is pinned by URL and hash in `build.zig.zon`; to work on
both at once, build with `zig build --fork=../mcp`.

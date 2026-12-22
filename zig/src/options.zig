//! What `fastmcp.Server` is declared with. A name that is not an option is
//! a compile error.

const std = @import("std");
const mcp = @import("mcp");
const transforms = @import("transforms.zig");
const schema = mcp.schema;
const json = std.json;
const eql = std.mem.eql;
const Check = @import("access.zig").Check;
const Skill = @import("skill.zig").Skill;
const Transform = @import("provider.zig").Transform;

/// The options that mean the same whatever the app. The others name its
/// methods and fields: `Keyed`.
pub const Settings = struct {
    name: []const u8,
    version: []const u8,
    title: ?[]const u8 = null,
    description: ?[]const u8 = null,
    website_url: ?[]const u8 = null,
    icons: ?[]const schema.Icon = null,
    /// Told to the client in `server/discover`.
    instructions: ?[]const u8 = null,
    /// The caching hints on discover and the lists. A list may depend on who
    /// asks, so a shared cache is opt-in.
    cache_ttl_ms: u64 = 0,
    cache_scope: schema.CacheScope = .private,
    /// Serve `subscriptions/listen` and advertise `listChanged` and
    /// `resources.subscribe`. What `Server.enable`, `Server.disable` and a
    /// `Registry` change is announced by itself. The rest is announced with
    /// `Context.notifyResourceUpdated`, `notifyToolsChanged`,
    /// `notifyResourcesChanged` and `notifyPromptsChanged`, or the server's
    /// methods of the same names from outside a request.
    subscriptions: bool = true,
    /// When `false`, a tool argument a model sent as a string is read as the
    /// number or boolean the schema asks for, in the spellings pydantic takes
    /// (`" 3 "`, `"3.0"` and `"1_000"` for an integer, `"2.5"` for a number,
    /// `"true"`, `"yes"` and `"1"` for a boolean), before the arguments are
    /// checked against the input schema. Unlike pydantic, a boolean is never
    /// read as a number, nor a number as a boolean. When `true`, the arguments
    /// must match the schema as sent.
    strict_input_validation: bool = false,
    /// Tell clients that a tool, resource or prompt failed but not why, unless
    /// it said so itself with `ctx.fail`.
    mask_error_details: bool = false,
    /// Run the app's methods one at a time, so that state only they touch needs
    /// no lock. What they return is copied before the next one runs. It covers
    /// everything named in the server's options as a method, routes included,
    /// but not middleware, checks (`.auth`), providers, or tasks of your own.
    /// A slow method holds up all others, so this is refused with a tool that
    /// has `.task`. A server mounted on this one goes by its own setting.
    serial: bool = false,
    /// How many components one page of a list has; null for all of them.
    list_page_size: ?usize = null,
    /// Which components are shown. The last rule that matches one wins.
    /// `Server.enable` and `Server.disable` add more at run time.
    visibility: []const transforms.Visibility.Rule = &.{},
    /// For tools with `ToolOptions.task`. With any such tool the server runs a
    /// task manager (an in-memory store) from `init` to `deinit` and serves
    /// the tasks extension.
    task_options: mcp.tasks.Options = .{},
    /// `nextPollMs` of `.events`.
    event_poll_ms: u64 = 30_000,
    /// The app method that suggests values for prompt arguments and template
    /// variables. It takes (like a tool) the app, the context and a
    /// `CompletionRequest`, and returns `[]const []const u8`, a `Completion`,
    /// or an optional of either. It is only asked about what the client can
    /// see. Without it the server does not offer completions; one mounted
    /// elsewhere is not asked.
    completion: ?[]const u8 = null,
    /// Folders (relative to the working directory) whose every subdirectory
    /// holding a `SKILL.md` is a skill at its relative path, read once by
    /// `init`.
    skill_dirs: []const []const u8 = &.{},
    skill_options: SkillOptions = .{},
    /// The app method `fn (*App, *fastmcp.Context, *fastmcp.skills.Catalog)
    /// !void` that adds the skills of one request (from a database, or for its
    /// caller) to a copy of the fixed ones. It runs once per request that
    /// touches skills or resources, allocating from `ctx.arena`; a skill it
    /// adds is checked like any other (`Catalog.add`), and its errors are
    /// JSON-RPC errors.
    load_skills: ?[]const u8 = null,

    pub fn of(comptime given: anytype) Settings {
        return coerceBut(Keyed, Settings, given, "fastmcp.Server");
    }
};

/// How `.skills` and `.skill_dirs` are served.
pub const SkillOptions = struct {
    /// Answer `resources/directory/read` and advertise `directoryRead`
    /// (optional in SEP-2640, and opt-in, as in python FastMCP).
    directory_read: bool = false,
};

/// The options whose own type depends on the app; documented on
/// `fastmcp.Server`.
pub const Keyed = enum { tools, resources, prompts, skills, extensions, routes, events, middleware, mount };

/// `given`'s option of that name, or `.{}`.
pub fn keyed(comptime given: anytype, comptime option: Keyed) if (@hasField(@TypeOf(given), @tagName(option))) @FieldType(@TypeOf(given), @tagName(option)) else @TypeOf(.{}) {
    if (!@hasField(@TypeOf(given), @tagName(option))) return .{};
    const value = @field(given, @tagName(option));
    if (option != .skills and option != .middleware) {
        const info = @typeInfo(@TypeOf(value));
        if (info != .@"struct" or (info.@"struct".is_tuple and info.@"struct".field_names.len > 0))
            @compileError("." ++ @tagName(option) ++ " is keyed by name, .{ .<name> = .{ ... } }");
    }
    return value;
}

/// An anonymous literal as a `T`, its nested ones included.
pub fn coerce(comptime T: type, comptime value: anytype) T {
    return coerceBut(enum {}, T, value, @typeName(T));
}

/// `coerce`, leaving out the fields of `value` that `Rest` names.
fn coerceBut(comptime Rest: type, comptime T: type, comptime value: anytype, comptime what: []const u8) T {
    const V = @TypeOf(value);
    if (V == T) return value;
    switch (@typeInfo(T)) {
        .optional => |o| return coerce(o.child, value),
        .@"struct" => |s| if (@typeInfo(V) == .@"struct") {
            var out: T = undefined;
            inline for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| {
                @field(out, name) = if (@hasField(V, name))
                    coerce(F, @field(value, name))
                else
                    attrs.defaultValue(F) orelse @compileError(what ++ " needs ." ++ name);
            }
            inline for (@typeInfo(V).@"struct".field_names) |name| {
                if (!@hasField(T, name) and !@hasField(Rest, name)) @compileError(what ++ " has no option ." ++ name);
            }
            return out;
        },
        .pointer => |p| if (p.size == .slice and isListLiteral(V)) {
            const items = value.*;
            var out: [items.len]p.child = undefined;
            inline for (&out, 0..) |*item, i| item.* = coerce(p.child, items[i]);
            const final = out;
            return &final;
        },
        else => {},
    }
    return value;
}

/// `&.{ a, b }`: a pointer to a tuple.
fn isListLiteral(comptime V: type) bool {
    const info = @typeInfo(V);
    if (info != .pointer or info.pointer.size != .one) return false;
    const child = @typeInfo(info.pointer.child);
    return child == .@"struct" and child.@"struct".is_tuple;
}

pub const ToolOptions = struct {
    /// Defaults to the method name. Methods may share a name when each has
    /// its own `.version`.
    name: ?[]const u8 = null,
    /// Clients are shown the highest version of a tool, and may ask for
    /// another in the request's `_meta.fastmcp.version`. PEP 440 versions and
    /// dates are ordered as such, anything else alphabetically.
    version: ?[]const u8 = null,
    /// Sent as `_meta.fastmcp.tags`, and to pick components by
    /// (`.visibility`).
    tags: []const []const u8 = &.{},
    /// Who may see and call it: whoever passes all of these. To anyone else
    /// there is no such tool.
    auth: []const Check = &.{},
    /// Extra `_meta`, a JSON object.
    meta: ?schema.Json = null,
    icons: ?[]const schema.Icon = null,
    /// Defaults to the name in title case (`search_notes` → `Search Notes`).
    title: ?[]const u8 = null,
    description: ?[]const u8 = null,
    annotations: ?schema.ToolAnnotations = null,
    /// Whether the tool runs as a background task (the tasks extension,
    /// SEP-2663), as python FastMCP's `task=`: `.optional` makes it a task
    /// when the client declared the extension and an ordinary call when it
    /// did not; `.required` refuses such a client (`-32021`).
    task: TaskMode = .forbidden,
    /// How long a call may take. Past it the tool is cancelled (what it
    /// waits for gives `error.Canceled`, and `ctx.cancelled()` is true) and
    /// the call fails. The client is answered once the tool has stopped, so
    /// one that computes without waiting should look at `ctx.cancelled()`.
    /// Does not apply to background tasks, which have a TTL.
    timeout_ms: ?u64 = null,
};

/// `ToolOptions.task`.
pub const TaskMode = enum { forbidden, optional, required };

pub const ResourceOptions = struct {
    /// A URI, or an RFC 6570 template whose variables are the fields of the
    /// method's argument struct.
    uri: []const u8,
    /// Defaults to the method name.
    name: ?[]const u8 = null,
    title: ?[]const u8 = null,
    description: ?[]const u8 = null,
    /// Defaults to `text/plain` for strings and `application/json` for
    /// anything serialized.
    mime_type: ?[]const u8 = null,
    annotations: ?schema.Annotations = null,
    /// As for tools.
    version: ?[]const u8 = null,
    tags: []const []const u8 = &.{},
    auth: []const Check = &.{},
    meta: ?schema.Json = null,
    icons: ?[]const schema.Icon = null,
};

pub const PromptOptions = struct {
    /// Defaults to the method name.
    name: ?[]const u8 = null,
    title: ?[]const u8 = null,
    description: ?[]const u8 = null,
    /// As for tools.
    version: ?[]const u8 = null,
    tags: []const []const u8 = &.{},
    auth: []const Check = &.{},
    meta: ?schema.Json = null,
    icons: ?[]const schema.Icon = null,
};

/// What `.completion` is asked: the values that fit what the user has typed
/// so far for one argument.
pub const CompletionRequest = struct {
    of: union(enum) {
        /// A prompt's name.
        prompt: []const u8,
        /// A resource template, or a URI that fits one.
        resource: []const u8,
    },
    argument: []const u8,
    /// As typed so far.
    value: []const u8,
    /// The arguments already chosen, when the client sent any.
    chosen: ?json.ObjectMap = null,
};

/// What `.completion` may return to say more than a list of values does.
pub const Completion = struct {
    values: []const []const u8,
    /// How many there are, if not all are here.
    total: ?u64 = null,
    has_more: ?bool = null,

    /// The most the protocol lets one answer have; the rest is cut off.
    pub const max_values = 100;
};

/// How a server or provider is mounted, at run time (`Server.mount`,
/// `Server.addProvider`). In a spec's `.mount`, `.tool_names` is written
/// `.{ .old = "new" }`.
pub const MountOptions = struct {
    /// Goes before everything mounted: tool `add` becomes `ns_add`, and
    /// `data://x` becomes `data://ns/x`. Null leaves the names alone.
    namespace: ?[]const u8 = null,
    /// New names for tools, before the namespace is added.
    tool_names: []const transforms.Rename.Pair = &.{},
    /// Applied before either, the first of them innermost.
    transforms: []const Transform = &.{},
};

/// An entry of `.events`.
pub const EventOptions = struct {
    /// The payload type: a struct whose fields are the payload schema. An
    /// optional `pub fn forSubscription(event: T, args: Args) ?T` takes the
    /// subscription arguments (`Args`, a struct, gives the input schema) and
    /// decides per subscriber what it receives: the event, a changed copy,
    /// or nothing, like python FastMCP's `for_subscription`.
    payload: type,
    /// The app method that reads the upstream: taking a
    /// `fastmcp.EventPoll(payload)` and, each optional, the app and the
    /// `*Context`, and returning
    /// `!fastmcp.EventBatch(payload)`.
    read: []const u8,
    description: ?[]const u8 = null,
};

/// What the reader of payload `T` is asked (`.events`): the subscription's
/// arguments (the `args` struct of `T.forSubscription`, or void when `T`
/// has none), and the poll's cursor and limits. A null `cursor` means
/// "start from now": return no events and the current position.
pub fn EventPoll(comptime T: type) type {
    return struct {
        arguments: @import("method.zig").EventArgs(T),
        cursor: ?[]const u8 = null,
        /// Do not replay events older than this; set `truncated` when that
        /// skipped some. Always null without a cursor.
        max_age_ms: ?u64 = null,
        /// The most events the batch may hold.
        max_events: ?u64 = null,
    };
}

/// What an event reader returns for one poll.
pub fn EventBatch(comptime T: type) type {
    return struct {
        events: []const Event(T) = &.{},
        /// The position after `events`, which the client sends back on its
        /// next poll. Null for an event type that cannot replay.
        cursor: ?[]const u8 = null,
        truncated: bool = false,
        has_more: bool = false,
        /// Overrides `.event_poll_ms` for this answer.
        next_poll_ms: ?u64 = null,
    };
}

/// One event a reader reports, with its payload as a `T`.
pub fn Event(comptime T: type) type {
    return struct {
        data: T,
        /// The upstream's stable id, so clients can drop duplicates. Null
        /// gets a random one, different on every poll.
        event_id: ?[]const u8 = null,
        /// When it happened (ISO 8601); null means now.
        timestamp: ?[]const u8 = null,
        meta: ?schema.Json = null,
    };
}

/// A method a custom extension adds, served by a method of the app.
pub const ExtensionMethod = struct {
    /// The app's `pub` method.
    method: []const u8,
    /// The params field HTTP requests mirror in `Mcp-Name`, if any.
    name_param: ?[]const u8 = null,
};

/// Transport settings for `Server.run`. Everything else comes from argv and
/// the environment:
///
/// - `--stdio` serves one client on stdin/stdout.
/// - otherwise streamable HTTP at `/mcp`, on `--port`, else `$PORT`, else
///   8000. The interface is `--host`, else `$HOST`, else `0.0.0.0` when
///   `$PORT` is set (a platform runs us) and `127.0.0.1` when it is not.
/// - `$ALLOWED_HOSTS` (comma separated) adds public host names to the DNS
///   rebinding allowlist.
pub const RunOptions = struct {
    /// Your own routes beside `/mcp`. Borrowed.
    fallback: ?mcp.http.Route = null,
    /// Bearer tokens at the endpoint. Borrowed.
    auth: ?Auth = null,
    response_mode: mcp.http.ResponseMode = .auto,

    /// `mcp.resource_server.Config`, but for the URL, which `run` can work
    /// out from where it listens.
    pub const Auth = struct {
        verifier: mcp.resource_server.Verifier,
        /// The URL clients reach the endpoint at, which tokens are issued
        /// for: `https://mcp.example.com/mcp`. Null is the address `run`
        /// listens on, `http://127.0.0.1:8000/mcp` say. Behind a proxy or a
        /// platform the two differ, so give it there: `run` refuses to
        /// guess when it listens on every interface.
        resource: ?[]const u8 = null,
        authorization_servers: []const []const u8 = &.{},
        required_scopes: []const []const u8 = &.{},
        tool_scopes: []const mcp.resource_server.ToolScopes = &.{},
        policy: ?mcp.resource_server.ScopePolicy = null,
        scopes_supported: ?[]const []const u8 = null,
        resource_name: ?[]const u8 = null,
        resource_documentation: ?[]const u8 = null,
        implies: ?*const fn (granted: []const u8, required: []const u8) bool = null,
        leeway_s: i64 = 0,

        /// The endpoint's configuration, for an endpoint listening on
        /// `address` and `port`. `resource` is formatted into `arena`.
        pub fn config(a: Auth, arena: std.mem.Allocator, address: []const u8, port: u16) error{ OutOfMemory, PublicUrlNeeded }!mcp.resource_server.Config {
            const resource = a.resource orelse resource: {
                if (eql(u8, address, "0.0.0.0") or eql(u8, address, "::")) return error.PublicUrlNeeded;
                const bracketed = std.mem.indexOfScalar(u8, address, ':') != null;
                break :resource try std.fmt.allocPrint(arena, "http://{s}{s}{s}:{d}/mcp", .{
                    if (bracketed) "[" else "", address, if (bracketed) "]" else "", port,
                });
            };
            var out: mcp.resource_server.Config = .{ .verifier = a.verifier, .resource = resource };
            inline for (@typeInfo(mcp.resource_server.Config).@"struct".field_names) |name| {
                if (comptime !eql(u8, name, "verifier") and !eql(u8, name, "resource")) @field(out, name) = @field(a, name);
            }
            return out;
        }
    };
};

test "the resource defaults to where the server listens, except on every interface" {
    const verifier: mcp.resource_server.Verifier = undefined;
    var arena: std.heap.ArenaAllocator = .init(std.testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const auth: RunOptions.Auth = .{ .verifier = verifier, .required_scopes = &.{"read"} };

    const local = try auth.config(a, "127.0.0.1", 8000);
    try std.testing.expectEqualStrings("http://127.0.0.1:8000/mcp", local.resource);
    try std.testing.expectEqualStrings("read", local.required_scopes[0]);
    try std.testing.expectEqualStrings("http://[::1]:9000/mcp", (try auth.config(a, "::1", 9000)).resource);
    try std.testing.expectError(error.PublicUrlNeeded, auth.config(a, "0.0.0.0", 8000));

    var public = auth;
    public.resource = "https://mcp.example.com/mcp";
    try std.testing.expectEqualStrings("https://mcp.example.com/mcp", (try public.config(a, "0.0.0.0", 8000)).resource);
}

/// An entry of `.mount` as `MountOptions`.
pub fn mountOf(comptime given: anytype) MountOptions {
    const G = @TypeOf(given);
    for (@typeInfo(G).@"struct".field_names) |f| if (!eql(u8, f, "server") and !@hasField(MountOptions, f)) @compileError(".mount has no option " ++ f);
    var pairs: []const transforms.Rename.Pair = &.{};
    if (@hasField(G, "tool_names")) for (@typeInfo(@TypeOf(given.tool_names)).@"struct".field_names) |from| {
        pairs = pairs ++ &[_]transforms.Rename.Pair{.{ .from = from, .to = @field(given.tool_names, from) }};
    };
    return .{
        .namespace = if (@hasField(G, "namespace")) given.namespace else null,
        .tool_names = pairs,
        .transforms = if (@hasField(G, "transforms")) given.transforms else &.{},
    };
}

/// `.skills` as a slice of `Skill`: `&.{...}` or a tuple of them.
pub fn skillsOf(comptime value: anytype) []const Skill {
    comptime {
        const T = @TypeOf(value);
        if (@typeInfo(T) == .@"struct") {
            const s = @typeInfo(T).@"struct";
            if (!s.is_tuple and s.field_names.len > 0)
                @compileError(".skills takes fastmcp.Skill values, e.g. &.{fastmcp.Skill.fromFiles(\"" ++ s.field_names[0] ++ "\", .{ .@\"SKILL.md\" = ... })}");
            var list: [s.field_names.len]Skill = undefined;
            for (s.field_names, &list) |name, *skill| skill.* = @field(value, name);
            const final = list;
            return &final;
        }
        return value;
    }
}

test "a list of anonymous structs is read as a slice of options" {
    const settings = comptime Settings.of(.{
        .name = "n",
        .version = "0",
        .visibility = &.{.{ .enabled = false, .of = .{ .tags = &.{"internal"} } }},
    });
    try std.testing.expectEqual(1, settings.visibility.len);
    try std.testing.expectEqualStrings("internal", settings.visibility[0].of.tags.?[0]);
}

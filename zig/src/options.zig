//! What `fastmcp.Server` is declared with. A name that is not an option is
//! a compile error.

const std = @import("std");
const mcp = @import("mcp");
const transforms = @import("transforms.zig");
const schema = mcp.schema;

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
    /// `resources.subscribe`. Changes are announced with
    /// `Context.notifyResourceUpdated`, `notifyToolsChanged`,
    /// `notifyResourcesChanged` and `notifyPromptsChanged`, or the server's
    /// methods of the same names from outside a request. Nothing announces
    /// them by itself, `Server.enable` and `Server.disable` included.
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
    return if (@hasField(@TypeOf(given), @tagName(option))) @field(given, @tagName(option)) else .{};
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
        else => {},
    }
    return value;
}

//! fastmcp: the ergonomic layer over `mcp`, in the spirit of python's
//! FastMCP. Tools, resources and prompts are plain methods on your own
//! struct; their schemas come from the parameter and return types.
//!
//! ```zig
//! const Notes = struct {
//!     pub fn add(_: *Notes, args: struct { a: i64, b: i64 }) i64 {
//!         return args.a + args.b;
//!     }
//! };
//!
//! const Server = fastmcp.Server(Notes, .{
//!     .name = "notes",
//!     .version = "0.1.0",
//!     .tools = .{ .add = .{ .description = "Add two integers." } },
//! });
//!
//! pub fn main(init: std.process.Init) !void {
//!     var notes: Notes = .{};
//!     try Server.run(&notes, init, .{});
//! }
//! ```
//!
//! Each entry of `.tools`, `.resources` and `.prompts` names a `pub` method
//! of the app. A method takes, in any order and each optional, the app
//! (`*App`), the request context (`*fastmcp.Context`) and one argument
//! struct, whose fields are the tool's (or template's, or prompt's)
//! arguments. See `Server` for what each may return.

const std = @import("std");
/// The slim layer underneath, for anything fastmcp does not wrap.
pub const mcp = @import("mcp");
const zschema = @import("zschema");
/// Tool and event arguments, and tool results, as python FastMCP derives them
/// from pydantic: a field's description and title sit on the property, beside
/// the `anyOf` of an optional, not inside its value branch.
const input_options: zschema.Options = .{ .property_annotations = true };
/// Elicitation forms: flat, no `anyOf`, and open, as the spec restricts them.
const form_options: zschema.Options = .{ .flat = true, .optional = .value_only, .closed = false };
/// Event payloads are what the server sends, every field every time, so all
/// are required, as pydantic has a model without defaults. They describe
/// output, so neither closing the object nor an integer's type bounds tell a
/// subscriber anything.
const payload_options: zschema.Options = .{ .required = .all, .closed = false, .int_bounds = .none, .property_annotations = true };
/// An Agent Skill as a value (see `skill.zig`).
pub const Skill = @import("skill.zig").Skill;
/// The skill catalog behind `.skills`, `.skill_dirs` and `.load_skills`.
pub const skills = @import("catalog.zig");
/// The events extension behind `.events`, for servers and clients.
pub const events = @import("events.zig");

/// Code that runs around every message (`.middleware`).
pub const middleware = @import("middleware.zig");
/// Tools, resources, resource templates and prompts as values, as lists in
/// middleware, providers and transforms have them.
pub const components = @import("components.zig");
pub const Tool = components.Tool;
pub const Resource = components.Resource;
pub const Template = components.Template;
pub const Prompt = components.Prompt;
const providers = @import("provider.zig");
/// A source of components beside the app's own methods (`.mount`).
pub const Provider = providers.Provider;
/// Changes what a provider or a server shows.
pub const Transform = providers.Transform;
/// The transforms fastmcp ships.
pub const transforms = @import("transforms.zig");
const routes = @import("routes.zig");
/// Plain HTTP endpoints beside the MCP one (`.routes`).
pub const RouteOptions = routes.RouteOptions;
pub const HttpRequest = routes.HttpRequest;
pub const HttpResponse = routes.HttpResponse;
/// Where what outlives a request is kept, such as cached responses.
pub const Store = @import("store.zig").Store;
pub const MemoryStore = @import("store.zig").Memory;
/// Checks of bearer tokens, for `RunOptions.auth`.
pub const auth = @import("auth.zig");
/// A condition on who may use a component (`.auth`, `middleware.Authorize`).
pub const Check = access.Check;
pub const Subject = access.Subject;
/// Components added and removed while the server runs.
pub const Registry = @import("registry.zig").Registry;
/// Component versions: their order, and ranges of them.
pub const versions = @import("versions.zig");
const arguments_mod = @import("arguments.zig");
const access = @import("access.zig");
const Kind = components.Kind;
const Component = components.Component;

const schema = mcp.schema;
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const log = std.log.scoped(.fastmcp);

pub const ToolAnnotations = schema.ToolAnnotations;

/// Per request: the arena results are allocated from, the HTTP headers, the
/// caller's identity, and ways to fail. A tool running as a background task
/// (`ToolOptions.task`) gets one too, with `task` set and no `request`.
pub const Context = struct {
    /// The request being answered; null while a background task runs and
    /// in middleware around a notification.
    request: ?*mcp.Request,
    /// The background task this tool runs as, if any.
    task: ?*mcp.tasks.Context = null,
    /// Where change notifications go (`notifyResourceUpdated`).
    hub: ?*mcp.hub.Hub = null,
    /// The server this runs in, which may be a mounted one.
    here: ?*const providers.Here = null,
    /// Everything allocated here lives until the response is written (in
    /// a task: until its result is stored).
    arena: Allocator,
    io: Io,
    /// Set by `fail`; the message the client sees.
    failure: ?[]const u8 = null,
    /// With `error.InvalidArguments`: which argument was wrong.
    invalid: ?InvalidArguments = null,
    /// Every elicitation answered so far in this call, across rounds:
    /// read lazily from the sealed request state and this round's
    /// `inputResponses`.
    answers: ?json.ObjectMap = null,
    /// What `elicit` asked for this round.
    pending: ?schema.NamedInputRequest = null,
    /// The version of the component the client asked for, in the request's
    /// `_meta.fastmcp.version`. Null means the highest.
    version: ?[]const u8 = null,
    /// `version` is not what the client asked for but what
    /// `middleware.Authorize` chose from those the caller may use.
    pinned: bool = false,
    /// With `error.Timeout`: that the tool ran past `ToolOptions.timeout_ms`.
    overdue: ?[]const u8 = null,
    /// Set once it has.
    late: std.atomic.Value(bool) = .init(false),
    /// What was running when an error came up.
    blame: ?Blame = null,
    /// Runs tools in the background: that of the server the client talks
    /// to, also for the tools of a mounted one.
    tasks: ?*mcp.tasks.Manager = null,
    /// Set while a server takes stock of what it and those mounted on it
    /// have, whoever may see it.
    census: bool = false,
    /// What `.load_skills` gave, once it ran for this request.
    loaded: std.ArrayList(Loaded) = .empty,

    const Loaded = struct { core: *const anyopaque, catalog: *const skills.Catalog };

    const Blame = struct {
        /// `Error calling tool 'add'`.
        text: []const u8,
        /// Whether the client is told no more than that.
        masked: bool,
    };

    /// The value of HTTP request header `name` (case-insensitive), or null
    /// on stdio and when absent. Borrowed for the request.
    /// Null in a background task.
    pub fn header(ctx: *const Context, name: []const u8) ?[]const u8 {
        const req = ctx.request orelse return null;
        const h = req.exchange.headers orelse return null;
        return h.get(name);
    }

    /// The verified access token, when the HTTP endpoint checks them. Null
    /// in a background task.
    pub fn auth(ctx: *const Context) ?*const mcp.TokenInfo {
        const req = ctx.request orelse return null;
        return req.authInfo();
    }

    /// Fails the tool with a message the model sees (`isError`). In a
    /// resource or prompt it is a JSON-RPC error carrying the message.
    /// `return ctx.fail("no space for {s}", .{project});`
    pub fn fail(ctx: *Context, comptime fmt: []const u8, args: anytype) error{ ToolFailed, OutOfMemory } {
        ctx.failure = try std.fmt.allocPrint(ctx.arena, fmt, args);
        return error.ToolFailed;
    }

    /// What the client is told about `err`, for middleware: the message of
    /// `fail` or `reject` when there is one, else the error's name.
    pub fn errorMessage(ctx: *const Context, err: anyerror) []const u8 {
        switch (err) {
            error.ToolFailed, error.InvalidArguments => if (ctx.failure) |text| return text,
            error.Rejected => if (ctx.request) |req| if (req.rejection) |r| return r.message,
            else => {},
        }
        return @errorName(err);
    }

    /// A protocol error for the client rather than the model: bad input the
    /// schema could not catch. `message` must outlive the request.
    /// In a background task the task fails with this error.
    pub fn reject(ctx: *Context, code: mcp.jsonrpc.ErrorCode, message: []const u8) error{Rejected} {
        if (ctx.task) |t| return t.reject(code, message);
        const req = ctx.request orelse return error.Rejected;
        return req.reject(code, message);
    }

    /// Formats into the request arena.
    pub fn print(ctx: *const Context, comptime fmt: []const u8, args: anytype) Allocator.Error![]u8 {
        return std.fmt.allocPrint(ctx.arena, fmt, args);
    }

    /// Reports progress, when the client asked for it. In a background
    /// task it becomes the task's `statusMessage` (the message, or
    /// `value/total`), as in python FastMCP.
    pub fn progress(ctx: *Context, value: f64, total: ?f64, message: ?[]const u8) !void {
        if (ctx.task) |t| {
            const text = message orelse if (total) |all|
                try std.fmt.allocPrint(ctx.arena, "{d}/{d}", .{ value, all })
            else
                try std.fmt.allocPrint(ctx.arena, "{d}", .{value});
            return t.setStatusMessage(text);
        }
        const req = ctx.request orelse return;
        return req.progress(value, total, message);
    }

    /// Whether the client cancelled this request (or task, or its TTL ran
    /// out), or the tool is past its `timeout_ms`.
    pub fn cancelled(ctx: *const Context) bool {
        if (ctx.late.load(.acquire)) return true;
        if (ctx.task) |t| return t.cancelled();
        const req = ctx.request orelse return false;
        return req.cancelled();
    }

    /// Tells clients subscribed to `uri` that the resource changed, like
    /// python FastMCP's `notify_resource_updated`. `uri` is matched exactly
    /// and borrowed for the call. Does nothing with `.subscriptions = false`.
    pub fn notifyResourceUpdated(ctx: *Context, uri: []const u8) Allocator.Error!void {
        return ctx.publish(.{ .resource_updated = uri });
    }

    /// Tells listening clients that the resource list changed, like python
    /// FastMCP's `notify_resources_changed`. Those listening to a server
    /// this one is mounted on are told too.
    pub fn notifyResourcesChanged(ctx: *Context) Allocator.Error!void {
        return ctx.publish(.resources_list_changed);
    }

    /// `notifyResourcesChanged` for the tool list, such as after
    /// `Server.disable`.
    pub fn notifyToolsChanged(ctx: *Context) Allocator.Error!void {
        return ctx.publish(.tools_list_changed);
    }

    /// `notifyResourcesChanged` for the prompt list.
    pub fn notifyPromptsChanged(ctx: *Context) Allocator.Error!void {
        return ctx.publish(.prompts_list_changed);
    }

    pub const InvalidArguments = struct {
        tool: []const u8,
        /// A JSON pointer to the value; empty for the arguments themselves.
        path: []const u8,
        message: []const u8,
    };

    /// Says what is wrong with a tool's arguments, beside
    /// `error.InvalidArguments`.
    pub fn invalidArguments(ctx: *Context, what: InvalidArguments) Allocator.Error!void {
        ctx.invalid = what;
        const colon = if (what.path.len > 0) ": " else "";
        ctx.failure = try ctx.print("Input validation error: Invalid arguments for tool {s}: {s}{s}{s}", .{ what.tool, what.path, colon, what.message });
    }

    /// `arguments` read as `input_schema` has them (`"3"` for an integer is
    /// 3) and checked against it, for a tool whose schema is only known at
    /// run time. Fails as a method's own arguments do.
    pub fn checkArguments(ctx: *Context, tool: []const u8, input_schema: json.Value, arguments: ?json.Value) error{ OutOfMemory, InvalidArguments, InvalidToolSchema }!json.Value {
        const read = try arguments_mod.forSchema(ctx.arena, input_schema, input_schema, arguments orelse .{ .object = .empty });
        const failure = zschema.validate(ctx.arena, input_schema, read, .{}) catch |err| switch (err) {
            error.OutOfMemory => |e| return e,
            error.TooDeep, error.PatternTooExpensive => {
                try ctx.invalidArguments(.{ .tool = tool, .path = "", .message = "value is too expensive to validate" });
                return error.InvalidArguments;
            },
            else => return error.InvalidToolSchema,
        };
        const f = failure orelse return read;
        try ctx.invalidArguments(.{ .tool = tool, .path = f.instance_path, .message = f.message });
        return error.InvalidArguments;
    }

    fn publish(ctx: *Context, change: mcp.hub.Change) Allocator.Error!void {
        if (ctx.here) |here| if (change == .resource_updated) here.news.update(ctx.io) else return here.news.publish(ctx.io, change);
        if (ctx.request) |req| return req.publish(change);
        const hub = ctx.hub orelse return;
        return hub.publish(ctx.io, change);
    }

    /// The user's answer to an elicitation: the form's values, or that
    /// they declined or cancelled (an ordinary answer, not an error).
    pub fn Elicited(comptime T: type) type {
        return union(enum) {
            accept: T,
            decline,
            cancel,
        };
    }

    /// Asks the user to fill in `T` (a flat struct of strings, numbers,
    /// booleans and enums, optional or defaulted fields not required), as
    /// multi round-trip elicitation (2026-07-28): when `key` has no answer
    /// yet, the tool stops with `error.InputRequired`, the client gets an
    /// `input_required` result with `T`'s schema, and the tool runs again
    /// from the top once the user answers. Earlier answers are carried
    /// across rounds in sealed request state, so a tool asks one thing
    /// after another as straight-line code:
    ///
    /// ```zig
    /// const where = switch (try ctx.elicit("where", struct { city: []const u8 }, "Where to?")) {
    ///     .accept => |a| a.city,
    ///     .decline, .cancel => return "cancelled",
    /// };
    /// const when = switch (try ctx.elicit("when", struct { date: []const u8 }, "When?")) { ... };
    /// ```
    ///
    /// Tools only; `key` must be unique within the tool. Answers borrow
    /// the request arena. In a background task the question goes out as one
    /// of the task's `inputRequests` and `elicit` waits for the answer; a
    /// task cancelled meanwhile reads as `.cancel`.
    pub fn elicit(ctx: *Context, comptime key: []const u8, comptime T: type, message: []const u8) !Elicited(T) {
        comptime checkElicitSchema(T);
        if (ctx.task) |t| {
            const request = try mcp.json_text.valueAlloc(ctx.arena, schema.ElicitRequest{ .form = .{
                .message = message,
                .requestedSchema = .{ .raw = comptime zschema.schemaOf(T, form_options) },
            } }, .{ .emit_null_optional_fields = false });
            const answer = t.input(key, .{ .raw = request }) catch |err| switch (err) {
                error.OutOfMemory => |e| return e,
                // The task was cancelled: as good as the user cancelling.
                error.Canceled => return .cancel,
                else => return t.reject(.internal_error, "the client cannot answer an elicitation"),
            };
            return ctx.accepted(T, answer);
        }
        const answers = try ctx.gathered();
        const raw = answers.get(key) orelse {
            ctx.pending = .{ .key = key, .request = .{ .form = .{
                .message = message,
                .requestedSchema = .{ .raw = comptime zschema.schemaOf(T, form_options) },
            } } };
            return error.InputRequired;
        };
        return ctx.accepted(T, switch (raw) {
            .object => |o| o,
            else => return ctx.reject(.invalid_params, "Invalid input response"),
        });
    }

    /// An elicitation answer (an `ElicitResult` object) as `Elicited(T)`.
    fn accepted(ctx: *Context, comptime T: type, raw: json.ObjectMap) !Elicited(T) {
        const answer = schema.ElicitResult.fromObject(raw) orelse return ctx.reject(.invalid_params, "Invalid input response");
        return switch (answer.action) {
            .decline => .decline,
            .cancel => .cancel,
            .accept => {
                const mismatch = "input response does not match the requested schema";
                const content: json.Value = .{ .object = answer.content orelse .empty };
                // The decoder takes more than the schema does: a number for
                // an enum, a string for a number.
                const given = try withoutNulls(T, ctx.arena, content);
                if (!try fits(ctx.arena, comptime zschema.schemaOf(T, form_options), given))
                    return ctx.reject(.invalid_params, mismatch);
                const v = try withNulls(T, ctx.arena, given);
                return .{ .accept = mcp.json_decode.fromValue(T, ctx.arena, v, .{ .ignore_unknown_fields = true }) catch |err| switch (err) {
                    error.OutOfMemory => |e| return e,
                    else => return ctx.reject(.invalid_params, mismatch),
                } };
            },
        };
    }

    /// `answers`, read on first use.
    fn gathered(ctx: *Context) !*json.ObjectMap {
        if (ctx.answers == null) {
            var map: json.ObjectMap = .empty;
            const req = ctx.request.?;
            if (req.request_state) |state| if (answersOf(ctx.arena, state)) |carried| {
                var it = carried.iterator();
                while (it.next()) |e| try map.put(ctx.arena, e.key_ptr.*, e.value_ptr.*);
            };
            if (req.input_responses) |fresh| {
                var it = fresh.iterator();
                while (it.next()) |e| try map.put(ctx.arena, e.key_ptr.*, e.value_ptr.*);
            }
            ctx.answers = map;
        }
        return &ctx.answers.?;
    }

    /// The field of the request state fastmcp writes; state a tool minted
    /// itself (a hand-built `schema.Outcome`) does not have it.
    const answers_field = "fastmcp/answers";

    fn answersOf(arena: Allocator, state: []const u8) ?json.ObjectMap {
        const value = json.parseFromSliceLeaky(json.Value, arena, state, .{}) catch return null;
        if (value != .object) return null;
        const carried = value.object.get(answers_field) orelse return null;
        return if (carried == .object) carried.object else null;
    }

    /// The `input_required` result for what `elicit` asked, carrying every
    /// answer so far.
    fn inputRequired(ctx: *Context) !?schema.InputRequiredResult {
        const pending = ctx.pending orelse return null;
        const answers = try ctx.gathered();
        var state: json.ObjectMap = .empty;
        try state.put(ctx.arena, answers_field, .{ .object = answers.* });
        return .{
            .inputRequests = try schema.inputRequests(ctx.arena, &.{pending}),
            // `json_text` keeps large floats, which must decode the same
            // in every round.
            .requestState = try mcp.json_text.valueAlloc(ctx.arena, json.Value{ .object = state }, .{}),
        };
    }
};

/// Elicitation forms are flat: every field a string, number, boolean or
/// enum (optionally optional).
fn checkElicitSchema(comptime T: type) void {
    if (@typeInfo(T) != .@"struct") @compileError("elicit takes a struct, got " ++ @typeName(T));
    const info = @typeInfo(T).@"struct";
    for (info.field_names, info.field_types) |name, FieldType| {
        const F = switch (@typeInfo(FieldType)) {
            .optional => |o| o.child,
            else => FieldType,
        };
        const ok = F == []const u8 or F == bool or switch (@typeInfo(F)) {
            .int, .float, .@"enum" => true,
            else => false,
        };
        if (!ok) @compileError("elicit form field " ++ name ++ " of " ++ @typeName(T) ++ " must be a string, number, boolean or enum, not " ++ @typeName(FieldType));
    }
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

/// How `.skills` and `.skill_dirs` are served.
pub const SkillOptions = struct {
    /// Answer `resources/directory/read` and advertise `directoryRead`
    /// (optional in SEP-2640, and opt-in, as in python FastMCP).
    directory_read: bool = false,
};

/// What the reader of payload `T` is asked (`.events`): the subscription's
/// arguments (the `args` struct of `T.forSubscription`, or void when `T`
/// has none), and the poll's cursor and limits. A null `cursor` means
/// "start from now": return no events and the current position.
pub fn EventPoll(comptime T: type) type {
    return struct {
        arguments: EventArgs(T),
        cursor: ?[]const u8 = null,
        /// Do not replay events older than this; set `truncated` when that
        /// skipped some. Always null without a cursor.
        max_age_ms: ?u64 = null,
        /// The most events the batch may hold.
        max_events: ?u64 = null,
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
    /// OAuth bearer verification at the endpoint. Borrowed.
    auth: ?mcp.resource_server.Config = null,
    response_mode: mcp.http.ResponseMode = .auto,
};

/// An MCP server for `App`, described by `spec`:
///
/// - `.name`, `.version` (required), `.title`, `.description`,
///   `.website_url`, `.icons` (`[]const schema.Icon`), `.instructions`
/// - `.tools`: method name → `ToolOptions`. A tool may return `void`,
///   `[]const schema.Content`, `schema.CallToolResult`
///   or `schema.Outcome(schema.CallToolResult)` as they are, or any other
///   serializable value, which becomes `structuredContent` with a derived
///   `outputSchema` (non-objects are wrapped as `{"result": ...}`). Errors
///   become `isError` results: `ctx.fail`'s message, or the error's name.
///   Out of memory and `ctx.reject` stay protocol errors.
/// - `.resources`: method name → `ResourceOptions`. Returns a string, a
///   serializable value (as JSON) or `schema.ReadResourceResult`.
/// - `.prompts`: method name → `PromptOptions`. Its argument struct's
///   fields must be strings (optional ones are optional arguments). Returns
///   a string (one user message), `[]const schema.PromptMessage` or
///   `schema.GetPromptResult`.
/// - `.skills`: `Skill` values (`&.{ Skill.fromFiles(...), Skill.define(...) }`),
///   served through the Skills extension (SEP-2640) as `skill://` resources
///   beside the app's. `init` refuses a skill whose frontmatter breaks the
///   rules or whose `name` is not the last segment of its path.
/// - `.skill_dirs`: folders (relative to the working directory) whose every
///   subdirectory holding a `SKILL.md` is a skill at its relative path, read
///   once by `init`.
/// - `.load_skills`: the name of an app method
///   `fn (*App, *fastmcp.Context, *fastmcp.skills.Catalog) !void` that adds the
///   skills of one request (from a database, or for its caller) to a copy of
///   the fixed ones, like python FastMCP's `load_skills()`. It runs once per
///   request that touches skills or resources, allocating from `ctx.arena`;
///   a skill it adds is checked like any other (`Catalog.add`), and its
///   errors are JSON-RPC errors.
/// - `.skill_options`: `SkillOptions`.
/// - `.extensions`: extension id → `.{ .settings = <comptime value>,
///   .methods = .{ .@"vendor/method" = ExtensionMethod or "appMethod" } }`.
///   Each is advertised in `server/discover`; each method is served by an
///   app method taking (like a tool) the app, the context and an argument
///   struct decoded from the params, and returning a struct (the result
///   object), `schema.Json` or `void`. Bad params are `-32602`; `ctx.fail`
///   and other errors are JSON-RPC errors, as for resources. `.{}` only
///   advertises.
/// - `.completion`: the method that suggests values for prompt arguments and
///   template variables, as python FastMCP's `@mcp.completion`. It takes
///   (like a tool) the app, the context and a `CompletionRequest`, and
///   returns `[]const []const u8`, a `Completion`, or an optional of either.
///   It is only asked about what the client can see. Without it the server
///   does not offer completions; one mounted elsewhere is not asked.
/// - `.routes`: method name → `RouteOptions`: plain HTTP endpoints beside
///   `/mcp`, as python FastMCP's `custom_route`, for `run` and `router`. The
///   method takes the app and a `*HttpRequest` and returns an
///   `HttpResponse`. A mounted server's routes are served too, after the
///   app's own.
/// - `.subscriptions`: serve `subscriptions/listen` and advertise
///   `listChanged` and `resources.subscribe` (default `true`, as python
///   FastMCP's `enable_subscriptions_listen`). Changes are announced with
///   `Context.notifyResourceUpdated`, `notifyToolsChanged`,
///   `notifyResourcesChanged` and `notifyPromptsChanged`, or the server's
///   methods of the same names from outside a request. Nothing announces
///   them by itself, `Server.enable` and `Server.disable` included.
/// - `.strict_input_validation`: when `false` (the default, as python
///   FastMCP), a tool argument a model sent as a string is read as the
///   number or boolean the schema asks for, in the spellings pydantic
///   takes (`" 3 "`, `"3.0"` and `"1_000"` for an integer, `"2.5"` for a
///   number, `"true"`, `"yes"` and `"1"` for a boolean), before the
///   arguments are checked against the input schema. Unlike pydantic, a
///   boolean is never read as a number, nor a number as a boolean. When
///   `true`, the arguments must match the schema as sent.
/// - `.events`: event name → `EventOptions`, served through the events
///   extension (SEP-3415) with poll delivery, from readers: the server
///   keeps no state, every `events/poll` runs the reader with the client's
///   cursor (python FastMCP's `@events.reader`). A reader's errors are
///   JSON-RPC errors (`ctx.reject(fastmcp.events.codes.forbidden, ...)` for a
///   revoked caller).
///   `.event_poll_ms` (default 30000, as python FastMCP) is `nextPollMs`.
/// - `.task_options`: `mcp.tasks.Options` (TTL and polling interval) for
///   tools with `ToolOptions.task`. With any such tool the server runs a
///   task manager (an in-memory store) from `init` to `deinit` and serves
///   the tasks extension.
/// - `.middleware`: the names of the app's fields that are middleware
///   (`fastmcp.middleware`), outermost first: `.{ "timing", "limits" }`.
///   Results are then no longer checked against their output schema, since
///   middleware may change either.
/// - `.mount`: what else this server serves, as python FastMCP's `mount`
///   and `add_provider`: field of the app → `.{ .server = fastmcp.Server(...),
///   .namespace = "...", .tool_names = .{ .old = "new" } }`. With `.server`
///   the field is that server's app (or a pointer to it), and every list and
///   call goes through the mounted server's own middleware. Without, the
///   field is a `fastmcp.Provider` or has the methods of one. The app's own
///   components come first, then these in order; of one name, the highest
///   version answers. A mounted server's tools may run as background tasks,
///   but its events and extension methods stay its own.
/// - `.visibility`: `transforms.Visibility.Rule`s, `&.{ .{ .enabled = false, .of =
///   .{ .tags = &.{"internal"} } } }`: which components are shown. The last
///   rule that matches one wins. `Server.enable` and `Server.disable` add
///   more at run time.
/// - `.auth` on a tool, resource or prompt: the `Check`s a caller must pass to
///   see and use it.
/// - `.mask_error_details`: when `true`, clients are told that a tool, resource
///   or prompt failed but not why, unless it said so itself with
///   `ctx.fail` (default `false`, as python FastMCP).
/// - `.list_page_size`: how many components one page of a list has (default:
///   all of them).
/// - `.cache_ttl_ms`, `.cache_scope`: caching hints on discover and the lists
///   (default: `0`, `.private`, as python FastMCP: a list may depend on who
///   asks, so a shared cache is opt-in).
pub fn Server(comptime App: type, comptime spec: anytype) type {
    const Spec = @TypeOf(spec);
    const tools = if (@hasField(Spec, "tools")) spec.tools else .{};
    const resources = if (@hasField(Spec, "resources")) spec.resources else .{};
    const prompts = if (@hasField(Spec, "prompts")) spec.prompts else .{};
    const tool_names = @typeInfo(@TypeOf(tools)).@"struct".field_names;
    const resource_names = @typeInfo(@TypeOf(resources)).@"struct".field_names;
    const prompt_names = @typeInfo(@TypeOf(prompts)).@"struct".field_names;
    const cache_ttl_ms: u64 = if (@hasField(Spec, "cache_ttl_ms")) spec.cache_ttl_ms else 0;
    const cache_scope: schema.CacheScope = if (@hasField(Spec, "cache_scope")) spec.cache_scope else .private;
    const subscriptions: bool = if (@hasField(Spec, "subscriptions")) spec.subscriptions else true;
    const strict_input: bool = if (@hasField(Spec, "strict_input_validation")) spec.strict_input_validation else false;

    const tool_modes = comptime blk: {
        var modes: [tool_names.len]TaskMode = undefined;
        for (tool_names, &modes) |method, *mode| mode.* = coerce(ToolOptions, @field(tools, method)).task;
        const final = modes;
        break :blk final;
    };
    const mount_spec = if (@hasField(Spec, "mount")) spec.mount else .{};
    const mount_names = @typeInfo(@TypeOf(mount_spec)).@"struct".field_names;
    const Children = ChildrenOf(App, mount_spec);

    const has_tasks = for (tool_modes) |mode| {
        if (mode != .forbidden) break true;
    } else for (@typeInfo(Children).@"struct".field_types) |Child| {
        if (Child != void and Child.uses_tasks) break true;
    } else false;
    const mask_errors: bool = if (@hasField(Spec, "mask_error_details")) spec.mask_error_details else false;
    const page_size: ?usize = if (@hasField(Spec, "list_page_size")) spec.list_page_size else null;
    if (page_size == 0) @compileError(".list_page_size must be at least 1");
    const visibility_rules: []const transforms.Visibility.Rule = if (@hasField(Spec, "visibility")) spec.visibility else &.{};
    const task_options: mcp.tasks.Options = if (@hasField(Spec, "task_options")) coerce(mcp.tasks.Options, spec.task_options) else .{};

    const middleware_fields = if (@hasField(Spec, "middleware")) spec.middleware else .{};
    const MiddlewarePointers = MiddlewareOf(App, middleware_fields);
    const Chain = middleware.Chain(MiddlewarePointers);
    const authorizer_names: []const []const u8 = comptime blk: {
        var names: []const []const u8 = &.{};
        for (middleware_fields) |name| if (@FieldType(App, name) == middleware.Authorize) {
            names = names ++ &[_][]const u8{name};
        };
        break :blk names;
    };
    if (cache_scope == .public and authorizer_names.len > 0)
        @compileError(".cache_scope = .public lets one caller's lists be shown to another, which middleware.Authorize must not allow");

    const event_spec = if (@hasField(Spec, "events")) spec.events else .{};
    const event_names = @typeInfo(@TypeOf(event_spec)).@"struct".field_names;
    const has_events = event_names.len > 0;
    const event_poll_ms: u64 = if (@hasField(Spec, "event_poll_ms")) spec.event_poll_ms else 30_000;
    const event_options = comptime blk: {
        var list: [event_names.len]EventOptions = undefined;
        for (event_names, &list) |name, *o| {
            o.* = coerce(EventOptions, @field(event_spec, name));
            if (@typeInfo(o.payload) != .@"struct") @compileError("event " ++ name ++ ": payload must be a struct");
            _ = Signature(App, o.read);
        }
        const final = list;
        break :blk final;
    };

    const completion: ?[]const u8 = if (@hasField(Spec, "completion")) spec.completion else null;
    const route_spec = if (@hasField(Spec, "routes")) spec.routes else .{};
    const route_names = @typeInfo(@TypeOf(route_spec)).@"struct".field_names;

    const tool_list = comptime blk: {
        var list: [tool_names.len]schema.Tool = undefined;
        for (tool_names, &list) |method, *tool| {
            const options = coerce(ToolOptions, @field(tools, method));
            const sig = Signature(App, method);
            const R = sig.Result;
            tool.* = .{
                .name = options.name orelse method,
                .title = options.title,
                .description = options.description,
                .inputSchema = .{ .raw = zschema.schemaOf(sig.Args, input_options) },
                .outputSchema = if (structured(R)) .{ .raw = outputSchema(R) } else null,
                .annotations = options.annotations,
                .icons = options.icons,
                ._meta = options.meta,
            };
        }
        const final = list;
        break :blk final;
    };

    const skill_list: []const Skill = if (@hasField(Spec, "skills")) skillsOf(spec.skills) else &.{};
    const skill_dirs: []const []const u8 = if (@hasField(Spec, "skill_dirs")) spec.skill_dirs else &.{};
    const skill_options = coerce(SkillOptions, if (@hasField(Spec, "skill_options")) spec.skill_options else .{});
    const load_skills: ?[]const u8 = if (@hasField(Spec, "load_skills")) spec.load_skills else null;
    if (load_skills) |name| comptime checkLoader(App, name);
    const has_skills = skill_list.len > 0 or skill_dirs.len > 0 or load_skills != null;

    const extension_spec = if (@hasField(Spec, "extensions")) spec.extensions else .{};
    const extension_ids = @typeInfo(@TypeOf(extension_spec)).@"struct".field_names;
    const CustomExtension = struct { id: []const u8, settings: []const u8, methods: []const mcp.Extension.Method, app_methods: []const []const u8 };
    const custom_extensions = comptime blk: {
        var list: [extension_ids.len]CustomExtension = undefined;
        for (extension_ids, &list) |id, *ext| {
            if (!schema.validExtensionIdentifier(id)) @compileError("extension id \"" ++ id ++ "\" is not a vendor-prefix/name identifier");
            if (has_skills and std.mem.eql(u8, id, mcp.skills.extension_id)) @compileError(id ++ " is served from .skills; leave it out of .extensions");
            const entry = @field(extension_spec, id);
            const E = @TypeOf(entry);
            for (@typeInfo(E).@"struct".field_names) |f| if (!std.mem.eql(u8, f, "settings") and !std.mem.eql(u8, f, "methods"))
                @compileError("extension " ++ id ++ ": unknown field " ++ f);
            const methods = if (@hasField(E, "methods")) entry.methods else .{};
            const wire_names = @typeInfo(@TypeOf(methods)).@"struct".field_names;
            var wire: [wire_names.len]mcp.Extension.Method = undefined;
            var app_methods: [wire_names.len][]const u8 = undefined;
            for (wire_names, &wire, &app_methods) |name, *w, *a| {
                const m = @field(methods, name);
                const binding: ExtensionMethod = if (@TypeOf(m) == ExtensionMethod) m else if (@typeInfo(@TypeOf(m)) == .pointer) .{ .method = m } else coerce(ExtensionMethod, m);
                w.* = .{ .name = name, .name_param = binding.name_param };
                a.* = binding.method;
                _ = Signature(App, binding.method);
            }
            const final_wire = wire;
            const final_app = app_methods;
            ext.* = .{
                .id = id,
                .settings = zschema.jsonOf(if (@hasField(E, "settings")) entry.settings else .{}),
                .methods = &final_wire,
                .app_methods = &final_app,
            };
        }
        const final = list;
        break :blk final;
    };
    const skills_slot = !@hasField(@TypeOf(extension_spec), mcp.skills.extension_id);
    const extension_count = custom_extensions.len + @intFromBool(has_tasks) + @intFromBool(has_events) + @intFromBool(skills_slot);

    const ResourceKind = enum { fixed, template };
    const resource_kinds = comptime blk: {
        var kinds: [resource_names.len]ResourceKind = undefined;
        for (resource_names, &kinds) |method, *kind| {
            const options = coerce(ResourceOptions, @field(resources, method));
            kind.* = if (mcp.uri_template.isTemplate(options.uri)) .template else .fixed;
        }
        const final = kinds;
        break :blk final;
    };
    const prompt_list = comptime blk: {
        var list: [prompt_names.len]schema.Prompt = undefined;
        for (prompt_names, &list) |method, *prompt| {
            const options = coerce(PromptOptions, @field(prompts, method));
            const Args = Signature(App, method).Args;
            const s = @typeInfo(Args).@"struct";
            var arguments: [s.field_names.len]schema.PromptArgument = undefined;
            for (s.field_names, s.field_types, s.field_attrs, &arguments) |name, F, attrs, *arg| {
                if (F != []const u8 and F != ?[]const u8)
                    @compileError("prompt " ++ method ++ ": argument " ++ name ++ " must be []const u8 or ?[]const u8");
                arg.* = .{
                    .name = name,
                    .description = if (@hasDecl(Args, "json_schema") and @hasField(@TypeOf(Args.json_schema), "fields") and @hasField(@TypeOf(Args.json_schema.fields), name) and @hasField(@TypeOf(@field(Args.json_schema.fields, name)), "description")) @field(Args.json_schema.fields, name).description else null,
                    .required = F == []const u8 and attrs.default_value_ptr == null,
                };
            }
            const final_args = arguments;
            prompt.* = .{
                .name = options.name orelse method,
                .title = options.title,
                .description = options.description,
                .arguments = &final_args,
                .icons = options.icons,
                ._meta = options.meta,
            };
        }
        const final = list;
        break :blk final;
    };

    return struct {
        const Self = @This();

        pub const Mcp = mcp.Server(Handler);

        handler: Handler,
        /// `.extensions`, then the tasks extension (when a tool has
        /// `.task`), the events extension and the Skills extension, which
        /// is last so that it can be left out: until a server with skills is
        /// mounted, there may be none.
        extensions: [extension_count]mcp.Extension,
        event_types: [event_names.len]events.EventType,
        event_registry: events.Registry,
        task_store: if (has_tasks) mcp.tasks.MemoryStore else void,
        task_manager: if (has_tasks) mcp.tasks.Manager else void,
        mcp: Mcp,

        pub const info: schema.Implementation = .{
            .name = spec.name,
            .version = spec.version,
            .title = if (@hasField(Spec, "title")) spec.title else null,
            .description = if (@hasField(Spec, "description")) spec.description else null,
            .websiteUrl = if (@hasField(Spec, "website_url")) spec.website_url else null,
            .icons = if (@hasField(Spec, "icons")) spec.icons else null,
        };

        /// The `mcp.Options` this server is built with, without the
        /// extensions (`init` points those at `self.extensions`).
        pub fn mcpOptions() mcp.Options {
            return .{
                .info = info,
                .instructions = if (@hasField(Spec, "instructions")) spec.instructions else null,
                .discover_ttl_ms = cache_ttl_ms,
                .discover_cache_scope = cache_scope,
                .list_changed = subscriptions,
                // Lax arguments are coerced, then checked, in `runTool`.
                .validate_tool_input = strict_input,
                // Middleware may change a result, and the schema it is listed
                // with, after the tool has answered.
                .validate_tool_output = Chain.len == 0,
                .resource_subscriptions = subscriptions,
            };
        }

        /// `Context.notifyResourceUpdated` from outside a request, such as a
        /// background task.
        pub fn notifyResourceUpdated(self: *Self, io: Io, uri: []const u8) Allocator.Error!void {
            self.handler.news.update(io);
            return self.mcp.publish(io, .{ .resource_updated = uri });
        }

        /// `Context.notifyResourcesChanged` from outside a request.
        pub fn notifyResourcesChanged(self: *Self, io: Io) Allocator.Error!void {
            return self.handler.news.publish(io, .resources_list_changed);
        }

        /// `Context.notifyToolsChanged` from outside a request.
        pub fn notifyToolsChanged(self: *Self, io: Io) Allocator.Error!void {
            return self.handler.news.publish(io, .tools_list_changed);
        }

        /// `Context.notifyPromptsChanged` from outside a request.
        pub fn notifyPromptsChanged(self: *Self, io: Io) Allocator.Error!void {
            return self.handler.news.publish(io, .prompts_list_changed);
        }

        pub const InitError = Mcp.InitError || Handler.InitError;

        /// Initializes in place: the server points at `self.handler` and
        /// `self.extensions`, so `self` must not move afterwards. `app` is
        /// borrowed. Reads `.skill_dirs`.
        pub fn init(self: *Self, io: Io, gpa: Allocator, app: *App) InitError!void {
            if (has_tasks) {
                self.task_store = .init(gpa);
                self.task_manager = .init(gpa, io, self.task_store.store(), task_options);
            }
            errdefer if (has_tasks) {
                self.task_manager.deinit();
                self.task_store.deinit();
            };
            try self.handler.init(io, gpa, app);
            errdefer self.handler.deinit();
            if (has_tasks) self.handler.tasks = &self.task_manager;
            inline for (custom_extensions, 0..) |ext, i| {
                self.extensions[i] = .bind(ext.id, .{ .raw = ext.settings }, ext.methods, &self.handler, Handler.ExtensionServe(i).serve);
            }
            if (has_tasks) self.extensions[custom_extensions.len] = self.task_manager.extension();
            if (has_events) {
                inline for (event_names, event_options, &self.event_types) |name, o, *t| t.* = .{
                    .name = name,
                    .description = o.description,
                    .inputSchema = if (comptime EventArgs(o.payload) != void) .{ .raw = comptime zschema.schemaOf(EventArgs(o.payload), input_options) } else null,
                    .payloadSchema = .{ .raw = comptime zschema.schemaOf(o.payload, payload_options) },
                    .check = Handler.EventCheck(name, o).check,
                    .state = &self.handler,
                    .next_poll_ms = event_poll_ms,
                };
                self.event_registry = .{ .types = &self.event_types };
                self.extensions[custom_extensions.len + @intFromBool(has_tasks)] = self.event_registry.extension();
            }
            var options = mcpOptions();
            if (skills_slot) self.extensions[extension_count - 1] = mcp.skills.extension(&self.handler, .{ .directory_read = skill_options.directory_read });
            options.extensions = self.offered();
            self.mcp = try .init(io, gpa, &self.handler, options);
            if (completion == null) self.mcp.capabilities.completions = null;
            if (subscriptions) self.handler.news.hub = &self.mcp.hub;
        }

        /// Frees what `init` took for skills, and cancels the background
        /// tasks still running and waits for them.
        pub fn deinit(self: *Self) void {
            if (has_tasks) {
                self.task_manager.deinit();
                self.task_store.deinit();
            }
            self.handler.deinit();
        }

        fn offered(self: *const Self) []const mcp.Extension {
            const without = skills_slot and !self.handler.mounted.servesSkills();
            return self.extensions[0 .. extension_count - @intFromBool(without)];
        }

        /// This server's components, to mount on another.
        pub fn provider(self: *Self) Provider {
            return .of(&self.handler.mounted);
        }

        /// What the app's method `method` serves, to add to a `Registry` that
        /// another server mounts. This server must outlive its use there.
        pub fn component(self: *Self, comptime kind: Kind, comptime method: []const u8) Component(kind) {
            const index = comptime blk: {
                const names = switch (kind) {
                    .tool => tool_names,
                    .resource, .template => resource_names,
                    .prompt => prompt_names,
                };
                var n: usize = 0;
                for (names, 0..) |name, i| {
                    if ((kind == .resource or kind == .template) and (resource_kinds[i] == .template) != (kind == .template)) continue;
                    if (eql(u8, name, method)) break :blk n;
                    n += 1;
                }
                @compileError("the server has no " ++ @tagName(kind) ++ " method " ++ method);
            };
            var found = Handler.methodComponents(kind)[index];
            found.handler.ptr = &self.handler;
            return found;
        }

        /// Serves everything `child` (a pointer to another `fastmcp.Server`)
        /// has, as `.mount` does, for servers only known at run time. `child`
        /// is borrowed: it must not move, and `deinit` this server first. Call
        /// this before serving, and after mounting what `child` is to have.
        pub fn mount(self: *Self, child: anytype, options: MountOptions) (Allocator.Error || error{MountCycle})!void {
            const Child = @typeInfo(@TypeOf(child)).pointer.child;
            if (Child.Handler.uses_tasks and !has_tasks)
                @compileError("the mounted server has background tools, so this one needs the tasks extension: give a tool .task, or name the server in .mount");
            return self.addProvider(child.provider(), options);
        }

        /// Serves what `source` has beside the app's own components. Call
        /// this before serving.
        pub fn addProvider(self: *Self, source: Provider, options: MountOptions) (Allocator.Error || error{MountCycle})!void {
            try self.handler.attach(source, options);
            const extensions = self.offered();
            self.mcp.options.extensions = extensions;
            self.mcp.capabilities.extensions = if (extensions.len > 0) .{ .items = extensions } else null;
        }

        /// Changes everything this server shows. It runs after those added
        /// before, and before `.visibility`. Call this before serving.
        pub fn addTransform(self: *Self, transform: Transform) Allocator.Error!void {
            return self.handler.addTransform(transform);
        }

        /// Shows the components `of` picks, whatever was said of them before.
        /// Safe while serving; clients that listen learn of it from
        /// `notifyToolsChanged` and its like.
        pub fn enable(self: *Self, io: Io, of: transforms.Selector) Allocator.Error!void {
            return self.handler.visibility.add(io, &.{.{ .enabled = true, .of = of }});
        }

        /// Shows the components `of` picks and no others.
        pub fn enableOnly(self: *Self, io: Io, of: transforms.Selector) Allocator.Error!void {
            return self.handler.visibility.add(io, &.{ .{ .enabled = false, .of = .{ .all = true } }, .{ .enabled = true, .of = of } });
        }

        /// Hides the components `of` picks: not listed, and answered as if
        /// they did not exist.
        pub fn disable(self: *Self, io: Io, of: transforms.Selector) Allocator.Error!void {
            return self.handler.visibility.add(io, &.{.{ .enabled = false, .of = of }});
        }

        /// The HTTP routes of this server and of those mounted on it, for
        /// `mcp.http.Options.fallback`, beside an MCP endpoint at
        /// `endpoint`. `run` does this itself. `arena` holds the list.
        pub fn router(self: *Self, arena: Allocator, endpoint: []const u8, fallback: ?mcp.http.Route) Allocator.Error!routes.Router {
            var all: std.ArrayList(routes.Route) = .empty;
            try self.handler.mounted.addRoutes(arena, &all);
            return .{ .routes = all.items, .endpoint = endpoint, .io = self.handler.io, .fallback = fallback };
        }

        /// Serves `app` until the process is stopped, on stdio or HTTP as
        /// argv and the environment say (see `RunOptions`).
        pub fn run(app: *App, init_: std.process.Init, run_options: RunOptions) !void {
            const io = init_.io;
            const gpa = init_.gpa;
            const env = init_.environ_map;
            var self: Self = undefined;
            try self.init(io, gpa, app);
            defer self.deinit();

            var stdio = false;
            var port: ?[]const u8 = null;
            var host: ?[]const u8 = null;
            var args = try init_.minimal.args.iterateAllocator(init_.arena.allocator());
            _ = args.skip();
            while (args.next()) |arg| {
                if (eql(u8, arg, "--stdio")) {
                    stdio = true;
                } else if (eql(u8, arg, "--port")) {
                    port = args.next() orelse return error.MissingPort;
                } else if (eql(u8, arg, "--host")) {
                    host = args.next() orelse return error.MissingHost;
                } else {
                    log.err("unknown argument {s} (expected --stdio, --port N, --host H)", .{arg});
                    return error.InvalidArgument;
                }
            }

            if (stdio) {
                var in_buf: [64 * 1024]u8 = undefined;
                var out_buf: [64 * 1024]u8 = undefined;
                var stdin = Io.File.stdin().readerStreaming(io, &in_buf);
                var stdout = Io.File.stdout().writerStreaming(io, &out_buf);
                return mcp.stdio.serve(&self.mcp, io, gpa, &stdin.interface, &stdout.interface, .{});
            }

            const platform_port = env.get("PORT");
            const port_text = port orelse platform_port orelse "8000";
            const port_number = std.fmt.parseInt(u16, port_text, 10) catch return error.InvalidPort;
            const address = host orelse env.get("HOST") orelse if (platform_port != null) "0.0.0.0" else "127.0.0.1";

            var hosts: std.ArrayList([]const u8) = .empty;
            defer hosts.deinit(gpa);
            var names = std.mem.tokenizeScalar(u8, env.get("ALLOWED_HOSTS") orelse "", ',');
            while (names.next()) |name| {
                const trimmed = std.mem.trim(u8, name, " ");
                if (trimmed.len > 0) try hosts.append(gpa, trimmed);
            }

            const defaults: mcp.http.Options = .{};
            var beside = try self.router(init_.arena.allocator(), defaults.path, run_options.fallback);
            try mcp.http.serve(&self.mcp, io, gpa, .{
                .address = address,
                .port = port_number,
                .allowed_hosts = hosts.items,
                .fallback = beside.route(),
                .auth = run_options.auth,
                .response_mode = run_options.response_mode,
            });
        }

        pub const Handler = Core;

        /// The app's tools, resources and prompts, its skills beside its
        /// resources, and its extensions' methods.
        pub const Core = struct {
            const Op = middleware.Op;

            /// For `.mount` of another server.
            pub const AppType = App;
            pub const uses_tasks = has_tasks;
            pub const masks_errors = mask_errors;

            app: *App,
            skills: if (has_skills) skills.Catalog else void,
            /// Set on the server the client talks to, not on a mounted one.
            tasks: ?*mcp.tasks.Manager = null,
            /// Holds what is below.
            arena: std.heap.ArenaAllocator,
            io: Io,
            news: providers.News = .{},
            here: providers.Here,
            shown: Shown,
            authorizers: [authorizer_names.len]*const middleware.Authorize,
            children: Children,
            own: Own,
            mounted: Mounted,
            visibility: transforms.Visibility,
            sources: std.ArrayList(Provider) = .empty,
            changes: std.ArrayList(Transform) = .empty,
            joined: providers.Joined,
            guarded: providers.Guarded,
            all: providers.Layered,

            pub const InitError = skills.Catalog.AddDirError || error{MountCycle};

            /// Initializes in place: `h` must not move afterwards.
            pub fn init(h: *Core, io: Io, gpa: Allocator, app: *App) Core.InitError!void {
                h.* = .{
                    .app = app,
                    .skills = if (has_skills) .init(gpa, .{
                        .ttl_ms = cache_ttl_ms,
                        .cache_scope = cache_scope,
                        .directory_read = skill_options.directory_read,
                    }) else {},
                    .arena = .init(gpa),
                    .io = io,
                    .here = .{ .news = &h.news, .shown = .of(&h.shown), .authorizers = &h.authorizers },
                    .shown = .{ .core = h },
                    .authorizers = undefined,
                    .children = undefined,
                    .own = .{ .core = h },
                    .mounted = .{ .core = h },
                    .visibility = .init(gpa),
                    .joined = undefined,
                    .guarded = .{ .inner = .of(&h.joined) },
                    .all = undefined,
                };
                inline for (authorizer_names, &h.authorizers) |name, *guard| guard.* = &@field(app, name);
                errdefer h.deinitSelf();
                if (has_skills) {
                    for (skill_list) |skill| try h.skills.add(skill.source());
                    for (skill_dirs) |dir| _ = try h.skills.addRoot(io, Io.Dir.cwd(), dir);
                }
                try h.sources.append(h.arena.allocator(), .of(&h.own));
                h.joined = .{ .providers = h.sources.items };
                try h.visibility.add(io, visibility_rules);
                try h.changes.append(h.arena.allocator(), .of(&h.visibility));
                h.all = .{ .inner = .of(&h.guarded), .transforms = h.changes.items };
                h.news.generationFn = generationOf;

                var started: usize = 0;
                errdefer inline for (@typeInfo(Children).@"struct".field_types, 0..) |Child, i| {
                    if (Child != void and i < started) h.children[i].deinit();
                };
                inline for (mount_names, @typeInfo(Children).@"struct".field_types, 0..) |name, Child, i| {
                    const given = @field(mount_spec, name);
                    const field = if (@typeInfo(@FieldType(App, name)) == .pointer) @field(app, name) else &@field(app, name);
                    const options = comptime mountOptions(given);
                    if (Child == void) {
                        started = i + 1;
                        try h.attach(.of(field), options);
                    } else {
                        if (mask_errors and !Child.masks_errors)
                            log.warn("{s} masks error details but the server mounted as {s} does not, so its errors reach clients in full", .{ spec.name, name });
                        try h.children[i].init(io, gpa, field);
                        started = i + 1;
                        try h.attach(.of(&h.children[i].mounted), options);
                    }
                }
            }

            pub fn deinit(h: *Core) void {
                for (h.sources.items) |source| if (source.news()) |news| news.unfollow(h.io, &h.news);
                inline for (@typeInfo(Children).@"struct".field_types, 0..) |Child, i| {
                    if (Child != void) h.children[i].deinit();
                }
                h.deinitSelf();
            }

            fn deinitSelf(h: *Core) void {
                h.visibility.deinit();
                h.news.above.deinit(h.arena.child_allocator);
                h.arena.deinit();
                if (has_skills) h.skills.deinit();
            }

            fn attach(h: *Core, source: Provider, options: MountOptions) (Allocator.Error || error{MountCycle})!void {
                const inner = source.news();
                if (inner) |news| if (h.news.within(h.io, news)) return error.MountCycle;
                const a = h.arena.allocator();
                var layers: std.ArrayList(Transform) = .empty;
                try layers.appendSlice(a, options.transforms);
                if (options.tool_names.len > 0) {
                    const names = try a.alloc(transforms.Rename.Pair, options.tool_names.len);
                    for (options.tool_names, names) |given, *own| own.* = .{ .from = try a.dupe(u8, given.from), .to = try a.dupe(u8, given.to) };
                    const rename = try a.create(transforms.Rename);
                    rename.* = .{ .names = names };
                    try layers.append(a, .of(rename));
                }
                if (options.namespace) |prefix| if (prefix.len > 0) {
                    const namespace = try a.create(transforms.Namespace);
                    namespace.* = .{ .prefix = try a.dupe(u8, prefix) };
                    try layers.append(a, .of(namespace));
                };
                const layered = try a.create(providers.Layered);
                layered.* = .{ .inner = source, .transforms = layers.items };
                try h.sources.ensureUnusedCapacity(a, 1);
                if (inner) |news| try news.follow(h.io, h.arena.child_allocator, &h.news);
                h.sources.appendAssumeCapacity(if (layers.items.len == 0) source else .of(layered));
                h.joined.providers = h.sources.items;
                _ = h.news.changes.fetchAdd(1, .release);
            }

            fn generationOf(news: *providers.News) u64 {
                const h: *Core = @alignCast(@fieldParentPtr("news", news));
                return h.news.changes.load(.acquire) +% h.all.generation();
            }

            fn addTransform(h: *Core, transform: Transform) Allocator.Error!void {
                try h.changes.insert(h.arena.allocator(), h.changes.items.len - 1, transform);
                h.all.transforms = h.changes.items;
                _ = h.news.changes.fetchAdd(1, .release);
            }

            fn context(h: *Core, req: *mcp.Request) Context {
                return .{
                    .request = req,
                    .arena = req.arena,
                    .io = req.io,
                    .here = &h.here,
                    .tasks = h.tasks,
                    .version = requestedVersion(req),
                };
            }

            fn requestedVersion(req: *const mcp.Request) ?[]const u8 {
                const meta = req.meta orelse return null;
                const fastmcp = meta.get("fastmcp") orelse return null;
                if (fastmcp != .object) return null;
                const version = fastmcp.object.get("version") orelse return null;
                return if (version == .string) version.string else null;
            }

            /// The app's methods and skills, as a provider.
            const Own = struct {
                core: *Core,

                pub fn listComponents(own: *const Own, comptime kind: Kind, ctx: *Context) anyerror![]const Component(kind) {
                    const table = methodComponents(kind);
                    const served: []const schema.Resource = if (kind == .resource and has_skills) try (try own.core.catalog(ctx)).resources(ctx.arena) else &.{};
                    const out = try ctx.arena.alloc(Component(kind), table.len + served.len);
                    for (table, out[0..table.len]) |item, *o| {
                        o.* = item;
                        o.handler.ptr = own.core;
                    }
                    if (kind == .resource and has_skills) for (served, out[table.len..]) |file, *o| {
                        const skill = (try (try own.core.catalog(ctx)).file(ctx.arena, file.uri)).?.skill;
                        o.* = .{ .info = file, .skill = skill, .handler = .{ .ptr = own.core, .runFn = readSkill } };
                    };
                    return out;
                }

                pub fn getComponent(own: *const Own, comptime kind: Kind, ctx: *Context, id: []const u8, spec_: ?versions.Spec) anyerror!?Component(kind) {
                    if (try components.highest(kind, ctx.arena, methodComponents(kind), id, spec_)) |item| {
                        var found = item;
                        found.handler.ptr = own.core;
                        return found;
                    }
                    if (kind == .resource and has_skills) {
                        const files = try own.core.catalog(ctx);
                        const known = try files.file(ctx.arena, id) orelse return null;
                        const SkillFile = struct {
                            files: *const skills.Catalog,

                            pub fn run(file: *const @This(), c: *Context, params: schema.ReadResourceParams) anyerror!schema.ReadResourceResult {
                                return (try file.files.readResource(c.arena, params.uri)).?;
                            }
                        };
                        const file = try ctx.arena.create(SkillFile);
                        file.* = .{ .files = files };
                        return .{ .info = known.info, .skill = known.skill, .handler = .of(file) };
                    }
                    return null;
                }

                fn readSkill(ptr: *anyopaque, ctx: *Context, params: schema.ReadResourceParams) anyerror!schema.ReadResourceResult {
                    const core: *Core = @ptrCast(@alignCast(ptr));
                    return try (try core.catalog(ctx)).readResource(ctx.arena, params.uri) orelse core.noResource(ctx, params.uri);
                }
            };

            /// What the app's methods serve, with `handler.ptr` still to be set
            /// to the core.
            fn methodComponents(comptime kind: Kind) []const Component(kind) {
                return comptime blk: {
                    @setEvalBranchQuota(100_000);
                    var table: []const Component(kind) = &.{};
                    switch (kind) {
                        .tool => for (tool_names, tool_list, tool_modes) |method, tool, mode| {
                            const options = coerce(ToolOptions, @field(tools, method));
                            table = table ++ &[_]Component(kind){.{ .info = tool, .version = options.version, .tags = options.tags, .auth = options.auth, .handler = .{ .ptr = undefined, .runFn = ToolMethod(method, tool.name, mode).run } }};
                        },
                        .resource, .template => for (resource_names, resource_kinds) |method, of| {
                            if ((of == .template) != (kind == .template)) continue;
                            const options = coerce(ResourceOptions, @field(resources, method));
                            const name = options.name orelse method;
                            var told: kind.Info() = if (kind == .resource) .{ .uri = options.uri, .name = name } else .{ .uriTemplate = options.uri, .name = name };
                            told.title = options.title;
                            told.description = options.description;
                            told.mimeType = options.mime_type orelse defaultMime(Signature(App, method).Result);
                            told.annotations = options.annotations;
                            told.icons = options.icons;
                            told._meta = options.meta;
                            table = table ++ &[_]Component(kind){.{ .info = told, .version = options.version, .tags = options.tags, .auth = options.auth, .handler = .{ .ptr = undefined, .runFn = ResourceMethod(method, of).run } }};
                        },
                        .prompt => for (prompt_names, prompt_list) |method, prompt| {
                            const options = coerce(PromptOptions, @field(prompts, method));
                            table = table ++ &[_]Component(kind){.{ .info = prompt, .version = options.version, .tags = options.tags, .auth = options.auth, .handler = .{ .ptr = undefined, .runFn = PromptMethod(method, prompt.description).run } }};
                        },
                    }
                    components.checkKeys(kind, table);
                    if (cache_scope == .public) for (table) |item| if (item.auth.len > 0)
                        @compileError(".cache_scope = .public lets one caller's lists be shown to another, which .auth on " ++ item.id() ++ " must not allow");
                    break :blk table;
                };
            }

            /// This server as a provider of another: what it lists and runs
            /// goes through its own middleware.
            const Mounted = struct {
                core: *Core,

                pub fn listComponents(m: *const Mounted, comptime kind: Kind, ctx: *Context) anyerror![]const Component(kind) {
                    const above = ctx.here;
                    ctx.here = &m.core.here;
                    defer ctx.here = above;
                    const found = if (ctx.census)
                        try ServeList(kind).serve(m.core, ctx, {})
                    else
                        try m.core.through(listOp(kind), ServeList(kind).serve, ctx, {});
                    const out = try ctx.arena.dupe(Component(kind), found);
                    for (out) |*item| try m.wrap(kind, ctx.arena, item);
                    return out;
                }

                pub fn getComponent(m: *const Mounted, comptime kind: Kind, ctx: *Context, id: []const u8, spec_: ?versions.Spec) anyerror!?Component(kind) {
                    const above = ctx.here;
                    ctx.here = &m.core.here;
                    defer ctx.here = above;
                    var found = switch (try m.core.find(kind, ctx, id, spec_)) {
                        .found => |f| f,
                        .hidden, .none => return null,
                    };
                    if (kind == .resource and found.skill != null and !try m.core.mayRead(ctx, &found)) found.skill = null;
                    try m.wrap(kind, ctx.arena, &found);
                    return found;
                }

                pub fn servesSkills(m: *const Mounted) bool {
                    if (has_skills) return true;
                    for (m.core.sources.items) |source| if (source.servesSkills()) return true;
                    return false;
                }

                pub fn news(m: *const Mounted) ?*providers.News {
                    return &m.core.news;
                }

                pub fn generation(m: *const Mounted) u64 {
                    return m.core.news.generation();
                }

                pub fn addRoutes(m: *const Mounted, arena: Allocator, out: *std.ArrayList(routes.Route)) Allocator.Error!void {
                    inline for (route_names) |method| {
                        const options = comptime coerce(RouteOptions, @field(route_spec, method));
                        comptime routes.checkPath(options.path);
                        try out.append(arena, .{ .options = options, .ptr = m.core, .runFn = RouteMethod(method).run });
                    }
                    for (m.core.sources.items) |source| try source.addRoutes(arena, out);
                }

                /// Runs `item` by asking the mounted server for it: by the name
                /// it has there, and exactly that version.
                fn wrap(m: *const Mounted, comptime kind: Kind, arena: Allocator, item: *Component(kind)) Allocator.Error!void {
                    const Call = struct {
                        core: *Core,
                        id: []const u8,
                        version: ?[]const u8,

                        pub fn run(call: *const @This(), ctx: *Context, given: kind.Params()) anyerror!kind.Reply() {
                            var params = given;
                            switch (kind) {
                                .tool, .prompt => params.name = call.id,
                                .resource => params.uri = call.id,
                                .template => {},
                            }
                            const asked = ctx.version;
                            const pinned = ctx.pinned;
                            const above = ctx.here;
                            ctx.version = call.version;
                            ctx.pinned = false;
                            ctx.here = &call.core.here;
                            defer {
                                ctx.version = asked;
                                ctx.pinned = pinned;
                                ctx.here = above;
                            }
                            return switch (kind) {
                                .tool => call.core.through(.call_tool, serveTool, ctx, params),
                                .resource, .template => call.core.through(.read_resource, serveResource, ctx, params),
                                .prompt => call.core.through(.get_prompt, servePrompt, ctx, params),
                            };
                        }
                    };
                    const call = try arena.create(Call);
                    call.* = .{ .core = m.core, .id = item.id(), .version = item.version };
                    item.handler = .of(call);
                    // The mounted server sees to it.
                    item.auth = &.{};
                    item.mounted = true;
                }
            };

            /// What clients are shown, for `Here`.
            const Shown = struct {
                core: *Core,

                pub fn listComponents(s: *const Shown, comptime kind: Kind, ctx: *Context) anyerror![]const Component(kind) {
                    return ServeList(kind).serve(s.core, ctx, {});
                }

                pub fn getComponent(s: *const Shown, comptime kind: Kind, ctx: *Context, id: []const u8, spec_: ?versions.Spec) anyerror!?Component(kind) {
                    return switch (try s.core.find(kind, ctx, id, spec_)) {
                        .found => |found| found,
                        .hidden, .none => null,
                    };
                }
            };

            fn shows(ctx: *Context, item: anytype) !bool {
                return ctx.census or item.enabled and !item.refused and try access.allows(item.auth, ctx, .of(item));
            }

            fn Found(comptime kind: Kind) type {
                return union(enum) { found: Component(kind), hidden, none };
            }

            /// What answers to `id`: the highest version that is shown. Every
            /// version is looked up as if it had been asked for.
            fn find(h: *Core, comptime kind: Kind, ctx: *Context, id: []const u8, spec_: ?versions.Spec) anyerror!Found(kind) {
                var listed: ?[]const Component(kind) = null;
                return h.findWith(kind, ctx, id, spec_, &listed);
            }

            /// `listed` keeps the list, if it took one, for the next lookup.
            fn findWith(h: *Core, comptime kind: Kind, ctx: *Context, id: []const u8, spec_: ?versions.Spec, listed: *?[]const Component(kind)) anyerror!Found(kind) {
                const first = try h.all.getComponent(kind, ctx, id, spec_) orelse return .none;
                if (try shows(ctx, &first)) return .{ .found = first };
                if (spec_ != null and first.refused) return .hidden;
                if (listed.* == null) listed.* = try h.all.listComponents(kind, ctx);
                // Of one that is turned off, a mounted server may have its
                // own. One that is kept from the caller is not made up for:
                // they must not take another for it.
                if (!first.refused) for (listed.*.?) |*twin| {
                    if (twin.mounted and twin.sameKey(&first) and try shows(ctx, twin)) return .{ .found = twin.* };
                };
                if (spec_ != null) return .hidden;
                // An older version may be shown, if asking for it finds it.
                var older: std.ArrayList([]const u8) = .empty;
                for (listed.*.?) |*item| if (item.version) |version| {
                    if (try item.answers(ctx.arena, id)) try older.append(ctx.arena, version);
                };
                std.mem.sort([]const u8, older.items, {}, struct {
                    fn newer(_: void, a: []const u8, b: []const u8) bool {
                        return versions.compareStable(a, b) == .gt;
                    }
                }.newer);
                for (older.items, 0..) |version, i| {
                    if (i > 0 and eql(u8, version, older.items[i - 1])) continue;
                    const other = try h.findWith(kind, ctx, id, .{ .eq = version }, listed);
                    if (other == .found) return other;
                }
                return .hidden;
            }

            fn wanted(ctx: *const Context) ?versions.Spec {
                return if (ctx.version) |v| .{ .eq = v } else null;
            }

            fn listOp(comptime kind: Kind) Op {
                return switch (kind) {
                    .tool => .list_tools,
                    .resource => .list_resources,
                    .template => .list_resource_templates,
                    .prompt => .list_prompts,
                };
            }

            fn ServeList(comptime kind: Kind) type {
                return struct {
                    fn serve(h: *Core, ctx: *Context, _: void) anyerror![]const Component(kind) {
                        const all = try h.all.listComponents(kind, ctx);
                        var shown: std.ArrayList(Component(kind)) = try .initCapacity(ctx.arena, all.len);
                        for (all) |*item| if (try shows(ctx, item)) shown.appendAssumeCapacity(item.*);
                        return shown.items;
                    }
                };
            }

            /// One page of a list, as clients are told it.
            fn list(h: *Core, comptime kind: Kind, req: *mcp.Request, params: schema.ListParams) !struct { []const kind.Info(), ?[]const u8 } {
                var ctx = h.context(req);
                const found = h.through(listOp(kind), ServeList(kind).serve, &ctx, {}) catch |err| return protocolFailure(req, &ctx, "Error listing " ++ @tagName(kind) ++ "s", err);
                return pageOf(kind.Info(), req, try components.listed(kind, req.arena, found), params);
            }

            fn pageOf(comptime T: type, req: *mcp.Request, all: []const T, params: schema.ListParams) !struct { []const T, ?[]const u8 } {
                const size = page_size orelse return .{ all, null };
                const start = if (params.cursor) |cursor| try components.offsetOf(req.arena, cursor) orelse
                    return req.reject(.invalid_params, try std.fmt.allocPrint(req.arena, "Invalid cursor: {s}", .{cursor})) else 0;
                const from = @min(start, all.len);
                const to = @min(from +| size, all.len);
                return .{ all[from..to], if (to < all.len) try components.cursorAt(req.arena, to) else null };
            }

            /// Remembers what was running, for the client's error message.
            /// Of nested servers, the innermost.
            fn blame(ctx: *Context, comptime doing: []const u8, id: []const u8) Allocator.Error!void {
                if (ctx.blame != null) return;
                ctx.blame = .{ .text = try ctx.print("Error " ++ doing ++ " '{s}'", .{id}), .masked = mask_errors };
            }

            fn noResource(_: *Core, ctx: *Context, uri: []const u8) error{ Rejected, OutOfMemory } {
                const req = ctx.request orelse return error.Rejected;
                const data = try mcp.json_text.valueAlloc(ctx.arena, .{ .uri = uri }, .{});
                return req.rejectWithData(.invalid_params, try ctx.print("Resource not found: '{s}'", .{uri}), .{ .raw = data });
            }

            fn middlewares(h: *Core) MiddlewarePointers {
                var pointers: MiddlewarePointers = undefined;
                inline for (middleware_fields, 0..) |name, i| pointers[i] = &@field(h.app, name);
                return pointers;
            }

            /// Runs `serve` (this server's own answer to `op`) inside the
            /// middleware. What went wrong comes back as it was raised, for
            /// the caller to turn into the client's answer.
            fn through(
                h: *Core,
                comptime op: Op,
                comptime serve: fn (*Core, *Context, middleware.Params(op)) anyerror!middleware.Reply(op),
                ctx: *Context,
                params: middleware.Params(op),
            ) anyerror!middleware.Reply(op) {
                if (Chain.len == 0) return serve(h, ctx, params);
                const Terminal = struct {
                    fn run(ptr: *anyopaque, c: *Context, message: middleware.Message) anyerror!middleware.AnyReply {
                        const core: *Core = @ptrCast(@alignCast(ptr));
                        if (message.params != op) return error.MiddlewareParamsMismatch;
                        return @unionInit(middleware.AnyReply, @tagName(op), try serve(core, c, @field(message.params, @tagName(op))));
                    }
                };
                const reply = try Chain.run(h.middlewares(), ctx, .{
                    .method = comptime op.method(),
                    .params = @unionInit(middleware.AnyParams, @tagName(op), params),
                }, .{ .ptr = h, .runFn = Terminal.run });
                return @field(reply, @tagName(op));
            }

            /// Middleware around the requests the methods below do not
            /// answer, and around those that failed before reaching them.
            pub fn intercept(h: *Core, req: *mcp.Request, next: *mcp.Next) !void {
                if (Chain.len == 0) return next.run();
                switch (Op.of(req.method)) {
                    .discover => return h.interceptObject(.discover, req, next),
                    .other => return h.interceptObject(.other, req, next),
                    else => {},
                }
                try next.run();
                // A request the app saw was rejected by it, with a
                // `rejection`; one refused before that has none.
                if (req.rejection != null) return;
                switch (req.answer) {
                    .failed => |code| if (code != .invalid_params and code != .header_mismatch) return,
                    else => return,
                }
                const Refused = struct {
                    fn run(_: *anyopaque, _: *Context, _: middleware.Message) anyerror!middleware.AnyReply {
                        return error.Rejected;
                    }
                };
                var ctx = h.context(req);
                // The answer has been sent, so this only lets them see it.
                _ = Chain.runOuter(h.middlewares(), &ctx, .{
                    .method = req.method,
                    .params = .{ .other = req.params },
                }, .{ .ptr = h, .runFn = Refused.run }) catch {};
            }

            fn interceptObject(h: *Core, comptime op: Op, req: *mcp.Request, next: *mcp.Next) !void {
                const Terminal = struct {
                    fn run(ptr: *anyopaque, ctx: *Context, message: middleware.Message) anyerror!middleware.AnyReply {
                        const n: *mcp.Next = @ptrCast(@alignCast(ptr));
                        if (message.params != op) return error.MiddlewareParamsMismatch;
                        const r = ctx.request.?;
                        r.params = @field(message.params, @tagName(op));
                        if (try n.result()) |object| return @unionInit(middleware.AnyReply, @tagName(op), object);
                        switch (r.answer) {
                            .failed => return error.Rejected,
                            .withheld => return error.Canceled,
                            else => return if (op == .other) .{ .other = null } else error.Canceled,
                        }
                    }
                };
                var ctx = h.context(req);
                const reply = Chain.run(h.middlewares(), &ctx, .{
                    .method = req.method,
                    .params = @unionInit(middleware.AnyParams, @tagName(op), req.params),
                }, .{ .ptr = next, .runFn = Terminal.run }) catch |err| {
                    if (req.answer != .pending) return;
                    return protocolFailure(req, &ctx, null, err);
                };
                if (@as(?json.ObjectMap, @field(reply, @tagName(op)))) |object| return next.send(object);
                if (req.answer == .pending) return next.run();
            }

            pub fn onNotification(h: *Core, notification: mcp.Notification) !void {
                if (Chain.len == 0) return;
                const Terminal = struct {
                    fn run(_: *anyopaque, _: *Context, _: middleware.Message) anyerror!middleware.AnyReply {
                        return .notification;
                    }
                };
                var ctx: Context = .{ .request = null, .arena = notification.arena, .io = notification.io };
                _ = try Chain.run(h.middlewares(), &ctx, .{
                    .method = notification.method,
                    .params = .{ .notification = notification.params },
                }, .{ .ptr = h, .runFn = Terminal.run });
            }

            /// The skills this request sees: the fixed ones, plus what
            /// `.load_skills` adds for it.
            fn catalog(h: *Core, ctx: *Context) !*const skills.Catalog {
                const name = load_skills orelse return &h.skills;
                for (ctx.loaded.items) |loaded| if (loaded.core == @as(*const anyopaque, h)) return loaded.catalog;
                const per_request = try ctx.arena.create(skills.Catalog);
                per_request.* = try h.skills.copy(ctx.arena);
                try @field(App, name)(h.app, ctx, per_request);
                try ctx.loaded.append(ctx.arena, .{ .core = h, .catalog = per_request });
                return per_request;
            }

            /// Whether the caller gets past this server's `middleware.Authorize`.
            fn mayRead(h: *Core, ctx: *Context, resource: *const components.Resource) !bool {
                for (h.authorizers) |guard| if (!try access.allows(guard.checks, ctx, .of(resource))) return false;
                return true;
            }

            /// A skill the caller may use: all of its files are read, at the
            /// URIs here, as its `SKILL.md` says.
            const Published = struct {
                entry: mcp.skills.Entry,
                files: []const schema.Resource,
            };

            /// What this server says of the skill at `found`, a `SKILL.md`,
            /// or null when the caller would not read all of it: a file is
            /// kept from them, or another resource answers in its place.
            fn publish(h: *Core, ctx: *Context, found: *const components.Resource, listed: *?[]const components.Resource) !?Published {
                const manifest = (found.skill orelse return null).skill orelse return null;
                const uri = found.info.uri;
                if (!std.mem.endsWith(u8, uri, "/" ++ mcp.skills.skill_file)) return null;
                const root = uri[0 .. uri.len - mcp.skills.skill_file.len];
                const told = try ctx.arena.alloc(mcp.skills.FileDigest, manifest.files.len);
                const files = try ctx.arena.alloc(schema.Resource, manifest.files.len);
                for (manifest.files, told, files) |part, *t, *f| {
                    const at = try std.mem.concat(ctx.arena, u8, &.{ root, part.path });
                    const served = switch (try h.findWith(.resource, ctx, at, null, listed)) {
                        .found => |s| s,
                        .hidden, .none => return null,
                    };
                    const skill = served.skill orelse return null;
                    if (!eql(u8, skill.digest, part.digest) or !try h.mayRead(ctx, &served)) return null;
                    t.* = .{ .uri = at, .digest = part.digest, .size = part.size };
                    f.* = served.info;
                }
                return .{ .entry = .{ .uri = uri, .frontmatter = .{ .raw = manifest.frontmatter }, .resources = .{ .files = told } }, .files = files };
            }

            /// Every `SKILL.md` that is listed here or on a mounted server,
            /// whoever asks, before this server's own transforms: a skill
            /// these move away is not offered. One that two servers have at
            /// one URI is left out, for either could answer.
            fn skillFiles(h: *Core, ctx: *Context) ![]const components.Resource {
                ctx.census = true;
                defer ctx.census = false;
                var count: std.array_hash_map.String(struct { usize, components.Resource }) = .empty;
                for (try h.joined.listComponents(.resource, ctx)) |resource| {
                    if ((resource.skill orelse continue).skill == null) continue;
                    const entry = try count.getOrPut(ctx.arena, resource.info.uri);
                    entry.value_ptr.* = .{ if (entry.found_existing) entry.value_ptr[0] + 1 else 1, resource };
                }
                var out: std.ArrayList(components.Resource) = .empty;
                for (count.values()) |one| {
                    if (one[0] == 1)
                        try out.append(ctx.arena, one[1])
                    else
                        log.warn("{s} is on {d} servers, so it is not offered as a skill", .{ one[1].info.uri, one[0] });
                }
                std.mem.sort(components.Resource, out.items, {}, struct {
                    fn less(_: void, a: components.Resource, b: components.Resource) bool {
                        return std.mem.lessThan(u8, a.info.uri, b.info.uri);
                    }
                }.less);
                return out.items;
            }

            /// The skill whose `SKILL.md` is `uri`, listed or not.
            fn skillAt(h: *Core, ctx: *Context, uri: []const u8, listed: *?[]const components.Resource) !?Published {
                var times: usize = 0;
                const found = found: {
                    ctx.census = true;
                    defer ctx.census = false;
                    const one = try h.joined.getComponent(.resource, ctx, uri, null) orelse return null;
                    if ((one.skill orelse return null).skill == null) return null;
                    for (try h.joined.listComponents(.resource, ctx)) |resource| {
                        if (eql(u8, resource.info.uri, uri) and resource.skill != null) times += 1;
                    }
                    break :found one;
                };
                return if (times > 1) null else h.publish(ctx, &found, listed);
            }

            // The Skills extension's methods (`mcp.skills.extension`).
            pub fn listSkills(h: *Core, req: *mcp.Request, params: schema.ListParams) !mcp.skills.ListSkillsResult {
                var ctx = h.context(req);
                const all = h.allSkills(&ctx) catch |err| return protocolFailure(req, &ctx, null, err);
                const some, const next = try pageOf(mcp.skills.Entry, req, all, params);
                return .{ .skills = some, .nextCursor = next, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            fn allSkills(h: *Core, ctx: *Context) ![]const mcp.skills.Entry {
                var listed: ?[]const components.Resource = null;
                var out: std.ArrayList(mcp.skills.Entry) = .empty;
                for (try h.skillFiles(ctx)) |*file| {
                    if (try h.publish(ctx, file, &listed)) |skill| try out.append(ctx.arena, skill.entry);
                }
                return out.items;
            }

            pub fn getSkill(h: *Core, req: *mcp.Request, params: mcp.skills.GetSkillParams) !mcp.skills.GetSkillResult {
                var ctx = h.context(req);
                var listed: ?[]const components.Resource = null;
                const skill = h.skillAt(&ctx, params.uri, &listed) catch |err| return protocolFailure(req, &ctx, null, err);
                return .{
                    .skill = (skill orelse return req.reject(.invalid_params, try ctx.print("Unknown skill URI: {s}", .{params.uri}))).entry,
                    .ttlMs = cache_ttl_ms,
                    .cacheScope = cache_scope,
                };
            }

            pub fn readDirectory(h: *Core, req: *mcp.Request, params: mcp.skills.ReadDirectoryParams) !mcp.skills.ReadDirectoryResult {
                var ctx = h.context(req);
                const files = h.filesNear(&ctx, params.uri) catch |err| return protocolFailure(req, &ctx, null, err);
                var children: std.ArrayList(schema.Resource) = .empty;
                var dirs: std.array_hash_map.String(void) = .empty;
                for (files) |file| {
                    if (eql(u8, file.uri, params.uri)) return noDirectory(req, "Not a directory", params.uri);
                    if (!mcp.skills.under(file.uri, params.uri)) continue;
                    const rest = file.uri[params.uri.len + 1 ..];
                    const slash = std.mem.indexOfScalar(u8, rest, '/') orelse {
                        try children.append(req.arena, file);
                        continue;
                    };
                    try dirs.put(req.arena, file.uri[0 .. params.uri.len + 1 + slash], {});
                }
                if (children.items.len + dirs.count() == 0) return noDirectory(req, "Resource not found", params.uri);
                if (params.cursor != null) return req.reject(.invalid_params, "Invalid cursor");
                for (dirs.keys()) |dir| try children.append(req.arena, .{
                    .uri = dir,
                    .name = try skills.percentDecode(req.arena, dir[params.uri.len + 1 ..]),
                    .mimeType = mcp.skills.directory_mime_type,
                });
                return .{ .resources = children.items };
            }

            fn noDirectory(req: *mcp.Request, message: []const u8, uri: []const u8) error{ Rejected, OutOfMemory } {
                return req.rejectWithData(.invalid_params, message, .{ .raw = try mcp.json_text.valueAlloc(req.arena, .{ .uri = uri }, .{}) });
            }

            /// The files of every skill the caller may use that is in `uri`,
            /// or that `uri` is in.
            fn filesNear(h: *Core, ctx: *Context, uri: []const u8) ![]const schema.Resource {
                var listed: ?[]const components.Resource = null;
                var files: std.array_hash_map.String(schema.Resource) = .empty;
                const add = struct {
                    fn add(arena: Allocator, to: *@TypeOf(files), skill: ?Published) !void {
                        for ((skill orelse return).files) |file| try to.put(arena, file.uri, file);
                    }
                }.add;
                for (try h.skillFiles(ctx)) |*file| {
                    if (mcp.skills.under(file.info.uri, uri)) try add(ctx.arena, &files, try h.publish(ctx, file, &listed));
                }
                // Those that are not listed: the app's own, and any around `uri`.
                if (has_skills) for ((try h.catalog(ctx)).skills.items) |*skill| {
                    if (!skill.listed and mcp.skills.under(skill.uri, uri)) try add(ctx.arena, &files, try h.skillAt(ctx, skill.uri, &listed));
                };
                var above: ?[]const u8 = uri;
                while (above) |dir| : (above = mcp.skills.parentOf(dir)) {
                    const at = try std.mem.concat(ctx.arena, u8, &.{ dir, "/" ++ mcp.skills.skill_file });
                    if (!files.contains(at)) try add(ctx.arena, &files, try h.skillAt(ctx, at, &listed));
                }
                return files.values();
            }

            fn ExtensionServe(comptime index: usize) type {
                const ext = custom_extensions[index];
                return struct {
                    fn serve(h: *Core, req: *mcp.Request) !schema.Json {
                        inline for (ext.methods, ext.app_methods) |wire, method| {
                            if (eql(u8, req.method, wire.name)) return h.runMethod(method, req);
                        }
                        return req.reject(.method_not_found, "Method not found");
                    }
                };
            }

            /// The check function of event type `name`: decodes the
            /// subscription's arguments, runs the reader, and lets the
            /// payload's `forSubscription` decide what this subscriber gets.
            fn EventCheck(comptime name: []const u8, comptime o: EventOptions) type {
                const T = o.payload;
                const Args = EventArgs(T);
                return struct {
                    fn check(ectx: *events.Context, arguments: ?json.ObjectMap, cursor: ?[]const u8) anyerror!events.Batch {
                        const h: *Core = @ptrCast(@alignCast(ectx.event.state.?));
                        const req = ectx.req;
                        const given: json.Value = .{ .object = arguments orelse .empty };
                        const args = if (Args == void) {
                            if (given.object.count() > 0) return req.reject(.invalid_params, try std.fmt.allocPrint(req.arena, "{s} takes no arguments", .{name}));
                        } else try decodeArgs(Args, req, given, "Invalid arguments for event " ++ name);
                        const Poll = EventPoll(T);
                        if (comptime Signature(App, o.read).Args != Poll) @compileError("event reader " ++ o.read ++ " must take a fastmcp.EventPoll(" ++ @typeName(T) ++ ")");
                        var ctx: Context = .{ .request = req, .arena = req.arena, .io = req.io };
                        const poll: Poll = .{
                            .arguments = args,
                            .cursor = cursor,
                            .max_age_ms = ectx.max_age_ms,
                            .max_events = ectx.max_events,
                        };
                        const batch: EventBatch(T) = h.invoke(o.read, &ctx, poll) catch |err| return protocolFailure(req, &ctx, null, err);
                        var occurrences: std.ArrayList(events.Occurrence) = .empty;
                        for (batch.events) |event| {
                            const data: T = if (comptime Args != void) T.forSubscription(event.data, args) orelse continue else event.data;
                            if (try nonFinite(req.arena, data)) |found| return req.reject(.internal_error, try found.message(req.arena, "Event"));
                            try occurrences.append(req.arena, .{
                                .event_id = event.event_id,
                                .timestamp = event.timestamp,
                                .data = .{ .raw = try mcp.json_text.valueAlloc(req.arena, data, .{}) },
                                .meta = event.meta,
                            });
                        }
                        return .{
                            .events = occurrences.items,
                            .cursor = batch.cursor,
                            .truncated = batch.truncated,
                            .has_more = batch.has_more,
                            .next_poll_ms = batch.next_poll_ms,
                        };
                    }
                };
            }

            fn runMethod(h: *Core, comptime method: []const u8, req: *mcp.Request) !schema.Json {
                const sig = Signature(App, method);
                var ctx: Context = .{ .request = req, .arena = req.arena, .io = req.io };
                const params: json.Value = .{ .object = req.params orelse .empty };
                const args = try decodeArgs(sig.Args, req, params, "Invalid params");
                const value = h.invoke(method, &ctx, args) catch |err| return protocolFailure(req, &ctx, null, err);
                const R = sig.Result;
                if (R == schema.Json) return value;
                if (R == void) return .{ .raw = "{}" };
                if (comptime !zschema.isObject(R)) @compileError("extension method " ++ method ++ " must return a struct, schema.Json or void");
                if (try nonFinite(req.arena, value)) |found| return req.reject(.internal_error, try found.message(req.arena, "Result"));
                return .{ .raw = try mcp.json_text.valueAlloc(req.arena, value, .{}) };
            }

            pub fn listTools(h: *Core, req: *mcp.Request, params: schema.ListParams) !schema.ListToolsResult {
                const page, const next = try h.list(.tool, req, params);
                return .{ .tools = page, .nextCursor = next, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            /// The tool itself, whatever middleware hides from the list.
            pub fn getTool(h: *Core, req: *mcp.Request, name: []const u8) !?schema.Tool {
                var ctx = h.context(req);
                return switch (h.find(.tool, &ctx, name, wanted(&ctx)) catch |err| return protocolFailure(req, &ctx, null, err)) {
                    .found => |tool| tool.info,
                    .hidden, .none => null,
                };
            }

            pub fn callTool(h: *Core, req: *mcp.Request, params: schema.CallToolParams) !mcp.ToolOutcome {
                var ctx = h.context(req);
                return h.through(.call_tool, serveTool, &ctx, params) catch |err| {
                    if (err == error.InputRequired) if (try ctx.inputRequired()) |asked| return .{ .input_required = asked };
                    try blame(&ctx, "calling tool", params.name);
                    return .{ .complete = try failedTool(req.arena, &ctx, err) };
                };
            }

            fn serveTool(h: *Core, ctx: *Context, params: schema.CallToolParams) anyerror!mcp.ToolOutcome {
                return switch (try h.find(.tool, ctx, params.name, wanted(ctx))) {
                    .found => |tool| tool.handler.run(ctx, params) catch |err| {
                        try blame(ctx, "calling tool", params.name);
                        return err;
                    },
                    .hidden, .none => ctx.reject(.invalid_params, try ctx.print("Unknown tool: '{s}'", .{params.name})),
                };
            }

            fn ToolMethod(comptime method: []const u8, comptime name: []const u8, comptime mode: TaskMode) type {
                return struct {
                    fn run(ptr: *anyopaque, ctx: *Context, params: schema.CallToolParams) anyerror!mcp.ToolOutcome {
                        const core: *Core = @ptrCast(@alignCast(ptr));
                        return core.runTool(method, name, mode, ctx, params);
                    }
                };
            }

            /// A tool call: run here, or (`ToolOptions.task`, for a client
            /// that declared the tasks extension) started as a background
            /// task once its arguments check out.
            fn runTool(
                h: *Core,
                comptime method: []const u8,
                comptime name: []const u8,
                comptime mode: TaskMode,
                ctx: *Context,
                params: schema.CallToolParams,
            ) anyerror!mcp.ToolOutcome {
                const sig = Signature(App, method);
                const req = ctx.request.?;
                var arguments = params.arguments orelse json.Value{ .object = .empty };
                if (!strict_input) arguments = try arguments_mod.forType(sig.Args, req.arena, arguments);
                if (try inputProblem(sig.Args, req, arguments)) |problem| {
                    try ctx.invalidArguments(.{ .tool = name, .path = problem.path, .message = problem.message });
                    return error.InvalidArguments;
                }
                // Arguments the schema check let through but that do not
                // decode are a tool execution error, as the spec has it for
                // invalid arguments: the model can read and retry.
                const args = decodeArgs(sig.Args, req, arguments, "") catch |err| switch (err) {
                    error.OutOfMemory => |e| return e,
                    error.Rejected => {
                        req.rejection = null;
                        ctx.failure = "Invalid arguments for tool " ++ name ++ ": arguments do not match the tool's input schema";
                        return error.InvalidArguments;
                    },
                };
                if (mode != .forbidden) {
                    if (ctx.tasks) |manager| if (mcp.tasks.declared(req.client_capabilities)) {
                        const job: TaskJob = .{ .core = h, .hub = req.hub };
                        return manager.start(req, params, .required, TaskRun(method, name).run, job);
                    };
                    if (mode == .required) return req.rejectWithData(.missing_required_client_capability, "Missing required client capability", .{ .raw = mcp.tasks.required_capability_data });
                }
                const limit = comptime coerce(ToolOptions, @field(tools, method)).timeout_ms;
                const value = (if (limit) |ms| h.invokeWithin(method, name, ms, ctx, args) else h.invoke(method, ctx, args)) catch |err| {
                    // An answer like any other to the middleware, not a failure.
                    if (err == error.InputRequired) if (try ctx.inputRequired()) |asked| return .{ .input_required = asked };
                    return err;
                };
                return switch (try toolResult(sig.Result, req.arena, value)) {
                    inline else => |r, tag| @unionInit(mcp.ToolOutcome, @tagName(tag), r),
                };
            }

            /// What a background task needs of the server: copied into the
            /// task, so it must outlive it (the server does, until `deinit`
            /// waits for every task).
            const TaskJob = struct {
                core: *Core,
                hub: ?*mcp.hub.Hub,
            };

            /// Tool `method` as a background task: the arguments were
            /// checked when the call came in; its errors end the task as
            /// they would end a call (an `isError` result), except
            /// `ctx.reject`, which fails it.
            fn TaskRun(comptime method: []const u8, comptime name: []const u8) type {
                return struct {
                    fn run(job: TaskJob, task: *mcp.tasks.Context) !schema.CallToolResult {
                        const sig = Signature(App, method);
                        var ctx: Context = .{ .request = null, .task = task, .hub = job.hub, .here = &job.core.here, .arena = task.arena, .io = task.io };
                        var arguments = task.params.arguments orelse json.Value{ .object = .empty };
                        if (!strict_input) arguments = try arguments_mod.forType(sig.Args, task.arena, arguments);
                        const args: sig.Args = if (@typeInfo(sig.Args).@"struct".field_names.len == 0) .{} else mcp.json_decode.fromValue(
                            sig.Args,
                            task.arena,
                            try withNulls(sig.Args, task.arena, arguments),
                            .{ .ignore_unknown_fields = true },
                        ) catch |err| switch (err) {
                            error.OutOfMemory => |e| return e,
                            else => return task.reject(.invalid_params, "Invalid arguments for tool " ++ name),
                        };
                        const value = job.core.invoke(method, &ctx, args) catch |err| {
                            const e: anyerror = err;
                            if (e == error.InputRequired) return task.reject(.internal_error, "a background task asks with ctx.elicit, which waits; it cannot stop for input");
                            try blame(&ctx, "calling tool", name);
                            return failedTool(task.arena, &ctx, e);
                        };
                        return switch (try toolResult(sig.Result, task.arena, value)) {
                            .complete => |c| c,
                            .input_required => task.reject(.internal_error, "a background task cannot answer input_required"),
                        };
                    }
                };
            }

            /// `invoke` for a tool with `ToolOptions.timeout_ms`.
            fn invokeWithin(h: *Core, comptime method: []const u8, comptime name: []const u8, comptime limit_ms: u64, ctx: *Context, args: Signature(App, method).Args) anyerror!Signature(App, method).Result {
                const Race = union(enum) { done: anyerror!Signature(App, method).Result, late: Io.Cancelable!void };
                const Call = struct {
                    fn run(core: *Core, c: *Context, a: Signature(App, method).Args) anyerror!Signature(App, method).Result {
                        return core.invoke(method, c, a);
                    }
                };
                // A retry starts afresh.
                ctx.late.store(false, .release);
                ctx.overdue = null;
                const limit: Io.Duration = .fromMilliseconds(limit_ms);
                var buffer: [2]Race = undefined;
                var race: Io.Select(Race) = .init(ctx.io, &buffer);
                defer race.cancelDiscard();
                try race.concurrent(.late, Io.sleep, .{ ctx.io, limit, .awake });
                try race.concurrent(.done, Call.run, .{ h, ctx, args });
                switch (try race.await()) {
                    .done => |result| return result,
                    .late => |slept| try slept,
                }
                ctx.late.store(true, .release);
                race.cancelDiscard();
                log.warn("tool {s} timed out after {d} ms", .{ name, limit_ms });
                ctx.failure = null;
                ctx.pending = null;
                ctx.overdue = comptime std.fmt.comptimePrint("Tool '{s}' execution timed out after {d}s", .{ name, @as(f64, @floatFromInt(limit_ms)) / 1000 });
                return error.Timeout;
            }

            fn RouteMethod(comptime method: []const u8) type {
                return struct {
                    fn run(ptr: *anyopaque, request: *HttpRequest) anyerror!HttpResponse {
                        const core: *Core = @ptrCast(@alignCast(ptr));
                        if (!@hasDecl(App, method)) @compileError(@typeName(App) ++ " has no pub method " ++ method ++ " for .routes");
                        const f = @field(App, method);
                        var call: std.meta.ArgsTuple(@TypeOf(f)) = undefined;
                        inline for (@typeInfo(@TypeOf(f)).@"fn".param_types, 0..) |P, i| {
                            call[i] = switch (P.?) {
                                *App, *const App => core.app,
                                *HttpRequest => request,
                                else => @compileError("route " ++ method ++ " takes the app and a *fastmcp.HttpRequest, not " ++ @typeName(P.?)),
                            };
                        }
                        return @call(.auto, f, call);
                    }
                };
            }

            pub fn complete(h: *Core, req: *mcp.Request, params: schema.CompleteParams) !schema.CompleteResult {
                const method = completion orelse return req.reject(.method_not_found, "Method not found");
                const invalid = "Invalid params";
                if (params.ref != .object) return req.reject(.invalid_params, invalid);
                const of = params.ref.object.get("type") orelse .null;
                if (of != .string) return req.reject(.invalid_params, invalid);
                const prompt = eql(u8, of.string, "ref/prompt");
                if (!prompt and !eql(u8, of.string, "ref/resource")) return req.reject(.invalid_params, invalid);
                const id = params.ref.object.get(if (prompt) "name" else "uri") orelse .null;
                if (id != .string) return req.reject(.invalid_params, invalid);

                var ctx = h.context(req);
                const none: schema.CompleteResult = .{ .completion = .{ .values = &.{} } };
                const seen = if (prompt) try h.find(.prompt, &ctx, id.string, null) == .found else try h.seesTemplate(&ctx, id.string);
                if (!seen) return none;

                const chosen = if (params.context) |c| c.arguments else null;
                const answer = h.invoke(method, &ctx, .{
                    .of = if (prompt) .{ .prompt = id.string } else .{ .resource = id.string },
                    .argument = params.argument.name,
                    .value = params.argument.value,
                    .chosen = if (chosen) |c| if (c == .object) c.object else null else null,
                }) catch |err| switch (@as(anyerror, err)) {
                    error.OutOfMemory, error.Rejected => |e| return e,
                    else => |e| {
                        log.warn("completing {s} failed: {s}", .{ params.argument.name, ctx.errorMessage(e) });
                        return req.reject(.internal_error, "Internal server error");
                    },
                };
                const given: Completion = completionOf(answer) orelse return none;
                const cut = given.values.len > Completion.max_values;
                return .{ .completion = .{
                    .values = given.values[0..@min(given.values.len, Completion.max_values)],
                    .total = given.total orelse if (cut) given.values.len else null,
                    .hasMore = if (cut) true else given.has_more,
                } };
            }

            fn completionOf(answer: anytype) ?Completion {
                return switch (@TypeOf(answer)) {
                    Completion => answer,
                    []const []const u8, [][]const u8 => .{ .values = answer },
                    ?Completion, ?[]const []const u8, ?[][]const u8 => completionOf(answer orelse return null),
                    else => |T| @compileError(".completion must return []const []const u8 or a fastmcp.Completion, not " ++ @typeName(T)),
                };
            }

            /// Whether clients are shown template `id`, or one that `id` fits.
            fn seesTemplate(h: *Core, ctx: *Context, id: []const u8) anyerror!bool {
                for (try ServeList(.template).serve(h, ctx, {})) |t| if (eql(u8, t.id(), id)) return true;
                return try h.find(.template, ctx, id, null) == .found;
            }

            pub fn listResources(h: *Core, req: *mcp.Request, params: schema.ListParams) !schema.ListResourcesResult {
                const page, const next = try h.list(.resource, req, params);
                return .{ .resources = page, .nextCursor = next, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            pub fn listResourceTemplates(h: *Core, req: *mcp.Request, params: schema.ListParams) !schema.ListResourceTemplatesResult {
                const page, const next = try h.list(.template, req, params);
                return .{ .resourceTemplates = page, .nextCursor = next, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            pub fn readResource(h: *Core, req: *mcp.Request, params: schema.ReadResourceParams) !schema.ReadResourceResult {
                var ctx = h.context(req);
                return h.through(.read_resource, serveResource, &ctx, params) catch |err| return protocolFailure(req, &ctx, "Error reading resource", err);
            }

            fn serveResource(h: *Core, ctx: *Context, params: schema.ReadResourceParams) anyerror!schema.ReadResourceResult {
                const handler = switch (try h.find(.resource, ctx, params.uri, wanted(ctx))) {
                    .found => |resource| resource.handler,
                    // A template that fits must not answer for what is hidden.
                    .hidden => return h.noResource(ctx, params.uri),
                    .none => switch (try h.find(.template, ctx, params.uri, wanted(ctx))) {
                        .found => |template| components.Handler(.resource){ .ptr = template.handler.ptr, .runFn = template.handler.runFn },
                        .hidden, .none => return h.noResource(ctx, params.uri),
                    },
                };
                return handler.run(ctx, params) catch |err| {
                    try blame(ctx, "reading resource", params.uri);
                    return err;
                };
            }

            fn ResourceMethod(comptime method: []const u8, comptime of: ResourceKind) type {
                return struct {
                    fn run(ptr: *anyopaque, ctx: *Context, params: schema.ReadResourceParams) anyerror!schema.ReadResourceResult {
                        const core: *Core = @ptrCast(@alignCast(ptr));
                        if (of == .fixed) return core.runResource(method, ctx, params.uri, .{});
                        const template = coerce(ResourceOptions, @field(resources, method)).uri;
                        const matched = try components.matchTemplate(ctx.arena, template, params.uri) orelse return core.noResource(ctx, params.uri);
                        return core.runResource(method, ctx, params.uri, matched);
                    }
                };
            }

            fn runResource(h: *Core, comptime method: []const u8, ctx: *Context, uri: []const u8, matched: anytype) anyerror!schema.ReadResourceResult {
                const sig = Signature(App, method);
                const options = coerce(ResourceOptions, @field(resources, method));
                const req = ctx.request.?;
                var args: sig.Args = undefined;
                if (@TypeOf(matched) == mcp.uri_template.Match) {
                    var object: json.ObjectMap = .empty;
                    for (matched.bindings) |b| switch (b.value) {
                        .string => |s| try object.put(req.arena, b.name, .{ .string = s }),
                        else => {},
                    };
                    args = try decodeArgs(sig.Args, req, .{ .object = object }, "the URI does not fit the resource's arguments");
                } else args = .{};
                const value = try h.invoke(method, ctx, args);
                const R = sig.Result;
                if (R == schema.ReadResourceResult) return value;
                const mime = options.mime_type orelse defaultMime(R);
                if (comptime !isString(R)) if (try nonFinite(req.arena, value)) |found|
                    return req.reject(.internal_error, try found.message(req.arena, "Resource"));
                const text = if (comptime isString(R)) value else try mcp.json_text.valueAlloc(req.arena, value, .{});
                return .{ .contents = try req.arena.dupe(schema.ResourceContents, &.{.{ .text = .{
                    .uri = uri,
                    .mimeType = mime,
                    .text = text,
                } }}) };
            }

            pub fn listPrompts(h: *Core, req: *mcp.Request, params: schema.ListParams) !schema.ListPromptsResult {
                const page, const next = try h.list(.prompt, req, params);
                return .{ .prompts = page, .nextCursor = next, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            pub fn getPrompt(h: *Core, req: *mcp.Request, params: schema.GetPromptParams) !schema.GetPromptResult {
                var ctx = h.context(req);
                return h.through(.get_prompt, servePrompt, &ctx, params) catch |err| return protocolFailure(req, &ctx, "Error rendering prompt", err);
            }

            fn servePrompt(h: *Core, ctx: *Context, params: schema.GetPromptParams) anyerror!schema.GetPromptResult {
                return switch (try h.find(.prompt, ctx, params.name, wanted(ctx))) {
                    .found => |prompt| prompt.handler.run(ctx, params) catch |err| {
                        try blame(ctx, "rendering prompt", params.name);
                        return err;
                    },
                    .hidden, .none => ctx.reject(.invalid_params, try ctx.print("Unknown prompt: '{s}'", .{params.name})),
                };
            }

            fn PromptMethod(comptime method: []const u8, comptime description: ?[]const u8) type {
                return struct {
                    fn run(ptr: *anyopaque, ctx: *Context, params: schema.GetPromptParams) anyerror!schema.GetPromptResult {
                        const core: *Core = @ptrCast(@alignCast(ptr));
                        const sig = Signature(App, method);
                        const req = ctx.request.?;
                        if (try missingArguments(sig.Args, ctx.arena, params.arguments)) |names|
                            return req.reject(.invalid_params, try ctx.print("Missing required arguments: {s}", .{names}));
                        const args = try decodeArgs(sig.Args, req, params.arguments, "arguments do not match the prompt");
                        const value = try core.invoke(method, ctx, args);
                        const R = sig.Result;
                        if (R == schema.GetPromptResult) return value;
                        if (R == []const schema.PromptMessage) return .{ .description = description, .messages = value };
                        if (comptime !isString(R)) @compileError("prompt " ++ method ++ " must return a string, []const schema.PromptMessage or schema.GetPromptResult");
                        return .{
                            .description = description,
                            .messages = try ctx.arena.dupe(schema.PromptMessage, &.{.{ .role = .user, .content = .fromText(value) }}),
                        };
                    }
                };
            }

            /// Calls method `method` of the app with whichever of the app,
            /// the context and the arguments it takes.
            fn invoke(h: *Core, comptime method: []const u8, ctx: *Context, args: Signature(App, method).Args) anyerror!Signature(App, method).Result {
                const f = @field(App, method);
                const F = @TypeOf(f);
                var call: std.meta.ArgsTuple(F) = undefined;
                inline for (@typeInfo(F).@"fn".param_types, 0..) |P, i| {
                    switch (comptime paramRole(App, P.?)) {
                        .app => call[i] = h.app,
                        .context => call[i] = ctx,
                        .args => call[i] = args,
                    }
                }
                return @call(.auto, f, call);
            }
        };
    };
}

/// The subscription arguments of payload `T`: the second parameter of its
/// `forSubscription`, or `void` when it has none.
fn EventArgs(comptime T: type) type {
    if (!@hasDecl(T, "forSubscription")) return void;
    const info = @typeInfo(@TypeOf(T.forSubscription)).@"fn";
    if (info.param_types.len != 2 or info.param_types[0] != T or info.return_type != ?T or @typeInfo(info.param_types[1].?) != .@"struct")
        @compileError(@typeName(T) ++ ".forSubscription must be fn (" ++ @typeName(T) ++ ", args: struct {...}) ?" ++ @typeName(T));
    return info.param_types[1].?;
}

/// A tuple of pointers to the fields `names` of the app.
fn MiddlewareOf(comptime App: type, comptime names: anytype) type {
    var types: [names.len]type = undefined;
    for (names, &types) |name, *P| {
        if (!@hasField(App, name)) @compileError(@typeName(App) ++ " has no field " ++ name ++ " for .middleware");
        P.* = *@FieldType(App, name);
    }
    return @Tuple(&types);
}

/// The servers `.mount` names, or `void` for what is already a provider.
fn ChildrenOf(comptime App: type, comptime given: anytype) type {
    const names = @typeInfo(@TypeOf(given)).@"struct".field_names;
    var types: [names.len]type = undefined;
    for (names, &types) |name, *T| {
        if (!@hasField(App, name)) @compileError(@typeName(App) ++ " has no field " ++ name ++ " for .mount");
        const entry = @field(given, name);
        if (!@hasField(@TypeOf(entry), "server")) {
            T.* = void;
            continue;
        }
        T.* = entry.server.Handler;
        const F = @FieldType(App, name);
        const Field = if (@typeInfo(F) == .pointer) @typeInfo(F).pointer.child else F;
        if (Field != T.*.AppType) @compileError(@typeName(App) ++ "." ++ name ++ " must be the " ++ @typeName(T.*.AppType) ++ " that the server mounted there serves");
    }
    return @Tuple(&types);
}

/// An entry of `.mount` as `MountOptions`.
fn mountOptions(comptime given: anytype) MountOptions {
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

/// The required arguments of a prompt that `given` lacks, as python FastMCP
/// writes them (`{'a', 'b'}`), or null.
fn missingArguments(comptime Args: type, arena: Allocator, given: ?json.Value) Allocator.Error!?[]const u8 {
    const s = @typeInfo(Args).@"struct";
    var out: std.ArrayList(u8) = .empty;
    inline for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| if (F == []const u8 and attrs.default_value_ptr == null) {
        const has = if (given) |g| g == .object and g.object.contains(name) else false;
        if (!has) try out.print(arena, "{s}'{s}'", .{ if (out.items.len == 0) "{" else ", ", name });
    };
    if (out.items.len == 0) return null;
    try out.append(arena, '}');
    return out.items;
}

fn checkLoader(comptime App: type, comptime name: []const u8) void {
    if (!@hasDecl(App, name)) @compileError(@typeName(App) ++ " has no pub method " ++ name ++ " for .load_skills");
    const info = @typeInfo(@TypeOf(@field(App, name))).@"fn";
    const want = [_]type{ *App, *Context, *skills.Catalog };
    const ok = info.param_types.len == 3 and for (info.param_types, want) |P, W| {
        if (P != W) break false;
    } else true;
    if (!ok) @compileError(".load_skills " ++ name ++ " must be fn (*App, *fastmcp.Context, *fastmcp.skills.Catalog) !void");
}

/// `.skills` as a slice of `Skill`: `&.{...}` or a tuple of them.
fn skillsOf(comptime value: anytype) []const Skill {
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

/// What the client is told of `err`, with `ctx.blame` set.
fn failureMessage(arena: Allocator, ctx: *const Context, err: anyerror) Allocator.Error![]const u8 {
    if (err == error.ToolFailed or err == error.InvalidArguments) if (ctx.failure) |text| return text;
    const b = ctx.blame.?;
    const why = if (err == error.Timeout) ctx.overdue orelse @errorName(err) else @errorName(err);
    return if (b.masked) b.text else std.fmt.allocPrint(arena, "{s}: {s}", .{ b.text, why });
}

/// A failed tool's `isError` result: `ctx.fail`'s message, or the error's
/// name. Out of memory, rejections and cancellation stay errors.
fn failedTool(arena: Allocator, ctx: *Context, err: anyerror) error{ OutOfMemory, Rejected, Canceled }!schema.CallToolResult {
    if (err == error.OutOfMemory) return error.OutOfMemory;
    if (err == error.Rejected) return error.Rejected;
    if (err == error.Canceled) return error.Canceled;
    return .{
        .content = try arena.dupe(schema.Content, &.{.fromText(try failureMessage(arena, ctx, err))}),
        .isError = true,
    };
}

/// A request other than a tool call that failed: a JSON-RPC error, since
/// there is no `isError` for it. `doing` is for an error from outside any
/// component, such as middleware.
fn protocolFailure(req: *mcp.Request, ctx: *Context, doing: ?[]const u8, err: anyerror) error{ Rejected, OutOfMemory } {
    if (err == error.OutOfMemory) return error.OutOfMemory;
    if (err == error.Rejected) return error.Rejected;
    if (err == error.InputRequired) {
        log.warn("{s}: ctx.elicit is for tools", .{req.method});
        return req.reject(.internal_error, "elicitation is only supported in tools");
    }
    if (ctx.blame == null) ctx.blame = .{ .text = doing orelse "failed", .masked = false };
    return req.reject(.internal_error, try failureMessage(req.arena, ctx, err));
}

/// Why `instance` does not match the derived schema `schema_text`, as
/// `mcp` words it, or null when it does.
fn inputProblem(comptime Args: type, req: *mcp.Request, instance: json.Value) error{ OutOfMemory, Rejected }!?struct { path: []const u8, message: []const u8 } {
    const arena = req.arena;
    const failure = zschema.Checker(Args, input_options).validate(arena, instance) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        error.TooDeep => return .{ .path = "", .message = "value is nested too deeply to validate" },
        error.PatternTooExpensive => return .{ .path = "", .message = "value is too expensive to match against a pattern" },
        // A `pattern` or `$ref` from the type's own `json_schema` metadata
        // that cannot be applied: the server's fault, not the caller's.
        error.UnresolvedRef, error.UnsupportedPattern, error.InvalidSchema => return req.reject(.internal_error, "the tool's input schema cannot be applied"),
    };
    const f = failure orelse return null;
    return .{ .path = f.instance_path, .message = f.message };
}

/// A form's `content` without the optional fields sent as `null`. A form
/// cannot say that a value may be null, but it means the same as leaving
/// the field out.
fn withoutNulls(comptime T: type, arena: Allocator, content: json.Value) Allocator.Error!json.Value {
    var object = try content.object.clone(arena);
    const s = @typeInfo(T).@"struct";
    inline for (s.field_names, s.field_types) |name, F| if (@typeInfo(F) == .optional) {
        if (object.get(name)) |member| if (member == .null) {
            _ = object.orderedRemove(name);
        };
    };
    return .{ .object = object };
}

/// Whether `content` is valid against `form`, a schema from `zschema`.
/// Only running out of memory is an error, so that callers with explicit
/// error sets do not inherit the validator's.
fn fits(arena: Allocator, form: []const u8, content: json.Value) Allocator.Error!bool {
    const parsed = json.parseFromSliceLeaky(json.Value, arena, form, .{}) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        else => unreachable, // generated from a type
    };
    const failure = zschema.validate(arena, parsed, content, .{}) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        // Nested too deeply, or a form this validator cannot apply.
        else => return false,
    };
    return failure == null;
}

/// Decodes `value` (a JSON object, or absent) into `Args`, already checked
/// against the schema by the server for tools.
fn decodeArgs(comptime Args: type, req: *mcp.Request, value: ?json.Value, comptime mismatch: []const u8) !Args {
    if (@typeInfo(Args).@"struct".field_names.len == 0) return .{};
    const v = try withNulls(Args, req.arena, value orelse json.Value{ .object = .empty });
    return mcp.json_decode.fromValue(Args, req.arena, v, .{ .ignore_unknown_fields = true }) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        else => return req.reject(.invalid_params, mismatch),
    };
}

/// `value` with an explicit `null` for every `?T` field without a default
/// that it leaves out, at any depth. The schema does not require those
/// fields, but `std.json` only fills in absent fields that have a default.
/// Objects and arrays on the way to such a field are copied into `arena`;
/// `value` itself is not changed.
fn withNulls(comptime T: type, arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    if (comptime !hasBareOptional(T)) return value;
    switch (@typeInfo(T)) {
        .optional => |o| return if (value == .null) value else withNulls(o.child, arena, value),
        .pointer => |p| return items(p.child, arena, value),
        .array => |a| return items(a.child, arena, value),
        .@"struct" => |s| {
            if (value != .object) return value;
            var object = try value.object.clone(arena);
            inline for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| {
                if (object.getPtr(name)) |member| {
                    member.* = try withNulls(F, arena, member.*);
                } else if (@typeInfo(F) == .optional and attrs.default_value_ptr == null) {
                    try object.put(arena, name, .null);
                }
            }
            return .{ .object = object };
        },
        else => comptime unreachable,
    }
}

fn items(comptime T: type, arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    if (value != .array) return value;
    var array: json.Array = try .initCapacity(arena, value.array.items.len);
    for (value.array.items) |item| array.appendAssumeCapacity(try withNulls(T, arena, item));
    return .{ .array = array };
}

/// Whether `T` has, at any depth, a `?T` struct field with no default.
fn hasBareOptional(comptime T: type) bool {
    if (T == json.Value or isString(T)) return false;
    return switch (@typeInfo(T)) {
        .optional => |o| hasBareOptional(o.child),
        .pointer => |p| p.size == .slice and hasBareOptional(p.child),
        .array => |a| hasBareOptional(a.child),
        .@"struct" => |s| for (s.field_types, s.field_attrs) |F, attrs| {
            if (@typeInfo(F) == .optional and attrs.default_value_ptr == null) break true;
            if (hasBareOptional(F)) break true;
        } else false,
        else => false,
    };
}

const ParamRole = enum { app, context, args };

fn paramRole(comptime App: type, comptime P: type) ParamRole {
    if (P == *App or P == *const App) return .app;
    if (P == *Context) return .context;
    if (@typeInfo(P) == .@"struct") return .args;
    @compileError("unsupported parameter type " ++ @typeName(P) ++ ": expected *App, *fastmcp.Context or an argument struct");
}

/// What a method of `App` takes and returns.
fn Signature(comptime App: type, comptime method: []const u8) type {
    if (!@hasDecl(App, method)) @compileError(@typeName(App) ++ " has no pub method " ++ method);
    const F = @TypeOf(@field(App, method));
    const info = @typeInfo(F).@"fn";
    var args_type: type = struct {};
    var seen_args = false;
    for (info.param_types) |P| {
        const T = P orelse @compileError(method ++ ": generic parameters are not supported");
        if (paramRole(App, T) == .args) {
            if (seen_args) @compileError(method ++ ": only one argument struct is allowed");
            seen_args = true;
            args_type = T;
        }
    }
    const Ret = info.return_type orelse @compileError(method ++ ": generic return types are not supported");
    const Res = switch (@typeInfo(Ret)) {
        .error_union => |eu| eu.payload,
        else => Ret,
    };
    const FinalArgs = args_type;
    return struct {
        pub const Args = FinalArgs;
        pub const Return = Ret;
        pub const Result = Res;
    };
}

/// `value` (typically an anonymous struct literal from a spec) as a `T`,
/// field by field, so nested literals coerce too.
fn coerce(comptime T: type, comptime value: anytype) T {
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
                    attrs.defaultValue(F) orelse @compileError("missing field " ++ name ++ " of " ++ @typeName(T));
            }
            inline for (@typeInfo(V).@"struct".field_names) |name| {
                if (!@hasField(T, name)) @compileError(@typeName(T) ++ " has no field " ++ name);
            }
            return out;
        },
        else => {},
    }
    return value;
}

fn isString(comptime T: type) bool {
    return T == []const u8 or T == []u8 or T == [:0]const u8 or T == [:0]u8;
}

/// Whether a tool returning `R` reports `structuredContent`.
fn structured(comptime R: type) bool {
    return !(R == void or R == []const schema.Content or
        R == schema.CallToolResult or R == schema.Outcome(schema.CallToolResult));
}

fn outputSchema(comptime R: type) []const u8 {
    if (zschema.isObject(R)) return zschema.schemaOf(R, input_options);
    return "{\"type\":\"object\",\"properties\":{\"result\":" ++ zschema.schemaOf(R, input_options) ++
        "},\"required\":[\"result\"],\"x-fastmcp-wrap-result\":true}";
}

fn defaultMime(comptime R: type) []const u8 {
    return if (isString(R)) "text/plain" else "application/json";
}

/// Says that `structuredContent` is the value inside `{"result": ...}`, so
/// that python FastMCP's client takes it out again.
const wrapped_meta = "{\"fastmcp\":{\"wrap_result\":true}}";

fn toolResult(comptime R: type, arena: Allocator, value: R) !schema.Outcome(schema.CallToolResult) {
    if (R == schema.Outcome(schema.CallToolResult)) return value;
    if (R == schema.CallToolResult) return .{ .complete = value };
    if (R == void) return .{ .complete = .{ .content = &.{} } };
    if (R == []const schema.Content) return .{ .complete = .{ .content = value } };
    // A string is its own text, and `{"result": ...}` in structuredContent
    // beside it, as python FastMCP sends for a `str` return.
    if (comptime isString(R)) return .{ .complete = .{
        .content = try arena.dupe(schema.Content, &.{.fromText(value)}),
        .structuredContent = .{ .raw = try mcp.json_text.valueAlloc(arena, .{ .result = value }, .{}) },
        ._meta = .{ .raw = wrapped_meta },
    } };
    if (try nonFinite(arena, value)) |found| return .{ .complete = .{
        .content = try arena.dupe(schema.Content, &.{.fromText(try found.message(arena, "Tool result"))}),
        .isError = true,
    } };
    // The text is the value itself; only structuredContent wraps a
    // non-object, as python FastMCP does.
    const text = try mcp.json_text.valueAlloc(arena, value, .{});
    const structured_text = if (comptime zschema.isObject(R))
        text
    else
        try mcp.json_text.valueAlloc(arena, .{ .result = value }, .{});
    return .{ .complete = .{
        .content = try arena.dupe(schema.Content, &.{.fromText(text)}),
        .structuredContent = .{ .raw = structured_text },
        ._meta = if (comptime zschema.isObject(R)) null else .{ .raw = wrapped_meta },
    } };
}

/// A NaN or infinity in a result, and where it is (`.a[0]`, below `$`).
const NonFinite = struct {
    value: f64,
    path: []const u8 = "",

    fn message(found: NonFinite, arena: Allocator, what: []const u8) Allocator.Error![]const u8 {
        return std.fmt.allocPrint(arena, "{s} contains a non-finite float ({d}) at ${s}; JSON cannot represent NaN or Infinity", .{ what, found.value, found.path });
    }

    fn under(found: NonFinite, arena: Allocator, comptime fmt: []const u8, args: anytype) Allocator.Error!NonFinite {
        return .{ .value = found.value, .path = try std.mem.concat(arena, u8, &.{ try std.fmt.allocPrint(arena, fmt, args), found.path }) };
    }
};

/// The first float in `value` that JSON cannot represent. A type with its
/// own `jsonStringify` decides for itself how to write its floats, except
/// `std.json.ArrayHashMap` and `schema.Json`, which only hold others.
fn nonFinite(arena: Allocator, value: anytype) Allocator.Error!?NonFinite {
    const T = @TypeOf(value);
    if (T == json.Value) {
        switch (value) {
            .float => |f| return nonFinite(arena, f),
            .array => |a| return nonFinite(arena, @as([]const json.Value, a.items)),
            .object => |o| for (o.keys(), o.values()) |key, member| {
                if (try nonFinite(arena, member)) |found| return try found.under(arena, ".{s}", .{key});
            },
            else => {},
        }
        return null;
    }
    if (T == schema.Json) return switch (value) {
        .value => |v| nonFinite(arena, v),
        .raw => null,
    };
    if (comptime isJsonMap(T)) {
        var it = value.map.iterator();
        while (it.next()) |entry| {
            if (try nonFinite(arena, entry.value_ptr.*)) |found| return try found.under(arena, ".{s}", .{entry.key_ptr.*});
        }
        return null;
    }
    if (comptime isString(T)) return null;
    switch (@typeInfo(T)) {
        .vector => |v| return nonFinite(arena, @as([v.len]v.child, value)),
        .float => if (!std.math.isFinite(value)) return .{ .value = @floatCast(value) },
        .optional => if (value) |payload| return nonFinite(arena, payload),
        .pointer => |p| switch (p.size) {
            .one => return nonFinite(arena, value.*),
            .slice => if (p.child != u8) for (value, 0..) |item, i| {
                if (try nonFinite(arena, item)) |found| return try found.under(arena, "[{d}]", .{i});
            },
            else => {},
        },
        .array => |a| if (a.child != u8) for (value, 0..) |item, i| {
            if (try nonFinite(arena, item)) |found| return try found.under(arena, "[{d}]", .{i});
        },
        .@"struct" => |s| if (comptime !std.meta.hasFn(T, "jsonStringify")) {
            inline for (s.field_names, s.field_types, 0..) |name, F, i| {
                if (F == void) continue;
                if (try nonFinite(arena, @field(value, name))) |found|
                    return try if (s.is_tuple) found.under(arena, "[{d}]", .{i}) else found.under(arena, ".{s}", .{name});
            }
        },
        .@"union" => |u| if (u.tag_type != null and comptime !std.meta.hasFn(T, "jsonStringify")) switch (value) {
            inline else => |payload, tag| if (@TypeOf(payload) != void) {
                if (try nonFinite(arena, payload)) |found| return try found.under(arena, ".{s}", .{@tagName(tag)});
            },
        },
        else => {},
    }
    return null;
}

/// Whether `T` is `std.json.ArrayHashMap(V)` for some `V`.
fn isJsonMap(comptime T: type) bool {
    if (@typeInfo(T) != .@"struct" or !@hasField(T, "map")) return false;
    const Map = @FieldType(T, "map");
    if (@typeInfo(Map) != .@"struct" or !@hasDecl(Map, "KV")) return false;
    return @hasField(Map.KV, "value") and T == std.json.ArrayHashMap(@FieldType(Map.KV, "value"));
}

pub const testing = @import("testing.zig");

test {
    _ = zschema;
    _ = @import("skill.zig");
    _ = @import("access_tests.zig");
    _ = @import("skills_tests.zig");
    _ = @import("tests.zig");
    _ = @import("catalog_tests.zig");
    _ = events;
    _ = middleware;
    _ = components;
    _ = versions;
    _ = arguments_mod;
    _ = Registry;
    _ = routes;
    _ = @import("serving_tests.zig");
    _ = @import("store.zig");
    _ = @import("jose.zig");
    _ = @import("auth.zig");
    _ = @import("wire.zig");
    _ = @import("cache_tests.zig");
    _ = transforms;
    _ = @import("events_client.zig");
    _ = @import("middleware_tests.zig");
    _ = @import("events_tests.zig");
    _ = @import("mount_tests.zig");
}

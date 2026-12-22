//! Per request: the arena results are allocated from, the HTTP headers, the
//! caller's identity, and ways to fail. A tool running as a background task
//! (`ToolOptions.task`) gets one too, with `task` set and no `request`.

const Context = @This();

const std = @import("std");
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;
const mcp = @import("mcp");
const zschema = @import("zschema");
const schema = mcp.schema;
const Version = @import("Version.zig");
const arguments_mod = @import("arguments.zig");
const decode = @import("decode.zig");
const providers = @import("provider.zig");
const skills = @import("catalog.zig");

/// Elicitation forms: flat, no `anyOf`, and open, as the spec restricts them.
const form_options: zschema.Options = .{ .flat = true, .optional = .value_only, .closed = false };

/// The request being answered; null while a background task runs and
/// in middleware around a notification.
request: ?*mcp.Request,
/// The background task this tool runs as, if any.
task: ?*mcp.tasks.Context,
/// Everything allocated here lives until the response is written (in
/// a task: until its result is stored).
arena: Allocator,
io: Io,
/// The version of the component the client asked for, in the request's
/// `_meta.fastmcp.version`. Null means the highest.
version: ?Version,
/// For fastmcp itself: where the request is on its way. What sends it
/// on, into a mounted server say, does so with a changed copy of the
/// context, so there is nothing to put back afterwards.
at: At,
/// For fastmcp itself: what all copies of the context share.
call: *Call,

pub const At = struct {
    /// The server this runs in, which may be a mounted one.
    here: *const providers.Here,
    /// `version` is not what the client asked for but what
    /// `middleware.Authorize` chose from those the caller may use.
    pinned: bool = false,
    /// A server takes stock of what it and those mounted on it have,
    /// whoever may see it.
    census: bool = false,
};

pub const Call = struct {
    /// Where the client that is answered listens for changes. Null with
    /// `.subscriptions = false`.
    hub: ?*mcp.hub.Hub,
    /// Runs tools in the background: that of the server the client
    /// talks to, also for the tools of a mounted one.
    tasks: ?*mcp.tasks.Manager,
    trouble: Trouble = .{},
    /// Every elicitation answered so far in this call, across rounds:
    /// read lazily from the sealed request state and this round's
    /// `inputResponses`.
    answers: ?json.ObjectMap = null,
    /// Set once a tool ran past its `ToolOptions.timeout_ms`.
    late: std.atomic.Value(bool) = .init(false),
    /// What `.load_skills` gave, once it ran for this request.
    loaded: std.ArrayList(Loaded) = .empty,
};

/// What goes with an error. A retry starts with none.
pub const Trouble = struct {
    /// Set by `fail`; the message the client sees.
    failure: ?[]const u8 = null,
    /// With `error.InvalidArguments`: which argument was wrong.
    invalid: ?InvalidArguments = null,
    /// With `error.InputRequired`: what `elicit` asked for this round.
    pending: ?schema.NamedInputRequest = null,
    /// With `error.Timeout`: that the tool ran too long.
    overdue: ?[]const u8 = null,
    /// What was running when the error came up.
    blame: ?Blame = null,
};

const Loaded = struct { core: *const anyopaque, catalog: *const skills.Catalog };

const Blame = struct {
    /// `Error calling tool 'add'`.
    text: []const u8,
    /// Whether the client is told no more than that.
    masked: bool,
};

/// For fastmcp itself: the same call, asking for `version` in the server `here`.
pub fn enter(ctx: *const Context, here: *const providers.Here, version: ?Version) Context {
    var inner = ctx.*;
    inner.version = version;
    inner.at = .{ .here = here, .census = ctx.at.census };
    return inner;
}

/// For fastmcp itself: the same call, with `At.census` set.
pub fn takingStock(ctx: *const Context) Context {
    var inner = ctx.*;
    inner.at.census = true;
    return inner;
}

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
    ctx.call.trouble.failure = try std.fmt.allocPrint(ctx.arena, fmt, args);
    return error.ToolFailed;
}

/// What the client is told about `err`, for middleware: the message of
/// `fail` or `reject` when there is one, else the error's name.
pub fn errorMessage(ctx: *const Context, err: anyerror) []const u8 {
    switch (err) {
        error.ToolFailed, error.InvalidArguments => if (ctx.call.trouble.failure) |text| return text,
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
    if (ctx.call.late.load(.acquire)) return true;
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
/// FastMCP's `notify_resources_changed`: for lists that depend on something of
/// your own, such as a `Provider`'s. What `Server.enable`, `Server.disable`
/// and a `Registry` change is announced without it. Those listening to a server
/// this one is mounted on are told too.
pub fn notifyResourcesChanged(ctx: *Context) Allocator.Error!void {
    return ctx.publish(.resources_list_changed);
}

/// `notifyResourcesChanged` for the tool list.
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
    ctx.call.trouble.invalid = what;
    const colon = if (what.path.len > 0) ": " else "";
    ctx.call.trouble.failure = try ctx.print("Input validation error: Invalid arguments for tool {s}: {s}{s}{s}", .{ what.tool, what.path, colon, what.message });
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
    const news = ctx.at.here.news;
    if (change != .resource_updated) return news.publish(ctx.io, change);
    news.update(ctx.io);
    if (ctx.call.hub) |hub| try hub.publish(ctx.io, change);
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
        ctx.call.trouble.pending = .{ .key = key, .request = .{ .form = .{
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
            const given = try decode.withoutNulls(T, ctx.arena, content);
            if (!try decode.fits(ctx.arena, comptime zschema.schemaOf(T, form_options), given))
                return ctx.reject(.invalid_params, mismatch);
            const v = try decode.withNulls(T, ctx.arena, given);
            return .{ .accept = mcp.json_decode.fromValue(T, ctx.arena, v, .{ .ignore_unknown_fields = true }) catch |err| switch (err) {
                error.OutOfMemory => |e| return e,
                else => return ctx.reject(.invalid_params, mismatch),
            } };
        },
    };
}

/// `answers`, read on first use.
fn gathered(ctx: *Context) !*json.ObjectMap {
    if (ctx.call.answers == null) {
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
        ctx.call.answers = map;
    }
    return &ctx.call.answers.?;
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

/// For fastmcp itself: the `input_required` result for what `elicit` asked, carrying every
/// answer so far.
pub fn inputRequired(ctx: *Context) !?schema.InputRequiredResult {
    const pending = ctx.call.trouble.pending orelse return null;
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

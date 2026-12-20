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

/// Component versions: their order, and ranges of them.
pub const versions = @import("versions.zig");

/// Code that runs around every message (`.middleware`).
pub const middleware = @import("middleware.zig");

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
    /// Everything allocated here lives until the response is written (in
    /// a task: until its result is stored).
    arena: Allocator,
    io: Io,
    /// Set by `fail`; the message the client sees.
    failure: ?[]const u8 = null,
    /// Every elicitation answered so far in this call, across rounds:
    /// read lazily from the sealed request state and this round's
    /// `inputResponses`.
    answers: ?json.ObjectMap = null,
    /// What `elicit` asked for this round.
    pending: ?schema.NamedInputRequest = null,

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
    /// out).
    pub fn cancelled(ctx: *const Context) bool {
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
    /// FastMCP's `notify_resources_changed`.
    pub fn notifyResourcesChanged(ctx: *Context) Allocator.Error!void {
        return ctx.publish(.resources_list_changed);
    }

    fn publish(ctx: *Context, change: mcp.hub.Change) Allocator.Error!void {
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
    /// Defaults to the method name.
    name: ?[]const u8 = null,
    /// Defaults to the name in title case (`search_notes` → `Search Notes`).
    title: ?[]const u8 = null,
    description: ?[]const u8 = null,
    annotations: ?schema.ToolAnnotations = null,
    /// Whether the tool runs as a background task (the tasks extension,
    /// SEP-2663), as python FastMCP's `task=`: `.optional` makes it a task
    /// when the client declared the extension and an ordinary call when it
    /// did not; `.required` refuses such a client (`-32021`).
    task: TaskMode = .forbidden,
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
};

pub const PromptOptions = struct {
    /// Defaults to the method name.
    name: ?[]const u8 = null,
    title: ?[]const u8 = null,
    description: ?[]const u8 = null,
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
/// - `.subscriptions`: serve `subscriptions/listen` and advertise
///   `listChanged` and `resources.subscribe` (default `true`, as python
///   FastMCP's `enable_subscriptions_listen`). Changes are announced with
///   `Context.notifyResourceUpdated` and `notifyResourcesChanged`, or the
///   server's methods of the same names from outside a request. Tool and
///   prompt lists are fixed at compile time, so they never announce one.
/// - `.strict_input_validation`: when `false` (the default, as python
///   FastMCP), a tool argument a model sent as a string is read as the
///   number or boolean the schema asks for, in the spellings pydantic
///   takes (`" 3 "`, `"3.0"` and `"1_000"` for an integer, `"2.5"` for a
///   number, `"true"`, `"yes"` and `"1"` for a boolean), before the
///   arguments are checked against the input schema. Unlike pydantic, a
///   boolean is never read as a number, nor a number as a boolean. When `true`, the arguments must
///   match the schema as sent.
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
/// - `.cache_ttl_ms`, `.cache_scope`: caching hints on discover and the lists, which
///   never change at run time (default: `0`, `.private`, as python FastMCP:
///   a list may depend on who asks, so a shared cache is opt-in).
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
    const has_tasks = for (tool_modes) |mode| {
        if (mode != .forbidden) break true;
    } else false;
    const task_options: mcp.tasks.Options = if (@hasField(Spec, "task_options")) coerce(mcp.tasks.Options, spec.task_options) else .{};

    const middleware_fields = if (@hasField(Spec, "middleware")) spec.middleware else .{};
    const MiddlewarePointers = MiddlewareOf(App, middleware_fields);
    const Chain = middleware.Chain(MiddlewarePointers);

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

    const tool_list = comptime blk: {
        var list: [tool_names.len]schema.Tool = undefined;
        for (tool_names, &list) |method, *tool| {
            const options = coerce(ToolOptions, @field(tools, method));
            const sig = Signature(App, method);
            const R = sig.Result;
            tool.* = .{
                .name = options.name orelse method,
                .title = options.title orelse defaultTitle(options.name orelse method),
                .description = options.description,
                .inputSchema = .{ .raw = zschema.schemaOf(sig.Args, input_options) },
                .outputSchema = if (structured(R)) .{ .raw = outputSchema(R) } else null,
                .annotations = options.annotations,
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
    const extension_count = custom_extensions.len + @intFromBool(has_skills) + @intFromBool(has_tasks) + @intFromBool(has_events);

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
    const resource_lists = comptime blk: {
        var fixed: []const schema.Resource = &.{};
        var templates: []const schema.ResourceTemplate = &.{};
        for (resource_names, resource_kinds) |method, kind| {
            const options = coerce(ResourceOptions, @field(resources, method));
            const sig = Signature(App, method);
            const mime = options.mime_type orelse defaultMime(sig.Result);
            switch (kind) {
                .fixed => fixed = fixed ++ &[_]schema.Resource{.{
                    .uri = options.uri,
                    .name = options.name orelse method,
                    .title = options.title,
                    .description = options.description,
                    .mimeType = mime,
                }},
                .template => templates = templates ++ &[_]schema.ResourceTemplate{.{
                    .uriTemplate = options.uri,
                    .name = options.name orelse method,
                    .title = options.title,
                    .description = options.description,
                    .mimeType = mime,
                }},
            }
        }
        break :blk .{ .fixed = fixed, .templates = templates };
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
            };
        }
        const final = list;
        break :blk final;
    };

    return struct {
        const Self = @This();

        pub const Mcp = mcp.Server(Handler);

        handler: Handler,
        /// The Skills extension (when the spec has skills), then
        /// `.extensions`, then the tasks extension (when a tool has
        /// `.task`).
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
            return self.mcp.publish(io, .{ .resource_updated = uri });
        }

        /// `Context.notifyResourcesChanged` from outside a request.
        pub fn notifyResourcesChanged(self: *Self, io: Io) Allocator.Error!void {
            return self.mcp.publish(io, .resources_list_changed);
        }

        pub const InitError = Mcp.InitError || skills.Catalog.AddDirError;

        /// Initializes in place: the server points at `self.handler` and
        /// `self.extensions`, so `self` must not move afterwards. `app` is
        /// borrowed. Reads `.skill_dirs`.
        pub fn init(self: *Self, io: Io, gpa: Allocator, app: *App) InitError!void {
            if (has_tasks) {
                self.task_store = .init(gpa);
                self.task_manager = .init(gpa, io, self.task_store.store(), task_options);
            }
            self.handler = .{
                .app = app,
                .skills = if (has_skills) .init(gpa, .{
                    .ttl_ms = cache_ttl_ms,
                    .cache_scope = cache_scope,
                    .directory_read = skill_options.directory_read,
                }) else {},
                .tasks = if (has_tasks) &self.task_manager else {},
            };
            errdefer self.deinit();
            if (has_skills) {
                for (skill_list) |skill| try self.handler.skills.add(skill.source());
                for (skill_dirs) |dir| _ = try self.handler.skills.addRoot(io, Io.Dir.cwd(), dir);
                self.extensions[0] = mcp.skills.extension(&self.handler, .{ .directory_read = skill_options.directory_read });
            }
            inline for (custom_extensions, 0..) |ext, i| {
                self.extensions[@intFromBool(has_skills) + i] = .bind(ext.id, .{ .raw = ext.settings }, ext.methods, &self.handler, Handler.ExtensionServe(i).serve);
            }
            if (has_tasks) self.extensions[extension_count - 1 - @intFromBool(has_events)] = self.task_manager.extension();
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
                self.extensions[extension_count - 1] = self.event_registry.extension();
            }
            var options = mcpOptions();
            options.extensions = &self.extensions;
            self.mcp = try .init(io, gpa, &self.handler, options);
        }

        /// Frees what `init` took for skills, and cancels the background
        /// tasks still running and waits for them.
        pub fn deinit(self: *Self) void {
            if (has_tasks) {
                self.task_manager.deinit();
                self.task_store.deinit();
            }
            if (has_skills) self.handler.skills.deinit();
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

            try mcp.http.serve(&self.mcp, io, gpa, .{
                .address = address,
                .port = port_number,
                .allowed_hosts = hosts.items,
                .fallback = run_options.fallback,
                .auth = run_options.auth,
                .response_mode = run_options.response_mode,
            });
        }

        pub const Handler = Core;

        /// The app's tools, resources and prompts, its skills beside its
        /// resources, and its extensions' methods.
        pub const Core = struct {
            const Op = middleware.Op;

            app: *App,
            skills: if (has_skills) skills.Catalog else void,
            tasks: if (has_tasks) *mcp.tasks.Manager else void,

            fn context(req: *mcp.Request) Context {
                return .{ .request = req, .arena = req.arena, .io = req.io };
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
                    .method = ctx.request.?.method,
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
                var ctx = context(req);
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
                var ctx = context(req);
                const reply = Chain.run(h.middlewares(), &ctx, .{
                    .method = req.method,
                    .params = @unionInit(middleware.AnyParams, @tagName(op), req.params),
                }, .{ .ptr = next, .runFn = Terminal.run }) catch |err| {
                    if (req.answer != .pending) return;
                    return protocolFailure(req, &ctx, err);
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
            fn catalog(h: *Core, req: *mcp.Request) !*const skills.Catalog {
                const name = load_skills orelse return &h.skills;
                const per_request = try req.arena.create(skills.Catalog);
                per_request.* = try h.skills.copy(req.arena);
                var ctx: Context = .{ .request = req, .arena = req.arena, .io = req.io };
                @field(App, name)(h.app, &ctx, per_request) catch |err| return protocolFailure(req, &ctx, err);
                return per_request;
            }

            // The Skills extension's methods (`mcp.skills.extension`), from
            // this request's catalog.
            pub fn listSkills(h: *Core, req: *mcp.Request, params: schema.ListParams) !mcp.skills.ListSkillsResult {
                return (try h.catalog(req)).listSkills(req, params);
            }

            pub fn getSkill(h: *Core, req: *mcp.Request, params: mcp.skills.GetSkillParams) !mcp.skills.GetSkillResult {
                return (try h.catalog(req)).getSkill(req, params);
            }

            pub fn readDirectory(h: *Core, req: *mcp.Request, params: mcp.skills.ReadDirectoryParams) !mcp.skills.ReadDirectoryResult {
                return (try h.catalog(req)).readDirectory(req, params);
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
                        const batch: EventBatch(T) = h.invoke(o.read, &ctx, poll) catch |err| return protocolFailure(req, &ctx, err);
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
                const value = h.invoke(method, &ctx, args) catch |err| return protocolFailure(req, &ctx, err);
                const R = sig.Result;
                if (R == schema.Json) return value;
                if (R == void) return .{ .raw = "{}" };
                if (comptime !zschema.isObject(R)) @compileError("extension method " ++ method ++ " must return a struct, schema.Json or void");
                if (try nonFinite(req.arena, value)) |found| return req.reject(.internal_error, try found.message(req.arena, "Result"));
                return .{ .raw = try mcp.json_text.valueAlloc(req.arena, value, .{}) };
            }

            pub fn listTools(h: *Core, req: *mcp.Request, _: schema.ListParams) !schema.ListToolsResult {
                var ctx = context(req);
                const listed = h.through(.list_tools, serveTools, &ctx, {}) catch |err| return protocolFailure(req, &ctx, err);
                return .{ .tools = listed, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            fn serveTools(_: *Core, _: *Context, _: void) anyerror![]const schema.Tool {
                return &tool_list;
            }

            /// The tool itself, whatever middleware hides from the list.
            pub fn getTool(_: *Core, _: *mcp.Request, name: []const u8) !?schema.Tool {
                for (tool_list) |tool| if (eql(u8, tool.name, name)) return tool;
                return null;
            }

            pub fn callTool(h: *Core, req: *mcp.Request, params: schema.CallToolParams) !mcp.ToolOutcome {
                var ctx = context(req);
                return h.through(.call_tool, serveTool, &ctx, params) catch |err| {
                    if (err == error.InputRequired) if (try ctx.inputRequired()) |asked| return .{ .input_required = asked };
                    return .{ .complete = try failedTool(req.arena, &ctx, params.name, err) };
                };
            }

            fn serveTool(h: *Core, ctx: *Context, params: schema.CallToolParams) anyerror!mcp.ToolOutcome {
                inline for (tool_names, tool_list, tool_modes) |method, tool, mode| {
                    if (eql(u8, params.name, tool.name)) return h.runTool(method, tool.name, mode, ctx, params);
                }
                return ctx.reject(.invalid_params, "Unknown tool");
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
                var arguments = params.arguments;
                if (!strict_input) {
                    const coerced = try laxArguments(sig.Args, req.arena, arguments orelse .{ .object = .empty });
                    if (try inputProblem(sig.Args, req, coerced)) |problem| {
                        ctx.failure = try ctx.print("Input validation error: Invalid arguments for tool {s}: {s}", .{ name, problem });
                        return error.InvalidArguments;
                    }
                    arguments = coerced;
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
                    if (mcp.tasks.declared(req.client_capabilities)) {
                        const job: TaskJob = .{ .core = h, .hub = req.hub };
                        return h.tasks.start(req, params, .required, TaskRun(method, name).run, job);
                    }
                    if (mode == .required) return req.rejectWithData(.missing_required_client_capability, "Missing required client capability", .{ .raw = mcp.tasks.required_capability_data });
                }
                const value = h.invoke(method, ctx, args) catch |err| {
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
                        var ctx: Context = .{ .request = null, .task = task, .hub = job.hub, .arena = task.arena, .io = task.io };
                        var arguments = task.params.arguments orelse json.Value{ .object = .empty };
                        if (!strict_input) arguments = try laxArguments(sig.Args, task.arena, arguments);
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
                            return failedTool(task.arena, &ctx, name, e);
                        };
                        return switch (try toolResult(sig.Result, task.arena, value)) {
                            .complete => |c| c,
                            .input_required => task.reject(.internal_error, "a background task cannot answer input_required"),
                        };
                    }
                };
            }

            pub fn listResources(h: *Core, req: *mcp.Request, _: schema.ListParams) !schema.ListResourcesResult {
                var ctx = context(req);
                const all = h.through(.list_resources, serveResources, &ctx, {}) catch |err| return protocolFailure(req, &ctx, err);
                return .{ .resources = all, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            fn serveResources(h: *Core, ctx: *Context, _: void) anyerror![]const schema.Resource {
                if (!has_skills) return resource_lists.fixed;
                const served = try (try h.catalog(ctx.request.?)).resources(ctx.arena);
                return std.mem.concat(ctx.arena, schema.Resource, &.{ resource_lists.fixed, served });
            }

            pub fn listResourceTemplates(h: *Core, req: *mcp.Request, _: schema.ListParams) !schema.ListResourceTemplatesResult {
                var ctx = context(req);
                const all = h.through(.list_resource_templates, serveTemplates, &ctx, {}) catch |err| return protocolFailure(req, &ctx, err);
                return .{ .resourceTemplates = all, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            fn serveTemplates(_: *Core, _: *Context, _: void) anyerror![]const schema.ResourceTemplate {
                return resource_lists.templates;
            }

            pub fn readResource(h: *Core, req: *mcp.Request, params: schema.ReadResourceParams) !schema.ReadResourceResult {
                var ctx = context(req);
                return h.through(.read_resource, serveResource, &ctx, params) catch |err| return protocolFailure(req, &ctx, err);
            }

            fn serveResource(h: *Core, ctx: *Context, params: schema.ReadResourceParams) anyerror!schema.ReadResourceResult {
                const req = ctx.request.?;
                if (has_skills) if (try (try h.catalog(req)).readResource(req, params.uri)) |file| return file;
                // Fixed URIs first, so a template never shadows one.
                inline for (resource_names, resource_kinds) |method, kind| {
                    if (kind == .fixed and eql(u8, params.uri, coerce(ResourceOptions, @field(resources, method)).uri))
                        return h.runResource(method, ctx, params.uri, .{});
                }
                inline for (resource_names, resource_kinds) |method, kind| {
                    if (kind == .template) {
                        const options = coerce(ResourceOptions, @field(resources, method));
                        const template = mcp.uri_template.Template.parse(req.arena, options.uri) catch |err| switch (err) {
                            error.OutOfMemory => |e| return e,
                            error.InvalidTemplate => unreachable, // checked by isTemplate's caller at comptime
                        };
                        const matched = template.match(req.arena, params.uri, .{}) catch |err| switch (err) {
                            error.OutOfMemory => |e| return e,
                            else => null,
                        };
                        if (matched) |m| return h.runResource(method, ctx, params.uri, m);
                    }
                }
                return req.resourceNotFound(params.uri);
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

            pub fn listPrompts(h: *Core, req: *mcp.Request, _: schema.ListParams) !schema.ListPromptsResult {
                var ctx = context(req);
                const listed = h.through(.list_prompts, servePrompts, &ctx, {}) catch |err| return protocolFailure(req, &ctx, err);
                return .{ .prompts = listed, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            fn servePrompts(_: *Core, _: *Context, _: void) anyerror![]const schema.Prompt {
                return &prompt_list;
            }

            pub fn getPrompt(h: *Core, req: *mcp.Request, params: schema.GetPromptParams) !schema.GetPromptResult {
                var ctx = context(req);
                return h.through(.get_prompt, servePrompt, &ctx, params) catch |err| return protocolFailure(req, &ctx, err);
            }

            fn servePrompt(h: *Core, ctx: *Context, params: schema.GetPromptParams) anyerror!schema.GetPromptResult {
                const req = ctx.request.?;
                inline for (prompt_names, prompt_list) |method, prompt| {
                    if (eql(u8, params.name, prompt.name)) {
                        const sig = Signature(App, method);
                        const args = try decodeArgs(sig.Args, req, params.arguments, "arguments do not match the prompt");
                        const value = try h.invoke(method, ctx, args);
                        const R = sig.Result;
                        if (R == schema.GetPromptResult) return value;
                        if (R == []const schema.PromptMessage) return .{ .description = prompt.description, .messages = value };
                        if (comptime !isString(R)) @compileError("prompt " ++ method ++ " must return a string, []const schema.PromptMessage or schema.GetPromptResult");
                        return .{
                            .description = prompt.description,
                            .messages = try req.arena.dupe(schema.PromptMessage, &.{.{ .role = .user, .content = .fromText(value) }}),
                        };
                    }
                }
                return req.reject(.invalid_params, "Unknown prompt");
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

/// A failed tool's `isError` result: `ctx.fail`'s message, or the error's
/// name. Out of memory, rejections and cancellation stay errors.
fn failedTool(arena: Allocator, ctx: *Context, name: []const u8, err: anyerror) error{ OutOfMemory, Rejected, Canceled }!schema.CallToolResult {
    if (err == error.OutOfMemory) return error.OutOfMemory;
    if (err == error.Rejected) return error.Rejected;
    if (err == error.Canceled) return error.Canceled;
    const message = if (err == error.ToolFailed or err == error.InvalidArguments)
        ctx.failure orelse "tool failed"
    else
        try std.fmt.allocPrint(arena, "{s} failed: {s}", .{ name, @errorName(err) });
    return .{
        .content = try arena.dupe(schema.Content, &.{.fromText(message)}),
        .isError = true,
    };
}

/// A resource or prompt that failed: a JSON-RPC error, since there is no
/// `isError` for them.
fn protocolFailure(req: *mcp.Request, ctx: *Context, err: anyerror) error{ Rejected, OutOfMemory } {
    if (err == error.OutOfMemory) return error.OutOfMemory;
    if (err == error.Rejected) return error.Rejected;
    if (err == error.InputRequired) {
        log.warn("{s}: ctx.elicit is for tools", .{req.method});
        return req.reject(.internal_error, "elicitation is only supported in tools");
    }
    const message = if (err == error.ToolFailed)
        ctx.failure orelse "failed"
    else
        try std.fmt.allocPrint(req.arena, "failed: {s}", .{@errorName(err)});
    return req.reject(.internal_error, message);
}

/// `value` with each string where `T` has an integer, float or boolean read
/// as one, when it reads cleanly: models often send `"3"` for `3`. Anything
/// else is left for the schema check to refuse. Objects and arrays on the way
/// are copied into `arena`; `value` itself is not changed.
fn laxArguments(comptime T: type, arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    if (T == json.Value or isString(T)) return value;
    switch (@typeInfo(T)) {
        .int => if (value == .string) {
            var text = std.mem.trim(u8, value.string, &std.ascii.whitespace);
            if (std.mem.lastIndexOfScalar(u8, text, '.')) |dot| {
                const zeros = text[dot + 1 ..];
                if (dot > 0 and zeros.len > 0 and std.mem.allEqual(u8, zeros, '0')) text = text[0..dot];
            }
            const digits = try numeral(arena, text) orelse return value;
            if (std.fmt.parseInt(i64, digits, 10)) |n| return .{ .integer = n } else |_| {}
            if (std.fmt.parseInt(u64, digits, 10)) |n| return .{ .number_string = try std.fmt.allocPrint(arena, "{d}", .{n}) } else |_| {}
        },
        .float => if (value == .string) {
            const text = std.mem.trim(u8, value.string, &std.ascii.whitespace);
            const digits = try numeral(arena, text) orelse return value;
            if (std.fmt.parseFloat(f64, digits)) |x| {
                if (std.math.isFinite(x)) return .{ .float = x };
            } else |_| {}
        },
        .bool => if (value == .string) {
            for ([_][]const u8{ "true", "t", "yes", "y", "on", "1" }) |word| if (std.ascii.eqlIgnoreCase(value.string, word)) return .{ .bool = true };
            for ([_][]const u8{ "false", "f", "no", "n", "off", "0" }) |word| if (std.ascii.eqlIgnoreCase(value.string, word)) return .{ .bool = false };
        },
        .optional => |o| return if (value == .null) value else laxArguments(o.child, arena, value),
        .pointer => |p| if (p.size == .slice) return laxItems(p.child, arena, value),
        .array => |a| return laxItems(a.child, arena, value),
        .@"struct" => |s| if (value == .object) {
            var object = try value.object.clone(arena);
            inline for (s.field_names, s.field_types) |name, F| {
                if (object.getPtr(name)) |member| member.* = try laxArguments(F, arena, member.*);
            }
            return .{ .object = object };
        },
        else => {},
    }
    return value;
}

/// `text` without the underscores python allows between digits, or null when
/// it has anything a decimal number does not.
fn numeral(arena: Allocator, text: []const u8) Allocator.Error!?[]const u8 {
    if (text.len == 0) return null;
    var out: std.ArrayList(u8) = try .initCapacity(arena, text.len);
    for (text, 0..) |c, i| switch (c) {
        '0'...'9', '+', '-', '.', 'e', 'E' => out.appendAssumeCapacity(c),
        '_' => {
            const between = i > 0 and i + 1 < text.len and std.ascii.isDigit(text[i - 1]) and std.ascii.isDigit(text[i + 1]);
            if (!between) return null;
        },
        else => return null,
    };
    return out.items;
}

fn laxItems(comptime T: type, arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    if (value != .array) return value;
    var array: json.Array = try .initCapacity(arena, value.array.items.len);
    for (value.array.items) |item| array.appendAssumeCapacity(try laxArguments(T, arena, item));
    return .{ .array = array };
}

/// Why `instance` does not match the derived schema `schema_text`, as
/// `mcp` words it, or null when it does.
fn inputProblem(comptime Args: type, req: *mcp.Request, instance: json.Value) error{ OutOfMemory, Rejected }!?[]const u8 {
    const arena = req.arena;
    const failure = zschema.Checker(Args, input_options).validate(arena, instance) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        error.TooDeep => return "value is nested too deeply to validate",
        error.PatternTooExpensive => return "value is too expensive to match against a pattern",
        // A `pattern` or `$ref` from the type's own `json_schema` metadata
        // that cannot be applied: the server's fault, not the caller's.
        error.UnresolvedRef, error.UnsupportedPattern, error.InvalidSchema => return req.reject(.internal_error, "the tool's input schema cannot be applied"),
    };
    const f = failure orelse return null;
    if (f.instance_path.len == 0) return f.message;
    return try std.fmt.allocPrint(arena, "{s}: {s}", .{ f.instance_path, f.message });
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
    const failure = @import("zschema").validate(arena, parsed, content, .{}) catch |err| switch (err) {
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

/// A display title from a tool's name, as python FastMCP derives one
/// (`name.replace("_", " ").replace("-", " ").title()`): some clients drop a
/// tool with no title instead of falling back to its name.
fn defaultTitle(comptime name: []const u8) []const u8 {
    return comptime blk: {
        var out: [name.len]u8 = undefined;
        var after_letter = false;
        for (name, &out) |c, *o| {
            const ch = if (c == '_' or c == '-') ' ' else c;
            o.* = if (std.ascii.isAlphabetic(ch))
                (if (after_letter) std.ascii.toLower(ch) else std.ascii.toUpper(ch))
            else
                ch;
            after_letter = std.ascii.isAlphabetic(ch);
        }
        const final = out;
        break :blk &final;
    };
}

test defaultTitle {
    try std.testing.expectEqualStrings("Add", defaultTitle("add"));
    try std.testing.expectEqualStrings("Search Notes", defaultTitle("search_notes"));
    try std.testing.expectEqualStrings("Get Http Status", defaultTitle("get-HTTP_status"));
    try std.testing.expectEqualStrings("V2Sync", defaultTitle("v2sync"));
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
    _ = @import("tests.zig");
    _ = @import("catalog_tests.zig");
    _ = events;
    _ = middleware;
    _ = @import("events_client.zig");
    _ = @import("middleware_tests.zig");
    _ = @import("events_tests.zig");
    _ = versions;
}

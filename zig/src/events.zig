//! The events extension (SEP-3415, `io.modelcontextprotocol/events`), poll
//! delivery only. `.events` of a `fastmcp.Server` is built on this; use it
//! directly with a plain `mcp.Server`. `Client` is the other side: clients discover event types with `events/list`
//! and ask what happened since a cursor with `events/poll`. Push
//! (`events/stream`) and webhook (`events/subscribe`) delivery are not
//! implemented, so every event type advertises `delivery: ["poll"]`.
//!
//! ## Event types
//!
//! An event type is a descriptor and a check function. A server serves the
//! two methods when a `Registry` of its event types is one of
//! `Options.extensions`:
//!
//! ```zig
//! fn checkMail(ctx: *fastmcp.events.Context, arguments: ?std.json.ObjectMap, cursor: ?[]const u8) !fastmcp.events.Batch {
//!     const inbox: *Inbox = @ptrCast(@alignCast(ctx.event.state.?));
//!     // No cursor: start from now. No events, the current position.
//!     const since = cursor orelse return .{ .cursor = try inbox.position(ctx.req.arena) };
//!     ...
//!     return .{ .events = occurrences, .cursor = position };
//! }
//!
//! const event_types = [_]fastmcp.events.EventType{.{
//!     .name = "email.received",
//!     .inputSchema = .{ .raw = "{\"type\":\"object\"}" },
//!     .state = &inbox,
//!     .check = checkMail,
//! }};
//! const registry: fastmcp.events.Registry = .{ .types = &event_types };
//! // Options: .extensions = &.{registry.extension()}
//! ```
//!
//! The server holds no state between polls: every `events/poll` runs the
//! check function with the arguments and cursor the client sent. The check
//! function owns the cursor's meaning, replay (`Context.max_age_ms`,
//! `Batch.truncated`) and batching: it returns at most `Context.max_events`
//! occurrences and sets `Batch.has_more` when it held some back. The library
//! does not buffer, so a batch larger than the cap is a broken check function
//! (`-32603`).
//!
//! ## Errors
//!
//! An unknown event name is `NotFound` (`-32023`, `data.kind = "event"`);
//! arguments that are not an object or that break the event type's
//! `inputSchema` are `-32602`. Over HTTP, arguments the `inputSchema` mirrors
//! into headers (`x-mcp-header`) must match their `Mcp-Param-*` headers, or
//! the poll is `400` `HeaderMismatch` (`-32020`). A check function refuses a poll with
//! `ctx.req.reject` (`codes.forbidden`, `.invalid_params`, ...);
//! any other error it returns is `-32603`. A server without the registry in
//! `Options.extensions` answers both methods with `-32601`.
//!
//! ## Ownership
//!
//! The `Registry` and everything its event types point at are borrowed for
//! the server's lifetime. What a check function returns is borrowed until the
//! response is written: allocate it from `ctx.req.arena`.

const std = @import("std");
const json = std.json;
const Stringify = json.Stringify;

const mcp = @import("mcp");
const json_schema = @import("zschema");
const schema = mcp.schema;
const Request = mcp.Request;
const ErrorCode = mcp.jsonrpc.ErrorCode;

const client_mod = @import("events_client.zig");
pub const Client = client_mod.Client;
pub const Subscription = client_mod.Subscription;
pub const Delivered = client_mod.Delivered;
pub const Polled = client_mod.Polled;
pub const PollOptions = client_mod.PollOptions;

const log = std.log.scoped(.fastmcp_events);

pub const extension_id = "io.modelcontextprotocol/events";

/// The error codes the SEP asks for, provisional until it is accepted. Each
/// carries its specifics in `data`.
pub const codes = struct {
    /// A referenced entity does not exist; `data.kind` may say which.
    pub const not_found: ErrorCode = @fromBackingInt(@intCast(-32023));
    /// The principal is not permitted, or its access was revoked.
    pub const forbidden: ErrorCode = @fromBackingInt(@intCast(-32024));
    /// A server-imposed limit was reached; `data.limit` names it.
    pub const resource_exhausted: ErrorCode = @fromBackingInt(@intCast(-32025));
    /// A requested capability or option is not supported here; `data`
    /// identifies it.
    pub const unsupported: ErrorCode = @fromBackingInt(@intCast(-32026));
    /// A client-supplied callback endpoint failed verification or could not
    /// be reached; `data.reason` says how.
    pub const callback_endpoint_error: ErrorCode = @fromBackingInt(@intCast(-32027));
};

/// The request methods the extension adds. `events/poll` names its event
/// type in `name`, which HTTP requests mirror in `Mcp-Name`.
pub const methods = [_]mcp.Extension.Method{
    .{ .name = "events/list" },
    .{ .name = "events/poll", .name_param = "name" },
};

/// The event types a server serves. `extension` is its `Options.extensions`
/// entry: it advertises the extension (empty settings, so no `listChanged`)
/// and answers `events/list` and `events/poll`.
///
/// ```zig
/// const registry: fastmcp.events.Registry = .{ .types = &event_types };
/// var server: mcp.Server(Handler) = try .init(io, gpa, &handler, .{
///     .info = info,
///     .extensions = &.{registry.extension()},
/// });
/// ```
pub const Registry = struct {
    types: []const EventType,

    /// Binds this registry, which must outlive the server and not move.
    pub fn extension(self: *const Registry) mcp.Extension {
        return .bind(extension_id, .{ .raw = "{}" }, &methods, self, serve);
    }

    /// Answers `events/list` or `events/poll` in `req.arena`: what
    /// `extension` routes here, public for an extension of your own that
    /// wraps the registry.
    pub fn serve(self: *const Registry, req: *Request) anyerror!schema.Json {
        return switch (try handle(self.types, req)) {
            inline else => |result| .{ .raw = try Stringify.valueAlloc(req.arena, result, .{ .emit_null_optional_fields = false }) },
        };
    }
};

/// `error.data` of the `NotFound` answer to an unknown event name.
pub const not_found_data = "{\"kind\":\"event\"}";

/// What `events/poll` asks of a check function beyond arguments and cursor.
pub const Context = struct {
    /// The `events/poll` request: its arena, `io`, access token and `reject`.
    req: *Request,
    /// The event type being polled.
    event: *const EventType,
    /// Do not replay events older than this (`maxAgeMs`): start from the
    /// later of the cursor and now minus this, and set `Batch.truncated`
    /// when that skipped events. Always null without a cursor.
    max_age_ms: ?u64,
    /// The most occurrences the batch may hold (`maxEvents`); null leaves
    /// the cap to the check function.
    max_events: ?u64,
};

/// Reports what happened to subscription (`ctx.event`, `arguments`) since
/// `cursor`. A null `cursor` means "start from now": no events, and the
/// current position as `Batch.cursor`.
pub const Check = *const fn (ctx: *Context, arguments: ?json.ObjectMap, cursor: ?[]const u8) anyerror!Batch;

/// One event type. Field names of the descriptor are the wire names.
pub const EventType = struct {
    name: []const u8,
    description: ?[]const u8 = null,
    /// A JSON Schema for the subscription arguments. Arguments of a poll are
    /// checked against it before `check` runs.
    inputSchema: ?schema.Json = null,
    /// A JSON Schema for `data` in delivered events.
    payloadSchema: ?schema.Json = null,
    _meta: ?schema.Json = null,
    check: Check,
    /// For `check`, through `Context.event`.
    state: ?*anyopaque = null,
    /// `nextPollMs` when `check` recommends none.
    next_poll_ms: u64 = 30_000,

    pub fn jsonStringify(self: EventType, jw: *Stringify) Stringify.Error!void {
        try jw.beginObject();
        try jw.objectField("name");
        try jw.write(self.name);
        if (self.description) |description| {
            try jw.objectField("description");
            try jw.write(description);
        }
        try jw.objectField("delivery");
        try jw.write([_][]const u8{"poll"});
        inline for (.{ "inputSchema", "payloadSchema", "_meta" }) |field| if (@field(self, field)) |value| {
            try jw.objectField(field);
            try jw.write(value);
        };
        try jw.endObject();
    }
};

/// One event, as a check function reports it.
pub const Occurrence = struct {
    /// The upstream's stable identifier of the event, which lets clients
    /// drop duplicates. Null gets a random one, different on every poll.
    event_id: ?[]const u8 = null,
    /// When the event occurred (ISO 8601). Null means now.
    timestamp: ?[]const u8 = null,
    /// A JSON object that conforms to the event type's `payloadSchema`.
    data: schema.Json,
    meta: ?schema.Json = null,
};

/// What a check function returns.
pub const Batch = struct {
    events: []const Occurrence = &.{},
    /// The position after `events`, which the client sends with its next
    /// poll. Null for an event type that cannot replay.
    cursor: ?[]const u8 = null,
    /// Delivery started later than the cursor the client sent: events were
    /// skipped.
    truncated: bool = false,
    /// More events are available now; the client polls again at once.
    has_more: bool = false,
    /// How long the client should wait before the next poll; null uses
    /// `EventType.next_poll_ms`.
    next_poll_ms: ?u64 = null,
};

/// `EventOccurrence` as a poll result carries it.
pub const EventOccurrence = struct {
    eventId: []const u8,
    name: []const u8,
    timestamp: []const u8,
    data: schema.Json,
    _meta: ?schema.Json = null,
};

/// A cursor, or `null` (written, not omitted).
pub const Cursor = struct {
    value: ?[]const u8,

    pub fn jsonStringify(self: Cursor, jw: *Stringify) Stringify.Error!void {
        if (self.value) |value| return jw.write(value);
        return jw.write(null);
    }
};

pub const PollResult = struct {
    events: []const EventOccurrence,
    cursor: Cursor,
    truncated: bool,
    hasMore: bool,
    nextPollMs: u64,
};

pub const ListEventsResult = struct {
    events: []const EventType,
};

const PollParams = struct {
    name: []const u8,
    arguments: ?json.Value = null,
    cursor: ?[]const u8 = null,
    maxAgeMs: ?u64 = null,
    maxEvents: ?u64 = null,
};

/// The answer to an event method, to be written with `resultType:
/// "complete"`.
pub const Answer = union(enum) {
    list: ListEventsResult,
    poll: PollResult,
};

/// Answers `events/list` or `events/poll` from `types`. Protocol errors are
/// recorded on `req` (`error.Rejected`); any other error is the check
/// function's, or a broken event type. Everything returned borrows `types`
/// and `req.arena`.
pub fn handle(types: []const EventType, req: *Request) anyerror!Answer {
    if (std.mem.eql(u8, req.method, "events/list")) {
        // Everything fits one page, so no cursor was ever handed out.
        if (req.params) |p| if (p.get("cursor")) |cursor| if (cursor != .null)
            return req.reject(.invalid_params, "Invalid cursor");
        return .{ .list = .{ .events = types } };
    }
    std.debug.assert(std.mem.eql(u8, req.method, "events/poll"));
    const params = mcp.json_decode.fromValue(PollParams, req.arena, .{ .object = req.params orelse .empty }, .{ .ignore_unknown_fields = true }) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        else => return req.reject(.invalid_params, "Invalid params"),
    };
    const event = for (types) |*t| {
        if (std.mem.eql(u8, t.name, params.name)) break t;
    } else return req.rejectWithData(codes.not_found, "Event not found", .{ .raw = not_found_data });
    const arguments: ?json.ObjectMap = if (params.arguments) |a| switch (a) {
        .object => |o| o,
        else => return req.reject(.invalid_params, "Invalid params: arguments must be an object"),
    } else null;
    if (event.inputSchema) |input_schema| {
        const schema_value = try parseSchema(req, event.name, input_schema);
        // Over HTTP, arguments the schema mirrors into `Mcp-Param-*` headers
        // must match them (`400`, `HeaderMismatch`).
        if (try req.paramHeaderProblem(schema_value, arguments)) |problem|
            return req.reject(.header_mismatch, problem);
        try checkArguments(req, event.name, schema_value, arguments);
    }

    var ctx: Context = .{
        .req = req,
        .event = event,
        .max_age_ms = if (params.cursor != null) params.maxAgeMs else null,
        .max_events = params.maxEvents,
    };
    const batch = try event.check(&ctx, arguments, params.cursor);
    if (params.maxEvents) |max| if (batch.events.len > max) {
        log.warn("event {s}: check returned {d} events for maxEvents {d}", .{ event.name, batch.events.len, max });
        return error.TooManyEvents;
    };

    const occurrences = try req.arena.alloc(EventOccurrence, batch.events.len);
    var now: ?[]const u8 = null;
    for (batch.events, occurrences) |reported, *occurrence| occurrence.* = .{
        .eventId = reported.event_id orelse id: {
            var raw: [16]u8 = undefined;
            req.io.random(&raw);
            break :id try req.arena.dupe(u8, &std.fmt.bytesToHex(raw, .lower));
        },
        .name = event.name,
        .timestamp = reported.timestamp orelse now orelse stamp: {
            var buf: [40]u8 = undefined;
            now = try req.arena.dupe(u8, mcp.tasks.formatIso(&buf, mcp.tasks.Manager.nowMs(req.io)));
            break :stamp now.?;
        },
        .data = reported.data,
        ._meta = reported.meta,
    };
    return .{ .poll = .{
        .events = occurrences,
        .cursor = .{ .value = batch.cursor },
        .truncated = batch.truncated,
        .hasMore = batch.has_more,
        .nextPollMs = batch.next_poll_ms orelse event.next_poll_ms,
    } };
}

fn parseSchema(req: *Request, name: []const u8, input_schema: schema.Json) !json.Value {
    return switch (input_schema) {
        .value => |v| v,
        .raw => |bytes| json.parseFromSliceLeaky(json.Value, req.arena, bytes, .{}) catch |err| switch (err) {
            error.OutOfMemory => |e| e,
            else => {
                log.warn("event {s}: inputSchema is not valid JSON", .{name});
                return error.InvalidEventSchema;
            },
        },
    };
}

/// Rejects `arguments` that break the event type's `inputSchema`.
fn checkArguments(req: *Request, name: []const u8, schema_value: json.Value, arguments: ?json.ObjectMap) !void {
    const failure = json_schema.validate(req.arena, schema_value, .{ .object = arguments orelse .empty }, .{}) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        error.TooDeep => return req.reject(.invalid_params, "Invalid arguments: nested too deeply to validate"),
        error.PatternTooExpensive => return req.reject(.invalid_params, "Invalid arguments: too expensive to match against a pattern"),
        error.UnresolvedRef, error.UnsupportedPattern, error.InvalidSchema => |e| {
            log.warn("event {s}: inputSchema cannot be validated: {s}", .{ name, @errorName(e) });
            return e;
        },
    };
    const f = failure orelse return;
    return req.reject(.invalid_params, if (f.instance_path.len == 0)
        try std.fmt.allocPrint(req.arena, "Invalid arguments for event {s}: {s}", .{ name, f.message })
    else
        try std.fmt.allocPrint(req.arena, "Invalid arguments for event {s}: {s}: {s}", .{ name, f.instance_path, f.message }));
}

const testing = std.testing;

test "an event type is listed with poll delivery" {
    const Noop = struct {
        fn check(_: *Context, _: ?json.ObjectMap, _: ?[]const u8) !Batch {
            return .{};
        }
    };
    const text = try Stringify.valueAlloc(testing.allocator, EventType{
        .name = "email.received",
        .description = "New email",
        .inputSchema = .{ .raw = "{ \"type\": \"object\" }" },
        .check = Noop.check,
    }, .{});
    defer testing.allocator.free(text);
    try testing.expectEqualStrings(
        \\{"name":"email.received","description":"New email","delivery":["poll"],"inputSchema":{"type":"object"}}
    , text);
}

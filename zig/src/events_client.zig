//! The client side of the events extension's poll delivery (SEP-3415). A
//! subscription is an event name and its arguments, and the client owns its
//! state: a `Subscription` keeps the cursor, the ids of the events already
//! delivered and the wait the server asked for, and `Client.next` runs one
//! turn of its poll loop.
//!
//! ```zig
//! // `client` is an `mcp.Client` that declares `fastmcp.events.extension_id`.
//! var events: fastmcp.events.Client(@TypeOf(client)) = .init(gpa, &client);
//! defer events.deinit();
//! var sub: fastmcp.events.Subscription = try .init(gpa, "email.received", .{});
//! defer sub.deinit();
//! while (true) {
//!     defer _ = arena.reset(.retain_capacity);
//!     switch (try events.next(arena.allocator(), &sub)) {
//!         // Handle the events, then persist `batch.cursor` to resume from.
//!         .batch => |batch| for (batch.events) |event| handle(event),
//!         // The server ended the subscription.
//!         .failure => break,
//!     }
//! }
//! ```

const std = @import("std");
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;

const mcp = @import("mcp");
const Response = mcp.client.Response;
const RequestOptions = mcp.client.RequestOptions;

const log = std.log.scoped(.fastmcp_events);

/// The events methods over `C`, an `mcp.Client`. Like it, usable from several
/// tasks at once.
pub fn Client(comptime C: type) type {
    return struct {
        const Self = @This();
        pub const Error = mcp.client.Error;

        /// Borrowed.
        client: *C,
        gpa: Allocator,
        /// Guards `headers`.
        mutex: Io.Mutex = .init,
        /// `x-mcp-header` mirrors per event type, from the last `list`; owned
        /// by `headers_arena`, except for the table.
        headers: std.StringHashMapUnmanaged([]const mcp.client.ParamHeader) = .empty,
        headers_arena: std.heap.ArenaAllocator,

        pub fn init(gpa: Allocator, client: *C) Self {
            return .{ .client = client, .gpa = gpa, .headers_arena = .init(gpa) };
        }

        pub fn deinit(self: *Self) void {
            self.headers.deinit(self.gpa);
            self.headers_arena.deinit();
            self.* = undefined;
        }

        /// `events/list`: one page of the event types the server offers.
        /// Remembers which subscription arguments each event type mirrors
        /// into `Mcp-Param-*` headers, and drops event types whose header
        /// annotations are invalid, as for tools.
        pub fn list(self: *Self, arena: Allocator, cursor: ?[]const u8) Error!Response {
            return self.listWith(arena, cursor, .{});
        }

        pub fn listWith(self: *Self, arena: Allocator, cursor: ?[]const u8, options: RequestOptions) Error!Response {
            var params: json.ObjectMap = .empty;
            if (cursor) |c| try params.put(arena, "cursor", .{ .string = c });
            var response = try self.client.requestWith(arena, "events/list", params, options);
            if (response != .result) return response;
            const types = switch (response.result.get("events") orelse return response) {
                .array => |a| a,
                else => return response,
            };
            self.mutex.lockUncancelable(self.client.io);
            defer self.mutex.unlock(self.client.io);
            if (cursor == null) {
                self.headers.clearRetainingCapacity();
                _ = self.headers_arena.reset(.retain_capacity);
            }
            const a = self.headers_arena.allocator();
            var kept: json.Array = .init(arena);
            for (types.items) |event_type| {
                const mirrors = (try mcp.client.paramHeaders(a, event_type)) orelse {
                    log.warn("dropping an event type with invalid x-mcp-header annotations", .{});
                    continue;
                };
                try kept.append(event_type);
                if (mirrors.len == 0) continue;
                const name = switch (event_type.object.get("name") orelse continue) {
                    .string => |str| str,
                    else => continue,
                };
                try self.headers.put(self.gpa, try a.dupe(u8, name), mirrors);
            }
            try response.result.put(arena, "events", .{ .array = kept });
            return response;
        }

        /// `events/poll`: what happened to subscription (`name`,
        /// `poll.arguments`) since `poll.cursor`. The result carries
        /// `events`, the `cursor` for the next poll, `truncated`, `hasMore`
        /// and `nextPollMs`; `next` acts on them.
        pub fn poll(self: *Self, arena: Allocator, name: []const u8, request: PollOptions) Error!Response {
            return self.pollWith(arena, name, request, .{});
        }

        pub fn pollWith(self: *Self, arena: Allocator, name: []const u8, request: PollOptions, options: RequestOptions) Error!Response {
            var params: json.ObjectMap = .empty;
            try params.put(arena, "name", .{ .string = name });
            if (request.arguments) |arguments| try params.put(arena, "arguments", .{ .object = arguments });
            try params.put(arena, "cursor", if (request.cursor) |c| .{ .string = c } else .null);
            if (request.max_age_ms) |ms| try params.put(arena, "maxAgeMs", .{ .integer = std.math.cast(i64, ms) orelse std.math.maxInt(i64) });
            if (request.max_events) |n| try params.put(arena, "maxEvents", .{ .integer = std.math.cast(i64, n) orelse std.math.maxInt(i64) });

            var headers: std.ArrayList(std.http.Header) = .empty;
            try headers.appendSlice(arena, options.headers);
            try headers.append(arena, .{ .name = "mcp-name", .value = try mcp.client.encodeHeaderValue(arena, name) });
            if (request.arguments) |arguments| {
                self.mutex.lockUncancelable(self.client.io);
                defer self.mutex.unlock(self.client.io);
                if (self.headers.get(name)) |mirrors| try mcp.client.appendParamHeaders(arena, &headers, mirrors, arguments);
            }
            var with_headers = options;
            with_headers.headers = headers.items;
            return self.client.requestWith(arena, "events/poll", params, with_headers);
        }

        /// One turn of `sub`'s poll loop: waits as long as the previous poll
        /// asked (not at all after `hasMore`, and never less than
        /// `Subscription.Options.min_poll_ms` otherwise), polls, and returns
        /// the events not seen before. Call it in a loop; cancel the calling
        /// task to stop. A `failure` is the server ending the subscription
        /// (`codes.not_found`, `codes.forbidden`, ...): stop polling.
        pub fn next(self: *Self, arena: Allocator, sub: *Subscription) Error!Polled {
            if (sub.wait_ms > 0) try self.client.io.sleep(.fromMilliseconds(@intCast(sub.wait_ms)), .awake);
            return switch (try self.poll(arena, sub.name, sub.poll())) {
                .failure => |f| .{ .failure = f },
                .result => |result| .{ .batch = try sub.accept(arena, result) },
            };
        }
    };
}

/// What one `events/poll` sends beside the event name.
pub const PollOptions = struct {
    /// The subscription's arguments, as the event type's `inputSchema`
    /// describes them.
    arguments: ?json.ObjectMap = null,
    /// The cursor of the previous poll's result. Null starts from now: the
    /// server returns no events and a cursor for later polls.
    cursor: ?[]const u8 = null,
    /// Do not replay events older than this many milliseconds.
    max_age_ms: ?u64 = null,
    /// The most events the server may return.
    max_events: ?u64 = null,
};

/// The new events of one poll.
pub const Delivered = struct {
    /// `EventOccurrence` objects (`eventId`, `name`, `timestamp`, `data`)
    /// not delivered before, in the order the server sent them. Borrows the
    /// poll's arena.
    events: []const json.ObjectMap,
    /// The server started later than the cursor it was sent: events may
    /// have been skipped, so state derived from them needs a refresh.
    truncated: bool,
    /// The position after this batch, to persist once the events are
    /// handled; null when the event type cannot replay. Borrows the
    /// subscription until its next poll.
    cursor: ?[]const u8,
};

pub const Polled = union(enum) {
    batch: Delivered,
    failure: mcp.client.Response.Failure,
};

/// The client's state of one poll-mode subscription: its cursor, the event
/// ids already delivered and when to poll next. `Client.next` drives
/// it; `poll` and `accept` are its two halves for a caller with its own
/// scheduling. Not safe for concurrent use.
pub const Subscription = struct {
    gpa: Allocator,
    /// Borrowed.
    name: []const u8,
    options: Options,
    /// Owned.
    cursor: ?[]u8,
    /// The ids of the last `Options.dedupe_window` events delivered, oldest
    /// first. Owns its keys.
    seen: std.StringArrayHashMapUnmanaged(void) = .empty,
    /// How long to wait before the next poll.
    wait_ms: u64 = 0,

    pub const Options = struct {
        /// Borrowed for the subscription's lifetime.
        arguments: ?json.ObjectMap = null,
        /// A cursor persisted earlier, to resume from. Copied.
        cursor: ?[]const u8 = null,
        max_age_ms: ?u64 = null,
        max_events: ?u64 = null,
        /// The shortest wait between polls, whatever `nextPollMs` says, so a
        /// misbehaving server cannot induce a tight loop.
        min_poll_ms: u64 = 1000,
        /// How many delivered event ids are remembered to drop duplicates;
        /// 0 delivers everything.
        dedupe_window: usize = 1024,
    };

    pub fn init(gpa: Allocator, name: []const u8, options: Options) Allocator.Error!Subscription {
        return .{
            .gpa = gpa,
            .name = name,
            .options = options,
            .cursor = if (options.cursor) |c| try gpa.dupe(u8, c) else null,
        };
    }

    pub fn deinit(sub: *Subscription) void {
        if (sub.cursor) |c| sub.gpa.free(c);
        for (sub.seen.keys()) |id| sub.gpa.free(id);
        sub.seen.deinit(sub.gpa);
        sub.* = undefined;
    }

    /// The next poll to send. Borrows the subscription.
    pub fn poll(sub: *const Subscription) PollOptions {
        return .{
            .arguments = sub.options.arguments,
            .cursor = sub.cursor,
            .max_age_ms = sub.options.max_age_ms,
            .max_events = sub.options.max_events,
        };
    }

    /// Takes in the result of the poll `poll` described: stores its cursor,
    /// sets the wait before the next poll and returns the events not
    /// delivered before. A failure leaves the subscription as it was.
    pub fn accept(sub: *Subscription, arena: Allocator, result: json.ObjectMap) (Allocator.Error || error{InvalidResponse})!Delivered {
        const occurrences = switch (result.get("events") orelse return error.InvalidResponse) {
            .array => |a| a.items,
            else => return error.InvalidResponse,
        };
        var fresh: std.ArrayList(json.ObjectMap) = .empty;
        var ids: std.ArrayList([]const u8) = .empty;
        for (occurrences) |occurrence| {
            if (occurrence != .object) return error.InvalidResponse;
            const id = switch (occurrence.object.get("eventId") orelse return error.InvalidResponse) {
                .string => |s| s,
                else => return error.InvalidResponse,
            };
            if (sub.options.dedupe_window > 0) {
                if (sub.seen.contains(id)) continue;
                for (ids.items) |earlier| {
                    if (std.mem.eql(u8, earlier, id)) break;
                } else {
                    try ids.append(arena, id);
                    try fresh.append(arena, occurrence.object);
                }
            } else try fresh.append(arena, occurrence.object);
        }
        const cursor: ?[]u8 = switch (result.get("cursor") orelse .null) {
            .string => |c| try sub.gpa.dupe(u8, c),
            .null => null,
            else => return error.InvalidResponse,
        };
        errdefer if (cursor) |c| sub.gpa.free(c);

        try sub.seen.ensureUnusedCapacity(sub.gpa, ids.items.len);
        var remembered: usize = 0;
        errdefer for (0..remembered) |_| sub.gpa.free(sub.seen.pop().?.key);
        for (ids.items) |id| {
            sub.seen.putAssumeCapacity(try sub.gpa.dupe(u8, id), {});
            remembered += 1;
        }
        while (sub.seen.count() > sub.options.dedupe_window) {
            const oldest = sub.seen.keys()[0];
            sub.seen.orderedRemoveAt(0);
            sub.gpa.free(oldest);
        }

        if (sub.cursor) |old| sub.gpa.free(old);
        sub.cursor = cursor;
        const has_more = switch (result.get("hasMore") orelse .null) {
            .bool => |b| b,
            else => false,
        };
        const next_poll_ms: u64 = switch (result.get("nextPollMs") orelse .null) {
            .integer => |ms| @intCast(std.math.clamp(ms, 0, std.math.maxInt(u32))),
            else => 0,
        };
        sub.wait_ms = if (has_more) 0 else @max(next_poll_ms, sub.options.min_poll_ms);
        return .{
            .events = fresh.items,
            .truncated = switch (result.get("truncated") orelse .null) {
                .bool => |b| b,
                else => false,
            },
            .cursor = sub.cursor,
        };
    }
};

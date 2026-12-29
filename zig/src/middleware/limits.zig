//! Middleware that limits how often a client may ask and how much it gets.

const std = @import("std");
const Io = std.Io;
const Allocator = std.mem.Allocator;

const mcp = @import("mcp");
const schema = mcp.schema;
const mw = @import("../middleware.zig");
const components = @import("../components.zig");
const Context = @import("../Context.zig");
const Sink = @import("log.zig").Sink;

const rate_limited: mcp.jsonrpc.ErrorCode = @fromBackingInt(@intCast(-32000));

/// Names the client a request counts against. The name is copied.
pub const ClientOf = *const fn (ctx: *Context) []const u8;

/// A `ClientOf` that counts each bearer token's client apart, and requests
/// without a token together.
pub fn perToken(ctx: *Context) []const u8 {
    const token = ctx.auth() orelse return "anonymous";
    return token.client_id orelse "anonymous";
}

/// One `State` per client, dropped once it has been idle so long that a new
/// one would be the same.
fn PerClient(comptime State: type) type {
    return struct {
        const Self = @This();
        const Entry = struct {
            node: std.DoublyLinkedList.Node = .{},
            client: []const u8,
            used: Io.Timestamp,
            state: State,
        };
        /// Bounds the work one request does for others.
        const max_pruned = 64;

        entries: std.StringHashMapUnmanaged(*Entry) = .empty,
        /// Least recently used first.
        order: std.DoublyLinkedList = .{},

        fn deinit(self: *Self, gpa: Allocator) void {
            while (self.order.first) |node| self.drop(gpa, entryOf(node));
            self.entries.deinit(gpa);
        }

        fn entryOf(node: *std.DoublyLinkedList.Node) *Entry {
            return @alignCast(@as(*align(@alignOf(std.DoublyLinkedList.Node)) Entry, @fieldParentPtr("node", node)));
        }

        fn drop(self: *Self, gpa: Allocator, entry: *Entry) void {
            self.order.remove(&entry.node);
            _ = self.entries.remove(entry.client);
            entry.state.deinit(gpa);
            gpa.free(entry.client);
            gpa.destroy(entry);
        }

        /// The state of `client`, made with `fresh` when it has none.
        fn get(self: *Self, gpa: Allocator, client: []const u8, now: Io.Timestamp, idle: ?Io.Duration, fresh: State) Allocator.Error!*State {
            if (idle) |limit| for (0..max_pruned) |_| {
                const oldest = entryOf(self.order.first orelse break);
                if (oldest.used.durationTo(now).toNanoseconds() <= limit.toNanoseconds()) break;
                self.drop(gpa, oldest);
            };
            if (self.entries.get(client)) |entry| {
                entry.used = now;
                self.order.remove(&entry.node);
                self.order.append(&entry.node);
                return &entry.state;
            }
            const entry = try gpa.create(Entry);
            errdefer gpa.destroy(entry);
            const name = try gpa.dupe(u8, client);
            errdefer gpa.free(name);
            entry.* = .{ .client = name, .used = now, .state = fresh };
            try self.entries.put(gpa, name, entry);
            self.order.append(&entry.node);
            return &entry.state;
        }
    };
}

const Bucket = struct {
    tokens: f64,
    refilled: Io.Timestamp,

    fn deinit(_: *Bucket, _: Allocator) void {}

    fn take(b: *Bucket, now: Io.Timestamp, capacity: f64, per_second: f64) bool {
        const elapsed = seconds(b.refilled.durationTo(now));
        b.tokens = @min(capacity, b.tokens + elapsed * per_second);
        b.refilled = now;
        if (b.tokens < 1) return false;
        b.tokens -= 1;
        return true;
    }
};

fn seconds(d: Io.Duration) f64 {
    return @as(f64, @floatFromInt(d.toNanoseconds())) / std.time.ns_per_s;
}

/// Allows a steady rate of requests with bursts above it (a token bucket),
/// like python FastMCP's `RateLimitingMiddleware`. `deinit` frees its
/// buckets.
pub const RateLimit = struct {
    gpa: Allocator,
    max_requests_per_second: f64 = 10,
    /// The most requests at once. Null is twice the rate, and at least one
    /// unless the rate is zero, which refuses everything.
    burst_capacity: ?u32 = null,
    /// One bucket per client. Null is one bucket for everyone.
    client_of: ?ClientOf = null,

    mutex: Io.Mutex = .init,
    buckets: PerClient(Bucket) = .{},

    pub fn deinit(r: *RateLimit) void {
        r.buckets.deinit(r.gpa);
    }

    fn capacity(r: *const RateLimit) f64 {
        if (r.burst_capacity) |most| return @floatFromInt(most);
        const twice = @trunc(r.max_requests_per_second * 2);
        return if (r.max_requests_per_second > 0) @max(1, twice) else 0;
    }

    /// How long until an untouched bucket is full again; null is never.
    fn idle(r: *const RateLimit) ?Io.Duration {
        const full = r.capacity();
        if (full <= 0) return .zero;
        if (r.max_requests_per_second <= 0) return null;
        const ns = full / r.max_requests_per_second * std.time.ns_per_s;
        return .fromNanoseconds(@trunc(@min(ns, 1e18)));
    }

    /// Whether one more request of `client` is allowed at `now`.
    fn allow(r: *RateLimit, io: Io, client: []const u8, now: Io.Timestamp) Allocator.Error!bool {
        r.mutex.lockUncancelable(io);
        defer r.mutex.unlock(io);
        const most = r.capacity();
        const bucket = try r.buckets.get(r.gpa, client, now, r.idle(), .{ .tokens = most, .refilled = now });
        return bucket.take(now, most, r.max_requests_per_second);
    }

    pub fn onRequest(r: *RateLimit, ctx: *Context, message: mw.Message, next: mw.NextMessage) anyerror!mw.AnyReply {
        const client = if (r.client_of) |f| f(ctx) else "global";
        if (!try r.allow(ctx.io, client, .now(ctx.io, .awake)))
            return ctx.reject(rate_limited, try ctx.print("Rate limit exceeded for client: {s}", .{client}));
        return next.run(ctx, message);
    }
};

/// The times of the requests still inside the window, oldest first.
const Window = struct {
    times: std.Deque(Io.Timestamp) = .empty,

    fn deinit(w: *Window, gpa: Allocator) void {
        w.times.deinit(gpa);
    }

    fn take(w: *Window, gpa: Allocator, now: Io.Timestamp, most: usize, window: Io.Duration) Allocator.Error!bool {
        while (w.times.front()) |oldest| {
            if (oldest.durationTo(now).toNanoseconds() <= window.toNanoseconds()) break;
            _ = w.times.popFront();
        }
        if (w.times.len >= most) return false;
        try w.times.pushBack(gpa, now);
        return true;
    }
};

/// Allows a number of requests in any window of time, like python FastMCP's
/// `SlidingWindowRateLimitingMiddleware`. `deinit` frees its windows.
pub const SlidingWindow = struct {
    gpa: Allocator,
    max_requests: usize,
    window_minutes: u32 = 1,
    /// One window per client. Null is one for everyone.
    client_of: ?ClientOf = null,

    mutex: Io.Mutex = .init,
    windows: PerClient(Window) = .{},

    pub fn deinit(s: *SlidingWindow) void {
        s.windows.deinit(s.gpa);
    }

    fn allow(s: *SlidingWindow, io: Io, client: []const u8, now: Io.Timestamp) Allocator.Error!bool {
        s.mutex.lockUncancelable(io);
        defer s.mutex.unlock(io);
        const window: Io.Duration = .fromSeconds(@as(i64, s.window_minutes) * 60);
        const state = try s.windows.get(s.gpa, client, now, window, .{});
        return state.take(s.gpa, now, s.max_requests, window);
    }

    pub fn onRequest(s: *SlidingWindow, ctx: *Context, message: mw.Message, next: mw.NextMessage) anyerror!mw.AnyReply {
        const client = if (s.client_of) |f| f(ctx) else "global";
        if (!try s.allow(ctx.io, client, .now(ctx.io, .awake)))
            return ctx.reject(rate_limited, try ctx.print("Rate limit exceeded: {d} requests per {d} minutes for client: {s}", .{ s.max_requests, s.window_minutes, client }));
        return next.run(ctx, message);
    }
};

/// Cuts a tool result that is too large down to one text that fits, like
/// python FastMCP's `ResponseLimitingMiddleware`. A limited tool is listed
/// without its `outputSchema`, which a cut result could not keep.
pub const ResponseLimit = struct {
    sink: Sink = .{},
    /// Bytes of the result as JSON.
    max_size: usize = 1_000_000,
    truncation_suffix: []const u8 = "\n\n[Response truncated due to size limit]",
    /// Only these tools; null is all of them.
    tools: ?[]const []const u8 = null,

    fn limits(r: *const ResponseLimit, name: []const u8) bool {
        for (r.tools orelse return true) |t| if (std.mem.eql(u8, t, name)) return true;
        return false;
    }

    pub fn onListTools(r: *ResponseLimit, ctx: *Context, params: void, next: mw.Next(.list_tools)) anyerror![]const components.Tool {
        const tools = try ctx.arena.dupe(components.Tool, try next.run(ctx, params));
        for (tools) |*tool| if (r.limits(tool.info.name)) {
            tool.info.outputSchema = null;
        };
        return tools;
    }

    pub fn onCallTool(r: *ResponseLimit, ctx: *Context, call: schema.CallToolParams, next: mw.Next(.call_tool)) anyerror!mcp.ToolOutcome {
        const outcome = try next.run(ctx, call);
        if (outcome != .complete or !r.limits(call.name)) return outcome;
        const result = outcome.complete;
        const size = try sizeOf(ctx, result);
        if (size <= r.max_size) return outcome;
        r.sink.print(ctx, .warn, "Tool '{s}' response exceeds size limit: {d} bytes > {d} bytes, truncating", .{ call.name, size, r.max_size });

        var texts: std.ArrayList(u8) = .empty;
        var any = false;
        for (result.content) |block| switch (block) {
            .text => |t| {
                if (any) try texts.appendSlice(ctx.arena, "\n\n");
                try texts.appendSlice(ctx.arena, t.text);
                any = true;
            },
            else => {},
        };
        const text = if (any) texts.items else try serialized(ctx, result);

        // The longest prefix of whole characters whose result fits.
        var low: usize = 0;
        var high = text.len;
        while (low < high) {
            const middle = low + (high - low + 1) / 2;
            if (try sizeOf(ctx, try r.cut(ctx, result, text[0..boundary(text, middle)])) <= r.max_size)
                low = middle
            else
                high = middle - 1;
        }
        return .{ .complete = try r.cut(ctx, result, text[0..boundary(text, low)]) };
    }

    fn cut(r: *const ResponseLimit, ctx: *Context, whole: schema.CallToolResult, prefix: []const u8) !schema.CallToolResult {
        return .{
            .content = try ctx.arena.dupe(schema.Content, &.{.fromText(try ctx.print("{s}{s}", .{ prefix, r.truncation_suffix }))}),
            ._meta = whole._meta,
            .isError = whole.isError,
        };
    }

    /// The end of the last whole character of `text[0..end]`.
    fn boundary(text: []const u8, end: usize) usize {
        var i = end;
        while (i > 0 and i < text.len and text[i] & 0xC0 == 0x80) i -= 1;
        return i;
    }

    fn serialized(ctx: *Context, result: schema.CallToolResult) ![]const u8 {
        return mcp.json_text.valueAlloc(ctx.arena, result, .{ .emit_null_optional_fields = false });
    }

    fn sizeOf(ctx: *Context, result: schema.CallToolResult) !usize {
        var discarding: Io.Writer.Discarding = .init(&.{});
        var jw: std.json.Stringify = .{ .writer = &discarding.writer, .options = .{ .emit_null_optional_fields = false } };
        mcp.json_text.write(&jw, result) catch return (try serialized(ctx, result)).len;
        return @intCast(discarding.fullCount());
    }
};

const testing = std.testing;

fn at(ms: i64) Io.Timestamp {
    return .fromNanoseconds(@as(i96, ms) * std.time.ns_per_ms);
}

test "a bucket allows a burst, then the steady rate" {
    var r: RateLimit = .{ .gpa = testing.allocator, .max_requests_per_second = 2, .burst_capacity = 3 };
    defer r.deinit();
    const io = testing.io;
    for (0..3) |_| try testing.expect(try r.allow(io, "a", at(0)));
    try testing.expect(!try r.allow(io, "a", at(0)));
    try testing.expect(try r.allow(io, "b", at(0)));
    try testing.expect(!try r.allow(io, "a", at(400)));
    try testing.expect(try r.allow(io, "a", at(500)));
    try testing.expect(!try r.allow(io, "a", at(500)));
    // Full again after 1.5s of rest, so idle clients are forgotten.
    try testing.expect(try r.allow(io, "c", at(9000)));
    try testing.expectEqual(@as(u32, 1), r.buckets.entries.count());
}

test "a rate of zero refuses everything, unless a burst is allowed" {
    var none: RateLimit = .{ .gpa = testing.allocator, .max_requests_per_second = 0 };
    defer none.deinit();
    try testing.expect(!try none.allow(testing.io, "a", at(0)));
    var once: RateLimit = .{ .gpa = testing.allocator, .max_requests_per_second = 0, .burst_capacity = 1 };
    defer once.deinit();
    try testing.expect(try once.allow(testing.io, "a", at(0)));
    // It never refills, so it is never forgotten either.
    try testing.expect(!try once.allow(testing.io, "a", at(1_000_000_000)));
}

test "a window counts the requests of the last minutes" {
    var s: SlidingWindow = .{ .gpa = testing.allocator, .max_requests = 2 };
    defer s.deinit();
    const io = testing.io;
    try testing.expect(try s.allow(io, "a", at(0)));
    try testing.expect(try s.allow(io, "a", at(30_000)));
    try testing.expect(!try s.allow(io, "a", at(59_000)));
    try testing.expect(try s.allow(io, "b", at(59_000)));
    try testing.expect(try s.allow(io, "a", at(60_001)));
    try testing.expect(!try s.allow(io, "a", at(60_002)));
}

test "limiters give back what they took when memory runs out" {
    try testing.checkAllAllocationFailures(testing.allocator, struct {
        fn run(gpa: Allocator) !void {
            var s: SlidingWindow = .{ .gpa = gpa, .max_requests = 2 };
            defer s.deinit();
            _ = try s.allow(testing.io, "a", at(0));
            _ = try s.allow(testing.io, "b", at(100_000));
            var r: RateLimit = .{ .gpa = gpa };
            defer r.deinit();
            _ = try r.allow(testing.io, "a", at(0));
            _ = try r.allow(testing.io, "b", at(100_000));
        }
    }.run, .{});
}

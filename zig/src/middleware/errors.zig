//! Middleware for what goes wrong: counting, translating and retrying.

const std = @import("std");
const Io = std.Io;
const Allocator = std.mem.Allocator;

const mw = @import("../middleware.zig");
const Context = @import("../root.zig").Context;
const Sink = @import("log.zig").Sink;

/// Whether `err` says how the message went. Running out of memory, being
/// cancelled and asking the user (`ctx.elicit`) do not.
fn isFailure(err: anyerror) bool {
    return switch (err) {
        error.OutOfMemory, error.Canceled, error.InputRequired => false,
        else => true,
    };
}

/// Logs and counts every error, and makes it a JSON-RPC error with the code
/// that fits, like python FastMCP's `ErrorHandlingMiddleware`. `deinit` frees
/// the counts.
pub const ErrorHandling = struct {
    gpa: Allocator,
    sink: Sink = .{},
    /// Called with each error, after it is logged.
    on_error: ?*const fn (ctx: *Context, message: mw.Message, err: anyerror) void = null,
    /// Off, errors go on as they were: a tool's stays an `isError` result.
    transform_errors: bool = true,

    mutex: Io.Mutex = .init,
    counts: std.StringArrayHashMapUnmanaged(u64) = .empty,

    /// Method names come from clients, so the counts are bounded; the rest
    /// are counted together under this key.
    pub const other_key = "<other>";
    const max_keys = 1000;

    pub fn deinit(e: *ErrorHandling) void {
        for (e.counts.keys()) |key| e.gpa.free(key);
        e.counts.deinit(e.gpa);
    }

    /// How often `err` ended a message of `method`.
    pub fn count(e: *ErrorHandling, io: Io, err: anyerror, method: []const u8) u64 {
        e.mutex.lockUncancelable(io);
        defer e.mutex.unlock(io);
        for (e.counts.keys(), e.counts.values()) |key, n| if (isKey(key, err, method)) return n;
        return 0;
    }

    pub fn onMessage(e: *ErrorHandling, ctx: *Context, message: mw.Message, next: mw.NextMessage) anyerror!mw.AnyReply {
        return next.run(ctx, message) catch |err| {
            if (!isFailure(err)) return err;
            const text = ctx.errorMessage(err);
            e.bump(ctx.io, err, message.method) catch {};
            e.sink.print(ctx, .err, "Error in {s}: {s}: {s}", .{ message.method, @errorName(err), text });
            if (e.on_error) |f| f(ctx, message, err);
            if (err == error.Rejected or !e.transform_errors) return err;
            return switch (kindOf(err)) {
                .invalid => ctx.reject(.invalid_params, try ctx.print("Invalid params: {s}", .{text})),
                .missing => if (std.mem.startsWith(u8, message.method, "resources/"))
                    ctx.reject(code(-32002), try ctx.print("Resource not found: {s}", .{text}))
                else
                    ctx.reject(code(-32001), try ctx.print("Not found: {s}", .{text})),
                .denied => ctx.reject(code(-32000), try ctx.print("Permission denied: {s}", .{text})),
                .timeout => ctx.reject(code(-32000), try ctx.print("Request timeout: {s}", .{text})),
                .internal => ctx.reject(.internal_error, try ctx.print("Internal error: {s}", .{text})),
            };
        };
    }

    fn bump(e: *ErrorHandling, io: Io, err: anyerror, method: []const u8) Allocator.Error!void {
        e.mutex.lockUncancelable(io);
        defer e.mutex.unlock(io);
        for (e.counts.keys(), e.counts.values()) |key, *n| if (isKey(key, err, method)) {
            n.* += 1;
            return;
        };
        if (e.counts.count() >= max_keys - 1) if (e.counts.getPtr(other_key)) |n| {
            n.* += 1;
            return;
        };
        const key = if (e.counts.count() < max_keys - 1)
            try std.fmt.allocPrint(e.gpa, "{s}:{s}", .{ @errorName(err), method })
        else
            try e.gpa.dupe(u8, other_key);
        errdefer e.gpa.free(key);
        try e.counts.put(e.gpa, key, 1);
    }

    fn isKey(key: []const u8, err: anyerror, method: []const u8) bool {
        const name = @errorName(err);
        return key.len == name.len + 1 + method.len and std.mem.startsWith(u8, key, name) and
            key[name.len] == ':' and std.mem.endsWith(u8, key, method);
    }

    const Kind = enum { invalid, missing, denied, timeout, internal };

    fn kindOf(err: anyerror) Kind {
        return switch (err) {
            error.InvalidArguments, error.InvalidArgument, error.InvalidParams, error.InvalidCharacter, error.Overflow => .invalid,
            error.FileNotFound, error.NotFound => .missing,
            error.AccessDenied, error.PermissionDenied => .denied,
            error.Timeout, error.ConnectionTimedOut => .timeout,
            else => .internal,
        };
    }
};

fn code(n: i32) @import("mcp").jsonrpc.ErrorCode {
    return @fromBackingInt(@intCast(n));
}

/// Runs a request again after an error that may pass, waiting longer each
/// time, like python FastMCP's `RetryMiddleware`. A tool runs again from the
/// top, so use it where running twice is harmless.
pub const Retry = struct {
    sink: Sink = .{},
    max_retries: u32 = 3,
    base_delay: Io.Duration = .fromSeconds(1),
    max_delay: Io.Duration = .fromSeconds(60),
    backoff_multiplier: f64 = 2,
    /// Which errors to retry; by default timeouts and lost connections.
    should_retry: *const fn (err: anyerror) bool = transient,

    pub fn transient(err: anyerror) bool {
        return switch (err) {
            error.Timeout,
            error.ConnectionTimedOut,
            error.ConnectionRefused,
            error.ConnectionResetByPeer,
            error.ConnectionAborted,
            error.BrokenPipe,
            error.NetworkUnreachable,
            error.HostUnreachable,
            => true,
            else => false,
        };
    }

    pub fn onRequest(r: *Retry, ctx: *Context, message: mw.Message, next: mw.NextMessage) anyerror!mw.AnyReply {
        var attempt: u32 = 0;
        while (true) : (attempt += 1) {
            return next.run(ctx, message) catch |err| {
                if (attempt == r.max_retries or !isFailure(err) or !r.should_retry(err)) return err;
                const wait = r.delay(attempt);
                r.sink.print(ctx, .warn, "Request {s} failed (attempt {d}/{d}): {s}. Retrying in {d:.1}s...", .{
                    message.method, attempt + 1, r.max_retries + 1, @errorName(err), @as(f64, @floatFromInt(wait.toMilliseconds())) / 1000,
                });
                try ctx.io.sleep(wait, .awake);
                continue;
            };
        }
    }

    fn delay(r: *const Retry, attempt: u32) Io.Duration {
        const base: f64 = @floatFromInt(r.base_delay.toNanoseconds());
        const most: f64 = @floatFromInt(r.max_delay.toNanoseconds());
        const wanted = base * std.math.pow(f64, r.backoff_multiplier, @floatFromInt(attempt));
        return .fromNanoseconds(@trunc(@min(wanted, most)));
    }
};

test "the delay doubles up to the most" {
    const r: Retry = .{ .max_delay = .fromSeconds(5) };
    try std.testing.expectEqual(@as(i64, 1000), r.delay(0).toMilliseconds());
    try std.testing.expectEqual(@as(i64, 4000), r.delay(2).toMilliseconds());
    try std.testing.expectEqual(@as(i64, 5000), r.delay(3).toMilliseconds());
    try std.testing.expectEqual(@as(i64, 5000), r.delay(4_000_000).toMilliseconds());
}

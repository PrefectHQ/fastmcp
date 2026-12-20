//! Middleware that writes a line about each message.

const std = @import("std");
const json = std.json;
const Io = std.Io;

const mcp = @import("mcp");
const mw = @import("../middleware.zig");
const Context = @import("../root.zig").Context;

/// Where the built-in middleware writes its lines: `std.log` in the scope
/// `fastmcp`, or a function of yours.
pub const Sink = struct {
    context: ?*anyopaque = null,
    writeFn: *const fn (context: ?*anyopaque, level: std.log.Level, line: []const u8) void = standard,

    pub fn write(sink: Sink, level: std.log.Level, line: []const u8) void {
        sink.writeFn(sink.context, level, line);
    }

    /// Formats into the message's arena. A line that does not fit in memory
    /// is dropped: logging never fails a request.
    pub fn print(sink: Sink, ctx: *Context, level: std.log.Level, comptime fmt: []const u8, args: anytype) void {
        sink.write(level, ctx.print(fmt, args) catch return);
    }

    fn standard(_: ?*anyopaque, level: std.log.Level, line: []const u8) void {
        const log = std.log.scoped(.fastmcp);
        switch (level) {
            .err => log.err("{s}", .{line}),
            .warn => log.warn("{s}", .{line}),
            .info => log.info("{s}", .{line}),
            .debug => log.debug("{s}", .{line}),
        }
    }
};

fn milliseconds(start: Io.Timestamp, io: Io) f64 {
    const elapsed: f64 = @floatFromInt(start.untilNow(io, .awake).toNanoseconds());
    return elapsed / std.time.ns_per_ms;
}

/// Logs how long every request took, like python FastMCP's
/// `TimingMiddleware`.
pub const Timing = struct {
    sink: Sink = .{},
    level: std.log.Level = .info,

    pub fn onRequest(t: *Timing, ctx: *Context, message: mw.Message, next: mw.NextMessage) anyerror!mw.AnyReply {
        const start = Io.Timestamp.now(ctx.io, .awake);
        const reply = next.run(ctx, message) catch |err| {
            t.sink.print(ctx, t.level, "Request {s} failed after {d:.2}ms: {s}", .{ message.method, milliseconds(start, ctx.io), ctx.errorMessage(err) });
            return err;
        };
        t.sink.print(ctx, t.level, "Request {s} completed in {d:.2}ms", .{ message.method, milliseconds(start, ctx.io) });
        return reply;
    }
};

/// Logs how long each tool, resource, prompt and list took, by name, like
/// python FastMCP's `DetailedTimingMiddleware`.
pub const DetailedTiming = struct {
    sink: Sink = .{},
    level: std.log.Level = .info,

    pub fn onRequest(t: *DetailedTiming, ctx: *Context, message: mw.Message, next: mw.NextMessage) anyerror!mw.AnyReply {
        const what = switch (message.params) {
            .call_tool => |p| try ctx.print("Tool '{s}'", .{p.name}),
            .read_resource => |p| try ctx.print("Resource '{s}'", .{p.uri}),
            .get_prompt => |p| try ctx.print("Prompt '{s}'", .{p.name}),
            .list_tools => "List tools",
            .list_resources => "List resources",
            .list_resource_templates => "List resource templates",
            .list_prompts => "List prompts",
            .discover, .other, .notification => return next.run(ctx, message),
        };
        const start = Io.Timestamp.now(ctx.io, .awake);
        const reply = next.run(ctx, message) catch |err| {
            t.sink.print(ctx, t.level, "{s} failed after {d:.2}ms: {s}", .{ what, milliseconds(start, ctx.io), ctx.errorMessage(err) });
            return err;
        };
        t.sink.print(ctx, t.level, "{s} completed in {d:.2}ms", .{ what, milliseconds(start, ctx.io) });
        return reply;
    }
};

/// Logs every message before and after it is handled, like python FastMCP's
/// `LoggingMiddleware`, and (`.structured`) `StructuredLoggingMiddleware`.
pub const Logging = struct {
    sink: Sink = .{},
    level: std.log.Level = .info,
    /// One JSON object per line instead of `key=value`.
    structured: bool = false,
    /// The message's params, as JSON. They may hold secrets.
    include_payloads: bool = false,
    include_payload_length: bool = false,
    /// A quarter of the payload's length.
    estimate_payload_tokens: bool = false,
    /// Cuts a longer payload, at a character boundary.
    max_payload_length: ?usize = 1000,
    /// Only these methods; null is all of them.
    methods: ?[]const []const u8 = null,

    pub fn onMessage(l: *Logging, ctx: *Context, message: mw.Message, next: mw.NextMessage) anyerror!mw.AnyReply {
        if (l.methods) |methods| {
            for (methods) |m| {
                if (std.mem.eql(u8, m, message.method)) break;
            } else return next.run(ctx, message);
        }
        l.before(ctx, message) catch {};
        const kind = if (message.isNotification()) "notification" else "request";
        const start = Io.Timestamp.now(ctx.io, .awake);
        const reply = next.run(ctx, message) catch |err| {
            l.line(ctx, .err, .{
                .event = try ctx.print("{s}_error", .{kind}),
                .method = message.method,
                .source = "client",
                .duration_ms = rounded(milliseconds(start, ctx.io)),
                .@"error" = ctx.errorMessage(err),
            }) catch {};
            return err;
        };
        l.line(ctx, l.level, .{
            .event = try ctx.print("{s}_success", .{kind}),
            .method = message.method,
            .source = "client",
            .duration_ms = rounded(milliseconds(start, ctx.io)),
        }) catch {};
        return reply;
    }

    fn before(l: *Logging, ctx: *Context, message: mw.Message) !void {
        const kind = if (message.isNotification()) "notification" else "request";
        const wanted = l.include_payloads or l.include_payload_length or l.estimate_payload_tokens;
        const payload: []const u8 = if (wanted) try payloadOf(ctx, message) else "";
        try l.line(ctx, l.level, .{
            .event = try ctx.print("{s}_start", .{kind}),
            .method = message.method,
            .source = "client",
            .payload_tokens = if (l.estimate_payload_tokens) @as(?usize, payload.len / 4) else null,
            .payload_length = if (l.include_payload_length) @as(?usize, payload.len) else null,
            .payload = if (l.include_payloads) @as(?[]const u8, try l.cut(ctx, payload)) else null,
        });
    }

    fn cut(l: *Logging, ctx: *Context, payload: []const u8) ![]const u8 {
        var end = l.max_payload_length orelse return payload;
        if (payload.len <= end) return payload;
        while (end > 0 and payload[end] & 0xC0 == 0x80) end -= 1;
        return ctx.print("{s}...", .{payload[0..end]});
    }

    /// `fields` on one line; a null field is left out.
    fn line(l: *Logging, ctx: *Context, level: std.log.Level, fields: anytype) !void {
        if (l.structured) return l.sink.write(level, try mcp.json_text.valueAlloc(ctx.arena, fields, .{ .emit_null_optional_fields = false }));
        var out: Io.Writer.Allocating = .init(ctx.arena);
        const w = &out.writer;
        inline for (@typeInfo(@TypeOf(fields)).@"struct".field_names) |name| {
            const value = @field(fields, name);
            switch (@typeInfo(@TypeOf(value))) {
                .optional => if (value) |v| try field(w, name, v),
                else => try field(w, name, value),
            }
        }
        return l.sink.write(level, out.written());
    }

    fn field(w: *Io.Writer, name: []const u8, value: anytype) !void {
        if (w.end > 0) try w.writeByte(' ');
        switch (@typeInfo(@TypeOf(value))) {
            .int, .float => try w.print("{s}={d}", .{ name, value }),
            else => try w.print("{s}={s}", .{ name, value }),
        }
    }

    fn rounded(ms: f64) f64 {
        return @round(ms * 100) / 100;
    }
};

fn payloadOf(ctx: *Context, message: mw.Message) ![]const u8 {
    const options: json.Stringify.Options = .{ .emit_null_optional_fields = false };
    return switch (message.params) {
        inline else => |params| switch (@TypeOf(params)) {
            void => "{}",
            ?json.ObjectMap => mcp.json_text.valueAlloc(ctx.arena, json.Value{ .object = params orelse .empty }, options),
            else => mcp.json_text.valueAlloc(ctx.arena, params, options),
        },
    };
}

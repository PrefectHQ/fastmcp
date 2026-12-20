//! Time limits, against what python
//! FastMCP 4.2 answers.

const std = @import("std");
const testing = std.testing;
const fastmcp = @import("root.zig");
const Context = fastmcp.Context;
const Harness = fastmcp.testing.Harness;

const Slow = struct {
    stopped: std.atomic.Value(u32) = .init(0),

    /// Waits for far longer than it may.
    pub fn waits(app: *Slow, ctx: *Context) ![]const u8 {
        defer _ = app.stopped.fetchAdd(1, .acq_rel);
        try ctx.io.sleep(.fromSeconds(3600), .awake);
        return "done";
    }
    /// Never waits, but looks.
    pub fn spins(app: *Slow, ctx: *Context) ![]const u8 {
        defer _ = app.stopped.fetchAdd(1, .acq_rel);
        while (!ctx.cancelled()) std.atomic.spinLoopHint();
        return "gave up";
    }
    pub fn quick(args: struct { n: i64 }) i64 {
        return args.n;
    }
    pub fn fails(ctx: *Context) ![]const u8 {
        return ctx.fail("no luck", .{});
    }
    pub fn asks(ctx: *Context) ![]const u8 {
        return switch (try ctx.elicit("who", struct { name: []const u8 }, "Who?")) {
            .accept => |who| who.name,
            .decline, .cancel => "nobody",
        };
    }
    fn Served(comptime mask: bool) type {
        return fastmcp.Server(Slow, .{ .name = "t", .version = "0", .mask_error_details = mask, .tools = .{
            .waits = .{ .timeout_ms = 200 },
            .spins = .{ .timeout_ms = 20 },
            .quick = .{ .timeout_ms = 3_600_000 },
            .fails = .{ .timeout_ms = 3_600_000 },
            .asks = .{ .timeout_ms = 3_600_000 },
        } });
    }
};

test "a tool past its time limit is stopped, and the call fails" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    inline for (.{ false, true }) |mask| {
        var app: Slow = .{};
        var h: Harness(Slow.Served(mask)) = undefined;
        try h.start(testing.io, testing.allocator, &app);
        defer h.stop();
        const waited = (try h.call(a, "waits", .{})).result;
        try testing.expect(waited.get("isError").?.bool);
        try testing.expectEqualStrings(
            if (mask) "Error calling tool 'waits'" else "Error calling tool 'waits': Tool 'waits' execution timed out after 0.2s",
            fastmcp.testing.firstText(waited).?,
        );
        const spun = (try h.call(a, "spins", .{})).result;
        try testing.expect(spun.get("isError").?.bool);
        // Both had stopped before the client was answered.
        try testing.expectEqual(2, app.stopped.load(.acquire));
        try testing.expectEqualStrings("7", try h.callText(a, "quick", .{ .n = 7 }));
        try testing.expectEqualStrings("no luck", fastmcp.testing.firstText((try h.call(a, "fails", .{})).result).?);
    }
}

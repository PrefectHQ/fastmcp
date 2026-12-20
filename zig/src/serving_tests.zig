//! Completions and time limits, against what python
//! FastMCP 4.2 answers.

const std = @import("std");
const json = std.json;
const testing = std.testing;
const fastmcp = @import("root.zig");
const Context = fastmcp.Context;
const Harness = fastmcp.testing.Harness;

const Suggesting = struct {
    pub fn p(args: struct { a: []const u8 }) []const u8 {
        return args.a;
    }
    pub fn hidden(args: struct { a: []const u8 }) []const u8 {
        return args.a;
    }
    pub fn t(args: struct { a: []const u8 }) []const u8 {
        return args.a;
    }
    pub fn suggest(ctx: *Context, asked: fastmcp.CompletionRequest) !?fastmcp.Completion {
        if (std.mem.eql(u8, asked.value, "none")) return null;
        if (std.mem.eql(u8, asked.value, "boom")) return error.Boom;
        if (std.mem.eql(u8, asked.value, "full")) return .{ .values = &.{"a"}, .total = 9, .has_more = true };
        const out = try ctx.arena.alloc([]const u8, if (std.mem.eql(u8, asked.value, "many")) 150 else 1);
        for (out, 0..) |*o, i| o.* = try ctx.print("{d}", .{i});
        if (out.len == 1) out[0] = if (asked.chosen) |c| c.get("b").?.string else switch (asked.of) {
            inline else => |id| id,
        };
        return .{ .values = out };
    }
    const Server = fastmcp.Server(Suggesting, .{
        .name = "t",
        .version = "0",
        .prompts = .{ .p = .{}, .hidden = .{} },
        .resources = .{ .t = .{ .uri = "x://{a}" } },
        .visibility = &.{fastmcp.transforms.Visibility.Rule{ .enabled = false, .of = .{ .names = &.{"hidden"} } }},
        .completion = "suggest",
    });
};

fn complete(h: anytype, a: std.mem.Allocator, ref: []const u8, value: []const u8) ![]const u8 {
    const params = try std.fmt.allocPrint(a, "{{\"ref\":{s},\"argument\":{{\"name\":\"a\",\"value\":\"{s}\"}}{s}}}", .{
        ref, value, if (std.mem.eql(u8, value, "ctx")) ",\"context\":{\"arguments\":{\"b\":\"1\"}}" else "",
    });
    switch (try h.client.request(a, "completion/complete", (try json.parseFromSliceLeaky(json.Value, a, params, .{})).object)) {
        .failure => |f| return std.fmt.allocPrint(a, "{d} {s}", .{ f.code, f.message }),
        .result => |r| {
            const c = r.get("completion").?.object;
            const values = c.get("values").?.array.items;
            return std.fmt.allocPrint(a, "{d} {s} {?d} {?}", .{
                values.len,
                if (values.len > 0) values[0].string else "-",
                if (c.get("total")) |n| n.integer else null,
                if (c.get("hasMore")) |m| m.bool else null,
            });
        },
    }
}

test "completions" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var app: Suggesting = .{};
    var h: Harness(Suggesting.Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const prompt = "{\"type\":\"ref/prompt\",\"name\":\"p\"}";
    for ([_][3][]const u8{
        .{ prompt, "none", "0 - null null" },
        .{ prompt, "many", "100 0 150 true" },
        .{ prompt, "boom", "-32603 Internal server error" },
        .{ prompt, "full", "1 a 9 true" },
        .{ prompt, "ctx", "1 1 null null" },
        .{ prompt, "z", "1 p null null" },
        .{ "{\"type\":\"ref/resource\",\"uri\":\"x://{a}\"}", "z", "1 x://{a} null null" },
        .{ "{\"type\":\"ref/resource\",\"uri\":\"x://1\"}", "z", "1 x://1 null null" },
        .{ "{\"type\":\"ref/resource\",\"uri\":\"y://1\"}", "z", "0 - null null" },
        .{ "{\"type\":\"ref/prompt\",\"name\":\"hidden\"}", "z", "0 - null null" },
        .{ "{\"type\":\"ref/tool\",\"name\":\"p\"}", "z", "-32602 Invalid params" },
    }) |case| try testing.expectEqualStrings(case[2], try complete(&h, a, case[0], case[1]));

    const offered = (try h.client.request(a, "server/discover", null)).result.get("capabilities").?.object;
    try testing.expect(offered.contains("completions"));
}

test "a server without .completion offers none" {
    const App = struct {};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var app: App = .{};
    var h: Harness(fastmcp.Server(App, .{ .name = "t", .version = "0" })) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    try testing.expectEqualStrings("-32601 Method not found", try complete(&h, a, "{\"type\":\"ref/prompt\",\"name\":\"p\"}", "z"));
    const offered = (try h.client.request(a, "server/discover", null)).result.get("capabilities").?.object;
    try testing.expect(!offered.contains("completions"));
}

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

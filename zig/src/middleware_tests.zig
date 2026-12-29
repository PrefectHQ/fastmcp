//! Middleware around a server, driven through the real protocol in memory.

const std = @import("std");
const mcp = @import("mcp");
const fastmcp = @import("root.zig");
const testing_mod = @import("testing.zig");

const testing = std.testing;
const schema = mcp.schema;
const json = std.json;
const mw = fastmcp.middleware;
const Context = fastmcp.Context;

/// What the hooks saw, in order.
const Trace = struct {
    lock: std.Io.Mutex = .init,
    lines: std.ArrayList(u8) = .empty,

    fn add(t: *Trace, io: std.Io, comptime fmt: []const u8, args: anytype) !void {
        t.lock.lockUncancelable(io);
        defer t.lock.unlock(io);
        try t.lines.print(testing.allocator, fmt ++ "\n", args);
    }

    fn expect(t: *Trace, want: []const u8) !void {
        defer t.lines.clearRetainingCapacity();
        try testing.expectEqualStrings(want, t.lines.items);
    }
};

/// Records every hook, before and after.
const Recorder = struct {
    name: []const u8,
    trace: *Trace,

    pub fn onMessage(r: *Recorder, ctx: *Context, message: mw.Message, next: mw.NextMessage) !mw.AnyReply {
        try r.trace.add(ctx.io, "{s} message {s}", .{ r.name, message.method });
        const reply = next.run(ctx, message) catch |err| {
            try r.trace.add(ctx.io, "{s} message failed {s}", .{ r.name, @errorName(err) });
            return err;
        };
        try r.trace.add(ctx.io, "{s} message done", .{r.name});
        return reply;
    }

    pub fn onRequest(r: *Recorder, ctx: *Context, message: mw.Message, next: mw.NextMessage) !mw.AnyReply {
        try r.trace.add(ctx.io, "{s} request", .{r.name});
        return next.run(ctx, message);
    }

    pub fn onNotification(r: *Recorder, ctx: *Context, message: mw.Message, next: mw.NextMessage) !mw.AnyReply {
        try r.trace.add(ctx.io, "{s} notification", .{r.name});
        return next.run(ctx, message);
    }

    pub fn onCallTool(r: *Recorder, ctx: *Context, call: mw.Params(.call_tool), next: mw.Next(.call_tool)) !mw.Reply(.call_tool) {
        try r.trace.add(ctx.io, "{s} tool {s}", .{ r.name, call.name });
        return next.run(ctx, call);
    }
};

/// Changes what passes through, one way per name.
const Editor = struct {
    attempts: usize = 0,

    pub fn onCallTool(e: *Editor, ctx: *Context, call: mw.Params(.call_tool), next: mw.Next(.call_tool)) !mw.Reply(.call_tool) {
        if (std.mem.eql(u8, call.name, "cached")) return .{ .complete = .{
            .content = try ctx.arena.dupe(schema.Content, &.{.fromText("from the cache")}),
        } };
        if (std.mem.eql(u8, call.name, "alias")) {
            var renamed = call;
            renamed.name = "hello";
            return next.run(ctx, renamed);
        }
        if (std.mem.eql(u8, call.name, "flaky")) {
            while (true) return next.run(ctx, call) catch |err| {
                e.attempts += 1;
                if (err == error.ToolFailed and e.attempts < 3) continue;
                return err;
            };
        }
        if (std.mem.eql(u8, call.name, "secret")) return next.run(ctx, call) catch |err| switch (err) {
            error.DiskOnFire => ctx.fail("something went wrong", .{}),
            else => err,
        };
        if (std.mem.eql(u8, call.name, "refused")) return ctx.reject(.invalid_request, "not today");
        return next.run(ctx, call);
    }

    pub fn onListTools(_: *Editor, ctx: *Context, params: void, next: mw.Next(.list_tools)) !mw.Reply(.list_tools) {
        var kept: std.ArrayList(@import("components.zig").Tool) = .empty;
        for (try next.run(ctx, params)) |tool| if (!std.mem.eql(u8, tool.info.name, "secret")) try kept.append(ctx.arena, tool);
        return kept.items;
    }

    pub fn onListResources(_: *Editor, ctx: *Context, params: void, next: mw.Next(.list_resources)) !mw.Reply(.list_resources) {
        const all = try ctx.arena.dupe(@import("components.zig").Resource, try next.run(ctx, params));
        for (all) |*r| r.info.description = "edited";
        return all;
    }

    pub fn onListResourceTemplates(_: *Editor, _: *Context, _: void, _: mw.Next(.list_resource_templates)) !mw.Reply(.list_resource_templates) {
        return &.{};
    }

    pub fn onReadResource(_: *Editor, ctx: *Context, read: mw.Params(.read_resource), next: mw.Next(.read_resource)) !mw.Reply(.read_resource) {
        if (std.mem.eql(u8, read.uri, "note://private")) return ctx.fail("private", .{});
        return next.run(ctx, read);
    }

    pub fn onListPrompts(_: *Editor, ctx: *Context, params: void, next: mw.Next(.list_prompts)) !mw.Reply(.list_prompts) {
        const all = try next.run(ctx, params);
        return all[0..1];
    }

    pub fn onGetPrompt(_: *Editor, ctx: *Context, get: mw.Params(.get_prompt), next: mw.Next(.get_prompt)) !mw.Reply(.get_prompt) {
        var result = try next.run(ctx, get);
        result.description = "edited";
        return result;
    }

    pub fn onDiscover(_: *Editor, ctx: *Context, params: mw.Params(.discover), next: mw.Next(.discover)) !mw.Reply(.discover) {
        var object = try next.run(ctx, params);
        try object.put(ctx.arena, "instructions", .{ .string = "edited" });
        return object;
    }

    pub fn onRequest(_: *Editor, ctx: *Context, message: mw.Message, next: mw.NextMessage) !mw.AnyReply {
        if (std.mem.eql(u8, message.method, "example/canned")) {
            var object: json.ObjectMap = .empty;
            try object.put(ctx.arena, "canned", .{ .bool = true });
            return .{ .other = object };
        }
        return next.run(ctx, message);
    }
};

const App = struct {
    outer: Recorder,
    editor: Editor = .{},
    inner: Recorder,
    tries: usize = 0,
    canned_runs: usize = 0,

    pub fn hello() []const u8 {
        return "hello";
    }

    pub fn flaky(app: *App, ctx: *Context) ![]const u8 {
        app.tries += 1;
        if (app.tries < 3) return ctx.fail("try {d}", .{app.tries});
        return "third time";
    }

    pub fn secret() ![]const u8 {
        return error.DiskOnFire;
    }

    pub fn add(args: struct { a: i64 }) i64 {
        return args.a;
    }

    pub fn ask(ctx: *Context) ![]const u8 {
        return switch (try ctx.elicit("who", struct { name: []const u8 }, "Who?")) {
            .accept => |a| a.name,
            else => "nobody",
        };
    }

    pub fn readme() []const u8 {
        return "readme";
    }

    pub fn private() []const u8 {
        return "private";
    }

    pub fn note(args: struct { id: []const u8 }) []const u8 {
        return args.id;
    }

    pub fn one() []const u8 {
        return "one";
    }

    pub fn two() []const u8 {
        return "two";
    }

    pub fn canned(app: *App) struct { canned: bool } {
        app.canned_runs += 1;
        return .{ .canned = false };
    }

    pub fn echo(args: struct { value: i64 }) struct { value: i64 } {
        return .{ .value = args.value };
    }
};

const server_spec = .{
    .name = "wrapped",
    .version = "1.0.0",
    .middleware = .{ "outer", "editor", "inner" },
    .tools = .{ .hello = .{}, .flaky = .{}, .secret = .{}, .add = .{}, .ask = .{} },
    .resources = .{
        .readme = .{ .uri = "note://readme" },
        .private = .{ .uri = "note://private" },
        .note = .{ .uri = "note://by-id/{id}" },
    },
    .prompts = .{ .one = .{}, .two = .{} },
    .extensions = .{ .@"example.com/things" = .{ .methods = .{
        .@"example/canned" = "canned",
        .@"example/echo" = "echo",
    } } },
};
const Server = fastmcp.Server(App, server_spec);

fn text(response: mcp.client.Response) []const u8 {
    return response.result.get("content").?.array.items[0].object.get("text").?.string;
}

test "hooks nest: the first middleware is outermost, message wraps request wraps the method's own" {
    var arena_state: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    var trace: Trace = .{};
    defer trace.lines.deinit(testing.allocator);
    var app: App = .{ .outer = .{ .name = "outer", .trace = &trace }, .inner = .{ .name = "inner", .trace = &trace } };
    var h: testing_mod.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    trace.lines.clearRetainingCapacity();

    try testing.expectEqualStrings("hello", try h.callText(arena, "hello", .{}));
    try trace.expect(
        \\outer message tools/call
        \\outer request
        \\outer tool hello
        \\inner message tools/call
        \\inner request
        \\inner tool hello
        \\inner message done
        \\outer message done
        \\
    );

    // A tool's own error reaches every middleware as it was raised, and the
    // client still gets a result it can read.
    _ = try h.call(arena, "add", .{ .a = "many" });
    try trace.expect(
        \\outer message tools/call
        \\outer request
        \\outer tool add
        \\inner message tools/call
        \\inner request
        \\inner tool add
        \\inner message failed InvalidArguments
        \\outer message failed InvalidArguments
        \\
    );

    // Params that do not parse never reach the app.
    var params: json.ObjectMap = .empty;
    try params.put(arena, "name", .{ .integer = 3 });
    const refused = try h.client.request(arena, "tools/call", params);
    try testing.expectEqual(@as(i64, -32602), refused.failure.code);
    try trace.expect(
        \\outer message tools/call
        \\outer request
        \\inner message tools/call
        \\inner request
        \\inner message failed Rejected
        \\outer message failed Rejected
        \\
    );
}

test "a middleware can answer, rename, retry, mask and refuse a call" {
    var arena_state: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    var trace: Trace = .{};
    defer trace.lines.deinit(testing.allocator);
    var app: App = .{ .outer = .{ .name = "outer", .trace = &trace }, .inner = .{ .name = "inner", .trace = &trace } };
    var h: testing_mod.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    try testing.expectEqualStrings("from the cache", try h.callText(arena, "cached", .{}));
    try testing.expectEqualStrings("hello", try h.callText(arena, "alias", .{}));
    try testing.expectEqualStrings("third time", try h.callText(arena, "flaky", .{}));
    try testing.expectEqual(@as(usize, 2), app.editor.attempts);
    try testing.expectEqualStrings("something went wrong", text(try h.call(arena, "secret", .{})));
    const refused = try h.call(arena, "refused", .{});
    try testing.expectEqual(@as(i64, -32600), refused.failure.code);
    try testing.expectEqualStrings("not today", refused.failure.message);
}

test "a middleware sees whole lists and can change them, reads, prompts and discovery" {
    var arena_state: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    var trace: Trace = .{};
    defer trace.lines.deinit(testing.allocator);
    var app: App = .{ .outer = .{ .name = "outer", .trace = &trace }, .inner = .{ .name = "inner", .trace = &trace } };
    var h: testing_mod.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const tools = try h.client.listTools(arena, null);
    try testing.expectEqual(@as(usize, 4), tools.result.get("tools").?.array.items.len);
    for (tools.result.get("tools").?.array.items) |tool|
        try testing.expect(!std.mem.eql(u8, tool.object.get("name").?.string, "secret"));
    // Hidden from the list, not from a call.
    try testing.expectEqualStrings("something went wrong", text(try h.call(arena, "secret", .{})));

    const listed = try h.client.request(arena, "resources/list", null);
    for (listed.result.get("resources").?.array.items) |r|
        try testing.expectEqualStrings("edited", r.object.get("description").?.string);
    const templates = try h.client.request(arena, "resources/templates/list", null);
    try testing.expectEqual(@as(usize, 0), templates.result.get("resourceTemplates").?.array.items.len);
    const private = try h.client.readResource(arena, "note://private");
    try testing.expectEqualStrings("private", private.failure.message);
    const prompts = try h.client.request(arena, "prompts/list", null);
    try testing.expectEqual(@as(usize, 1), prompts.result.get("prompts").?.array.items.len);
    const prompt = try h.client.getPrompt(arena, "two", null);
    try testing.expectEqualStrings("edited", prompt.result.get("description").?.string);
    const discovered = try h.client.request(arena, "server/discover", null);
    try testing.expectEqualStrings("edited", discovered.result.get("instructions").?.string);
}

test "middleware wraps extension methods, can answer them, and sees notifications" {
    var arena_state: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    var trace: Trace = .{};
    defer trace.lines.deinit(testing.allocator);
    var app: App = .{ .outer = .{ .name = "outer", .trace = &trace }, .inner = .{ .name = "inner", .trace = &trace } };
    var h: testing_mod.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    trace.lines.clearRetainingCapacity();

    var params: json.ObjectMap = .empty;
    try params.put(arena, "value", .{ .integer = 7 });
    const echoed = try h.client.request(arena, "example/echo", params);
    try testing.expectEqual(@as(i64, 7), echoed.result.get("value").?.integer);
    try trace.expect(
        \\outer message example/echo
        \\outer request
        \\inner message example/echo
        \\inner request
        \\inner message done
        \\outer message done
        \\
    );

    const canned = try h.client.request(arena, "example/canned", null);
    try testing.expect(canned.result.get("canned").?.bool);
    try testing.expectEqual(@as(usize, 0), app.canned_runs);
    trace.lines.clearRetainingCapacity();

    try h.client.notify(arena, "example/ping", null);
    // The link is in order, so the notification is handled before this is.
    _ = try h.callText(arena, "hello", .{});
    trace.lock.lockUncancelable(testing.io);
    defer trace.lock.unlock(testing.io);
    try testing.expect(std.mem.startsWith(u8, trace.lines.items,
        \\outer message example/ping
        \\outer notification
        \\inner message example/ping
        \\inner notification
        \\inner message done
        \\outer message done
        \\
    ));
}

const Asking = struct {
    pub fn elicit(_: *Asking, arena: std.mem.Allocator, _: ?json.ObjectMap) !json.Value {
        return json.parseFromSliceLeaky(json.Value, arena, "{\"action\":\"accept\",\"content\":{\"name\":\"ada\"}}", .{});
    }
};

test "a question is an answer to middleware, not a failure" {
    var arena_state: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    var trace: Trace = .{};
    defer trace.lines.deinit(testing.allocator);
    var app: App = .{ .outer = .{ .name = "outer", .trace = &trace }, .inner = .{ .name = "inner", .trace = &trace } };
    var h: testing_mod.HarnessWith(Server, Asking) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    try testing.expectEqualStrings("ada", try h.callText(arena, "ask", .{}));
    try testing.expect(std.mem.indexOf(u8, trace.lines.items, "failed") == null);
}

/// Collects the lines of the built-in middleware.
const Lines = struct {
    lock: std.Io.Mutex = .init,
    all: std.ArrayList(u8) = .empty,

    fn sink(l: *Lines) mw.Sink {
        return .{ .context = l, .writeFn = write };
    }

    fn write(context: ?*anyopaque, level: std.log.Level, line: []const u8) void {
        const l: *Lines = @ptrCast(@alignCast(context.?));
        l.lock.lockUncancelable(testing.io);
        defer l.lock.unlock(testing.io);
        l.all.print(testing.allocator, "{s}: {s}\n", .{ @tagName(level), line }) catch {};
    }

    fn has(l: *Lines, part: []const u8) !void {
        if (std.mem.indexOf(u8, l.all.items, part) != null) return;
        std.debug.print("no {s} in:\n{s}", .{ part, l.all.items });
        return error.TestExpectedLine;
    }
};

const Shop = struct {
    timing: mw.Timing,
    detailed: mw.DetailedTiming,
    plain: mw.Logging,
    structured: mw.Logging,
    errors: mw.ErrorHandling,
    retry: mw.Retry,
    size: mw.ResponseLimit,
    calls: usize = 0,

    pub fn order(app: *Shop, args: struct { failures: usize }) ![]const u8 {
        app.calls += 1;
        if (app.calls <= args.failures) return error.ConnectionResetByPeer;
        return "ordered";
    }

    pub fn find() ![]const u8 {
        return error.FileNotFound;
    }

    pub fn refuse(ctx: *Context) ![]const u8 {
        return ctx.fail("sold out", .{});
    }

    pub fn big(ctx: *Context) ![]const u8 {
        const accents = try ctx.arena.alloc(u8, 4000);
        for (accents, 0..) |*c, i| c.* = "\u{e9}"[i % 2];
        return accents;
    }

    pub fn small() struct { n: u8 } {
        return .{ .n = 1 };
    }

    pub fn shelf() ![]const u8 {
        return error.FileNotFound;
    }
};

fn shopOf(lines: *Lines) Shop {
    return .{
        .timing = .{ .sink = lines.sink() },
        .detailed = .{ .sink = lines.sink() },
        .plain = .{ .sink = lines.sink(), .include_payloads = true, .max_payload_length = 12, .methods = &.{"tools/call"} },
        .structured = .{ .sink = lines.sink(), .structured = true, .include_payload_length = true, .estimate_payload_tokens = true },
        .errors = .{ .gpa = testing.allocator, .sink = lines.sink() },
        .retry = .{ .sink = lines.sink(), .base_delay = .fromMilliseconds(1) },
        .size = .{ .sink = lines.sink(), .max_size = 500, .tools = &.{"big"} },
    };
}

const ShopServer = fastmcp.Server(Shop, .{
    .name = "shop",
    .version = "1.0.0",
    .middleware = .{ "timing", "detailed", "plain", "structured", "errors", "retry", "size" },
    .tools = .{ .order = .{}, .find = .{}, .refuse = .{}, .big = .{}, .small = .{} },
    .resources = .{ .shelf = .{ .uri = "shop://shelf" } },
});

test "the built-in middleware logs, retries and gives errors their codes" {
    var arena_state: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    var lines: Lines = .{};
    defer lines.all.deinit(testing.allocator);
    var app = shopOf(&lines);
    defer app.errors.deinit();
    var h: testing_mod.Harness(ShopServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    try testing.expectEqualStrings("ordered", try h.callText(arena, "order", .{ .failures = 2 }));
    try testing.expectEqual(@as(usize, 3), app.calls);
    try lines.has("info: Request tools/call completed in ");
    try lines.has("info: Tool 'order' completed in ");
    try lines.has("info: event=request_start method=tools/call source=client payload={\"name\":\"ord...\n");
    try lines.has("info: event=request_success method=tools/call source=client duration_ms=");
    try lines.has("info: {\"event\":\"request_start\",\"method\":\"tools/call\",\"source\":\"client\",\"payload_tokens\":");
    try lines.has("warn: Request tools/call failed (attempt 1/4): ConnectionResetByPeer. Retrying in 0.0s...");
    try lines.has("warn: Request tools/call failed (attempt 2/4)");

    // Retries run out, and the last error is the answer.
    app.calls = 0;
    const lost = try h.call(arena, "order", .{ .failures = 9 });
    try testing.expectEqual(@as(usize, 4), app.calls);
    try testing.expectEqual(@as(i64, -32603), lost.failure.code);
    try testing.expectEqualStrings("Internal error: ConnectionResetByPeer", lost.failure.message);

    const missing = try h.call(arena, "find", .{});
    try testing.expectEqual(@as(i64, -32001), missing.failure.code);
    const shelf = try h.client.readResource(arena, "shop://shelf");
    try testing.expectEqual(@as(i64, -32002), shelf.failure.code);
    try testing.expectEqualStrings("Resource not found: FileNotFound", shelf.failure.message);
    const invalid = try h.call(arena, "order", .{ .failures = "lots" });
    try testing.expectEqual(@as(i64, -32602), invalid.failure.code);
    const sold_out = try h.call(arena, "refuse", .{});
    try testing.expectEqualStrings("Internal error: sold out", sold_out.failure.message);
    const unknown = try h.call(arena, "steal", .{});
    try testing.expectEqualStrings("Unknown tool: 'steal'", unknown.failure.message);
    try lines.has("err: Error in tools/call: ToolFailed: sold out");
    try lines.has("info: Tool 'refuse' failed after ");
    try lines.has("err: {\"event\":\"request_error\",\"method\":\"resources/read\"");
    try testing.expectEqual(@as(u64, 1), app.errors.count(testing.io, error.FileNotFound, "tools/call"));
    try testing.expectEqual(@as(u64, 1), app.errors.count(testing.io, error.FileNotFound, "resources/read"));

    // Left as they are, a tool's errors are results the model reads.
    app.errors.transform_errors = false;
    try testing.expectEqualStrings("sold out", text(try h.call(arena, "refuse", .{})));
}

test "a result over the limit is cut to a text that fits, and the tool is listed without an output schema" {
    var arena_state: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    var lines: Lines = .{};
    defer lines.all.deinit(testing.allocator);
    var app = shopOf(&lines);
    defer app.errors.deinit();
    var h: testing_mod.Harness(ShopServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const cut = try h.callText(arena, "big", .{});
    try testing.expect(std.unicode.utf8ValidateSlice(cut));
    try testing.expect(std.mem.endsWith(u8, cut, "\u{e9}\n\n[Response truncated due to size limit]"));
    try testing.expect(cut.len > 400 and cut.len < 500);
    try lines.has("warn: Tool 'big' response exceeds size limit: ");

    const tools = (try h.client.listTools(arena, null)).result.get("tools").?.array.items;
    for (tools) |tool| {
        const name = tool.object.get("name").?.string;
        try testing.expectEqual(std.mem.eql(u8, name, "big"), tool.object.get("outputSchema") == null);
    }
}

const Busy = struct {
    limit: mw.RateLimit,

    pub fn ping() []const u8 {
        return "pong";
    }

    fn whoever(_: *Context) []const u8 {
        return "ada";
    }
};

test "too many requests are refused by the client's name" {
    var arena_state: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    var app: Busy = .{ .limit = .{ .gpa = testing.allocator, .max_requests_per_second = 0, .burst_capacity = 1000, .client_of = Busy.whoever } };
    defer app.limit.deinit();
    const BusyServer = fastmcp.Server(Busy, .{ .name = "busy", .version = "1", .middleware = .{"limit"}, .tools = .{ .ping = .{} } });
    var h: testing_mod.Harness(BusyServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    var allowed: usize = 0;
    const refused = while (allowed < 1001) : (allowed += 1) {
        const response = try h.call(arena, "ping", .{});
        if (response == .failure) break response.failure;
    } else return error.TestNeverRefused;
    try testing.expect(allowed >= 900);
    try testing.expectEqual(@as(i64, -32000), refused.code);
    try testing.expectEqualStrings("Rate limit exceeded for client: ada", refused.message);
}

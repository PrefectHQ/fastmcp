//! Cached responses, against what python FastMCP 4.2 answers, and where
//! fastmcp forgets what python would still serve.

const std = @import("std");
const json = std.json;
const testing = std.testing;
const fastmcp = @import("root.zig");
const mcp = fastmcp.mcp;
const schema = mcp.schema;
const mw = fastmcp.middleware;
const Context = fastmcp.Context;

const App = struct {
    cache: mw.ResponseCache,
    runs: std.atomic.Value(i64) = .init(0),

    fn run(app: *App) i64 {
        return app.runs.fetchAdd(1, .monotonic) + 1;
    }
    pub fn add(app: *App, args: struct { a: i64, b: i64 = 0, o: ?json.Value = null }) i64 {
        return app.run() * 100 + args.a + args.b;
    }
    pub fn skip(app: *App) i64 {
        return app.run();
    }
    pub fn boom(app: *App) !i64 {
        _ = app.run();
        return error.Boom;
    }
    pub fn soft(app: *App) schema.CallToolResult {
        _ = app.run();
        return .{ .content = &.{.fromText("bad")}, .isError = true };
    }
    pub fn big(app: *App) []const u8 {
        _ = app.run();
        return &@as([3000]u8, @splat(120));
    }
    pub fn rich(app: *App, ctx: *Context) !schema.CallToolResult {
        return .{
            .content = try ctx.arena.dupe(schema.Content, &.{ .fromText("c"), .{ .image = .{ .data = "AAE=", .mimeType = "image/png" } } }),
            .structuredContent = .{ .raw = try ctx.print("{{\"a\":{d},\"n\":null}}", .{app.run()}) },
            ._meta = .{ .raw = "{\"k\":1}" },
        };
    }
    pub fn ask(app: *App, ctx: *Context) ![]const u8 {
        _ = app.run();
        return switch (try ctx.elicit("who", struct { name: []const u8 }, "Who?")) {
            .accept => |who| who.name,
            .decline, .cancel => "nobody",
        };
    }
    pub fn read(app: *App, ctx: *Context) ![]const u8 {
        return ctx.print("{d}", .{app.run()});
    }
    pub fn skill(app: *App, ctx: *Context) ![]const u8 {
        return ctx.print("{d}", .{app.run()});
    }
    pub fn bytes(app: *App, ctx: *Context) !schema.ReadResourceResult {
        _ = app.run();
        return .{ .contents = try ctx.arena.dupe(schema.ResourceContents, &.{.{ .blob = .{ .uri = "x://b", .blob = "AAE=" } }}) };
    }
    pub fn item(app: *App, ctx: *Context, args: struct { id: []const u8 }) ![]const u8 {
        return ctx.print("{s}{d}", .{ args.id, app.run() });
    }
    pub fn hello(app: *App, ctx: *Context, args: struct { a: []const u8 }) ![]const u8 {
        return ctx.print("{s}{d}", .{ args.a, app.run() });
    }
    pub fn changed(_: *App, ctx: *Context) ![]const u8 {
        try ctx.notifyResourceUpdated("x://r");
        return "ok";
    }

    const Server = fastmcp.Server(App, .{
        .name = "p",
        .version = "0",
        .tools = .{ .add = .{}, .skip = .{}, .boom = .{}, .soft = .{}, .big = .{}, .rich = .{}, .ask = .{}, .changed = .{} },
        .resources = .{
            .read = .{ .uri = "x://r" },
            .bytes = .{ .uri = "x://b", .mime_type = "image/png" },
            .item = .{ .uri = "x://t/{id}" },
            .skill = .{ .uri = "skill://s/SKILL.md" },
        },
        .prompts = .{ .hello = .{} },
        .middleware = .{"cache"},
    });
};

const Names = struct {
    pub fn elicit(_: *Names, arena: std.mem.Allocator, _: ?json.ObjectMap) !json.Value {
        return json.parseFromSliceLeaky(json.Value, arena, "{\"action\":\"accept\",\"content\":{\"name\":\"ada\"}}", .{});
    }
};

const Fixture = struct {
    arena: std.heap.ArenaAllocator,
    app: App,
    h: fastmcp.testing.HarnessWith(App.Server, Names),

    fn start(f: *Fixture, options: mw.ResponseCache.Options) !void {
        f.arena = .init(testing.allocator);
        f.app = .{ .cache = .init(testing.allocator, options) };
        try f.h.start(testing.io, testing.allocator, &f.app);
    }
    fn stop(f: *Fixture) void {
        f.h.stop();
        f.app.cache.deinit();
        f.arena.deinit();
    }
    /// How often the app ran since the last call.
    fn ran(f: *Fixture) i64 {
        return f.app.runs.swap(0, .monotonic);
    }
    fn request(f: *Fixture, method: []const u8, params: []const u8) ![]const u8 {
        const a = f.arena.allocator();
        const given = (try json.parseFromSliceLeaky(json.Value, a, params, .{})).object;
        return switch (try f.h.client.request(a, method, given)) {
            .result => |r| try json.Stringify.valueAlloc(a, json.Value{ .object = r }, .{}),
            .failure => |e| try std.fmt.allocPrint(a, "{d} {s}", .{ e.code, e.message }),
        };
    }
    /// Asks twice: both answers must be alike. Returns how often it ran.
    fn twice(f: *Fixture, method: []const u8, params: []const u8) !i64 {
        _ = f.ran();
        const first = try f.request(method, params);
        const second = try f.request(method, params);
        const n = f.ran();
        if (n < 2) try testing.expectEqualStrings(first, second);
        return n;
    }
};

test "what is cached, and for which questions" {
    var f: Fixture = undefined;
    try f.start(.{ .except_tools = &.{"skip"}, .max_item_bytes = 2000 });
    defer f.stop();
    for ([_]struct { []const u8, []const u8, i64 }{
        .{ "tools/call", "{\"name\":\"add\",\"arguments\":{\"a\":1,\"b\":2}}", 1 },
        // The same, in another order.
        .{ "tools/call", "{\"name\":\"add\",\"arguments\":{\"b\":2,\"a\":1}}", 0 },
        // The same to the tool, but not the same question.
        .{ "tools/call", "{\"name\":\"add\",\"arguments\":{\"b\":\"2\",\"a\":1}}", 1 },
        .{ "tools/call", "{\"name\":\"add\",\"arguments\":{\"a\":1,\"o\":{\"x\":[1,2],\"y\":null}}}", 1 },
        .{ "tools/call", "{\"name\":\"add\",\"arguments\":{\"o\":{\"y\":null,\"x\":[1,2]},\"a\":1}}", 0 },
        .{ "tools/call", "{\"name\":\"add\",\"arguments\":{\"o\":{\"y\":null,\"x\":[2,1]},\"a\":1}}", 1 },
        .{ "tools/call", "{\"name\":\"skip\"}", 2 },
        .{ "tools/call", "{\"name\":\"boom\"}", 2 },
        .{ "tools/call", "{\"name\":\"soft\"}", 2 },
        .{ "tools/call", "{\"name\":\"big\"}", 2 },
        .{ "tools/call", "{\"name\":\"rich\"}", 1 },
        .{ "resources/read", "{\"uri\":\"x://r\"}", 1 },
        .{ "resources/read", "{\"uri\":\"x://b\"}", 1 },
        .{ "resources/read", "{\"uri\":\"x://t/1\"}", 1 },
        .{ "resources/read", "{\"uri\":\"x://t/2\"}", 1 },
        .{ "resources/read", "{\"uri\":\"skill://s/SKILL.md\"}", 2 },
        .{ "prompts/get", "{\"name\":\"hello\",\"arguments\":{\"a\":\"a\"}}", 1 },
        .{ "prompts/get", "{\"name\":\"hello\",\"arguments\":{\"a\":\"b\"}}", 1 },
    }) |case| {
        errdefer std.debug.print("{s} {s}\n", .{ case[0], case[1] });
        try testing.expectEqual(case[2], try f.twice(case[0], case[1]));
    }
    const calls = f.app.cache.statistics(.call_tool);
    try testing.expectEqual(calls.hits + calls.misses, 20);
    try testing.expectEqual(5, calls.kept);
}

test "a cached list says what the first one said" {
    var f: Fixture = undefined;
    try f.start(.{});
    defer f.stop();
    inline for (.{ .{ "tools/list", .list_tools }, .{ "resources/list", .list_resources }, .{ "prompts/list", .list_prompts } }) |case| {
        _ = try f.twice(case[0], "{}");
        try testing.expectEqual(mw.ResponseCache.Statistics{ .hits = 1, .misses = 1, .kept = 1 }, f.app.cache.statistics(case[1]));
    }
}

test "a question to the user is asked of everyone" {
    var f: Fixture = undefined;
    try f.start(.{});
    defer f.stop();
    const a = f.arena.allocator();
    for (0..2) |_| {
        const answer = try f.h.client.callToolResolved(a, "ask", .{ .object = .empty }, .{});
        try testing.expectEqualStrings("ada", fastmcp.testing.firstText(answer.result).?);
    }
    try testing.expectEqual(4, f.ran());
}

test "answers expire" {
    var f: Fixture = undefined;
    try f.start(.{ .call_tool_ms = 20, .get_prompt_ms = 0 });
    defer f.stop();
    _ = try f.request("tools/call", "{\"name\":\"add\",\"arguments\":{\"a\":1}}");
    try testing.io.sleep(.fromMilliseconds(40), .awake);
    _ = try f.request("tools/call", "{\"name\":\"add\",\"arguments\":{\"a\":1}}");
    try testing.expectEqual(2, f.ran());
    try testing.expectEqual(2, try f.twice("prompts/get", "{\"name\":\"hello\",\"arguments\":{\"a\":\"a\"}}"));
}

test "a tool disabled, added or removed is so at once" {
    var registry: fastmcp.Registry = .init(testing.allocator, .refuse);
    defer registry.deinit();
    var f: Fixture = undefined;
    try f.start(.{});
    defer f.stop();
    const io = testing.io;
    const a = f.arena.allocator();
    const call = "{\"name\":\"add\",\"arguments\":{\"a\":1}}";
    const listed = struct {
        fn listed(fx: *Fixture, name: []const u8) !bool {
            return std.mem.indexOf(u8, try fx.request("tools/list", "{}"), try std.fmt.allocPrint(fx.arena.allocator(), "\"name\":\"{s}\"", .{name})) != null;
        }
    }.listed;
    _ = try f.request("tools/call", call);
    try testing.expect(try listed(&f, "add"));
    try f.h.server.disable(io, .{ .names = &.{"add"} });
    try testing.expect(!try listed(&f, "add"));
    try testing.expectEqualStrings("-32602 Unknown tool: 'add'", try f.request("tools/call", call));

    try f.h.server.addProvider(.of(&registry), .{});
    try testing.expect(!try listed(&f, "late"));
    var plain = f.h.server.component(.tool, "skip");
    plain.info.name = "late";
    try registry.add(io, .tool, plain);
    try testing.expect(try listed(&f, "late"));
    _ = try f.h.callText(a, "late", .{});
    try testing.expect(registry.remove(io, .tool, "late", null));
    try testing.expect(!try listed(&f, "late"));
    try testing.expectEqualStrings("-32602 Unknown tool: 'late'", try f.request("tools/call", "{\"name\":\"late\"}"));
}

test "a resource is read again once it was updated" {
    var f: Fixture = undefined;
    try f.start(.{ .except_tools = &.{"changed"} });
    defer f.stop();
    const read = "{\"uri\":\"x://r\"}";
    try testing.expectEqual(1, try f.twice("resources/read", read));
    _ = try f.request("tools/call", "{\"name\":\"changed\"}");
    try testing.expectEqual(1, try f.twice("resources/read", read));
    try f.h.server.notifyResourceUpdated(testing.io, "x://r");
    try testing.expectEqual(1, try f.twice("resources/read", read));
    try testing.expectEqual(0, try f.twice("resources/read", read));
}

const Parent = struct {
    cache: mw.ResponseCache,
    child: App,
    const Server = fastmcp.Server(Parent, .{
        .name = "parent",
        .version = "0",
        .middleware = .{"cache"},
        .mount = .{ .child = .{ .namespace = "k", .server = App.Server } },
    });
};

test "a server and one mounted on it both cache, and both forget" {
    const gpa = testing.allocator;
    var arena: std.heap.ArenaAllocator = .init(gpa);
    defer arena.deinit();
    const a = arena.allocator();
    var app: Parent = .{ .cache = .init(gpa, .{}), .child = .{ .cache = .init(gpa, .{}) } };
    defer app.cache.deinit();
    defer app.child.cache.deinit();
    var h: fastmcp.testing.Harness(Parent.Server) = undefined;
    try h.start(testing.io, gpa, &app);
    defer h.stop();

    for (0..2) |_| try testing.expectEqualStrings("101", try h.callText(a, "k_add", .{ .a = 1 }));
    try testing.expectEqual(0, app.child.cache.statistics(.call_tool).hits);
    // The parent's list is found through the child's, which is cached too.
    for (0..2) |_| _ = try h.client.listTools(a, null);
    try testing.expectEqual(1, app.cache.statistics(.list_tools).hits);
    try h.server.notifyToolsChanged(testing.io);
    _ = try h.client.listTools(a, null);
    try testing.expectEqual(1, app.child.cache.statistics(.list_tools).hits);
    // So is the tool, and it still runs.
    try testing.expectEqualStrings("101", try h.callText(a, "k_add", .{ .a = 1 }));
    try testing.expectEqualStrings("202", try h.callText(a, "k_add", .{ .a = 2 }));

    const child = &h.server.handler.children[0];
    try child.visibility.add(testing.io, &.{.{ .enabled = false, .of = .{ .names = &.{"add"} } }});
    try testing.expect((try h.call(a, "k_add", .{ .a = 1 })) == .failure);
}

/// Who asks, for a test without tokens.
fn tenant(ctx: *Context) []const u8 {
    const meta = ctx.request.?.meta orelse return "";
    return if (meta.get("tenant")) |t| t.string else "";
}

test "a partition keeps callers apart" {
    var f: Fixture = undefined;
    try f.start(.{ .partition = tenant });
    defer f.stop();
    const a = "{\"name\":\"skip\",\"_meta\":{\"tenant\":\"a\"}}";
    const b = "{\"name\":\"skip\",\"_meta\":{\"tenant\":\"b\"}}";
    try testing.expectEqual(1, try f.twice("tools/call", a));
    try testing.expectEqual(1, try f.twice("tools/call", b));
    try testing.expectEqual(0, try f.twice("tools/call", a));
}

test "replicas share answers under one name, and others do not" {
    var memory: fastmcp.MemoryStore = .{ .gpa = testing.allocator };
    defer memory.deinit();
    const call = "{\"name\":\"skip\"}";
    for ([_][]const u8{ "one", "one", "two" }, [_]i64{ 1, 0, 1 }) |name, runs| {
        var f: Fixture = undefined;
        try f.start(.{ .shared = .{ .store = memory.store(), .name = name } });
        defer f.stop();
        try testing.expectEqual(runs, try f.twice("tools/call", call));
    }
}

test "a replica that changed while it ran is on its own" {
    var memory: fastmcp.MemoryStore = .{ .gpa = testing.allocator };
    defer memory.deinit();
    const shared: mw.ResponseCache.Shared = .{ .store = memory.store(), .name = "one" };
    var a: Fixture = undefined;
    try a.start(.{ .shared = shared });
    defer a.stop();
    var b: Fixture = undefined;
    try b.start(.{ .shared = shared });
    defer b.stop();
    const read = "{\"uri\":\"x://r\"}";
    for ([_]*Fixture{ &a, &b }) |f| _ = try f.request("resources/read", read);
    try testing.expectEqual(1, a.ran() + b.ran());

    try a.h.server.notifyResourceUpdated(testing.io, "x://r");
    try b.h.server.notifyResourceUpdated(testing.io, "x://r");
    for ([_]*Fixture{ &a, &b }) |f| try testing.expectEqual(1, try f.twice("resources/read", read));

    try a.h.server.disable(testing.io, .{ .names = &.{"skip"} });
    try b.h.server.disable(testing.io, .{ .names = &.{"rich"} });
    _ = try b.request("tools/call", "{\"name\":\"skip\"}");
    try testing.expectEqualStrings("-32602 Unknown tool: 'skip'", try a.request("tools/call", "{\"name\":\"skip\"}"));
}

/// Answers with nonsense, or fails.
const Broken = struct {
    nonsense: bool,
    pub fn get(b: *Broken, _: std.mem.Allocator, _: std.Io, _: []const u8, _: []const u8) fastmcp.Store.Error!?[]const u8 {
        return if (b.nonsense) "{\"surprise\":1}" else error.StoreFailed;
    }
    pub fn put(_: *Broken, _: std.Io, _: []const u8, _: []const u8, _: []const u8, _: fastmcp.Store.Put) fastmcp.Store.Error!bool {
        return error.StoreFailed;
    }
    pub fn delete(_: *Broken, _: std.Io, _: []const u8, _: []const u8) fastmcp.Store.Error!bool {
        return error.StoreFailed;
    }
};

test "a store that fails costs the cache, not the answer" {
    for ([_]bool{ true, false }) |nonsense| {
        var broken: Broken = .{ .nonsense = nonsense };
        var f: Fixture = undefined;
        try f.start(.{ .shared = .{ .store = .of(&broken), .name = "x" } });
        defer f.stop();
        try testing.expectEqual(2, try f.twice("tools/call", "{\"name\":\"skip\"}"));
        try testing.expect(std.mem.indexOf(u8, try f.request("tools/list", "{}"), "\"skip\"") != null);
    }
}

/// Any token of one letter names its holder; a capital one has a scope more.
const Letters = struct {
    fn verify(_: *anyopaque, arena: std.mem.Allocator, _: std.Io, token: []const u8, _: []const u8) anyerror!mcp.resource_server.Verdict {
        const scopes: []const []const u8 = if (std.ascii.isUpper(token[0])) &.{"more"} else &.{};
        return .{ .valid = .{ .token = "same", .subject = try std.ascii.allocLowerString(arena, token), .scopes = scopes } };
    }
};

test "a change told of by an extension's method or a notification hook is a change" {
    const Told = struct {
        cache: mw.ResponseCache,
        hook: Hook = .{},
        runs: i64 = 0,

        const Hook = struct {
            pub fn onNotification(_: *Hook, ctx: *Context, message: mw.Message, next: mw.NextMessage) !mw.AnyReply {
                try ctx.notifyResourceUpdated("x://r");
                return next.run(ctx, message);
            }
        };

        pub fn read(t: *@This(), ctx: *Context) ![]const u8 {
            t.runs += 1;
            return ctx.print("{d}", .{t.runs});
        }

        pub fn touch(_: *@This(), ctx: *Context) !void {
            try ctx.notifyResourceUpdated("x://r");
        }
    };
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var app: Told = .{ .cache = .init(testing.allocator, .{}) };
    defer app.cache.deinit();
    var h: fastmcp.testing.Harness(fastmcp.Server(Told, .{
        .name = "told",
        .version = "0",
        .resources = .{ .read = .{ .uri = "x://r" } },
        .middleware = .{ "cache", "hook" },
        .extensions = .{ .@"com.example/x" = .{ .methods = .{ .@"x/touch" = "touch" } } },
    })) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    _ = try h.client.readResource(a, "x://r");
    _ = try h.client.readResource(a, "x://r");
    try testing.expectEqual(1, app.runs);
    _ = try h.client.request(a, "x/touch", null);
    _ = try h.client.readResource(a, "x://r");
    try testing.expectEqual(2, app.runs);
    try h.client.notify(a, "example/ping", null);
    _ = try h.client.readResource(a, "x://r");
    try testing.expectEqual(3, app.runs);
}

test "one caller's answers are not another's" {
    const io = testing.io;
    const gpa = testing.allocator;
    var arena: std.heap.ArenaAllocator = .init(gpa);
    defer arena.deinit();
    const a = arena.allocator();
    var app: App = .{ .cache = .init(gpa, .{}) };
    defer app.cache.deinit();
    var server: App.Server = undefined;
    try server.init(io, gpa, &app);
    defer server.deinit();

    const address = try std.Io.net.IpAddress.parse("127.0.0.1", 0);
    var listener = try address.listen(io, .{ .reuse_address = true });
    defer listener.deinit(io);
    const Serve = struct {
        fn run(srv: *App.Server.Mcp, l: *std.Io.net.Server) std.Io.Cancelable!void {
            return mcp.http.serveListener(srv, testing.io, testing.allocator, l, .{ .auth = .{
                .verifier = .{ .ptr = undefined, .verifyFn = Letters.verify },
                .resource = "https://example.com/mcp",
            } });
        }
    };
    var serving = try io.concurrent(Serve.run, .{ &server.mcp, &listener });
    defer serving.cancel(io) catch {};
    const url = try std.fmt.allocPrint(a, "http://127.0.0.1:{d}/mcp", .{listener.socket.address.getPort()});

    for ([_][]const u8{ "a", "b", "a", "A", "b", "A" }, [_][]const u8{ "1", "2", "1", "3", "2", "3" }) |token, answer| {
        var none: struct {} = .{};
        var client = try mcp.Client(@TypeOf(none)).init(gpa, io, &none, url, .{
            .info = .{ .name = "t", .version = "0" },
            .headers = &.{.{ .name = "Authorization", .value = try std.fmt.allocPrint(a, "Bearer {s}", .{token}) }},
        });
        defer client.deinit();
        const result = (try client.callTool(a, "skip", .{ .object = .empty })).result;
        try testing.expectEqualStrings(answer, fastmcp.testing.firstText(result).?);
    }
}

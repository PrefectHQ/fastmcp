//! Servers made of servers: versions, tags, mounts, namespaces, visibility
//! and pages, held against what python FastMCP answers for the same servers
//! (`testdata/composition.py`).

const std = @import("std");
const json = std.json;
const testing = std.testing;
const Allocator = std.mem.Allocator;
const fastmcp = @import("root.zig");
const mcp = fastmcp.mcp;
const schema = mcp.schema;
const Context = fastmcp.Context;
const Harness = fastmcp.testing.Harness;

const Child = struct {
    pub fn c1(args: struct { a: i64 }) i64 {
        return args.a + 1;
    }
    pub fn c2(args: struct { a: i64 }) i64 {
        return args.a + 2;
    }
    pub fn c10(args: struct { a: i64 }) i64 {
        return args.a + 10;
    }
    pub fn boom() error{Nope}![]const u8 {
        return error.Nope;
    }
    pub fn a() []const u8 {
        return "A";
    }
    pub fn t(ctx: *Context, args: struct { x: []const u8 }) ![]const u8 {
        return ctx.print("T{s}", .{args.x});
    }
    pub fn hi(ctx: *Context, args: struct { who: []const u8 }) ![]const u8 {
        return ctx.print("hi {s}", .{args.who});
    }

    const Server = fastmcp.Server(Child, .{
        .name = "child",
        .version = "0",
        .tools = .{
            .c1 = .{ .name = "calc", .version = "1.0", .tags = &.{"math"} },
            .c2 = .{ .name = "calc", .version = "2.0", .tags = &.{ "new", "math" } },
            .c10 = .{ .name = "calc", .version = "10.0", .tags = &.{"internal"} },
            .boom = .{},
        },
        .resources = .{
            .a = .{ .uri = "data://a", .tags = &.{"t"} },
            .t = .{ .uri = "data://t/{x}" },
        },
        .prompts = .{ .hi = .{} },
    });
};

const Parent = struct {
    child: Child = .{},

    pub fn own() []const u8 {
        return "own";
    }
    pub fn calc(args: struct { a: i64 }) i64 {
        return args.a + 1500;
    }

    const Server = fastmcp.Server(Parent, .{
        .name = "parent",
        .version = "0",
        .tools = .{ .own = .{}, .calc = .{ .version = "1.5" } },
    });
};

/// The server of `composition.py`, mounted at run time.
const Composed = struct {
    app: Parent = .{},
    kid: Child.Server = undefined,
    h: Harness(Parent.Server) = undefined,

    fn start(c: *Composed) !void {
        try c.kid.init(testing.io, testing.allocator, &c.app.child);
        errdefer c.kid.deinit();
        try c.h.start(testing.io, testing.allocator, &c.app);
        errdefer c.h.stop();
        try c.h.server.mount(&c.kid, .{ .namespace = "kid", .tool_names = &.{.{ .from = "boom", .to = "bang" }} });
        try c.h.server.mount(&c.kid, .{});
    }

    fn stop(c: *Composed) void {
        c.h.stop();
        c.kid.deinit();
    }
};

fn sorted(jw: *json.Stringify, value: json.Value) !void {
    switch (value) {
        .object => |object| {
            const keys = try testing.allocator.dupe([]const u8, object.keys());
            defer testing.allocator.free(keys);
            std.mem.sort([]const u8, keys, {}, struct {
                fn less(_: void, a: []const u8, b: []const u8) bool {
                    return std.mem.lessThan(u8, a, b);
                }
            }.less);
            try jw.beginObject();
            for (keys) |key| {
                try jw.objectField(key);
                try sorted(jw, object.get(key).?);
            }
            try jw.endObject();
        },
        .array => |array| {
            try jw.beginArray();
            for (array.items) |item| try sorted(jw, item);
            try jw.endArray();
        },
        else => try jw.write(value),
    }
}

fn versioned(arena: Allocator, params: *json.ObjectMap, version: ?[]const u8) !void {
    const v = version orelse return;
    var version_meta: json.ObjectMap = .empty;
    try version_meta.put(arena, "version", .{ .string = v });
    var meta: json.ObjectMap = .empty;
    try meta.put(arena, "fastmcp", .{ .object = version_meta });
    try params.put(arena, "_meta", .{ .object = meta });
}

/// Calls tool `name` asking for `version`.
fn callVersion(h: anytype, arena: Allocator, name: []const u8, version: ?[]const u8, arguments: json.Value) !mcp.client.Response {
    var params: json.ObjectMap = .empty;
    try params.put(arena, "name", .{ .string = name });
    try params.put(arena, "arguments", arguments);
    try versioned(arena, &params, version);
    return h.client.request(arena, "tools/call", params);
}

/// Writes about `h` what `show` in `composition.py` does.
fn show(h: anytype, arena: Allocator, w: *std.Io.Writer, label: []const u8) !void {
    try w.print("## {s}\n", .{label});
    inline for (.{ .{ "tools", "tools/list", "tools" }, .{ "resources", "resources/list", "resources" }, .{ "templates", "resources/templates/list", "resourceTemplates" }, .{ "prompts", "prompts/list", "prompts" } }) |list| {
        const answer = (try h.client.request(arena, list[1], json.ObjectMap.empty)).result;
        var slim: json.Array = .init(arena);
        for (answer.get(list[2]).?.array.items) |item| {
            var kept: json.ObjectMap = .empty;
            for ([_][]const u8{ "name", "title", "_meta", "uri", "uriTemplate" }) |key| {
                if (item.object.get(key)) |v| try kept.put(arena, key, v);
            }
            try slim.append(.{ .object = kept });
        }
        try w.print("{s} ", .{list[0]});
        var jw: json.Stringify = .{ .writer = w, .options = .{} };
        try sorted(&jw, .{ .array = slim });
        try w.writeByte('\n');
    }
    for ([_]struct { []const u8, ?[]const u8 }{
        .{ "calc", null },     .{ "calc", "1.0" },    .{ "calc", "1.5" },    .{ "calc", "9" },
        .{ "kid_calc", null }, .{ "kid_calc", "v1" }, .{ "kid_bang", null }, .{ "kid_boom", null },
    }) |call| {
        var arguments: json.ObjectMap = .empty;
        if (std.mem.endsWith(u8, call[0], "calc")) try arguments.put(arena, "a", .{ .integer = 0 });
        try w.print("call {s} {s} ", .{ call[0], call[1] orelse "None" });
        switch (try callVersion(h, arena, call[0], call[1], .{ .object = arguments })) {
            .failure => |f| try w.print("{s} None\n", .{f.message}),
            .result => |r| {
                const meta = if (r.get("_meta")) |m| m.object.get("fastmcp") else null;
                const wrapped = if (meta) |m| m.object.get("wrap_result").?.bool else false;
                try w.print("{s} {s}\n", .{ fastmcp.testing.firstText(r).?, if (wrapped) "{'wrap_result': True}" else "None" });
            },
        }
    }
    for ([_][]const u8{ "data://a", "data://kid/a", "data://kid/t/9", "data://t/9", "data://kid/zz" }) |uri| {
        try w.print("read {s} ", .{uri});
        switch (try h.client.readResource(arena, uri)) {
            .failure => |f| {
                try testing.expectEqual(-32602, f.code);
                try testing.expectEqualStrings(uri, f.data.?.object.get("uri").?.string);
                try w.print("{s}\n", .{f.message});
            },
            .result => |r| {
                const content = r.get("contents").?.array.items[0].object;
                try testing.expectEqualStrings(uri, content.get("uri").?.string);
                try w.print("{s}\n", .{content.get("text").?.string});
            },
        }
    }
    for ([_][]const u8{ "hi", "kid_hi" }) |name| {
        var arguments: json.ObjectMap = .empty;
        try arguments.put(arena, "who", .{ .string = "x" });
        try w.print("prompt {s} ", .{name});
        switch (try h.client.getPrompt(arena, name, arguments)) {
            .failure => |f| try w.print("{s}\n", .{f.message}),
            .result => |r| try w.print("{s}\n", .{r.get("messages").?.array.items[0].object.get("content").?.object.get("text").?.string}),
        }
    }
}

test "composed, versioned and filtered servers answer as python FastMCP does" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const io = testing.io;
    var out: std.Io.Writer.Allocating = .init(a);
    inline for (.{ "plain", "hidden", "child hides", "only", "lt2" }) |label| {
        var c: Composed = .{};
        try c.start();
        defer c.stop();
        const server = &c.h.server;
        if (comptime std.mem.eql(u8, label, "hidden")) {
            try server.disable(io, .{ .tags = &.{"internal"} });
            try server.disable(io, .{ .names = &.{ "data://kid/t/{x}", "data://a" } });
            try server.disable(io, .{ .keys = &.{.{ .kind = .tool, .id = "own" }} });
        } else if (comptime std.mem.eql(u8, label, "child hides")) {
            try c.kid.disable(io, .{ .tags = &.{"math"} });
        } else if (comptime std.mem.eql(u8, label, "only")) {
            try server.enableOnly(io, .{ .version = .{ .gte = .parse("2") } });
        } else if (comptime std.mem.eql(u8, label, "lt2")) {
            try server.disable(io, .{ .names = &.{"calc"} });
            try server.enable(io, .{ .names = &.{"calc"}, .version = .{ .lt = .parse("2") } });
        }
        try show(&c.h, a, &out.writer, label);
    }
    try testing.expectEqualStrings(@embedFile("testdata/composition.txt"), out.written());
}

/// Counts what passes through, and what was asked for by name.
const Counter = struct {
    lists: usize = 0,
    calls: usize = 0,
    last: [32]u8 = undefined,
    last_len: usize = 0,

    const mw = fastmcp.middleware;

    pub fn onListTools(c: *Counter, ctx: *Context, params: void, next: mw.Next(.list_tools)) !mw.Reply(.list_tools) {
        c.lists += 1;
        return next.run(ctx, params);
    }

    pub fn onCallTool(c: *Counter, ctx: *Context, call: mw.Params(.call_tool), next: mw.Next(.call_tool)) !mw.Reply(.call_tool) {
        c.calls += 1;
        c.last_len = call.name.len;
        @memcpy(c.last[0..call.name.len], call.name);
        return next.run(ctx, call);
    }

    fn name(c: *const Counter) []const u8 {
        return c.last[0..c.last_len];
    }
};

const Weather = struct {
    seen: Counter = .{},

    pub fn report(ctx: *Context) ![]const schema.Content {
        return ctx.arena.dupe(schema.Content, &.{ .fromText("see"), .{ .resource_link = .{ .uri = "weather://today", .name = "today" } } });
    }
    pub fn today() []const u8 {
        return "sunny";
    }
    pub fn ask() ![]const schema.PromptMessage {
        return &.{.{ .role = .user, .content = .{ .resource_link = .{ .uri = "weather://today", .name = "today" } } }};
    }
    pub fn slow(ctx: *Context) []const u8 {
        return if (ctx.task != null) "background" else "call";
    }
    pub fn secret() error{TheReason}![]const u8 {
        return error.TheReason;
    }
    pub fn said(ctx: *Context) ![]const u8 {
        return ctx.fail("said so", .{});
    }
    pub fn where(ctx: *Context) ![]const u8 {
        return switch (try ctx.elicit("city", struct { city: []const u8 }, "Where?")) {
            .accept => |x| x.city,
            else => "nowhere",
        };
    }

    const Server = fastmcp.Server(Weather, .{
        .name = "weather",
        .version = "0",
        .tools = .{ .report = .{}, .slow = .{ .task = .optional }, .secret = .{}, .said = .{}, .where = .{} },
        .resources = .{ .today = .{ .uri = "weather://today" } },
        .prompts = .{ .ask = .{} },
        .middleware = .{"seen"},
        .mask_error_details = true,
    });
};

/// Tools made up at run time.
const Dynamic = struct {
    broken: bool = false,
    tools: []const fastmcp.Tool = &.{},

    pub fn listTools(d: *Dynamic, _: *Context, _: ?[]const u8) ![]const fastmcp.Tool {
        if (d.broken) return error.BackendDown;
        return d.tools;
    }

    const Echo = struct {
        pub fn run(_: *const Echo, ctx: *Context, params: schema.CallToolParams) !mcp.ToolOutcome {
            return .{ .complete = .{ .content = try ctx.arena.dupe(schema.Content, &.{.fromText(params.name)}) } };
        }
    };
    const echo: Echo = .{};

    fn tool(name: []const u8, version: ?[]const u8) fastmcp.Tool {
        return .{
            .info = .{ .name = name, .inputSchema = .{ .raw = "{\"type\":\"object\"}" } },
            .version = if (version) |v| .parse(v) else null,
            .handler = .of(&echo),
        };
    }
};

const Station = struct {
    weather: *Weather,
    dynamic: Dynamic = .{},
    seen: Counter = .{},

    pub fn ping() []const u8 {
        return "pong";
    }

    const Server = fastmcp.Server(Station, .{
        .name = "station",
        .version = "0",
        .tools = .{ .ping = .{} },
        .middleware = .{"seen"},
        .list_page_size = 2,
        .mount = .{
            .weather = .{ .server = Weather.Server, .namespace = "w", .tool_names = .{ .said = "spoke" } },
            .dynamic = .{ .namespace = "d" },
        },
    });
};

const Answers = struct {
    pub const capabilities = "{\"extensions\":{\"io.modelcontextprotocol/tasks\":{}},\"elicitation\":{\"form\":{}}}";

    pub fn elicit(_: *Answers, arena: Allocator, _: ?json.ObjectMap) !json.Value {
        return json.parseFromSliceLeaky(json.Value, arena, "{\"action\":\"accept\",\"content\":{\"city\":\"Oslo\"}}", .{});
    }
};

test "a mounted server answers through its own middleware, under its own names" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var weather: Weather = .{};
    var app: Station = .{ .weather = &weather };
    app.dynamic.tools = &.{ Dynamic.tool("x", "1"), Dynamic.tool("x", "2") };
    var h: fastmcp.testing.HarnessWith(Station.Server, Answers) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    // Two to a page, in the order own, mounted, provider.
    var names: std.ArrayList([]const u8) = .empty;
    var cursor: ?[]const u8 = null;
    var pages: usize = 0;
    while (true) {
        const page = (try h.client.listTools(a, cursor)).result;
        pages += 1;
        for (page.get("tools").?.array.items) |tool| try names.append(a, tool.object.get("name").?.string);
        cursor = if (page.get("nextCursor")) |c| c.string else break;
    }
    try testing.expectEqual(4, pages);
    const want = [_][]const u8{ "ping", "w_report", "w_slow", "w_secret", "w_spoke", "w_where", "d_x" };
    for (want, names.items) |w, n| try testing.expectEqualStrings(w, n);
    try testing.expectEqual(want.len, names.items.len);
    try testing.expectEqual(pages, weather.seen.lists);
    const bad = (try h.client.listTools(a, "!")).failure;
    try testing.expectEqual(-32602, bad.code);
    try testing.expectEqualStrings("Invalid cursor: !", bad.message);

    // Links lead to where the parent serves what they name.
    const report = (try h.call(a, "w_report", .{})).result;
    try testing.expectEqualStrings("weather://w/today", report.get("content").?.array.items[1].object.get("uri").?.string);
    const asked = (try h.client.getPrompt(a, "w_ask", null)).result;
    try testing.expectEqualStrings("weather://w/today", asked.get("messages").?.array.items[0].object.get("content").?.object.get("uri").?.string);
    const read = (try h.client.readResource(a, "weather://w/today")).result.get("contents").?.array.items[0].object;
    try testing.expectEqualStrings("sunny", read.get("text").?.string);
    try testing.expectEqualStrings("weather://w/today", read.get("uri").?.string);

    // Both see the call, each by the name it has there.
    weather.seen.calls = 0;
    const spoke = (try h.call(a, "w_spoke", .{})).result;
    try testing.expectEqualStrings("said so", fastmcp.testing.firstText(spoke).?);
    try testing.expectEqualStrings("said", weather.seen.name());
    try testing.expectEqualStrings("w_spoke", app.seen.name());
    try testing.expectEqual(1, weather.seen.calls);
    try testing.expect((try h.call(a, "w_said", .{})) == .failure);

    // The mounted server masks its errors, whoever it is mounted on.
    const secret = (try h.call(a, "w_secret", .{})).result;
    try testing.expect(secret.get("isError").?.bool);
    try testing.expectEqualStrings("Error calling tool 'secret'", fastmcp.testing.firstText(secret).?);

    try testing.expectEqualStrings("Oslo", try h.callText(a, "w_where", .{}));

    // Its background tools run on the parent's task manager.
    const started = try h.call(a, "w_slow", .{});
    const id = mcp.client.taskIdOf(started).?;
    const done = switch (try h.client.awaitTask(a, id, .{})) {
        .result => |r| r,
        .failure => return error.TaskFailed,
    };
    try testing.expect(std.mem.indexOf(u8, try json.Stringify.valueAlloc(a, json.Value{ .object = done }, .{}), "background") != null);

    // A provider's handler is given the name the provider knows.
    try testing.expectEqualStrings("x", try h.callText(a, "d_x", .{}));
}

test "a provider that fails is left out, and the rest answer" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var weather: Weather = .{};
    var app: Station = .{ .weather = &weather, .dynamic = .{ .broken = true } };
    var h: Harness(Station.Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const first = (try h.client.listTools(a, null)).result;
    try testing.expectEqual(2, first.get("tools").?.array.items.len);
    try testing.expectEqualStrings("pong", try h.callText(a, "ping", .{}));
    const missing = (try h.call(a, "d_x", .{})).failure;
    try testing.expectEqual(-32602, missing.code);
    try testing.expectEqualStrings("Unknown tool: 'd_x'", missing.message);
    // Without the tasks extension the mounted tool is an ordinary call.
    try testing.expectEqualStrings("call", try h.callText(a, "w_slow", .{}));
}

test "of a tool two sources have, the one that is not turned off is listed and answers" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    const Host = struct { first: Dynamic, second: Dynamic };
    var off = Dynamic.tool("t", null);
    off.enabled = false;
    var app: Host = .{ .first = .{ .tools = &.{off} }, .second = .{ .tools = &.{Dynamic.tool("t", null)} } };
    var h: Harness(fastmcp.Server(Host, .{ .name = "host", .version = "0", .mount = .{ .first = .{}, .second = .{} } })) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    try testing.expectEqual(1, (try h.client.listTools(a, null)).result.get("tools").?.array.items.len);
    try testing.expectEqualStrings("t", try h.callText(a, "t", .{}));
}

test "a transform of one tool or of all of them: what is listed is what answers" {
    const Loud = struct {
        pub fn changeTool(_: *const @This(), ctx: *Context, tool: fastmcp.Tool) !?fastmcp.Tool {
            if (std.mem.eql(u8, tool.info.name, "secret")) return null;
            var out = tool;
            out.info.name = try std.ascii.allocUpperString(ctx.arena, tool.info.name);
            return out;
        }
    };
    const More = struct {
        pub fn listTools(_: *const @This(), ctx: *Context, tools: []const fastmcp.Tool) ![]const fastmcp.Tool {
            const count = try std.fmt.allocPrint(ctx.arena, "after_{d}", .{tools.len});
            return std.mem.concat(ctx.arena, fastmcp.Tool, &.{ tools[1..], &.{Dynamic.tool(count, null)} });
        }
    };
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    const Host = struct { tools: Dynamic };
    var app: Host = .{ .tools = .{ .tools = &.{ Dynamic.tool("a", null), Dynamic.tool("b", null), Dynamic.tool("secret", null) } } };
    var h: Harness(fastmcp.Server(Host, .{ .name = "host", .version = "0", .mount = .{ .tools = .{} } })) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    try h.server.addTransform(.of(&Loud{}));
    try h.server.addTransform(.of(&More{}));

    var names: std.ArrayList([]const u8) = .empty;
    for ((try h.client.listTools(a, null)).result.get("tools").?.array.items) |tool| try names.append(a, tool.object.get("name").?.string);
    try testing.expectEqualDeep(@as([]const []const u8, &.{ "B", "after_2" }), names.items);
    for ([_][]const u8{ "a", "b", "secret", "A", "B", "after_2", "after_3" }) |name| {
        const listed = for (names.items) |n| {
            if (std.mem.eql(u8, n, name)) break true;
        } else false;
        try testing.expectEqual(listed, try h.call(a, name, .{}) == .result);
    }
}

test "a server cannot be mounted on itself, directly or not" {
    var kid_app: Child = .{};
    var kid: Child.Server = undefined;
    try kid.init(testing.io, testing.allocator, &kid_app);
    defer kid.deinit();
    var app: Parent = .{};
    var parent: Parent.Server = undefined;
    try parent.init(testing.io, testing.allocator, &app);
    defer parent.deinit();

    try parent.mount(&kid, .{ .namespace = "kid" });
    try testing.expectError(error.MountCycle, kid.mount(&kid, .{}));
    try testing.expectError(error.MountCycle, kid.mount(&parent, .{ .namespace = "p" }));
}

test "a list change is announced to whoever listens to the server or one it is mounted on" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const io = testing.io;
    const Shop = struct {
        const Shop = @This();
        const Inner = fastmcp.Server(Stock, .{ .name = "stock", .version = "0", .tools = .{ .hide = .{}, .item = .{} } });
        const Stock = struct {
            server: *Inner = undefined,

            pub fn item() []const u8 {
                return "item";
            }
            pub fn hide(s: *Stock, ctx: *Context) ![]const u8 {
                try s.server.disable(ctx.io, .{ .names = &.{"item"}, .kinds = &.{.tool} });
                return "hidden";
            }
        };
        const Server = fastmcp.Server(Shop, .{ .name = "shop", .version = "0" });
    };
    var stock_app: Shop.Stock = .{};
    var stock: Harness(Shop.Inner) = undefined;
    try stock.start(io, testing.allocator, &stock_app);
    defer stock.stop();
    stock_app.server = &stock.server;
    const wait: std.Io.Timeout = .{ .duration = .{ .raw = .fromMilliseconds(2000), .clock = .awake } };
    const here = (try stock.client.listen(a, .{ .tools_list_changed = true, .prompts_list_changed = true })).subscription;
    defer here.close();
    {
        var app: Shop = .{};
        var h: Harness(Shop.Server) = undefined;
        try h.start(io, testing.allocator, &app);
        defer h.stop();
        try h.server.mount(&stock.server, .{ .namespace = "s" });
        const above = (try h.client.listen(a, .{ .tools_list_changed = true, .prompts_list_changed = true, .resources_list_changed = true })).subscription;
        defer above.close();

        try testing.expectEqualStrings("item", try h.callText(a, "s_item", .{}));
        try testing.expectEqualStrings("hidden", try h.callText(a, "s_hide", .{}));
        try testing.expect((try above.next(a, wait)).? == .tools_list_changed);
        try testing.expect((try here.next(a, wait)).? == .tools_list_changed);
        try testing.expect((try h.call(a, "s_item", .{})) == .failure);

        try stock.server.notifyPromptsChanged(io);
        try testing.expect((try above.next(a, wait)).? == .prompts_list_changed);
        try testing.expect((try here.next(a, wait)).? == .prompts_list_changed);
        // Not the other way round: the next thing heard below is its own.
        try h.server.notifyToolsChanged(io);
        try h.server.notifyResourcesChanged(io);
        try testing.expect((try above.next(a, wait)).? != .prompts_list_changed);
    }
    // The server it was mounted on is gone, and nothing is sent there.
    try stock.server.notifyPromptsChanged(io);
    try testing.expect((try here.next(a, wait)).? == .prompts_list_changed);
}

test "a registry announces what is added to it and removed, wherever it is mounted" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const io = testing.io;
    const wait: std.Io.Timeout = .{ .duration = .{ .raw = .fromMilliseconds(2000), .clock = .awake } };
    const Source = struct {
        pub fn late() []const u8 {
            return "late";
        }
        const Server = fastmcp.Server(@This(), .{ .name = "source", .version = "0", .tools = .{ .late = .{} }, .prompts = .{ .late = .{} } });
    };
    var source_app: Source = .{};
    var source: Source.Server = undefined;
    try source.init(io, testing.allocator, &source_app);
    defer source.deinit();

    // It outlives the servers it is on, and has its own memory.
    var own: std.heap.DebugAllocator(.{}) = .init;
    defer testing.expectEqual(.ok, own.deinit()) catch unreachable;
    const Host = struct { added: fastmcp.Registry };
    var app: Host = .{ .added = .init(own.allocator(), .ignore) };
    defer app.added.deinit();
    var h: Harness(fastmcp.Server(Host, .{ .name = "host", .version = "0", .mount = .{ .added = .{ .namespace = "n" } } })) = undefined;
    try h.start(io, testing.allocator, &app);
    defer h.stop();
    const sub = (try h.client.listen(a, .{ .tools_list_changed = true, .prompts_list_changed = true })).subscription;
    defer sub.close();

    try app.added.add(io, .tool, source.component(.tool, "late"));
    try testing.expect((try sub.next(a, wait)).? == .tools_list_changed);
    try testing.expectEqualStrings("late", try h.callText(a, "n_late", .{}));
    try app.added.add(io, .prompt, source.component(.prompt, "late"));
    try testing.expect((try sub.next(a, wait)).? == .prompts_list_changed);
    // Neither of these changes anything, so the next thing heard is the prompt.
    try app.added.add(io, .tool, source.component(.tool, "late"));
    try testing.expect(!app.added.remove(io, .tool, "other", null));
    try testing.expect(app.added.remove(io, .prompt, "late", null));
    try testing.expect((try sub.next(a, wait)).? == .prompts_list_changed);
    try testing.expect(app.added.remove(io, .tool, "late", null));
    try testing.expect((try sub.next(a, wait)).? == .tools_list_changed);
}

test "a server that could not start leaves what it was to serve as it was" {
    const Kid = struct {
        const Server = fastmcp.Server(@This(), .{ .name = "kid", .version = "0" });
    };
    const Host = struct {
        added: fastmcp.Registry,
        kid: Kid = .{},
        const Server = fastmcp.Server(@This(), .{ .name = "host", .version = "0", .mount = .{ .added = .{ .namespace = "n" }, .kid = .{ .server = Kid.Server } } });

        fn run(gpa: Allocator) !void {
            var app: @This() = .{ .added = .init(testing.allocator, .refuse) };
            defer app.added.deinit();
            var server: Server = undefined;
            try server.init(testing.io, gpa, &app);
            server.deinit();
        }
    };
    try testing.checkAllAllocationFailures(testing.allocator, Host.run, .{});
}

test "showing and hiding announce the lists they may change" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const io = testing.io;
    const wait: std.Io.Timeout = .{ .duration = .{ .raw = .fromMilliseconds(2000), .clock = .awake } };
    const App = struct {
        pub fn item() []const u8 {
            return "item";
        }
        const Server = fastmcp.Server(@This(), .{ .name = "app", .version = "0", .tools = .{ .item = .{} }, .resources = .{ .item = .{ .uri = "x://item" } }, .prompts = .{ .item = .{} } });
    };
    var app: App = .{};
    var h: Harness(App.Server) = undefined;
    try h.start(io, testing.allocator, &app);
    defer h.stop();
    const tools = (try h.client.listen(a, .{ .tools_list_changed = true })).subscription;
    defer tools.close();
    const all = (try h.client.listen(a, .{ .tools_list_changed = true, .prompts_list_changed = true, .resources_list_changed = true })).subscription;
    defer all.close();

    try h.server.disable(io, .{ .kinds = &.{.prompt} });
    try testing.expect((try all.next(a, wait)).? == .prompts_list_changed);
    try h.server.disable(io, .{ .keys = &.{.{ .kind = .template, .id = "x://{y}" }} });
    try testing.expect((try all.next(a, wait)).? == .resources_list_changed);
    try h.server.enableOnly(io, .{ .kinds = &.{.tool} });
    // Everything else is hidden by it, so every list is announced.
    var heard: std.EnumSet(enum { tools, resources, prompts }) = .empty;
    for (0..3) |_| heard.insert(switch ((try all.next(a, wait)).?) {
        .tools_list_changed => .tools,
        .resources_list_changed => .resources,
        .prompts_list_changed => .prompts,
        else => return error.TestUnexpectedResult,
    });
    try testing.expect(heard.eql(.full));
    try testing.expect((try tools.next(a, wait)).? == .tools_list_changed);
}

test "a server and one it mounts at run time may have different allocators" {
    const App = struct {
        const Server = fastmcp.Server(@This(), .{ .name = "app", .version = "0" });
    };
    var own: std.heap.DebugAllocator(.{}) = .init;
    defer testing.expectEqual(.ok, own.deinit()) catch unreachable;
    var app: App = .{};
    var kid: App.Server = undefined;
    try kid.init(testing.io, own.allocator(), &app);
    defer kid.deinit();
    var parent: App.Server = undefined;
    try parent.init(testing.io, testing.allocator, &app);
    defer parent.deinit();
    try parent.mount(&kid, .{});
}

test "transforms: a version range, then a namespace over the whole server" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var c: Composed = .{};
    try c.start();
    defer c.stop();
    const below: fastmcp.transforms.VersionFilter = .{ .range = .{ .lt = .parse("2") }, .unversioned = false };
    const all: fastmcp.transforms.Namespace = .{ .prefix = "all" };
    try c.h.server.addTransform(.of(&below));
    try c.h.server.addTransform(.of(&all));

    const tools = (try c.h.client.listTools(a, null)).result.get("tools").?.array.items;
    try testing.expectEqual(2, tools.len);
    try testing.expectEqualStrings("all_calc", tools[0].object.get("name").?.string);
    try testing.expectEqualStrings("1.5", tools[0].object.get("_meta").?.object.get("fastmcp").?.object.get("version").?.string);
    try testing.expectEqualStrings("all_kid_calc", tools[1].object.get("name").?.string);
    try testing.expectEqualStrings("1", try c.h.callText(a, "all_kid_calc", .{ .a = 0 }));
    try testing.expect((try c.h.call(a, "all_own", .{})) == .failure);
    try testing.expect((try c.h.call(a, "calc", .{ .a = 0 })) == .failure);
}

const Sums = struct {
    made: i64 = 0,

    pub fn add(args: struct {
        a: i64,
        b: i64,
        c: i64 = 0,
        d: i64 = 1,

        pub const json_schema = .{ .fields = .{ .a = .{ .description = "first", .minimum = 0 } } };
    }) i64 {
        return args.a * 1000 + args.b * 10 + args.c + args.d;
    }
    pub fn need(args: struct { x: i64 }) i64 {
        return args.x;
    }
    pub fn opt(ctx: *Context, args: struct { n: i64 = 7 }) ![]const u8 {
        return ctx.print("n={d}", .{args.n});
    }
    pub fn ghost(args: struct { y: i64 }) i64 {
        return args.y;
    }
    pub fn off() i64 {
        return 1;
    }
    pub fn plain(args: struct { s: []const u8 }) []const u8 {
        return args.s;
    }

    const Server = fastmcp.Server(Sums, .{ .name = "t", .version = "0", .tools = .{
        .add = .{},
        .need = .{},
        .opt = .{ .version = "1", .tags = &.{"old"} },
        .ghost = .{},
        .off = .{},
        .plain = .{},
    } });
};

test "tool changes answer as python FastMCP's ToolTransform" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const changes: fastmcp.transforms.ToolChanges = .{ .changes = &.{
        .{ .tool = "add", .name = "sum", .description = "Sums.", .title = "T", .tags = &.{"new"}, .arguments = &.{
            .{ .argument = "a", .name = "left", .description = "the left" },
            .{ .argument = "b", .default = .{ .integer = 5 } },
            .{ .argument = "c", .hide = true, .default = .{ .integer = 100 } },
            .{ .argument = "d", .hide = true },
        } },
        .{ .tool = "need", .arguments = &.{.{ .argument = "x", .hide = true }} },
        .{ .tool = "opt", .version = .parse("3"), .arguments = &.{.{ .argument = "n", .required = true, .examples = &.{ .{ .integer = 1 }, .{ .integer = 2 } } }} },
        .{ .tool = "ghost", .arguments = &.{.{ .argument = "zz", .name = "y" }} },
        .{ .tool = "gone", .name = "other" },
        .{ .tool = "off", .enabled = false },
    } };
    var app: Sums = .{};
    var h: Harness(Sums.Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    try h.server.addTransform(.of(&changes));

    var out: std.Io.Writer.Allocating = .init(a);
    const w = &out.writer;
    for ((try h.client.listTools(a, null)).result.get("tools").?.array.items) |tool| {
        var kept = try tool.object.clone(a);
        _ = kept.orderedRemove("outputSchema");
        try w.writeAll("tool ");
        var line: std.Io.Writer.Allocating = .init(a);
        var jw: json.Stringify = .{ .writer = &line.writer, .options = .{} };
        try sorted(&jw, .{ .object = kept });
        try w.print("{s}\n", .{line.written()});
    }
    for ([_]struct { []const u8, []const u8, ?[]const u8 }{
        .{ "sum", "{\"left\": 1}", null },        .{ "sum", "{\"left\": 1, \"b\": 2}", null }, .{ "sum", "{\"left\": \"3\"}", null },
        .{ "sum", "{\"a\": 1}", null },           .{ "sum", "{\"left\": 1, \"c\": 1}", null }, .{ "sum", "{}", null },
        .{ "add", "{\"a\": 1, \"b\": 1}", null }, .{ "need", "{\"x\": 1}", null },             .{ "opt", "{}", null },
        .{ "opt", "{\"n\": 2}", null },           .{ "opt", "{\"n\": 2}", "3" },               .{ "opt", "{\"n\": 2}", "1" },
        .{ "ghost", "{\"y\": 1}", null },         .{ "off", "{}", null },                      .{ "plain", "{\"s\": \"x\"}", null },
    }) |call| {
        const text = switch (try callVersion(&h, a, call[0], call[2], try json.parseFromSliceLeaky(json.Value, a, call[1], .{}))) {
            .failure => |f| f.message,
            .result => |r| fastmcp.testing.firstText(r).?,
        };
        try w.print("call {s} {s} {s} {s}\n", .{ call[0], call[1], call[2] orelse "None", text });
    }
    try testing.expectEqualStrings(@embedFile("testdata/tool_changes.txt"), out.written());

    // What the tool itself refuses is told by the argument's new name.
    const bad = (try h.call(a, "sum", .{ .left = -1 })).result;
    const told = fastmcp.testing.firstText(bad).?;
    try testing.expect(std.mem.startsWith(u8, told, "Input validation error: Invalid arguments for tool add: /left: "));
}

test "a changed tool may run code around the call, with arguments of its own" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const own = struct {
        fn twice(ctx: *Context, arguments: json.ObjectMap, forward: fastmcp.transforms.Forward) anyerror!mcp.ToolOutcome {
            var given = try arguments.clone(ctx.arena);
            const times = given.fetchOrderedRemove("times").?.value.integer;
            const once = try forward.run(ctx, given);
            const raw = try forward.raw(ctx, (try json.parseFromSliceLeaky(json.Value, ctx.arena, "{\"a\":0,\"b\":0,\"d\":0}", .{})).object);
            const text = try ctx.print("{d}x {s} {s}", .{ times, once.complete.content[0].text.text, raw.complete.content[0].text.text });
            return .{ .complete = .{ .content = try ctx.arena.dupe(schema.Content, &.{.fromText(text)}) } };
        }
        fn now(ctx: *Context) anyerror!json.Value {
            return .{ .integer = if (ctx.request != null) 9 else 0 };
        }
    };
    const changes: fastmcp.transforms.ToolChanges = .{ .changes = &.{.{
        .tool = "add",
        .call = own.twice,
        .extra_arguments = .{ .raw = "{\"type\":\"object\",\"properties\":{\"times\":{\"type\":\"integer\",\"default\":2}}}" },
        .output_schema = .none,
        .arguments = &.{
            .{ .argument = "a", .name = "left" },
            .{ .argument = "d", .hide = true, .make = own.now },
            .{ .argument = "c", .schema = .{ .raw = "{\"$ref\":\"#/$defs/C\",\"$defs\":{\"C\":{\"type\":\"integer\",\"maximum\":3},\"D\":{}}}" } },
        },
    }} };
    var app: Sums = .{};
    var h: Harness(Sums.Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    try h.server.addTransform(.of(&changes));

    const tool = (try h.client.listTools(a, null)).result.get("tools").?.array.items[0].object;
    try testing.expect(tool.get("outputSchema") == null);
    var input: std.Io.Writer.Allocating = .init(a);
    var jw: json.Stringify = .{ .writer = &input.writer, .options = .{} };
    try sorted(&jw, tool.get("inputSchema").?);
    try testing.expectEqualStrings(
        \\{"$defs":{"C":{"maximum":3,"type":"integer"}},"additionalProperties":false,"properties":{"b":{"type":"integer"},"c":{"$ref":"#/$defs/C","default":0},"left":{"description":"first","minimum":0,"type":"integer"},"times":{"default":2,"type":"integer"}},"required":["left","b"],"type":"object"}
    , input.written());
    try testing.expectEqualStrings("2x 1029 0", try h.callText(a, "add", .{ .left = 1, .b = 2 }));
    try testing.expectEqualStrings("5x 1029 0", try h.callText(a, "add", .{ .left = 1, .b = 2, .times = 5 }));
    const missing = (try h.call(a, "add", .{ .times = 5 })).result;
    try testing.expectEqualStrings("Missing required argument(s): b, left", fastmcp.testing.firstText(missing).?);

    // Code around a call gets arguments that fit what clients were told.
    try testing.expectEqualStrings("5x 1029 0", try h.callText(a, "add", .{ .left = "1", .b = 2, .times = "5" }));
    const wrong = (try h.call(a, "add", .{ .left = 1, .b = 2, .times = "often" })).result;
    try testing.expect(std.mem.startsWith(u8, fastmcp.testing.firstText(wrong).?, "Input validation error: Invalid arguments for tool add: /times: "));
}

test "an argument has to fit the schema given in place of its own" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const changes: fastmcp.transforms.ToolChanges = .{ .changes = &.{.{ .tool = "add", .name = "sum", .arguments = &.{
        .{ .argument = "b", .name = "tens", .schema = .{ .raw = "{\"type\":\"integer\",\"minimum\":1}" } },
        .{ .argument = "c", .schema = .{ .raw = "{\"$ref\":\"#/$defs/C\",\"$defs\":{\"C\":{\"type\":\"integer\",\"maximum\":3}}}" } },
    } }} };
    var app: Sums = .{};
    var h: Harness(Sums.Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    try h.server.addTransform(.of(&changes));

    try testing.expectEqualStrings("1014", try h.callText(a, "sum", .{ .a = 1, .tens = 1, .c = 3 }));
    // Left out, `c` gets the tool's default; a string is read as before.
    try testing.expectEqualStrings("1021", try h.callText(a, "sum", .{ .a = "1", .tens = "2" }));

    const low = (try h.call(a, "sum", .{ .a = 1, .tens = 0 })).result;
    try testing.expect(std.mem.startsWith(u8, fastmcp.testing.firstText(low).?, "Input validation error: Invalid arguments for tool sum: /tens: "));
    const high = (try h.call(a, "sum", .{ .a = 1, .tens = "1", .c = "4" })).result;
    try testing.expect(std.mem.startsWith(u8, fastmcp.testing.firstText(high).?, "Input validation error: Invalid arguments for tool sum: /c: "));
    // The tool's own limits hold too, and a wrong name is told first.
    const own = (try h.call(a, "sum", .{ .a = -1, .tens = 1 })).result;
    try testing.expect(std.mem.startsWith(u8, fastmcp.testing.firstText(own).?, "Input validation error: Invalid arguments for tool add: /a: "));
    const unknown = (try h.call(a, "sum", .{ .a = 1, .tens = 0, .b = 1 })).result;
    try testing.expectEqualStrings("Got unexpected keyword argument(s): b", fastmcp.testing.firstText(unknown).?);
}

test "a schema given to an argument may point at another argument" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    // In each, `b` is an integer up to 3.
    for ([_][]const fastmcp.transforms.ArgumentChange{
        &.{
            .{ .argument = "b", .schema = .{ .raw = "{\"$ref\":\"#/properties/c\"}" } },
            .{ .argument = "c", .schema = .{ .raw = "{\"$ref\":\"#/$defs/C\",\"$defs\":{\"C\":{\"type\":\"integer\",\"maximum\":3}}}" } },
        },
        &.{.{ .argument = "b", .schema = .{ .raw = "{\"$ref\":\"#/$defs/C/properties/k\",\"$defs\":{\"C\":{\"properties\":{\"k\":{\"type\":\"integer\",\"maximum\":3}}}}}" } }},
        &.{.{ .argument = "b", .schema = .{ .raw = "{\"$ref\":\"#/$defs/a~1b%20c\",\"$defs\":{\"a/b c\":{\"type\":\"integer\",\"maximum\":3}}}" } }},
    }) |arguments| {
        const changes: fastmcp.transforms.ToolChanges = .{ .changes = &.{.{ .tool = "add", .arguments = arguments }} };
        var app: Sums = .{};
        var h: Harness(Sums.Server) = undefined;
        try h.start(testing.io, testing.allocator, &app);
        defer h.stop();
        try h.server.addTransform(.of(&changes));

        const tool = (try h.client.listTools(a, null)).result.get("tools").?.array.items[0].object;
        try testing.expectEqual(1, tool.get("inputSchema").?.object.get("$defs").?.object.count());
        try testing.expectEqualStrings("1032", try h.callText(a, "add", .{ .a = 1, .b = 3, .c = 1 }));
        try testing.expectEqualStrings("1032", try h.callText(a, "add", .{ .a = 1, .b = "3", .c = 1 }));
        const high = (try h.call(a, "add", .{ .a = 1, .b = 4 })).result;
        try testing.expect(std.mem.startsWith(u8, fastmcp.testing.firstText(high).?, "Input validation error: Invalid arguments for tool add: /b: "));
    }
}

test "an argument pointed at is left to the tool to check" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const changes: fastmcp.transforms.ToolChanges = .{ .changes = &.{.{ .tool = "add", .name = "sum", .arguments = &.{
        .{ .argument = "b", .schema = .{ .raw = "{\"$ref\":\"#/properties/a\"}" } },
    } }} };
    var app: Sums = .{};
    var h: Harness(Sums.Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    try h.server.addTransform(.of(&changes));

    try testing.expectEqualStrings("1011", try h.callText(a, "sum", .{ .a = 1, .b = 1, .c = 0 }));
    // The tool's own check is the one that names it `add`.
    const own = (try h.call(a, "sum", .{ .a = -1, .b = 1 })).result;
    try testing.expect(std.mem.startsWith(u8, fastmcp.testing.firstText(own).?, "Input validation error: Invalid arguments for tool add: /a: "));
}

test "components come and go while the server runs" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const io = testing.io;

    const Extra = struct {
        base: i64,

        pub fn plus(self: *const @This(), args: struct { n: i64 }) i64 {
            return self.base + args.n;
        }
        pub fn page(args: struct { name: []const u8 }) []const u8 {
            return args.name;
        }
        pub fn motd() []const u8 {
            return "hello";
        }
        pub fn ask() []const u8 {
            return "why?";
        }
    };
    const Extras = fastmcp.Server(Extra, .{
        .name = "extras",
        .version = "0",
        .tools = .{ .plus = .{ .tags = &.{"math"} } },
        .resources = .{ .page = .{ .uri = "page://{name}" }, .motd = .{ .uri = "data://motd" } },
        .prompts = .{ .ask = .{} },
    });
    var extra: Extra = .{ .base = 40 };
    var extras: Extras = undefined;
    try extras.init(io, testing.allocator, &extra);
    defer extras.deinit();

    // A tool whose schema is only known at run time.
    const Echo = struct {
        input: json.Value,

        pub fn run(e: *const @This(), ctx: *Context, params: schema.CallToolParams) anyerror!mcp.ToolOutcome {
            const arguments = try ctx.checkArguments(params.name, e.input, params.arguments);
            const text = try json.Stringify.valueAlloc(ctx.arena, arguments, .{});
            return .{ .complete = .{ .content = try ctx.arena.dupe(schema.Content, &.{.fromText(text)}) } };
        }
    };
    const echo: Echo = .{ .input = try json.parseFromSliceLeaky(json.Value, a, "{\"type\":\"object\",\"properties\":{\"k\":{\"type\":\"integer\"}},\"required\":[\"k\"]}", .{}) };

    const Host = struct { added: fastmcp.Registry };
    var app: Host = .{ .added = .init(testing.allocator, .refuse) };
    defer app.added.deinit();
    var h: Harness(fastmcp.Server(Host, .{ .name = "host", .version = "0", .mount = .{ .added = .{} } })) = undefined;
    try h.start(io, testing.allocator, &app);
    defer h.stop();

    try testing.expectEqual(0, (try h.client.listTools(a, null)).result.get("tools").?.array.items.len);
    {
        // What is added is copied.
        const name = try testing.allocator.dupe(u8, "echo");
        defer testing.allocator.free(name);
        try app.added.add(io, .tool, .{ .info = .{ .name = name, .inputSchema = .{ .value = echo.input } }, .handler = .of(&echo) });
        @memset(name, 'x');
    }
    try app.added.add(io, .tool, extras.component(.tool, "plus"));
    try app.added.add(io, .template, extras.component(.template, "page"));
    try app.added.add(io, .resource, extras.component(.resource, "motd"));
    try app.added.add(io, .prompt, extras.component(.prompt, "ask"));

    try testing.expectEqualStrings("42", try h.callText(a, "plus", .{ .n = "2" }));
    try testing.expectEqualStrings("{\"k\":7}", try h.callText(a, "echo", .{ .k = "7" }));
    const wrong = fastmcp.testing.firstText((try h.call(a, "echo", .{})).result).?;
    try testing.expect(std.mem.startsWith(u8, wrong, "Input validation error: Invalid arguments for tool echo: "));
    try testing.expectEqual(2, (try h.client.listTools(a, null)).result.get("tools").?.array.items.len);
    try testing.expectEqual(1, (try h.client.listResources(a, null)).result.get("resources").?.array.items.len);
    try testing.expectEqual(1, (try h.client.listResourceTemplates(a, null)).result.get("resourceTemplates").?.array.items.len);
    try testing.expectEqual(1, (try h.client.listPrompts(a, null)).result.get("prompts").?.array.items.len);

    // Of one name and version there is one, and versions are all or none.
    var plus = extras.component(.tool, "plus");
    try testing.expectError(error.Duplicate, app.added.add(io, .tool, plus));
    plus.version = .parse("2");
    try testing.expectError(error.MixedVersions, app.added.add(io, .tool, plus));
    plus.version = .parse("a@b");
    try testing.expectError(error.InvalidVersion, app.added.add(io, .tool, plus));
    plus.version = null;
    plus.info.description = "new";
    app.added.on_duplicate = .ignore;
    try app.added.add(io, .tool, plus);
    try testing.expectEqual(null, (try h.client.listTools(a, null)).result.get("tools").?.array.items[1].object.get("description"));
    app.added.on_duplicate = .replace;
    try app.added.add(io, .tool, plus);
    try testing.expectEqualStrings("new", (try h.client.listTools(a, null)).result.get("tools").?.array.items[1].object.get("description").?.string);

    try testing.expect(app.added.remove(io, .tool, "plus", null));
    const removed = app.added.generation();
    try testing.expect(!app.added.remove(io, .tool, "plus", null));
    try testing.expectEqual(removed, app.added.generation());
    try testing.expectEqualStrings("Unknown tool: 'plus'", (try callVersion(&h, a, "plus", null, try json.parseFromSliceLeaky(json.Value, a, "{\"n\":1}", .{}))).failure.message);
    plus.version = .parse("1");
    try app.added.add(io, .tool, plus);
    plus.version = .parse("2");
    try app.added.add(io, .tool, plus);
    try testing.expect(app.added.remove(io, .tool, "plus", .parse("2")));
    try testing.expect(!app.added.remove(io, .tool, "plus", .parse("2")));
    try testing.expectEqualStrings("41", try h.callText(a, "plus", .{ .n = 1 }));
}

test "adding to a registry leaves it whole when memory runs out" {
    const Run = struct {
        fn run(gpa: Allocator) !void {
            var r: fastmcp.Registry = .init(gpa, .replace);
            defer r.deinit();
            var input: json.ObjectMap = .empty;
            defer input.deinit(testing.allocator);
            try input.put(testing.allocator, "type", .{ .string = "object" });
            const nothing: fastmcp.components.Handler(.tool) = .{ .ptr = undefined, .runFn = undefined };
            for (0..2) |_| try r.add(testing.io, .tool, .{ .info = .{ .name = "t", .inputSchema = .{ .value = .{ .object = input } } }, .tags = &.{ "a", "b" }, .handler = nothing });
            try r.add(testing.io, .prompt, .{ .info = .{ .name = "t" }, .handler = .{ .ptr = undefined, .runFn = undefined } });
            try testing.expectEqual(2, r.entries.items.len);
        }
    };
    try testing.checkAllAllocationFailures(testing.allocator, Run.run, .{});
}

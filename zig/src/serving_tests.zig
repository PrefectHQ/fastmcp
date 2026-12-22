//! Completions, time limits and plain HTTP routes, against what python
//! FastMCP 4.2 answers.

const std = @import("std");
const Io = std.Io;
const json = std.json;
const testing = std.testing;
const fastmcp = @import("root.zig");
const mcp = fastmcp.mcp;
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

const Web = struct {
    pub fn health(request: *fastmcp.HttpRequest) !fastmcp.HttpResponse {
        return .fromJson(request.arena, .{ .status = "ok" });
    }
    pub fn item(_: *Web, request: *fastmcp.HttpRequest) !fastmcp.HttpResponse {
        const q = try request.queryParam("q") orelse "-";
        return .{ .body = try std.fmt.allocPrint(request.arena, "{s}|{s}|{s}", .{ request.param("id").?, q, try request.body(16) }) };
    }
    pub fn boom(_: *fastmcp.HttpRequest) !fastmcp.HttpResponse {
        return error.Boom;
    }
    pub fn splits(_: *fastmcp.HttpRequest) fastmcp.HttpResponse {
        return .{ .headers = &.{.{ .name = "x", .value = "a\r\nset-cookie: b" }} };
    }

    child: Child = .{},
    const Child = struct {
        pub fn health(_: *fastmcp.HttpRequest) fastmcp.HttpResponse {
            return .{ .body = "child" };
        }
        pub fn gone(_: *fastmcp.HttpRequest) fastmcp.HttpResponse {
            return .{ .body = "child" };
        }
    };
    const Server = fastmcp.Server(Web, .{
        .name = "p",
        .version = "0",
        .routes = .{
            .health = .{ .path = "/health" },
            .item = .{ .path = "/items/{id}", .methods = &.{ .GET, .POST } },
            .boom = .{ .path = "/boom" },
            .splits = .{ .path = "/splits" },
        },
        .mount = .{ .child = .{ .namespace = "k", .server = fastmcp.Server(Child, .{ .name = "c", .version = "0", .routes = .{
            .health = .{ .path = "/health" },
            .gone = .{ .path = "/child", .methods = &.{.DELETE} },
        } }) } },
    });
};

/// `METHOD target` with `body` on a connection of its own: the status, then
/// content type, allow, location and body, `-` for what is not there.
fn fetch(a: std.mem.Allocator, port: u16, line: []const u8, body: []const u8) ![]const u8 {
    const io = testing.io;
    const address = try Io.net.IpAddress.parse("127.0.0.1", port);
    const stream = try address.connect(io, .{ .mode = .stream });
    defer stream.close(io);
    var out_buffer: [1024]u8 = undefined;
    var writer = stream.writer(io, &out_buffer);
    try writer.interface.print("{s} HTTP/1.1\r\nhost: 127.0.0.1\r\nconnection: close\r\ncontent-length: {d}\r\n\r\n{s}", .{ line, body.len, body });
    try writer.interface.flush();
    var in_buffer: [1024]u8 = undefined;
    var reader = stream.reader(io, &in_buffer);
    const answer = try reader.interface.allocRemaining(a, .limited(64 * 1024));
    const end = std.mem.indexOf(u8, answer, "\r\n\r\n").?;
    const headers: mcp.Headers = .{ .raw = answer[0 .. end + 2] };
    return std.fmt.allocPrint(a, "{s} {s} {s} {s} {s}", .{
        answer[9..12],
        headers.get("content-type") orelse "-",
        headers.get("allow") orelse "-",
        headers.get("location") orelse "-",
        if (answer.len > end + 4) answer[end + 4 ..] else "-",
    });
}

test "HTTP routes beside the MCP endpoint" {
    const gpa = testing.allocator;
    const io = testing.io;
    var arena: std.heap.ArenaAllocator = .init(gpa);
    defer arena.deinit();
    const a = arena.allocator();
    var app: Web = .{};
    var server: Web.Server = undefined;
    try server.init(io, gpa, &app);
    defer server.deinit();
    var router = try server.router(a, "/mcp", null);

    const address = try Io.net.IpAddress.parse("127.0.0.1", 0);
    var listener = try address.listen(io, .{ .reuse_address = true });
    defer listener.deinit(io);
    const Serve = struct {
        fn run(srv: *Web.Server.Mcp, g: std.mem.Allocator, l: *Io.net.Server, route: mcp.http.Route) Io.Cancelable!void {
            return mcp.http.serveListener(srv, testing.io, g, l, .{ .fallback = route });
        }
    };
    var serving = try io.concurrent(Serve.run, .{ &server.mcp, gpa, &listener, router.route() });
    defer serving.cancel(io) catch {};
    const port = listener.socket.address.getPort();

    const text = "text/plain; charset=utf-8";
    const refused = "405 " ++ text ++ " ";
    for ([_][3][]const u8{
        .{ "GET /health", "", "200 application/json - - {\"status\":\"ok\"}" },
        .{ "HEAD /health", "", "200 application/json - - -" },
        .{ "POST /health", "", refused ++ "GET, HEAD - Method Not Allowed" },
        .{ "GET /health/?a=1", "", "307 - - /health?a=1 -" },
        .{ "GET /items/a%20b?q=1%262+3", "", "200 " ++ text ++ " - - a b|1&2 3|" },
        .{ "POST /items/7", "hey", "200 " ++ text ++ " - - 7|-|hey" },
        .{ "POST /items/7", "more than sixteen bytes", "500 " ++ text ++ " - - Internal Server Error" },
        .{ "PUT /items/7", "", refused ++ "GET, POST, HEAD - Method Not Allowed" },
        .{ "GET /items/a/b", "", "404 " ++ text ++ " - - Not Found" },
        .{ "GET /items/a%2Fb", "", "404 " ++ text ++ " - - Not Found" },
        .{ "GET /items/", "", "404 " ++ text ++ " - - Not Found" },
        .{ "GET /boom", "", "500 " ++ text ++ " - - Internal Server Error" },
        .{ "GET /splits", "", "500 - - - Internal Server Error" },
        .{ "DELETE /child", "", "200 " ++ text ++ " - - child" },
        .{ "GET /child", "", refused ++ "DELETE - Method Not Allowed" },
        .{ "GET /none", "", "404 " ++ text ++ " - - Not Found" },
        .{ "POST /mcp/", "{}", "307 - - /mcp -" },
    }) |case| try testing.expectEqualStrings(case[2], try fetch(a, port, case[0], case[1]));
}

/// Every kind of method, each using the same bytes.
const Serial = struct {
    inside: std.atomic.Value(bool) = .init(false),
    met: std.atomic.Value(bool) = .init(false),
    shared: [8]u8 = undefined,

    /// Points at bytes that whoever runs next writes over.
    fn use(app: *Serial, io: Io, letter: u8) ![]const u8 {
        if (app.inside.swap(true, .acq_rel)) app.met.store(true, .release);
        defer app.inside.store(false, .release);
        @memset(&app.shared, letter);
        try io.sleep(.fromMicroseconds(500), .awake);
        return &app.shared;
    }

    pub fn text(app: *Serial, ctx: *Context) ![]const u8 {
        return app.use(ctx.io, 't');
    }
    pub fn content(app: *Serial, ctx: *Context) ![]const mcp.schema.Content {
        return ctx.arena.dupe(mcp.schema.Content, &.{.fromText(try app.use(ctx.io, 'c'))});
    }
    pub fn limited(app: *Serial, ctx: *Context) ![]const u8 {
        return app.use(ctx.io, 'l');
    }
    pub fn fixed(app: *Serial, ctx: *Context) ![]const u8 {
        return app.use(ctx.io, 'f');
    }
    pub fn page(app: *Serial, ctx: *Context, args: struct { n: []const u8 }) ![]const u8 {
        return app.use(ctx.io, args.n[0]);
    }
    pub fn prompt(app: *Serial, ctx: *Context) ![]const u8 {
        return app.use(ctx.io, 'p');
    }
    pub fn suggest(app: *Serial, ctx: *Context, _: fastmcp.CompletionRequest) !fastmcp.Completion {
        return .{ .values = try ctx.arena.dupe([]const u8, &.{try app.use(ctx.io, 's')}) };
    }
    const Named = struct { name: []const u8 };
    pub fn extra(app: *Serial, ctx: *Context) !Named {
        return .{ .name = try app.use(ctx.io, 'x') };
    }
    pub fn read(app: *Serial, ctx: *Context, _: fastmcp.EventPoll(Named)) !fastmcp.EventBatch(Named) {
        return .{ .events = &.{}, .cursor = try app.use(ctx.io, 'e') };
    }
    pub fn route(app: *Serial, request: *fastmcp.HttpRequest) !fastmcp.HttpResponse {
        return .{ .body = try app.use(request.io, 'r') };
    }
    pub fn load(app: *Serial, ctx: *Context, _: *fastmcp.skills.Catalog) !void {
        _ = try app.use(ctx.io, 'k');
    }

    fn Served(comptime serial: bool) type {
        return fastmcp.Server(Serial, .{
            .name = "t",
            .version = "0",
            .serial = serial,
            .tools = .{ .text = .{}, .content = .{}, .limited = .{ .timeout_ms = 60_000 } },
            .resources = .{ .fixed = .{ .uri = "x://fixed" }, .page = .{ .uri = "y://{n}" } },
            .prompts = .{ .prompt = .{} },
            .completion = "suggest",
            .extensions = .{ .@"com.example/x" = .{ .methods = .{ .@"x/extra" = "extra" } } },
            .events = .{ .@"x.named" = .{ .payload = Named, .read = "read" } },
            .routes = .{ .route = .{ .path = "/route" } },
            .load_skills = "load",
        });
    }

    const kinds = 10;

    /// The answer to one request of kind `n`, and what it should be.
    fn ask(h: anytype, a: std.mem.Allocator, n: usize) ![2][]const u8 {
        const Reply = struct {
            fn in(harness: @TypeOf(h), arena: std.mem.Allocator, method: []const u8, params: []const u8, keys: []const []const u8) ![]const u8 {
                const given = try json.parseFromSliceLeaky(json.Value, arena, params, .{});
                var value: json.Value = .{ .object = (try harness.client.request(arena, method, given.object)).result };
                for (keys) |key| value = if (value == .array) value.array.items[0] else value.object.get(key).?;
                return value.string;
            }
        };
        return switch (n) {
            0 => .{ try h.callText(a, "text", .{}), "tttttttt" },
            1 => .{ try h.callText(a, "content", .{}), "cccccccc" },
            2 => .{ try h.callText(a, "limited", .{}), "llllllll" },
            3 => .{ try h.readText(a, "x://fixed"), "ffffffff" },
            4 => .{ try h.readText(a, "y://q"), "qqqqqqqq" },
            5 => .{ try h.promptText(a, "prompt", .{}), "pppppppp" },
            6 => .{ try Reply.in(h, a, "completion/complete", "{\"ref\":{\"type\":\"ref/prompt\",\"name\":\"prompt\"},\"argument\":{\"name\":\"a\",\"value\":\"\"}}", &.{ "completion", "values", "0" }), "ssssssss" },
            7 => .{ try Reply.in(h, a, "x/extra", "{}", &.{"name"}), "xxxxxxxx" },
            8 => .{ try Reply.in(h, a, "events/poll", "{\"name\":\"x.named\",\"cursor\":null}", &.{"cursor"}), "eeeeeeee" },
            9 => route: {
                const router = try h.server.router(a, "/mcp", null);
                var request: fastmcp.HttpRequest = .{ .http = undefined, .arena = a, .io = testing.io, .method = .GET, .headers = .{ .raw = "" }, .path = "/route", .query = "" };
                break :route .{ (try router.routes[0].runFn(router.routes[0].ptr, &request)).body, "rrrrrrrr" };
            },
            else => unreachable,
        };
    }

    /// Asks for everything from several clients at once. Whether two methods
    /// met, or an answer was not its own.
    fn collide(comptime serial: bool) !bool {
        var app: Serial = .{};
        var h: Harness(Served(serial)) = undefined;
        try h.start(testing.io, testing.allocator, &app);
        defer h.stop();
        const Asking = struct {
            fn run(harness: *Harness(Served(serial)), first: usize) anyerror!bool {
                var arena: std.heap.ArenaAllocator = .init(testing.allocator);
                defer arena.deinit();
                var wrong = false;
                for (0..3 * kinds) |i| {
                    const got, const want = try ask(harness, arena.allocator(), (first + i) % kinds);
                    if (!std.mem.eql(u8, got, want)) wrong = true;
                }
                return wrong;
            }
        };
        var asking: [kinds]Io.Future(anyerror!bool) = undefined;
        var started: usize = 0;
        defer for (asking[0..started]) |*future| {
            _ = future.cancel(testing.io) catch {};
        };
        for (&asking, 0..) |*future, i| {
            future.* = try testing.io.concurrent(Asking.run, .{ &h, i });
            started += 1;
        }
        var wrong = false;
        for (&asking) |*future| if (try future.await(testing.io)) {
            wrong = true;
        };
        return wrong or app.met.load(.acquire);
    }
};

test "a serial server runs one method at a time, and answers with what each returned" {
    try testing.expect(try Serial.collide(false));
    try testing.expect(!try Serial.collide(true));
}

test "waiting for a turn is not part of a tool's time limit" {
    const App = struct {
        const App = @This();
        pub fn naps(ctx: *Context) ![]const u8 {
            try ctx.io.sleep(.fromMilliseconds(100), .awake);
            return "rested";
        }
        const Server = fastmcp.Server(App, .{ .name = "t", .version = "0", .serial = true, .tools = .{ .naps = .{ .timeout_ms = 300 } } });
        fn call(h: *Harness(Server)) anyerror!void {
            var arena: std.heap.ArenaAllocator = .init(testing.allocator);
            defer arena.deinit();
            try testing.expectEqualStrings("rested", try h.callText(arena.allocator(), "naps", .{}));
        }
    };
    var app: App = .{};
    var h: Harness(App.Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    var calls: [6]Io.Future(anyerror!void) = undefined;
    var started: usize = 0;
    defer for (calls[0..started]) |*future| future.cancel(testing.io) catch {};
    for (&calls) |*future| {
        future.* = try testing.io.concurrent(App.call, .{&h});
        started += 1;
    }
    for (&calls) |*future| try future.await(testing.io);
}

test "a serial server does not run what was given up while it waited for its turn" {
    const App = struct {
        const App = @This();
        started: Io.Event = .unset,
        quick_runs: std.atomic.Value(u32) = .init(0),

        pub fn hangs(app: *App, ctx: *Context) ![]const u8 {
            app.started.set(ctx.io);
            while (!ctx.cancelled()) try ctx.io.sleep(.fromMilliseconds(1), .awake);
            return "gave up";
        }
        pub fn quick(app: *App) u32 {
            return app.quick_runs.fetchAdd(1, .monotonic) + 1;
        }
        const Server = fastmcp.Server(App, .{ .name = "t", .version = "0", .serial = true, .tools = .{ .hangs = .{}, .quick = .{} } });
        fn call(h: *Harness(Server), name: []const u8) anyerror!void {
            var arena: std.heap.ArenaAllocator = .init(testing.allocator);
            defer arena.deinit();
            _ = try h.callText(arena.allocator(), name, .{});
        }
    };
    var app: App = .{};
    var h: Harness(App.Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    var hanging = try testing.io.concurrent(App.call, .{ &h, "hangs" });
    try app.started.wait(testing.io);
    var waiting = try testing.io.concurrent(App.call, .{ &h, "quick" });
    try testing.io.sleep(.fromMilliseconds(20), .awake);
    try testing.expectError(error.Canceled, waiting.cancel(testing.io));
    try testing.expectError(error.Canceled, hanging.cancel(testing.io));
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    try testing.expectEqualStrings("1", try h.callText(arena.allocator(), "quick", .{}));
}

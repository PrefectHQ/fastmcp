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

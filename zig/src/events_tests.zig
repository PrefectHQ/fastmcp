//! End-to-end tests of the events extension (poll delivery): request bytes
//! through `Server.handle`, then a real client over a `mcp.memory.Link` and over
//! HTTP, and the client's poll-loop state on its own.

const std = @import("std");
const testing = std.testing;
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;

const mcp = @import("mcp");
const events = @import("events.zig");
const schema = mcp.schema;
const Subscription = events.Subscription;

/// A feed of numbered items. Item `n` is event `e<n>`; a cursor is the
/// number of the next item.
const Feed = struct {
    count: std.atomic.Value(usize) = .init(0),

    const input_schema =
        \\{"type":"object","properties":{"min":{"type":"integer","minimum":0,"x-mcp-header":"Min"}},"additionalProperties":false}
    ;

    const bad_header_schema =
        \\{"type":"object","properties":{"o":{"type":"object","x-mcp-header":"O"}}}
    ;

    fn of(ctx: *events.Context) *Feed {
        return @ptrCast(@alignCast(ctx.event.state.?));
    }

    fn occurrence(a: Allocator, n: usize) !events.Occurrence {
        return .{
            .event_id = try std.fmt.allocPrint(a, "e{d}", .{n}),
            .timestamp = "2026-02-19T15:30:00Z",
            .data = .{ .raw = try std.fmt.allocPrint(a, "{{\"n\":{d}}}", .{n}) },
        };
    }

    /// Replays from the cursor, two items at a time unless `maxEvents` says
    /// otherwise, skipping items below the `min` argument. Every item but
    /// the newest is older than any `maxAgeMs`.
    fn items(ctx: *events.Context, arguments: ?json.ObjectMap, cursor: ?[]const u8) !events.Batch {
        const a = ctx.req.arena;
        const count = of(ctx).count.load(.acquire);
        const position = cursor orelse return .{ .cursor = try std.fmt.allocPrint(a, "{d}", .{count}) };
        var next = std.fmt.parseInt(usize, position, 10) catch return ctx.req.reject(.invalid_params, "Invalid cursor");
        var truncated = false;
        if (ctx.max_age_ms != null and count > 0 and next < count - 1) {
            next = count - 1;
            truncated = true;
        }
        const min: usize = if (arguments) |args| switch (args.get("min") orelse .null) {
            .integer => |i| @intCast(i),
            else => 0,
        } else 0;
        var out: std.ArrayList(events.Occurrence) = .empty;
        while (next < count and out.items.len < (ctx.max_events orelse 2)) : (next += 1) {
            if (next >= min) try out.append(a, try occurrence(a, next));
        }
        return .{
            .events = out.items,
            .cursor = try std.fmt.allocPrint(a, "{d}", .{next}),
            .truncated = truncated,
            .has_more = next < count,
            .next_poll_ms = 5,
        };
    }

    /// No replay: every poll reports the newest item again, with no cursor.
    fn latest(ctx: *events.Context, _: ?json.ObjectMap, _: ?[]const u8) !events.Batch {
        const a = ctx.req.arena;
        const count = of(ctx).count.load(.acquire);
        if (count == 0) return .{};
        return .{ .events = try a.dupe(events.Occurrence, &.{try occurrence(a, count - 1)}) };
    }

    /// One event whose id and timestamp are left to the library.
    fn unnamed(ctx: *events.Context, _: ?json.ObjectMap, cursor: ?[]const u8) !events.Batch {
        if (cursor == null) return .{ .cursor = "now" };
        return .{ .events = try ctx.req.arena.dupe(events.Occurrence, &.{.{ .data = .{ .raw = "{}" }, .meta = .{ .raw = "{\"com.example/source\":\"test\"}" } }}), .cursor = "now" };
    }

    fn locked(ctx: *events.Context, _: ?json.ObjectMap, _: ?[]const u8) !events.Batch {
        return ctx.req.rejectWithData(events.codes.forbidden, "Forbidden", .{ .raw = "{\"reason\":\"Access revoked\"}" });
    }

    fn boom(_: *events.Context, _: ?json.ObjectMap, _: ?[]const u8) !events.Batch {
        return error.DiskOnFire;
    }

    /// Ignores `maxEvents`.
    fn greedy(ctx: *events.Context, _: ?json.ObjectMap, _: ?[]const u8) !events.Batch {
        const a = ctx.req.arena;
        return .{ .events = try a.dupe(events.Occurrence, &.{ try occurrence(a, 0), try occurrence(a, 1) }), .cursor = "2" };
    }

    fn quiet(_: *events.Context, _: ?json.ObjectMap, _: ?[]const u8) !events.Batch {
        return .{};
    }

    fn types(feed: *Feed) [8]events.EventType {
        return .{
            .{
                .name = "feed.item",
                .description = "A new item",
                .inputSchema = .{ .raw = input_schema },
                .payloadSchema = .{ .raw = "{\"type\":\"object\"}" },
                .check = items,
                .state = feed,
            },
            .{ .name = "feed.latest", .check = latest, .state = feed, .next_poll_ms = 0 },
            .{ .name = "feed.unnamed", .check = unnamed },
            .{ .name = "locked", .check = locked },
            .{ .name = "boom", .check = boom },
            .{ .name = "greedy", .check = greedy },
            .{ .name = "caf\u{e9}.opened", ._meta = .{ .raw = "{\"com.example/x\":1}" }, .check = quiet },
            // An object cannot be mirrored into a header: clients drop it.
            .{ .name = "bad.header", .inputSchema = .{ .raw = bad_header_schema }, .check = quiet },
        };
    }
};

const Handler = struct {};
const TestServer = mcp.Server(Handler);
const info: schema.Implementation = .{ .name = "t", .version = "1" };

const meta =
    \\"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{"extensions":{"io.modelcontextprotocol/events":{}}}}
;
const server_meta =
    \\"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"t","version":"1"}}
;

fn rpc(comptime id: []const u8, comptime method: []const u8, comptime params: []const u8) []const u8 {
    return "{\"jsonrpc\":\"2.0\",\"id\":" ++ id ++ ",\"method\":\"" ++ method ++ "\",\"params\":{" ++ params ++ (if (params.len > 0) "," else "") ++ meta ++ "}}";
}

fn poll(comptime id: []const u8, comptime params: []const u8) []const u8 {
    return rpc(id, "events/poll", params);
}

fn headers(comptime method: []const u8, comptime name: ?[]const u8) []const u8 {
    return "POST /mcp HTTP/1.1\r\nMCP-Protocol-Version: 2026-07-28\r\nMcp-Method: " ++ method ++ "\r\n" ++
        (if (name) |n| "Mcp-Name: " ++ n ++ "\r\n" else "") ++ "\r\n";
}

/// A sink that appends each message, newline-terminated, to `out`.
const Capture = struct {
    out: *Io.Writer,

    fn sink(c: *Capture) mcp.Sink {
        return .{ .ptr = c, .vtable = &.{ .begin = begin, .end = end } };
    }
    fn begin(ptr: *anyopaque, _: mcp.Frame) Io.Writer.Error!*Io.Writer {
        const c: *Capture = @ptrCast(@alignCast(ptr));
        return c.out;
    }
    fn end(ptr: *anyopaque) Io.Writer.Error!void {
        const c: *Capture = @ptrCast(@alignCast(ptr));
        try c.out.writeByte('\n');
    }
};

/// A server with the feed's event types (or without the extension) and one
/// connection, fed one message at a time, optionally as if over HTTP.
const Harness = struct {
    feed: Feed = .{},
    types: [8]events.EventType = undefined,
    registry: events.Registry = undefined,
    /// Borrowed by the server, so it lives here and not on `init`'s stack.
    extensions: [1]mcp.Extension = undefined,
    handler: Handler = .{},
    server: TestServer = undefined,
    connection: mcp.Connection = undefined,
    out: Io.Writer.Allocating = undefined,
    arena: std.heap.ArenaAllocator = undefined,

    fn init(h: *Harness, gpa: Allocator, with_events: bool) !void {
        h.* = .{};
        h.types = h.feed.types();
        h.registry = .{ .types = &h.types };
        h.extensions = .{h.registry.extension()};
        h.server = try .init(testing.io, gpa, &h.handler, if (with_events)
            .{ .info = info, .extensions = &h.extensions }
        else
            .{ .info = info });
        h.connection = .init(gpa);
        h.out = .init(gpa);
        h.arena = .init(gpa);
    }

    fn deinit(h: *Harness) void {
        h.connection.deinit();
        h.out.deinit();
        h.arena.deinit();
    }

    fn send(h: *Harness, message: []const u8) ![]const u8 {
        return h.sendWith(message, null);
    }

    /// Handles `message` (with HTTP request `head` when given) and returns
    /// what it wrote, valid until the next call.
    fn sendWith(h: *Harness, message: []const u8, head: ?[]const u8) ![]const u8 {
        _ = h.arena.reset(.retain_capacity);
        h.out.clearRetainingCapacity();
        var capture: Capture = .{ .out = &h.out.writer };
        var ex: mcp.Exchange = .{
            .io = testing.io,
            .arena = h.arena.allocator(),
            .sink = capture.sink(),
            .connection = if (head == null) &h.connection else null,
            .outlet = &h.connection,
            .headers = if (head) |raw| .{ .raw = raw } else null,
        };
        _ = try h.server.handle(&ex, message);
        return h.out.written();
    }
};

test "the extension is advertised and its event types are listed" {
    var h: Harness = undefined;
    try h.init(testing.allocator, true);
    defer h.deinit();
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":1,"result":{"supportedVersions":["2026-07-28"],"capabilities":{"extensions":{"io.modelcontextprotocol/events":{}}},"ttlMs":0,"cacheScope":"public","resultType":"complete",
    ++ server_meta ++ "}}\n", try h.send(rpc("1", "server/discover", "")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":2,"result":{"events":[{"name":"feed.item","description":"A new item","delivery":["poll"],"inputSchema":
    ++ Feed.input_schema ++
        \\,"payloadSchema":{"type":"object"}},{"name":"feed.latest","delivery":["poll"]},{"name":"feed.unnamed","delivery":["poll"]},{"name":"locked","delivery":["poll"]},{"name":"boom","delivery":["poll"]},{"name":"greedy","delivery":["poll"]},{"name":"café.opened","delivery":["poll"],"_meta":{"com.example/x":1}},{"name":"bad.header","delivery":["poll"],"inputSchema":
    ++ Feed.bad_header_schema ++
        \\}],"resultType":"complete",
    ++ server_meta ++ "}}\n", try h.send(rpc("2", "events/list", "")));
    // One page holds everything, so no cursor is valid.
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":3,"error":{"code":-32602,"message":"Invalid cursor"}}
    ++ "\n", try h.send(rpc("3", "events/list", "\"cursor\":\"page2\"")));
}

test "a poll without a cursor starts from now; a cursor replays from it" {
    var h: Harness = undefined;
    try h.init(testing.allocator, true);
    defer h.deinit();
    h.feed.count.store(3, .release);
    // Absent and null both mean "start from now": no events, a fresh cursor,
    // and the event type's default interval.
    const bootstrap =
        \\"result":{"events":[],"cursor":"3","truncated":false,"hasMore":false,"nextPollMs":30000,"resultType":"complete",
    ++ server_meta ++ "}}\n";
    try testing.expectEqualStrings("{\"jsonrpc\":\"2.0\",\"id\":1," ++ bootstrap, try h.send(poll("1", "\"name\":\"feed.item\"")));
    try testing.expectEqualStrings("{\"jsonrpc\":\"2.0\",\"id\":2," ++ bootstrap, try h.send(poll("2", "\"name\":\"feed.item\",\"cursor\":null,\"maxAgeMs\":1")));

    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":3,"result":{"events":[],"cursor":"3","truncated":false,"hasMore":false,"nextPollMs":5,"resultType":"complete",
    ++ server_meta ++ "}}\n", try h.send(poll("3", "\"name\":\"feed.item\",\"cursor\":\"3\"")));
    h.feed.count.store(4, .release);
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":4,"result":{"events":[{"eventId":"e3","name":"feed.item","timestamp":"2026-02-19T15:30:00Z","data":{"n":3}}],"cursor":"4","truncated":false,"hasMore":false,"nextPollMs":5,"resultType":"complete",
    ++ server_meta ++ "}}\n", try h.send(poll("4", "\"name\":\"feed.item\",\"cursor\":\"3\"")));
    // An event type that cannot replay answers with a null cursor.
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":5,"result":{"events":[{"eventId":"e3","name":"feed.latest","timestamp":"2026-02-19T15:30:00Z","data":{"n":3}}],"cursor":null,"truncated":false,"hasMore":false,"nextPollMs":0,"resultType":"complete",
    ++ server_meta ++ "}}\n", try h.send(poll("5", "\"name\":\"feed.latest\",\"cursor\":null")));
}

test "maxEvents, hasMore, arguments and maxAgeMs reach the check function" {
    var h: Harness = undefined;
    try h.init(testing.allocator, true);
    defer h.deinit();
    h.feed.count.store(4, .release);
    // The check function's own cap is two.
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":1,"result":{"events":[{"eventId":"e0","name":"feed.item","timestamp":"2026-02-19T15:30:00Z","data":{"n":0}},{"eventId":"e1","name":"feed.item","timestamp":"2026-02-19T15:30:00Z","data":{"n":1}}],"cursor":"2","truncated":false,"hasMore":true,"nextPollMs":5,"resultType":"complete",
    ++ server_meta ++ "}}\n", try h.send(poll("1", "\"name\":\"feed.item\",\"cursor\":\"0\"")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":2,"result":{"events":[{"eventId":"e0","name":"feed.item","timestamp":"2026-02-19T15:30:00Z","data":{"n":0}}],"cursor":"1","truncated":false,"hasMore":true,"nextPollMs":5,"resultType":"complete",
    ++ server_meta ++ "}}\n", try h.send(poll("2", "\"name\":\"feed.item\",\"cursor\":\"0\",\"maxEvents\":1")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":3,"result":{"events":[{"eventId":"e3","name":"feed.item","timestamp":"2026-02-19T15:30:00Z","data":{"n":3}}],"cursor":"4","truncated":false,"hasMore":false,"nextPollMs":5,"resultType":"complete",
    ++ server_meta ++ "}}\n", try h.send(poll("3", "\"name\":\"feed.item\",\"cursor\":\"0\",\"maxEvents\":10,\"arguments\":{\"min\":3}")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":4,"result":{"events":[{"eventId":"e3","name":"feed.item","timestamp":"2026-02-19T15:30:00Z","data":{"n":3}}],"cursor":"4","truncated":true,"hasMore":false,"nextPollMs":5,"resultType":"complete",
    ++ server_meta ++ "}}\n", try h.send(poll("4", "\"name\":\"feed.item\",\"cursor\":\"0\",\"maxAgeMs\":300000")));
}

test "an event without an id or a timestamp gets both" {
    var h: Harness = undefined;
    try h.init(testing.allocator, true);
    defer h.deinit();
    const parsed = try json.parseFromSlice(json.Value, testing.allocator, try h.send(poll("1", "\"name\":\"feed.unnamed\",\"cursor\":\"now\"")), .{});
    defer parsed.deinit();
    const occurrence = parsed.value.object.get("result").?.object.get("events").?.array.items[0].object;
    const id = occurrence.get("eventId").?.string;
    try testing.expectEqual(@as(usize, 32), id.len);
    for (id) |c| try testing.expect(std.ascii.isHex(c));
    const timestamp = occurrence.get("timestamp").?.string;
    try testing.expectEqual(@as(usize, 24), timestamp.len);
    try testing.expect(std.mem.startsWith(u8, timestamp, "20") and timestamp[10] == 'T' and timestamp[23] == 'Z');
    try testing.expectEqualStrings("feed.unnamed", occurrence.get("name").?.string);
    try testing.expectEqualStrings("test", occurrence.get("_meta").?.object.get("com.example/source").?.string);
}

test "poll errors carry the SEP's codes" {
    testing.log_level = .err;
    defer testing.log_level = .warn;
    var h: Harness = undefined;
    try h.init(testing.allocator, true);
    defer h.deinit();
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":1,"error":{"code":-32023,"message":"Event not found","data":{"kind":"event"}}}
    ++ "\n", try h.send(poll("1", "\"name\":\"nope\"")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":2,"error":{"code":-32602,"message":"Invalid arguments for event feed.item: /min: expected \"integer\", got string"}}
    ++ "\n", try h.send(poll("2", "\"name\":\"feed.item\",\"arguments\":{\"min\":\"three\"}")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":3,"error":{"code":-32602,"message":"Invalid params: arguments must be an object"}}
    ++ "\n", try h.send(poll("3", "\"name\":\"feed.item\",\"arguments\":[1]")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":4,"error":{"code":-32602,"message":"Invalid params"}}
    ++ "\n", try h.send(poll("4", "\"cursor\":\"0\"")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":5,"error":{"code":-32602,"message":"Invalid params"}}
    ++ "\n", try h.send(poll("5", "\"name\":\"feed.item\",\"maxEvents\":-1")));
    // The check function's own refusals.
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":6,"error":{"code":-32602,"message":"Invalid cursor"}}
    ++ "\n", try h.send(poll("6", "\"name\":\"feed.item\",\"cursor\":\"x\"")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":7,"error":{"code":-32024,"message":"Forbidden","data":{"reason":"Access revoked"}}}
    ++ "\n", try h.send(poll("7", "\"name\":\"locked\"")));
    // A broken check function, and one that ignores maxEvents.
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":8,"error":{"code":-32603,"message":"Internal error"}}
    ++ "\n", try h.send(poll("8", "\"name\":\"boom\"")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":9,"error":{"code":-32603,"message":"Internal error"}}
    ++ "\n", try h.send(poll("9", "\"name\":\"greedy\",\"maxEvents\":1")));
}

test "a server without the extension answers its methods with -32601" {
    var h: Harness = undefined;
    try h.init(testing.allocator, false);
    defer h.deinit();
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"Method not found"}}
    ++ "\n", try h.send(rpc("1", "events/list", "")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":2,"error":{"code":-32601,"message":"Method not found"}}
    ++ "\n", try h.send(poll("2", "\"name\":\"feed.item\"")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":3,"error":{"code":-32601,"message":"Method not found"}}
    ++ "\n", try h.sendWith(poll("3", "\"name\":\"feed.item\""), headers("events/poll", "feed.item")));
}

test "events/poll over HTTP needs an Mcp-Name header that matches the event name" {
    var h: Harness = undefined;
    try h.init(testing.allocator, true);
    defer h.deinit();
    const message = poll("1", "\"name\":\"feed.item\"");
    const answered =
        \\{"jsonrpc":"2.0","id":1,"result":{"events":[],"cursor":"0","truncated":false,"hasMore":false,"nextPollMs":30000,"resultType":"complete",
    ++ server_meta ++ "}}\n";
    try testing.expectEqualStrings(answered, try h.sendWith(message, headers("events/poll", "feed.item")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":1,"error":{"code":-32020,"message":"Mcp-Name header does not match the request body"}}
    ++ "\n", try h.sendWith(message, headers("events/poll", "feed.latest")));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":1,"error":{"code":-32020,"message":"Missing required Mcp-Name header"}}
    ++ "\n", try h.sendWith(message, headers("events/poll", null)));
    // A name that is not plain ASCII travels in the Base64 sentinel form.
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":2,"result":{"events":[],"cursor":null,"truncated":false,"hasMore":false,"nextPollMs":30000,"resultType":"complete",
    ++ server_meta ++ "}}\n", try h.sendWith(poll("2", "\"name\":\"café.opened\""), headers("events/poll", "=?base64?Y2Fmw6kub3BlbmVk?=")));
    // An argument the inputSchema mirrors into a header must match it.
    const with_min = poll("4", "\"name\":\"feed.item\",\"arguments\":{\"min\":2}");
    const head_min = "POST /mcp HTTP/1.1\r\nMCP-Protocol-Version: 2026-07-28\r\nMcp-Method: events/poll\r\nMcp-Name: feed.item\r\n";
    try testing.expect(std.mem.startsWith(u8, try h.sendWith(with_min, head_min ++ "Mcp-Param-Min: 2\r\n\r\n"), "{\"jsonrpc\":\"2.0\",\"id\":4,\"result\":"));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":4,"error":{"code":-32020,"message":"Mcp-Param header does not match the request body"}}
    ++ "\n", try h.sendWith(with_min, head_min ++ "Mcp-Param-Min: 3\r\n\r\n"));
    try testing.expectEqualStrings(
        \\{"jsonrpc":"2.0","id":4,"error":{"code":-32020,"message":"Missing required Mcp-Param header"}}
    ++ "\n", try h.sendWith(with_min, head_min ++ "\r\n"));
    // events/list has no name to carry.
    const listed = try h.sendWith(rpc("3", "events/list", ""), headers("events/list", null));
    try testing.expect(std.mem.startsWith(u8, listed, "{\"jsonrpc\":\"2.0\",\"id\":3,\"result\":{\"events\":["));
}

test "every allocation failure in a poll yields one internal-error line and no partial output" {
    var feed: Feed = .{};
    feed.count.store(2, .release);
    const types = feed.types();
    const registry: events.Registry = .{ .types = &types };
    var handler: Handler = .{};
    var server: TestServer = try .init(testing.io, testing.allocator, &handler, .{ .info = info, .extensions = &.{registry.extension()} });
    const message = poll("9", "\"name\":\"feed.item\",\"cursor\":\"0\",\"arguments\":{\"min\":1}");
    const success =
        \\{"jsonrpc":"2.0","id":9,"result":{"events":[{"eventId":"e1","name":"feed.item","timestamp":"2026-02-19T15:30:00Z","data":{"n":1}}],"cursor":"2","truncated":false,"hasMore":false,"nextPollMs":5,"resultType":"complete",
    ++ server_meta ++ "}}\n";
    const failed = "{\"jsonrpc\":\"2.0\",\"id\":9,\"error\":{\"code\":-32603,\"message\":\"Internal error\"}}\n";
    const failed_unparsed = "{\"jsonrpc\":\"2.0\",\"error\":{\"code\":-32603,\"message\":\"Internal error\"}}\n";
    testing.log_level = .err;
    defer testing.log_level = .warn;
    var fail_index: usize = 0;
    while (true) : (fail_index += 1) {
        var backing: std.heap.ArenaAllocator = .init(testing.allocator);
        defer backing.deinit();
        var failing: testing.FailingAllocator = .init(backing.allocator(), .{ .fail_index = fail_index });
        var buf: [2048]u8 = undefined;
        var out: Io.Writer = .fixed(&buf);
        var capture: Capture = .{ .out = &out };
        var ex: mcp.Exchange = .{ .io = testing.io, .arena = failing.allocator(), .sink = capture.sink(), .outlet = &server };
        _ = try server.handle(&ex, message);
        const written = out.buffered();
        if (!failing.has_induced_failure) {
            try testing.expectEqualStrings(success, written);
            break;
        }
        if (!std.mem.eql(u8, written, failed)) try testing.expectEqualStrings(failed_unparsed, written);
    }
    try testing.expect(fail_index > 5);
}

fn result(a: Allocator, text: []const u8) !json.ObjectMap {
    return mcp.client.objectFromJson(a, text);
}

fn expectIds(expected: []const []const u8, batch: events.Delivered) !void {
    try testing.expectEqual(expected.len, batch.events.len);
    for (expected, batch.events) |id, occurrence| try testing.expectEqualStrings(id, occurrence.get("eventId").?.string);
}

test "a subscription stores the cursor, drops duplicates and paces the next poll" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var sub: Subscription = try .init(testing.allocator, "feed.item", .{ .cursor = "7", .max_events = 5, .dedupe_window = 3 });
    defer sub.deinit();
    try testing.expectEqualStrings("7", sub.poll().cursor.?);
    try testing.expectEqual(@as(?u64, 5), sub.poll().max_events);
    try testing.expectEqual(@as(u64, 0), sub.wait_ms);

    // A duplicate inside one batch; `hasMore` means poll again at once.
    var batch = try sub.accept(a, try result(a,
        \\{"events":[{"eventId":"a"},{"eventId":"b"},{"eventId":"a"}],"cursor":"9","truncated":true,"hasMore":true,"nextPollMs":60000}
    ));
    try expectIds(&.{ "a", "b" }, batch);
    try testing.expect(batch.truncated);
    try testing.expectEqualStrings("9", batch.cursor.?);
    try testing.expectEqualStrings("9", sub.poll().cursor.?);
    try testing.expectEqual(@as(u64, 0), sub.wait_ms);

    // A duplicate of an earlier batch; `nextPollMs` is honored above the floor.
    batch = try sub.accept(a, try result(a,
        \\{"events":[{"eventId":"b"},{"eventId":"c"}],"cursor":"10","truncated":false,"hasMore":false,"nextPollMs":60000}
    ));
    try expectIds(&.{"c"}, batch);
    try testing.expect(!batch.truncated);
    try testing.expectEqual(@as(u64, 60000), sub.wait_ms);

    // Below the floor (or absent) the floor applies. Only the last three ids
    // are remembered, so `a` is delivered again.
    batch = try sub.accept(a, try result(a,
        \\{"events":[{"eventId":"d"},{"eventId":"c"}],"cursor":"11","nextPollMs":0}
    ));
    try expectIds(&.{"d"}, batch);
    try testing.expectEqual(@as(u64, 1000), sub.wait_ms);
    batch = try sub.accept(a, try result(a,
        \\{"events":[{"eventId":"a"}],"hasMore":false}
    ));
    try expectIds(&.{"a"}, batch);
    try testing.expectEqual(@as(u64, 1000), sub.wait_ms);
    // An absent cursor is a null cursor: nothing to resume from.
    try testing.expect(batch.cursor == null);
    try testing.expect(sub.poll().cursor == null);

    for ([_][]const u8{
        \\{"cursor":"1"}
        ,
        \\{"events":{}}
        ,
        \\{"events":[1]}
        ,
        \\{"events":[{"name":"x"}]}
        ,
        \\{"events":[],"cursor":1}
    }) |bad| try testing.expectError(error.InvalidResponse, sub.accept(a, try result(a, bad)));
}

test "a subscription without a dedupe window delivers everything" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var sub: Subscription = try .init(testing.allocator, "feed.item", .{ .dedupe_window = 0 });
    defer sub.deinit();
    const text =
        \\{"events":[{"eventId":"a"},{"eventId":"a"}],"cursor":"1"}
    ;
    try expectIds(&.{ "a", "a" }, try sub.accept(a, try result(a, text)));
    try expectIds(&.{ "a", "a" }, try sub.accept(a, try result(a, text)));
}

test "an allocation failure leaves a subscription as it was" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const polled = try result(a,
        \\{"events":[{"eventId":"b"},{"eventId":"c"}],"cursor":"2","hasMore":true}
    );
    var fail_index: usize = 0;
    while (true) : (fail_index += 1) {
        var failing: testing.FailingAllocator = .init(testing.allocator, .{ .fail_index = fail_index });
        var sub: Subscription = try .init(testing.allocator, "feed.item", .{ .cursor = "1" });
        defer sub.deinit();
        _ = try sub.accept(a, try result(a,
            \\{"events":[{"eventId":"a"}],"cursor":"1","nextPollMs":2000}
        ));
        sub.gpa = failing.allocator();
        defer sub.gpa = testing.allocator;
        const batch = sub.accept(a, polled) catch |err| {
            try testing.expectEqual(error.OutOfMemory, err);
            try testing.expectEqualStrings("1", sub.cursor.?);
            try testing.expectEqual(@as(usize, 1), sub.seen.count());
            try testing.expectEqualStrings("a", sub.seen.keys()[0]);
            try testing.expectEqual(@as(u64, 2000), sub.wait_ms);
            continue;
        };
        try expectIds(&.{ "b", "c" }, batch);
        try testing.expectEqualStrings("2", sub.cursor.?);
        break;
    }
    try testing.expect(fail_index >= 3);
}

const ClientHandler = struct {};
const Client = mcp.Client(ClientHandler);
const client_caps = "{\"extensions\":{\"" ++ events.extension_id ++ "\":{}}}";

fn elapsedMs(since: Io.Timestamp) i96 {
    return @divTrunc(Io.Clock.awake.now(testing.io).nanoseconds - since.nanoseconds, std.time.ns_per_ms);
}

/// Lists, polls and runs poll loops from a real client.
fn clientRoundTrips(protocol_client: *Client, feed: *Feed, a: Allocator) !void {
    var client: events.Client(Client) = .init(testing.allocator, protocol_client);
    defer client.deinit();
    const gpa = testing.allocator;
    const listed = (try client.list(a, null)).result.get("events").?.array.items;
    // The server lists eight; `bad.header` breaks the x-mcp-header rules.
    try testing.expectEqual(@as(usize, 7), listed.len);
    for (listed) |t| try testing.expect(!std.mem.eql(u8, "bad.header", t.object.get("name").?.string));
    try testing.expectEqualStrings("feed.item", listed[0].object.get("name").?.string);
    try testing.expectEqualStrings("poll", listed[0].object.get("delivery").?.array.items[0].string);
    // `listAll` gathers raw pages: it records no header mirrors and drops nothing.
    try testing.expectEqual(@as(usize, 8), (try protocol_client.listAll(a, "events/list", "events")).items.len);

    // One poll at a time.
    const bootstrap = (try client.poll(a, "feed.item", .{})).result;
    try testing.expectEqual(@as(usize, 0), bootstrap.get("events").?.array.items.len);
    try testing.expectEqualStrings("0", bootstrap.get("cursor").?.string);
    feed.count.store(3, .release);
    const page = (try client.poll(a, "feed.item", .{ .cursor = "0", .max_events = 2 })).result;
    try testing.expectEqual(@as(usize, 2), page.get("events").?.array.items.len);
    try testing.expectEqualStrings("2", page.get("cursor").?.string);
    try testing.expect(page.get("hasMore").?.bool);
    try testing.expectEqual(@as(i64, 5), page.get("nextPollMs").?.integer);
    var arguments: json.ObjectMap = .empty;
    try arguments.put(a, "min", .{ .integer = 2 });
    const filtered = (try client.poll(a, "feed.item", .{ .cursor = "0", .arguments = arguments, .max_age_ms = 1000 })).result;
    try testing.expectEqualStrings("e2", filtered.get("events").?.array.items[0].object.get("eventId").?.string);
    try testing.expect(filtered.get("truncated").?.bool);
    // A name that needs the Base64 header form over HTTP.
    try testing.expect((try client.poll(a, "caf\u{e9}.opened", .{})).result.get("cursor").? == .null);

    const unknown = (try client.poll(a, "nope", .{})).failure;
    try testing.expectEqual(@as(i64, -32023), unknown.code);
    try testing.expectEqualStrings("event", unknown.data.?.object.get("kind").?.string);
    try arguments.put(a, "min", .{ .string = "two" });
    try testing.expectEqual(@as(i64, -32602), (try client.poll(a, "feed.item", .{ .arguments = arguments })).failure.code);

    // The loop: bootstrap, then drain a backlog without waiting.
    var sub: Subscription = try .init(gpa, "feed.item", .{ .min_poll_ms = 1 });
    defer sub.deinit();
    try expectIds(&.{}, (try client.next(a, &sub)).batch);
    try testing.expectEqualStrings("3", sub.cursor.?);
    feed.count.store(6, .release);
    try expectIds(&.{ "e3", "e4" }, (try client.next(a, &sub)).batch);
    try testing.expectEqual(@as(u64, 0), sub.wait_ms);
    try expectIds(&.{"e5"}, (try client.next(a, &sub)).batch);
    try testing.expectEqual(@as(u64, 5), sub.wait_ms);
    try expectIds(&.{}, (try client.next(a, &sub)).batch);

    // With more to come the floor is not waited out.
    var backlog: Subscription = try .init(gpa, "feed.item", .{ .cursor = "0", .max_events = 1, .min_poll_ms = 30_000 });
    defer backlog.deinit();
    try expectIds(&.{"e0"}, (try client.next(a, &backlog)).batch);
    try expectIds(&.{"e1"}, (try client.next(a, &backlog)).batch);

    // The server recommends no wait and repeats the event: the floor is
    // waited out and the repeat dropped.
    var latest: Subscription = try .init(gpa, "feed.latest", .{ .min_poll_ms = 40 });
    defer latest.deinit();
    try expectIds(&.{"e5"}, (try client.next(a, &latest)).batch);
    try testing.expectEqual(@as(u64, 40), latest.wait_ms);
    const before = Io.Clock.awake.now(testing.io);
    const repeat = (try client.next(a, &latest)).batch;
    try testing.expect(elapsedMs(before) >= 40);
    try expectIds(&.{}, repeat);
    try testing.expect(repeat.cursor == null);

    // A refusal ends the subscription.
    var locked: Subscription = try .init(gpa, "locked", .{});
    defer locked.deinit();
    try testing.expectEqual(@as(i64, -32024), (try client.next(a, &locked)).failure.code);
}

test "client and server over a stream: list, poll and the poll loop" {
    const gpa = testing.allocator;
    var feed: Feed = .{};
    const types = feed.types();
    const registry: events.Registry = .{ .types = &types };
    var handler: Handler = .{};
    var server: TestServer = try .init(testing.io, gpa, &handler, .{ .info = info, .extensions = &.{registry.extension()} });
    var link: mcp.memory.Link = undefined;
    try link.start(&server, testing.io, gpa);
    defer link.close();
    var client_handler: ClientHandler = .{};
    var client: Client = undefined;
    try client.initStream(gpa, testing.io, &client_handler, link.clientReader(), link.clientWriter(), .{ .info = info, .capabilities = client_caps });
    defer client.deinit();
    var arena: std.heap.ArenaAllocator = .init(gpa);
    defer arena.deinit();
    try clientRoundTrips(&client, &feed, arena.allocator());
}

test "client and server over HTTP: list, poll and the poll loop" {
    const gpa = testing.allocator;
    const io = testing.io;
    var feed: Feed = .{};
    const types = feed.types();
    const registry: events.Registry = .{ .types = &types };
    var handler: Handler = .{};
    var server: TestServer = try .init(io, gpa, &handler, .{ .info = info, .extensions = &.{registry.extension()} });
    const address = try Io.net.IpAddress.parse("127.0.0.1", 0);
    var listener = try address.listen(io, .{ .reuse_address = true });
    defer listener.deinit(io);
    const Serve = struct {
        fn run(srv: *TestServer, io_: Io, gpa_: Allocator, l: *Io.net.Server) Io.Cancelable!void {
            return mcp.http.serveListener(srv, io_, gpa_, l, .{});
        }
    };
    var serving = io.concurrent(Serve.run, .{ &server, io, gpa, &listener }) catch return error.SkipZigTest;
    defer serving.cancel(io) catch {};

    const url = try std.fmt.allocPrint(gpa, "http://127.0.0.1:{d}/mcp", .{listener.socket.address.getPort()});
    defer gpa.free(url);
    var client_handler: ClientHandler = .{};
    var client: Client = try .init(gpa, io, &client_handler, url, .{ .info = info, .capabilities = client_caps });
    defer client.deinit();
    var arena: std.heap.ArenaAllocator = .init(gpa);
    defer arena.deinit();
    try clientRoundTrips(&client, &feed, arena.allocator());
}

test "a poll limit one past u64 is invalid params" {
    var h: Harness = undefined;
    try h.init(testing.allocator, true);
    defer h.deinit();
    const refused =
        \\"error":{"code":-32602,"message":"Invalid params"}}
    ++ "\n";
    try testing.expectEqualStrings("{\"jsonrpc\":\"2.0\",\"id\":1," ++ refused, try h.send(poll("1", "\"name\":\"feed.item\",\"cursor\":\"0\",\"maxAgeMs\":18446744073709551616.0")));
    try testing.expectEqualStrings("{\"jsonrpc\":\"2.0\",\"id\":2," ++ refused, try h.send(poll("2", "\"name\":\"feed.item\",\"cursor\":\"0\",\"maxEvents\":18446744073709551616.0")));
}

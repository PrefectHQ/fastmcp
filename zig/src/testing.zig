//! An in-memory client for a fastmcp server, for tests: no sockets, no
//! subprocess, the real protocol in between (like FastMCP's `Client(server)`).
//!
//! ```zig
//! var h: fastmcp.testing.Harness(Server) = undefined;
//! try h.start(io, gpa, &app);
//! defer h.stop();
//! const text = try h.callText(arena, "add", .{ .a = 1, .b = 2 });
//! ```

const std = @import("std");
const mcp = @import("mcp");
const Store = @import("store.zig").Store;

const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;

/// A harness whose client answers no input requests.
pub fn Harness(comptime S: type) type {
    return HarnessWith(S, struct {});
}

/// A harness whose client answers input requests with `Input`, an
/// `mcp.Client` handler: with `pub fn elicit(*Input, Allocator, ?json.ObjectMap) !json.Value`
/// the client declares form elicitation and `call` drives multi round-trip
/// tools to their final result. `pub const capabilities` (JSON text), when
/// `Input` declares it, replaces what the client declares (to declare the
/// tasks extension, say).
pub fn HarnessWith(comptime S: type, comptime Input: type) type {
    return struct {
        const Self = @This();
        const capabilities: []const u8 = if (@hasDecl(Input, "capabilities"))
            Input.capabilities
        else if (@hasDecl(Input, "elicit"))
            "{\"elicitation\":{\"form\":{}}}"
        else
            "{}";

        server: S,
        link: mcp.memory.Link,
        input: Input,
        client: mcp.Client(Input),

        /// Initializes in place; `self` must not move until `stop`. `app` is
        /// borrowed; `input` is copied into the harness.
        pub fn start(self: *Self, io: Io, gpa: Allocator, app: anytype) !void {
            return self.startWith(io, gpa, app, .{});
        }

        pub fn startWith(self: *Self, io: Io, gpa: Allocator, app: anytype, input: Input) !void {
            try self.server.init(io, gpa, app);
            errdefer self.server.deinit();
            try self.link.start(&self.server.mcp, io, gpa);
            errdefer self.link.close();
            self.input = input;
            try self.client.initStream(gpa, io, &self.input, self.link.clientReader(), self.link.clientWriter(), .{
                .info = .{ .name = "fastmcp-test", .version = "0" },
                .capabilities = capabilities,
            });
        }

        pub fn stop(self: *Self) void {
            // End the client's reader with its stream, not only by canceling
            // it. A cancel is delivered once, and on macOS std 0.17's debug
            // allocator can use it up: capturing a stack trace takes a
            // cancelable lock and drops the error.
            self.link.to_client.close();
            self.client.deinit();
            self.link.close();
            self.server.deinit();
        }

        /// `tools/call` with `arguments` given as any serializable value.
        /// The result is allocated in `arena`.
        pub fn call(self: *Self, arena: Allocator, name: []const u8, arguments: anytype) !mcp.client.Response {
            const A = @TypeOf(arguments);
            // `.{}` is an empty tuple, which would serialize as `[]`.
            const empty = @typeInfo(A) == .@"struct" and @typeInfo(A).@"struct".field_names.len == 0;
            const value: json.Value = if (empty) .{ .object = .empty } else value: {
                const bytes = try json.Stringify.valueAlloc(arena, arguments, .{});
                break :value try json.parseFromSliceLeaky(json.Value, arena, bytes, .{});
            };
            return self.client.callTool(arena, name, value);
        }

        /// The first text content of a successful, non-error tool result.
        pub fn callText(self: *Self, arena: Allocator, name: []const u8, arguments: anytype) ![]const u8 {
            const result = switch (try self.call(arena, name, arguments)) {
                .result => |r| r,
                .failure => return error.ProtocolError,
            };
            if (result.get("isError")) |e| if (e == .bool and e.bool) return error.ToolError;
            return firstText(result) orelse error.NoText;
        }
    };
}

/// Checks that `store` behaves as `fastmcp.Store` says, in collections of its
/// own (`checkStore-…`), which should be empty. Takes a moment, to see values
/// expire.
pub fn checkStore(io: Io, gpa: Allocator, store: Store) !void {
    const t = std.testing;
    var arena_state: std.heap.ArenaAllocator = .init(gpa);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    const one = "checkStore-1";
    const two = "checkStore-2";

    const expect = struct {
        /// The same JSON, however it is spelled.
        fn holds(s: Store, i: Io, a: Allocator, collection: []const u8, key: []const u8, want: ?[]const u8) !void {
            const got = try s.get(i, a, collection, key);
            if (want == null or got == null) return t.expect(want == null and got == null);
            const parsed = try json.parseFromSliceLeaky(json.Value, a, got.?, .{});
            try t.expectEqualStrings(want.?, try json.Stringify.valueAlloc(a, parsed, .{}));
        }
    }.holds;

    try expect(store, io, arena, one, "k", null);
    try t.expect(!try store.delete(io, one, "k"));
    try t.expect(try store.put(io, one, "k", " { \"n\": [1, null] }", .{}));
    try t.expect(try store.put(io, two, "k", "{\"in\":2}", .{}));
    try expect(store, io, arena, one, "k", "{\"n\":[1,null]}");
    try t.expect(try store.put(io, one, "k", "{\"n\":2}", .{ .ttl = .fromSeconds(3600) }));
    try expect(store, io, arena, one, "k", "{\"n\":2}");

    // What is read is a copy.
    const read = try arena.dupe(u8, (try store.get(io, arena, one, "k")).?);
    @memset(read, 'x');
    try expect(store, io, arena, one, "k", "{\"n\":2}");

    try t.expect(try store.delete(io, one, "k"));
    try t.expect(!try store.delete(io, one, "k"));
    try expect(store, io, arena, one, "k", null);
    try expect(store, io, arena, two, "k", "{\"in\":2}");

    for ([_][]const u8{ "", "[]", "\"text\"", "1", "null", "{", "{}{}", "{\"a\":}" }) |bad|
        try t.expectError(error.NotAnObject, store.put(io, one, "bad", bad, .{}));
    for ([_]i64{ 0, -1 }) |ttl|
        try t.expectError(error.InvalidTtl, store.put(io, one, "bad", "{}", .{ .ttl = .fromMilliseconds(ttl) }));
    try expect(store, io, arena, one, "bad", null);

    // Names that a file or a Redis key has to escape stay apart.
    const names = [_][]const u8{ "", "a b", "a/b", "a:b", "../../etc/passwd", "https://example.com/x", "ключ", "A", "a", &@as([400]u8, @splat(120)) };
    for (names, 0..) |name, i| for ([_][]const u8{ one, two ++ "/.." }, 0..) |collection, j|
        try t.expect(try store.put(io, collection, name, try std.fmt.allocPrint(arena, "{{\"i\":{d}}}", .{10 * i + j}), .{}));
    for (names, 0..) |name, i| for ([_][]const u8{ one, two ++ "/.." }, 0..) |collection, j| {
        try expect(store, io, arena, collection, name, try std.fmt.allocPrint(arena, "{{\"i\":{d}}}", .{10 * i + j}));
        try t.expect(try store.delete(io, collection, name));
    };

    try t.expect(!try store.put(io, one, "c", "{\"v\":1}", .{ .when = .present }));
    try expect(store, io, arena, one, "c", null);
    try t.expect(try store.put(io, one, "c", "{\"v\":2}", .{ .when = .absent }));
    try t.expect(!try store.put(io, one, "c", "{\"v\":3}", .{ .when = .absent }));
    try expect(store, io, arena, one, "c", "{\"v\":2}");
    try t.expect(try store.put(io, one, "c", "{\"v\":4}", .{ .when = .present }));
    try expect(store, io, arena, one, "c", "{\"v\":4}");
    try t.expect(try store.delete(io, one, "c"));

    const brief: Store.Put = .{ .ttl = .fromMilliseconds(30) };
    for ([_][]const u8{ "get", "delete", "absent", "present" }) |key| try t.expect(try store.put(io, one, key, "{\"old\":true}", brief));
    try io.sleep(.fromMilliseconds(60), .awake);
    try expect(store, io, arena, one, "get", null);
    try t.expect(!try store.delete(io, one, "delete"));
    try t.expect(!try store.put(io, one, "present", "{}", .{ .when = .present }));
    try t.expect(try store.put(io, one, "absent", "{\"new\":true}", .{ .when = .absent }));
    try expect(store, io, arena, one, "absent", "{\"new\":true}");
    try t.expect(try store.delete(io, one, "absent"));

    // Of many at once, one succeeds.
    const Racer = struct {
        fn claim(s: Store, i: Io, wins: *std.atomic.Value(u32), failed: *std.atomic.Value(bool)) Io.Cancelable!void {
            if (s.put(i, one, "race", "{}", .{ .when = .absent }) catch return failed.store(true, .release)) _ = wins.fetchAdd(1, .acq_rel);
        }
        fn use(s: Store, i: Io, wins: *std.atomic.Value(u32), failed: *std.atomic.Value(bool)) Io.Cancelable!void {
            if (s.delete(i, one, "race") catch return failed.store(true, .release)) _ = wins.fetchAdd(1, .acq_rel);
        }
    };
    inline for (.{ Racer.claim, Racer.use }) |race| {
        var wins: std.atomic.Value(u32) = .init(0);
        var failed: std.atomic.Value(bool) = .init(false);
        var group: Io.Group = .init;
        defer group.cancel(io);
        for (0..32) |_| group.async(io, race, .{ store, io, &wins, &failed });
        try group.await(io);
        try t.expect(!failed.load(.acquire));
        try t.expectEqual(1, wins.load(.acquire));
    }
    try t.expect(try store.delete(io, two, "k"));
}

/// The text of the first content item of a tool result.
pub fn firstText(result: json.ObjectMap) ?[]const u8 {
    const content = result.get("content") orelse return null;
    if (content != .array or content.array.items.len == 0) return null;
    const first = content.array.items[0];
    if (first != .object) return null;
    const text = first.object.get("text") orelse return null;
    return if (text == .string) text.string else null;
}

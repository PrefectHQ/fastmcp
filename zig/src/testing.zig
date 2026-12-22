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
            return self.client.callTool(arena, name, try argumentsValue(arena, arguments));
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

        /// The names of the tools the client is shown, in order, every page.
        pub fn toolNames(self: *Self, arena: Allocator) ![]const []const u8 {
            var names: std.ArrayList([]const u8) = .empty;
            var cursor: ?[]const u8 = null;
            while (true) {
                const page = switch (try self.client.listTools(arena, cursor)) {
                    .result => |r| r,
                    .failure => return error.ProtocolError,
                };
                for (page.get("tools").?.array.items) |tool| try names.append(arena, tool.object.get("name").?.string);
                cursor = if (page.get("nextCursor")) |next| next.string else return names.items;
            }
        }

        /// The text of the first content a successful `resources/read` gives.
        pub fn readText(self: *Self, arena: Allocator, uri: []const u8) ![]const u8 {
            const result = switch (try self.client.readResource(arena, uri)) {
                .result => |r| r,
                .failure => return error.ProtocolError,
            };
            const contents = result.get("contents") orelse return error.NoText;
            if (contents != .array or contents.array.items.len == 0 or contents.array.items[0] != .object) return error.NoText;
            const text = contents.array.items[0].object.get("text") orelse return error.NoText;
            return if (text == .string) text.string else error.NoText;
        }

        /// The values `completion/complete` suggests for `argument` of a
        /// prompt or resource template, typed so far as `value`.
        pub fn complete(self: *Self, arena: Allocator, of: Completable, argument: []const u8, value: []const u8) ![]const []const u8 {
            var ref: json.ObjectMap = .empty;
            switch (of) {
                .prompt => |name| {
                    try ref.put(arena, "type", .{ .string = "ref/prompt" });
                    try ref.put(arena, "name", .{ .string = name });
                },
                .resource => |uri| {
                    try ref.put(arena, "type", .{ .string = "ref/resource" });
                    try ref.put(arena, "uri", .{ .string = uri });
                },
            }
            const result = switch (try self.client.complete(arena, .{ .object = ref }, argument, value, null)) {
                .result => |r| r,
                .failure => return error.ProtocolError,
            };
            const values = (result.get("completion") orelse return error.NoValues).object.get("values") orelse return error.NoValues;
            const out = try arena.alloc([]const u8, values.array.items.len);
            for (out, values.array.items) |*o, v| o.* = v.string;
            return out;
        }

        /// The text of the first message a successful `prompts/get` gives.
        /// `arguments` is a struct of strings.
        pub fn promptText(self: *Self, arena: Allocator, name: []const u8, arguments: anytype) ![]const u8 {
            var given: json.ObjectMap = .empty;
            inline for (@typeInfo(@TypeOf(arguments)).@"struct".field_names) |field| {
                try given.put(arena, field, .{ .string = @field(arguments, field) });
            }
            const result = switch (try self.client.getPrompt(arena, name, given)) {
                .result => |r| r,
                .failure => return error.ProtocolError,
            };
            const messages = result.get("messages") orelse return error.NoText;
            if (messages != .array or messages.array.items.len == 0 or messages.array.items[0] != .object) return error.NoText;
            const content = messages.array.items[0].object.get("content") orelse return error.NoText;
            if (content != .object) return error.NoText;
            const text = content.object.get("text") orelse return error.NoText;
            return if (text == .string) text.string else error.NoText;
        }
    };
}

/// A server on a loopback port, for what only HTTP carries: bearer tokens,
/// headers and routes beside `/mcp`. Each call is a client of its own, so
/// one test can be several callers.
///
/// ```zig
/// var h: fastmcp.testing.Http(Server) = undefined;
/// try h.start(io, gpa, &app, tokens.verifier());
/// defer h.stop();
/// const text = try h.callText(arena, "alice-token", "add", .{ .a = 1, .b = 2 });
/// ```
pub fn Http(comptime S: type) type {
    return struct {
        const Self = @This();

        server: S,
        listener: Io.net.Server,
        serving: Io.Future(Io.Cancelable!void),
        io: Io,
        gpa: Allocator,
        router: @import("routes.zig").Router,
        router_arena: std.heap.ArenaAllocator,
        url_buffer: [64]u8,
        /// `http://127.0.0.1:<port>/mcp`.
        url: []const u8,

        /// Initializes in place; `self` must not move until `stop`. Asks for
        /// a token that `verifier` accepts, when given one.
        pub fn start(self: *Self, io: Io, gpa: Allocator, app: anytype, verifier: ?mcp.resource_server.Verifier) !void {
            self.io = io;
            self.gpa = gpa;
            try self.server.init(io, gpa, app);
            errdefer self.server.deinit();
            const address = try Io.net.IpAddress.parse("127.0.0.1", 0);
            self.listener = try address.listen(io, .{ .reuse_address = true });
            errdefer self.listener.deinit(io);
            self.url = std.fmt.bufPrint(&self.url_buffer, "http://127.0.0.1:{d}/mcp", .{self.listener.socket.address.getPort()}) catch unreachable;
            self.router_arena = .init(gpa);
            errdefer self.router_arena.deinit();
            self.router = try self.server.router(self.router_arena.allocator(), "/mcp", null);
            const options: mcp.http.Options = .{
                .fallback = self.router.route(),
                .auth = if (verifier) |v| .{ .verifier = v, .resource = self.url } else null,
            };
            self.serving = try io.concurrent(serve, .{ &self.server.mcp, io, gpa, &self.listener, options });
        }

        fn serve(server: *S.Mcp, io: Io, gpa: Allocator, listener: *Io.net.Server, options: mcp.http.Options) Io.Cancelable!void {
            return mcp.http.serveListener(server, io, gpa, listener, options);
        }

        pub fn stop(self: *Self) void {
            self.serving.cancel(self.io) catch {};
            self.listener.deinit(self.io);
            self.router_arena.deinit();
            self.server.deinit();
        }

        /// Calls a tool as the holder of `token` (none when null), from a
        /// client that connects for this call only.
        pub fn call(self: *Self, arena: Allocator, token: ?[]const u8, name: []const u8, arguments: anytype) !mcp.client.Response {
            const NoInput = struct {};
            var no_input: NoInput = .{};
            const headers: []const std.http.Header = if (token) |t| &.{.{ .name = "authorization", .value = try std.mem.concat(arena, u8, &.{ "Bearer ", t }) }} else &.{};
            var client: mcp.Client(NoInput) = try .init(self.gpa, self.io, &no_input, self.url, .{
                .info = .{ .name = "fastmcp-test", .version = "0" },
                .headers = headers,
            });
            defer client.deinit();
            return client.callTool(arena, name, try argumentsValue(arena, arguments));
        }

        /// The first text content of a successful, non-error tool result.
        pub fn callText(self: *Self, arena: Allocator, token: ?[]const u8, name: []const u8, arguments: anytype) ![]const u8 {
            const result = switch (try self.call(arena, token, name, arguments)) {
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
            const got = try s.get(a, i, collection, key);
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
    const read = try arena.dupe(u8, (try store.get(arena, io, one, "k")).?);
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

/// Tool arguments, given as a struct, as JSON.
fn argumentsValue(arena: Allocator, arguments: anytype) !json.Value {
    const A = @TypeOf(arguments);
    // `.{}` is an empty tuple, which would serialize as `[]`.
    if (@typeInfo(A) == .@"struct" and @typeInfo(A).@"struct".field_names.len == 0) return .{ .object = .empty };
    const bytes = try json.Stringify.valueAlloc(arena, arguments, .{});
    return json.parseFromSliceLeaky(json.Value, arena, bytes, .{});
}

/// What `Harness.complete` asks about: a prompt by name, or a resource
/// template by its URI template.
pub const Completable = union(enum) { prompt: []const u8, resource: []const u8 };

/// An elicitation answer for an `Input.elicit` to return: the user accepted
/// the form and filled it in with `content`, a struct.
pub fn accept(arena: Allocator, content: anytype) !json.Value {
    var answer: json.ObjectMap = .empty;
    try answer.put(arena, "action", .{ .string = "accept" });
    const bytes = try json.Stringify.valueAlloc(arena, content, .{});
    try answer.put(arena, "content", try json.parseFromSliceLeaky(json.Value, arena, bytes, .{}));
    return .{ .object = answer };
}

/// An elicitation answer: the user declined to fill in the form.
pub fn decline(arena: Allocator) !json.Value {
    var answer: json.ObjectMap = .empty;
    try answer.put(arena, "action", .{ .string = "decline" });
    return .{ .object = answer };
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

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

/// The text of the first content item of a tool result.
pub fn firstText(result: json.ObjectMap) ?[]const u8 {
    const content = result.get("content") orelse return null;
    if (content != .array or content.array.items.len == 0) return null;
    const first = content.array.items[0];
    if (first != .object) return null;
    const text = first.object.get("text") orelse return null;
    return if (text == .string) text.string else null;
}

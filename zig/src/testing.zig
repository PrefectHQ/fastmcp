//! An in-memory client for a fastmzp server, for tests: no sockets, no
//! subprocess, the real protocol in between (like FastMCP's `Client(server)`).
//!
//! ```zig
//! var h: fastmzp.testing.Harness(Server) = undefined;
//! try h.start(io, gpa, &app);
//! defer h.stop();
//! const text = try h.callText(arena, "add", .{ .a = 1, .b = 2 });
//! ```

const std = @import("std");
const mcp = @import("mcp");

const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;

pub fn Harness(comptime S: type) type {
    return struct {
        const Self = @This();
        const NoInput = struct {};

        server: S,
        link: mcp.memory.Link,
        no_input: NoInput,
        client: mcp.Client(NoInput),

        /// Initializes in place; `self` must not move until `stop`. `app` is
        /// borrowed.
        pub fn start(self: *Self, io: Io, gpa: Allocator, app: anytype) !void {
            try self.server.init(io, gpa, app);
            errdefer self.server.deinit();
            try self.link.start(&self.server.mcp, io, gpa);
            errdefer self.link.close();
            self.no_input = .{};
            try self.client.initStream(gpa, io, &self.no_input, self.link.clientReader(), self.link.clientWriter(), .{
                .info = .{ .name = "fastmzp-test", .version = "0" },
            });
        }

        pub fn stop(self: *Self) void {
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

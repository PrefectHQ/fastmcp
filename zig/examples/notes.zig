//! The smallest useful fastmcp server. `zig build example -- --stdio`, or
//! over HTTP on :8000.

const std = @import("std");
const fastmcp = @import("fastmcp");

const Notes = struct {
    gpa: std.mem.Allocator,
    notes: std.ArrayList([]const u8) = .empty,

    pub fn add(_: *Notes, args: struct { a: i64, b: i64 }) i64 {
        return args.a + args.b;
    }

    pub fn remember(app: *Notes, ctx: *fastmcp.Context, args: struct {
        text: []const u8,

        pub const json_schema = .{ .fields = .{ .text = .{ .description = "what to remember, verbatim" } } };
    }) !struct { count: usize } {
        if (args.text.len == 0) return ctx.fail("nothing to remember", .{});
        try app.notes.append(app.gpa, try app.gpa.dupe(u8, args.text));
        return .{ .count = app.notes.items.len };
    }

    pub fn all(app: *Notes) []const []const u8 {
        return app.notes.items;
    }
};

const Server = fastmcp.Server(Notes, .{
    .name = "notes",
    .version = "0.1.0",
    .instructions = "Adds numbers and keeps notes in memory.",
    .tools = .{
        .add = .{ .description = "Add two integers.", .annotations = .{ .readOnlyHint = true } },
        .remember = .{ .description = "Keep a note." },
    },
    .resources = .{
        .all = .{ .uri = "notes://all", .description = "Every note so far." },
    },
});

pub fn main(init: std.process.Init) !void {
    var notes: Notes = .{ .gpa = init.gpa };
    try Server.run(&notes, init, .{});
}

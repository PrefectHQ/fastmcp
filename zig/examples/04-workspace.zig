//! One server made of others: the notes and the library of the first two
//! examples, mounted side by side, with some of their tools changed and
//! some hidden.
//!
//! A mounted server keeps its own types, middleware and state. Its tools
//! come out under a namespace (`notes_add`) and its resources under one
//! (`notes://notes/titles`). `ToolChanges` renames and redescribes a
//! mounted tool without touching the server it came from, and tags it so
//! that `.visibility` can hide it. Rules can change while serving:
//! `Server.enable` shows what was hidden.
//!
//!     zig build run-workspace -- --stdio

const std = @import("std");
const fastmcp = @import("fastmcp");
const notes = @import("01-notes.zig");
const library = @import("02-library.zig");

pub const Workspace = struct {
    notes: *notes.Notebook,
    library: *library.Library,

    pub fn today() []const u8 {
        return "The library opens at 9. Notes are kept until the end of the day.";
    }
};

/// The library's tools, as this workspace offers them: lending is in the
/// librarian's words, and only while the desk is open.
const lending: fastmcp.transforms.ToolChanges = .{ .changes = &.{
    .{ .tool = "borrow", .name = "lend", .description = "Lend a book. Asks the reader for their library card.", .tags = &.{"desk"} },
    .{ .tool = "give_back", .name = "take_back", .description = "Take a lent book back.", .tags = &.{"desk"} },
} };

pub const Server = fastmcp.Server(Workspace, .{
    .name = "workspace",
    .version = "0.1.0",
    .instructions = "Notes and the library in one place. Lending opens with the desk.",
    .tools = .{ .today = .{ .description = "What is open today." } },
    .mount = .{
        .notes = .{ .server = notes.Server, .namespace = "notes" },
        .library = .{ .server = library.Server, .namespace = "library", .transforms = &.{fastmcp.Transform.of(&lending)} },
    },
    .visibility = &.{.{ .enabled = false, .of = .{ .tags = &.{"desk"} } }},
});

pub fn main(init: std.process.Init) !void {
    var kept: notes.Notebook = .{ .gpa = init.gpa };
    defer kept.deinit();
    var books = shelf;
    var lent: library.Library = .{ .books = &books };
    var workspace: Workspace = .{ .notes = &kept, .library = &lent };
    try Server.run(&workspace, init, .{});
}

const shelf = [_]library.Library.Book{
    .{ .title = "Middlemarch", .author = "George Eliot", .copies = 1 },
};

const testing = std.testing;
const json = std.json;

/// A reader who always has their card.
const Reader = struct {
    pub fn elicit(_: *Reader, arena: std.mem.Allocator, _: ?json.ObjectMap) !json.Value {
        return fastmcp.testing.accept(arena, .{ .number = "31415926" });
    }
};

test "the mounted servers answer under their namespaces, and lending opens with the desk" {
    var kept: notes.Notebook = .{ .gpa = testing.allocator };
    defer kept.deinit();
    var books = shelf;
    var lent: library.Library = .{ .books = &books };
    var workspace: Workspace = .{ .notes = &kept, .library = &lent };
    var h: fastmcp.testing.HarnessWith(Server, Reader) = undefined;
    try h.startWith(testing.io, testing.allocator, &workspace, .{});
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    try testing.expectEqualDeep(&[_][]const u8{ "today", "notes_add", "notes_search" }, try h.toolNames(a));
    _ = try h.callText(a, "notes_add", .{ .title = "to read", .body = "Middlemarch" });
    try testing.expectEqualStrings("Middlemarch", try h.readText(a, "notes://notes/note/to read"));
    try testing.expectError(error.ProtocolError, h.callText(a, "library_lend", .{ .title = "Middlemarch" }));

    try h.server.enable(testing.io, .{ .tags = &.{"desk"} });
    try testing.expectEqualDeep(&[_][]const u8{ "today", "notes_add", "notes_search", "library_lend", "library_take_back" }, try h.toolNames(a));
    try testing.expectEqualStrings(
        "Middlemarch is lent on card 31415926, due back in three weeks",
        try h.callText(a, "library_lend", .{ .title = "Middlemarch" }),
    );
}

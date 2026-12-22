//! Notes kept in memory: the three things an MCP server offers.
//!
//! A tool is something a model may do, a resource is something it may read,
//! and a prompt is a message a person may start from. Each is a method of
//! `Notes`; its parameters and return type are the schema.
//!
//!     zig build run-notes -- --stdio
//!     zig build run-notes                  # streamable HTTP on :8000/mcp

const std = @import("std");
const fastmcp = @import("fastmcp");
const Context = fastmcp.Context;

pub const Notes = struct {
    gpa: std.mem.Allocator,
    list: std.ArrayList(Note) = .empty,

    pub const Note = struct { title: []const u8, body: []const u8 };

    /// What `add` is given. Its fields are the tool's arguments.
    pub const Draft = struct {
        title: []const u8,
        body: []const u8,

        pub const json_schema = .{ .fields = .{
            .title = .{ .description = "a few words, unique among the notes" },
            .body = .{ .description = "the note itself, in markdown" },
        } };
    };
    pub const Query = struct { text: []const u8 };
    pub const ByTitle = struct { title: []const u8 };

    pub fn deinit(notes: *Notes) void {
        for (notes.list.items) |kept| {
            notes.gpa.free(kept.title);
            notes.gpa.free(kept.body);
        }
        notes.list.deinit(notes.gpa);
    }

    /// Returns how many notes there are now.
    pub fn add(notes: *Notes, ctx: *Context, draft: Draft) !usize {
        if (notes.find(draft.title) != null) return ctx.fail("there is already a note called {s}", .{draft.title});
        const title = try notes.gpa.dupe(u8, draft.title);
        errdefer notes.gpa.free(title);
        const body = try notes.gpa.dupe(u8, draft.body);
        errdefer notes.gpa.free(body);
        try notes.list.append(notes.gpa, .{ .title = title, .body = body });
        return notes.list.items.len;
    }

    pub fn search(notes: *Notes, ctx: *Context, query: Query) ![]const []const u8 {
        var found: std.ArrayList([]const u8) = .empty;
        for (notes.list.items) |kept| {
            if (contains(kept.title, query.text) or contains(kept.body, query.text)) try found.append(ctx.arena, kept.title);
        }
        return found.items;
    }

    pub fn titles(notes: *Notes, ctx: *Context) ![]const []const u8 {
        const out = try ctx.arena.alloc([]const u8, notes.list.items.len);
        for (out, notes.list.items) |*title, kept| title.* = kept.title;
        return out;
    }

    pub fn note(notes: *Notes, ctx: *Context, wanted: ByTitle) ![]const u8 {
        const found = notes.find(wanted.title) orelse return ctx.fail("no note called {s}", .{wanted.title});
        return found.body;
    }

    pub fn review(notes: *Notes, ctx: *Context, wanted: ByTitle) ![]const u8 {
        const found = notes.find(wanted.title) orelse return ctx.fail("no note called {s}", .{wanted.title});
        return ctx.print("Read my note \"{s}\" and tell me what is unclear or missing.\n\n{s}", .{ found.title, found.body });
    }

    fn find(notes: *Notes, title: []const u8) ?Note {
        for (notes.list.items) |kept| if (std.ascii.eqlIgnoreCase(kept.title, title)) return kept;
        return null;
    }

    fn contains(haystack: []const u8, needle: []const u8) bool {
        return std.ascii.findIgnoreCase(haystack, needle) != null;
    }
};

pub const Server = fastmcp.Server(Notes, .{
    .name = "notes",
    .version = "0.1.0",
    .instructions = "Keeps notes in memory. Search before adding, titles are unique.",
    .tools = .{
        .add = .{ .description = "Keep a new note." },
        .search = .{ .description = "Titles of the notes that mention some text.", .annotations = .{ .readOnlyHint = true } },
    },
    .resources = .{
        .titles = .{ .uri = "notes://titles", .description = "The title of every note." },
        .note = .{ .uri = "notes://note/{title}", .description = "One note, by title." },
    },
    .prompts = .{
        .review = .{ .description = "Ask for a review of one note." },
    },
});

pub fn main(init: std.process.Init) !void {
    var notes: Notes = .{ .gpa = init.gpa };
    defer notes.deinit();
    try Server.run(&notes, init, .{});
}

const testing = std.testing;

test "a note added by a tool can be searched for and read" {
    var notes: Notes = .{ .gpa = testing.allocator };
    defer notes.deinit();
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &notes);
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    try testing.expectEqualStrings("1", try h.callText(a, "add", .{ .title = "release", .body = "tag mcp first, then fastmcp" }));
    try testing.expectError(error.ToolError, h.callText(a, "add", .{ .title = "Release", .body = "again" }));
    try testing.expectEqualStrings("[\"release\"]", try h.callText(a, "search", .{ .text = "MCP" }));
    try testing.expectEqualStrings("tag mcp first, then fastmcp", try h.readText(a, "notes://note/release"));
    try testing.expectEqualStrings("[\"release\"]", try h.readText(a, "notes://titles"));
    const prompt = try h.promptText(a, "review", .{ .title = "release" });
    try testing.expect(std.mem.endsWith(u8, prompt, "tag mcp first, then fastmcp"));
}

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

pub const Notes = struct {
    gpa: std.mem.Allocator,
    notes: std.ArrayList(Note) = .empty,

    pub const Note = struct { title: []const u8, body: []const u8 };

    pub fn deinit(app: *Notes) void {
        for (app.notes.items) |kept| {
            app.gpa.free(kept.title);
            app.gpa.free(kept.body);
        }
        app.notes.deinit(app.gpa);
    }

    pub fn add(app: *Notes, ctx: *fastmcp.Context, args: struct {
        title: []const u8,
        body: []const u8,

        pub const json_schema = .{ .fields = .{
            .title = .{ .description = "a few words, unique among the notes" },
            .body = .{ .description = "the note itself, in markdown" },
        } };
    }) !struct { id: usize } {
        if (app.find(args.title) != null) return ctx.fail("there is already a note called {s}", .{args.title});
        const title = try app.gpa.dupe(u8, args.title);
        errdefer app.gpa.free(title);
        const body = try app.gpa.dupe(u8, args.body);
        errdefer app.gpa.free(body);
        try app.notes.append(app.gpa, .{ .title = title, .body = body });
        return .{ .id = app.notes.items.len - 1 };
    }

    pub fn search(app: *Notes, ctx: *fastmcp.Context, args: struct { text: []const u8 }) ![]const []const u8 {
        var found: std.ArrayList([]const u8) = .empty;
        for (app.notes.items) |kept| {
            if (contains(kept.title, args.text) or contains(kept.body, args.text)) try found.append(ctx.arena, kept.title);
        }
        return found.items;
    }

    pub fn titles(app: *Notes, ctx: *fastmcp.Context) ![]const []const u8 {
        const out = try ctx.arena.alloc([]const u8, app.notes.items.len);
        for (out, app.notes.items) |*title, kept| title.* = kept.title;
        return out;
    }

    pub fn note(app: *Notes, ctx: *fastmcp.Context, args: struct { title: []const u8 }) ![]const u8 {
        const found = app.find(args.title) orelse return ctx.fail("no note called {s}", .{args.title});
        return found.body;
    }

    pub fn review(app: *Notes, ctx: *fastmcp.Context, args: struct { title: []const u8 }) ![]const u8 {
        const found = app.find(args.title) orelse return ctx.fail("no note called {s}", .{args.title});
        return ctx.print("Read my note \"{s}\" and tell me what is unclear or missing.\n\n{s}", .{ found.title, found.body });
    }

    fn find(app: *Notes, title: []const u8) ?Note {
        for (app.notes.items) |n| if (std.ascii.eqlIgnoreCase(n.title, title)) return n;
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

    _ = try h.callText(a, "add", .{ .title = "release", .body = "tag mcp first, then fastmcp" });
    try testing.expectError(error.ToolError, h.callText(a, "add", .{ .title = "Release", .body = "again" }));
    try testing.expectEqualStrings("[\"release\"]", try h.callText(a, "search", .{ .text = "MCP" }));
    try testing.expectEqualStrings("tag mcp first, then fastmcp", try h.readText(a, "notes://note/release"));
    try testing.expectEqualStrings("[\"release\"]", try h.readText(a, "notes://titles"));
    const prompt = try h.promptText(a, "review", .{ .title = "release" });
    try testing.expect(std.mem.endsWith(u8, prompt, "tag mcp first, then fastmcp"));
}

//! Notebook kept in memory: the three things an MCP server offers.
//!
//! A tool is something a model may do, a resource is something it may read,
//! and a prompt is a message a person may start from. Each is a method of
//! `Notebook`. `self` is the server's own, `ctx` is about the request, and
//! the fields of `args` are what the client passes.
//!
//! Calls run at the same time, so each method holds the notebook's lock
//! while it uses the notes.
//!
//!     zig build run-notes -- --stdio
//!     zig build run-notes                  # streamable HTTP on :8000/mcp

const std = @import("std");
const fastmcp = @import("fastmcp");
const Context = fastmcp.Context;

pub const Notebook = struct {
    gpa: std.mem.Allocator,
    mutex: std.Io.Mutex = .init,
    notes: std.ArrayList(Note) = .empty,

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

    pub fn deinit(self: *Notebook) void {
        for (self.notes.items) |kept| {
            self.gpa.free(kept.title);
            self.gpa.free(kept.body);
        }
        self.notes.deinit(self.gpa);
    }

    /// Returns how many notes there are now.
    pub fn add(self: *Notebook, ctx: *Context, args: Draft) !usize {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);

        if (self.find(args.title) != null) return ctx.fail("there is already a note called {s}", .{args.title});
        const title = try self.gpa.dupe(u8, args.title);
        errdefer self.gpa.free(title);
        const body = try self.gpa.dupe(u8, args.body);
        errdefer self.gpa.free(body);
        try self.notes.append(self.gpa, .{ .title = title, .body = body });
        return self.notes.items.len;
    }

    pub fn search(self: *Notebook, ctx: *Context, args: Query) ![]const []const u8 {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);

        var found: std.ArrayList([]const u8) = .empty;
        for (self.notes.items) |kept| {
            if (contains(kept.title, args.text) or contains(kept.body, args.text)) try found.append(ctx.arena, kept.title);
        }
        return found.items;
    }

    pub fn titles(self: *Notebook, ctx: *Context) ![]const []const u8 {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);

        const out = try ctx.arena.alloc([]const u8, self.notes.items.len);
        for (out, self.notes.items) |*title, kept| title.* = kept.title;
        return out;
    }

    pub fn note(self: *Notebook, ctx: *Context, args: ByTitle) ![]const u8 {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);

        const found = self.find(args.title) orelse return ctx.fail("no note called {s}", .{args.title});
        return found.body;
    }

    pub fn review(self: *Notebook, ctx: *Context, args: ByTitle) ![]const u8 {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);

        const found = self.find(args.title) orelse return ctx.fail("no note called {s}", .{args.title});
        return ctx.print("Read my note \"{s}\" and tell me what is unclear or missing.\n\n{s}", .{ found.title, found.body });
    }

    /// Call it with the lock held.
    fn find(self: *Notebook, title: []const u8) ?Note {
        for (self.notes.items) |kept| if (std.ascii.eqlIgnoreCase(kept.title, title)) return kept;
        return null;
    }

    fn contains(haystack: []const u8, needle: []const u8) bool {
        return std.ascii.findIgnoreCase(haystack, needle) != null;
    }
};

pub const Server = fastmcp.Server(Notebook, .{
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
    var notebook: Notebook = .{ .gpa = init.gpa };
    defer notebook.deinit();
    try Server.run(&notebook, init, .{});
}

const testing = std.testing;
const overlapping = @import("overlap.zig");

test "a note added by a tool can be searched for and read" {
    var notebook: Notebook = .{ .gpa = testing.allocator };
    defer notebook.deinit();
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &notebook);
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

test "of clients adding the same title at once, one succeeds" {
    var pausing: overlapping.Pausing = .{ .io = testing.io, .child = testing.allocator };
    var notebook: Notebook = .{ .gpa = pausing.allocator() };
    defer notebook.deinit();
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &notebook);
    defer h.stop();

    const titles = 25;
    try overlapping.overlap(testing.io, &h, struct {
        fn call(harness: *fastmcp.testing.Harness(Server), arena: std.mem.Allocator, _: usize) !void {
            for (0..titles) |n| {
                const title = try std.fmt.allocPrint(arena, "note {d}", .{n});
                _ = harness.callText(arena, "add", .{ .title = title, .body = "whoever is first" }) catch |err| switch (err) {
                    error.ToolError => {},
                    else => |e| return e,
                };
            }
        }
    }.call);
    try testing.expectEqual(titles, notebook.notes.items.len);
}

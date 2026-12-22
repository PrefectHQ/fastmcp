//! A lending library: tools that ask the user something, suggestions for
//! arguments, and telling clients what changed.
//!
//! `borrow` needs a library card, which is the user's to give, not the
//! model's to make up. `ctx.elicit` asks for it: the call ends with a form for
//! the client to show, and the tool runs again from the top once the user
//! has answered, with the answer this time. So the tool reads as straight-line
//! code, and the server keeps nothing between the two runs. Someone else may
//! take the last copy between them, which is why `borrow` looks twice.
//!
//!     zig build run-library -- --stdio

const std = @import("std");
const fastmcp = @import("fastmcp");
const Context = fastmcp.Context;

pub const Library = struct {
    books: []Book,
    /// Held to read or change how many copies are out.
    mutex: std.Io.Mutex = .init,

    pub const Book = struct {
        title: []const u8,
        author: []const u8,
        copies: u8,
        /// How many copies are lent out.
        out: u8 = 0,
    };

    pub const ByTitle = struct { title: []const u8 };
    pub const Shelf = struct { title: []const u8, author: []const u8, available: u8 };

    pub fn borrow(self: *Library, ctx: *Context, args: ByTitle) ![]const u8 {
        const lent = self.find(args.title) orelse return ctx.fail("the library has no {s}", .{args.title});
        if (try self.available(ctx, lent) == 0) return ctx.fail("every copy of {s} is lent out", .{lent.title});

        const asked = try ctx.print("Which library card should {s} go on?", .{lent.title});
        const card = switch (try ctx.elicit("card", Card, asked)) {
            .accept => |answer| answer.number,
            .decline, .cancel => return "nothing was borrowed",
        };
        if (card.len != 8 or std.mem.indexOfNone(u8, card, "0123456789") != null) return ctx.fail("a library card number is 8 digits, not {s}", .{card});

        if (!try self.take(ctx, lent)) return ctx.fail("the last copy of {s} was just lent out", .{lent.title});
        try ctx.notifyResourceUpdated(try bookUri(ctx, lent.title));
        return ctx.print("{s} is lent on card {s}, due back in three weeks", .{ lent.title, card });
    }

    pub fn giveBack(self: *Library, ctx: *Context, args: ByTitle) ![]const u8 {
        const lent = self.find(args.title) orelse return ctx.fail("the library has no {s}", .{args.title});
        if (!try self.putBack(ctx, lent)) return ctx.fail("no copy of {s} is lent out", .{lent.title});
        try ctx.notifyResourceUpdated(try bookUri(ctx, lent.title));
        return ctx.print("thanks for bringing back {s}", .{lent.title});
    }

    pub fn book(self: *Library, ctx: *Context, args: ByTitle) !Shelf {
        const found = self.find(args.title) orelse return ctx.fail("the library has no {s}", .{args.title});
        return .{ .title = found.title, .author = found.author, .available = try self.available(ctx, found) };
    }

    /// Titles that start with what the user typed so far.
    pub fn suggest(self: *Library, ctx: *Context, request: fastmcp.CompletionRequest) ![]const []const u8 {
        var titles: std.ArrayList([]const u8) = .empty;
        for (self.books) |b| {
            if (std.ascii.startsWithIgnoreCase(b.title, request.value)) try titles.append(ctx.arena, b.title);
        }
        return titles.items;
    }

    const Card = struct {
        number: []const u8,

        pub const json_schema = .{ .fields = .{ .number = .{ .description = "the 8 digits on the back of the card" } } };
    };

    fn available(self: *Library, ctx: *Context, of: *const Book) !u8 {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);
        return of.copies - of.out;
    }

    /// Whether there was a copy left to take.
    fn take(self: *Library, ctx: *Context, of: *Book) !bool {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);
        if (of.out == of.copies) return false;
        of.out += 1;
        return true;
    }

    /// Whether there was a copy out to put back.
    fn putBack(self: *Library, ctx: *Context, of: *Book) !bool {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);
        if (of.out == 0) return false;
        of.out -= 1;
        return true;
    }

    fn find(self: *Library, title: []const u8) ?*Book {
        for (self.books) |*b| if (std.ascii.eqlIgnoreCase(b.title, title)) return b;
        return null;
    }

    fn bookUri(ctx: *Context, title: []const u8) ![]const u8 {
        return ctx.print("library://book/{s}", .{title});
    }
};

pub const Server = fastmcp.Server(Library, .{
    .name = "library",
    .version = "0.1.0",
    .tools = .{
        .borrow = .{ .description = "Lend a book to the user. Asks them for their library card." },
        .giveBack = .{ .name = "give_back", .description = "Take a lent book back." },
    },
    .resources = .{
        .book = .{ .uri = "library://book/{title}", .description = "A book, and how many copies are on the shelf." },
    },
    .completion = "suggest",
});

pub fn main(init: std.process.Init) !void {
    var books = shelf;
    var library: Library = .{ .books = &books };
    try Server.run(&library, init, .{});
}

const shelf = [_]Library.Book{
    .{ .title = "Dune", .author = "Frank Herbert", .copies = 2 },
    .{ .title = "Dubliners", .author = "James Joyce", .copies = 1 },
    .{ .title = "The Left Hand of Darkness", .author = "Ursula K. Le Guin", .copies = 1 },
};

const testing = std.testing;
const overlapping = @import("overlap.zig");
const json = std.json;

/// A user who gives their card number when asked, or declines.
const Reader = struct {
    card: ?[]const u8,

    pub fn elicit(reader: *Reader, arena: std.mem.Allocator, _: ?json.ObjectMap) !json.Value {
        const number = reader.card orelse return fastmcp.testing.decline(arena);
        return fastmcp.testing.accept(arena, .{ .number = number });
    }
};

test "borrowing asks the user for their card, and the shelf follows" {
    var books = shelf;
    var library: Library = .{ .books = &books };
    var h: fastmcp.testing.HarnessWith(Server, Reader) = undefined;
    try h.startWith(testing.io, testing.allocator, &library, .{ .card = "20261222" });
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    try testing.expectEqualStrings(
        "Dubliners is lent on card 20261222, due back in three weeks",
        try h.callText(a, "borrow", .{ .title = "dubliners" }),
    );
    try testing.expectError(error.ToolError, h.callText(a, "borrow", .{ .title = "Dubliners" }));
    try testing.expectEqualStrings(
        "{\"title\":\"Dubliners\",\"author\":\"James Joyce\",\"available\":0}",
        try h.readText(a, "library://book/Dubliners"),
    );

    h.input = .{ .card = null };
    try testing.expectEqualStrings("nothing was borrowed", try h.callText(a, "borrow", .{ .title = "Dune" }));
    try testing.expectEqual(0, books[0].out);

    _ = try h.callText(a, "give_back", .{ .title = "Dubliners" });
    try testing.expectEqual(0, books[1].out);
}

test "titles are suggested as the user types one" {
    var books = shelf;
    var library: Library = .{ .books = &books };
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &library);
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    const values = try h.complete(a, .{ .resource = "library://book/{title}" }, "title", "du");
    try testing.expectEqual(2, values.len);
    try testing.expectEqualStrings("Dune", values[0]);
    try testing.expectEqualStrings("Dubliners", values[1]);
}

test "readers who want the last copy at once cannot all have it" {
    var h: fastmcp.testing.HarnessWith(Server, Reader) = undefined;
    var books = shelf;
    var library: Library = .{ .books = &books };
    try h.startWith(testing.io, testing.allocator, &library, .{ .card = "20261222" });
    defer h.stop();

    for (0..50) |_| {
        try overlapping.overlap(testing.io, &h, struct {
            fn call(harness: *fastmcp.testing.HarnessWith(Server, Reader), arena: std.mem.Allocator, _: usize) !void {
                _ = harness.callText(arena, "borrow", .{ .title = "Dubliners" }) catch |err| switch (err) {
                    error.ToolError => {},
                    else => |e| return e,
                };
            }
        }.call);
        try testing.expectEqual(1, books[1].out);
        books[1].out = 0;
    }
}

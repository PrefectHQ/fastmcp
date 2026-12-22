//! A lending library: tools that ask the user something, suggestions for
//! arguments, and telling clients what changed.
//!
//! `borrow` needs a library card, which is the user's to give, not the
//! model's to make up. `ctx.elicit` asks for it: the call ends with a form for
//! the client to show, and the tool runs again from the top once the user
//! has answered, with the answer this time. So the tool reads as straight-line
//! code, and the server keeps nothing between the two runs.
//!
//!     zig build run-library -- --stdio

const std = @import("std");
const fastmcp = @import("fastmcp");
const Context = fastmcp.Context;

pub const Library = struct {
    books: []Book,

    pub const Book = struct {
        title: []const u8,
        author: []const u8,
        copies: u8,
        /// How many copies are lent out.
        out: u8 = 0,
    };

    pub const ByTitle = struct { title: []const u8 };
    pub const Shelf = struct { title: []const u8, author: []const u8, available: u8 };

    pub fn borrow(library: *Library, ctx: *Context, wanted: ByTitle) ![]const u8 {
        const lent = library.find(wanted.title) orelse return ctx.fail("the library has no {s}", .{wanted.title});
        if (lent.out == lent.copies) return ctx.fail("every copy of {s} is lent out", .{lent.title});

        const asked = try ctx.print("Which library card should {s} go on?", .{lent.title});
        const card = switch (try ctx.elicit("card", Card, asked)) {
            .accept => |answer| answer.number,
            .decline, .cancel => return "nothing was borrowed",
        };
        if (card.len != 8) return ctx.fail("a library card number has 8 digits, not {d}", .{card.len});

        lent.out += 1;
        try ctx.notifyResourceUpdated(try bookUri(ctx, lent.title));
        return ctx.print("{s} is lent on card {s}, due back in three weeks", .{ lent.title, card });
    }

    pub fn give_back(library: *Library, ctx: *Context, wanted: ByTitle) ![]const u8 {
        const lent = library.find(wanted.title) orelse return ctx.fail("the library has no {s}", .{wanted.title});
        if (lent.out == 0) return ctx.fail("no copy of {s} is lent out", .{lent.title});
        lent.out -= 1;
        try ctx.notifyResourceUpdated(try bookUri(ctx, lent.title));
        return ctx.print("thanks for bringing back {s}", .{lent.title});
    }

    pub fn book(library: *Library, ctx: *Context, wanted: ByTitle) !Shelf {
        const found = library.find(wanted.title) orelse return ctx.fail("the library has no {s}", .{wanted.title});
        return .{ .title = found.title, .author = found.author, .available = found.copies - found.out };
    }

    /// Titles that start with what the user typed so far.
    pub fn suggest(library: *Library, ctx: *Context, asked: fastmcp.CompletionRequest) ![]const []const u8 {
        var titles: std.ArrayList([]const u8) = .empty;
        for (library.books) |b| {
            if (std.ascii.startsWithIgnoreCase(b.title, asked.value)) try titles.append(ctx.arena, b.title);
        }
        return titles.items;
    }

    const Card = struct {
        number: []const u8,

        pub const json_schema = .{ .fields = .{ .number = .{ .description = "the 8 digits on the back of the card" } } };
    };

    fn find(library: *Library, title: []const u8) ?*Book {
        for (library.books) |*b| if (std.ascii.eqlIgnoreCase(b.title, title)) return b;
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
        .give_back = .{ .description = "Take a lent book back." },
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

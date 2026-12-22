//! A team's daily standup, served over HTTP to people who sign in.
//!
//! Every request carries a bearer token. The token's scopes decide what
//! its holder sees and may call: anyone on the team reads the standup,
//! `write` posts to it, and `admin` clears it. Middleware wraps every
//! request: each one is timed in the log, and each token gets its own rate
//! limit. `/health` answers beside `/mcp`, without a token, for the load
//! balancer.
//!
//! Static tokens keep this example self-contained. A real deployment
//! verifies tokens from its identity provider with `fastmcp.auth.Jwt`, or
//! asks it with `fastmcp.auth.Introspection`; nothing else changes.
//!
//!     zig build run-standup
//!     curl localhost:8000/health

const std = @import("std");
const fastmcp = @import("fastmcp");
const Context = fastmcp.Context;
const Check = fastmcp.Check;

pub const Standup = struct {
    gpa: std.mem.Allocator,
    /// Held to read or change `updates`.
    mutex: std.Io.Mutex = .init,
    updates: std.ArrayList(Update) = .empty,
    timing: fastmcp.middleware.Timing = .{},
    limits: fastmcp.middleware.RateLimit,

    pub const Update = struct { author: []const u8, text: []const u8 };
    pub const Post = struct { text: []const u8 };

    pub fn init(gpa: std.mem.Allocator) Standup {
        return .{ .gpa = gpa, .limits = .{ .gpa = gpa, .max_requests_per_second = 2, .client_of = fastmcp.middleware.perToken } };
    }

    pub fn deinit(self: *Standup) void {
        self.freeUpdates();
        self.updates.deinit(self.gpa);
        self.limits.deinit();
    }

    /// The author is whoever the token says, never what the caller claims.
    pub fn post(self: *Standup, ctx: *Context, args: Post) ![]const u8 {
        const caller = ctx.auth() orelse return ctx.fail("sign in to post", .{});
        const author = caller.client_id orelse return ctx.fail("this token names no one", .{});
        const text = try self.gpa.dupe(u8, args.text);
        errdefer self.gpa.free(text);
        const owned = try self.gpa.dupe(u8, author);
        errdefer self.gpa.free(owned);
        const reply = try ctx.print("posted for {s}", .{author});

        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);
        try self.updates.append(self.gpa, .{ .author = owned, .text = text });
        return reply;
    }

    pub fn today(self: *Standup, ctx: *Context) ![]const u8 {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);

        if (self.updates.items.len == 0) return "nobody has posted yet";
        var out: std.Io.Writer.Allocating = .init(ctx.arena);
        for (self.updates.items) |update| try out.writer.print("{s}: {s}\n", .{ update.author, update.text });
        return out.written();
    }

    pub fn clear(self: *Standup, ctx: *Context) !void {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);

        self.freeUpdates();
        self.updates.clearRetainingCapacity();
    }

    fn freeUpdates(self: *Standup) void {
        for (self.updates.items) |update| {
            self.gpa.free(update.author);
            self.gpa.free(update.text);
        }
    }

    pub fn health(self: *Standup, request: *fastmcp.HttpRequest) !fastmcp.HttpResponse {
        try self.mutex.lock(request.io);
        defer self.mutex.unlock(request.io);

        return .fromJson(request.arena, .{ .status = "ok", .updates = self.updates.items.len });
    }
};

const write: []const Check = &.{.{ .scopes = &.{"write"} }};
const admin: []const Check = &.{.{ .scopes = &.{"admin"} }};

pub const Server = fastmcp.Server(Standup, .{
    .name = "standup",
    .version = "0.1.0",
    .instructions = "Read today's standup, and post to it for the person who signed in.",
    .tools = .{
        .today = .{ .description = "Everything posted today, one line each.", .annotations = .{ .readOnlyHint = true } },
        .post = .{ .description = "Post your update.", .auth = write },
        .clear = .{ .description = "Start a new day.", .auth = admin, .annotations = .{ .destructiveHint = true } },
    },
    .middleware = .{ "timing", "limits" },
    .routes = .{ .health = .{ .path = "/health" } },
});

const team: fastmcp.auth.StaticTokens = .{ .tokens = &.{
    .{ .token = "ada-token", .client_id = "ada", .scopes = &.{ "write", "admin" } },
    .{ .token = "grace-token", .client_id = "grace", .scopes = &.{"write"} },
    .{ .token = "guest-token", .client_id = "guest" },
} };

pub fn main(init: std.process.Init) !void {
    var standup: Standup = .init(init.gpa);
    defer standup.deinit();
    try Server.run(&standup, init, .{ .auth = .{ .verifier = team.verifier() } });
}

const testing = std.testing;
const overlapping = @import("overlap.zig");

test "what a token may do is what its scopes say, and each token is limited apart" {
    var standup: Standup = .init(testing.allocator);
    defer standup.deinit();
    var h: fastmcp.testing.Http(Server) = undefined;
    try h.start(testing.io, testing.allocator, &standup, team.verifier());
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    try testing.expectError(error.Unauthorized, h.callText(a, null, "today", .{}));
    try testing.expectEqualStrings("posted for grace", try h.callText(a, "grace-token", "post", .{ .text = "fixed the flaky test" }));
    try testing.expectEqualStrings("posted for ada", try h.callText(a, "ada-token", "post", .{ .text = "reviewing the release" }));
    try testing.expectEqualStrings(
        "grace: fixed the flaky test\nada: reviewing the release\n",
        try h.callText(a, "guest-token", "today", .{}),
    );
    // A tool beyond a token's scopes is not there for its holder at all.
    try testing.expectEqualStrings("Unknown tool: 'post'", (try h.call(a, "guest-token", "post", .{ .text = "hi" })).failure.message);
    try testing.expectEqualStrings("Unknown tool: 'clear'", (try h.call(a, "grace-token", "clear", .{})).failure.message);

    // A guest who asks too fast is told to slow down; ada is not.
    const slowed = for (0..10) |_| switch (try h.call(a, "guest-token", "today", .{})) {
        .result => {},
        .failure => |refused| break refused.message,
    } else "";
    try testing.expectEqualStrings("Rate limit exceeded for client: guest", slowed);
    _ = try h.call(a, "ada-token", "clear", .{});
    try testing.expectEqual(0, standup.updates.items.len);
}

test "a team posting at once loses no update" {
    var pausing: overlapping.Pausing = .{ .io = testing.io, .child = testing.allocator };
    var standup: Standup = .init(pausing.allocator());
    defer standup.deinit();
    standup.limits.max_requests_per_second = 10_000;
    var h: fastmcp.testing.Http(Server) = undefined;
    try h.start(testing.io, testing.allocator, &standup, team.verifier());
    defer h.stop();

    // Every call is a connection of its own, and a machine has only so many.
    const each = 10;
    try overlapping.overlap(testing.io, &h, struct {
        fn call(http: *fastmcp.testing.Http(Server), arena: std.mem.Allocator, _: usize) !void {
            for (0..each) |_| {
                _ = try http.callText(arena, "ada-token", "post", .{ .text = "still reviewing" });
                _ = try http.callText(arena, "grace-token", "today", .{});
            }
        }
    }.call);
    try testing.expectEqual(each * overlapping.callers, standup.updates.items.len);
}

test "someone who did not sign in, as on stdio, is told to" {
    var standup: Standup = .init(testing.allocator);
    defer standup.deinit();
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &standup);
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();

    try testing.expectError(error.ToolError, h.callText(arena.allocator(), "post", .{ .text = "hello" }));
}

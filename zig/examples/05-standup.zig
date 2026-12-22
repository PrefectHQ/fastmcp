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
    updates: std.ArrayList(Update) = .empty,
    timing: fastmcp.middleware.Timing = .{},
    limits: fastmcp.middleware.RateLimit,

    pub const Update = struct { author: []const u8, text: []const u8 };
    pub const Post = struct { text: []const u8 };

    pub fn init(gpa: std.mem.Allocator) Standup {
        return .{ .gpa = gpa, .limits = .{ .gpa = gpa, .max_requests_per_second = 2, .client_of = fastmcp.middleware.perToken } };
    }

    pub fn deinit(standup: *Standup) void {
        standup.clear();
        standup.updates.deinit(standup.gpa);
        standup.limits.deinit();
    }

    /// The author is whoever the token says, never what the caller claims.
    pub fn post(standup: *Standup, ctx: *Context, update: Post) ![]const u8 {
        const author = ctx.auth().?.client_id orelse return ctx.fail("this token names no one", .{});
        const text = try standup.gpa.dupe(u8, update.text);
        errdefer standup.gpa.free(text);
        const owned = try standup.gpa.dupe(u8, author);
        errdefer standup.gpa.free(owned);
        try standup.updates.append(standup.gpa, .{ .author = owned, .text = text });
        return ctx.print("posted for {s}", .{author});
    }

    pub fn today(standup: *Standup, ctx: *Context) ![]const u8 {
        if (standup.updates.items.len == 0) return "nobody has posted yet";
        var out: std.Io.Writer.Allocating = .init(ctx.arena);
        for (standup.updates.items) |update| try out.writer.print("{s}: {s}\n", .{ update.author, update.text });
        return out.written();
    }

    pub fn clear(standup: *Standup) void {
        for (standup.updates.items) |update| {
            standup.gpa.free(update.author);
            standup.gpa.free(update.text);
        }
        standup.updates.clearRetainingCapacity();
    }

    pub fn health(standup: *Standup, request: *fastmcp.HttpRequest) !fastmcp.HttpResponse {
        return .fromJson(request.arena, .{ .status = "ok", .updates = standup.updates.items.len });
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

//! A CI server that tells its clients when builds finish, instead of being
//! asked over and over.
//!
//! Runners report each build with the `report` tool. Clients subscribe to
//! the `ci.build_finished` event, for one branch or all of them, and poll
//! for what is new since their cursor (the events extension, SEP-3415).
//! The server keeps no state per subscriber: the reader turns a cursor into
//! the builds after it, and `forSubscription` drops the ones a subscriber
//! did not ask for. A client that goes away and comes back with its last
//! cursor misses nothing.
//!
//!     zig build run-builds -- --stdio

const std = @import("std");
const fastmcp = @import("fastmcp");
const Context = fastmcp.Context;

pub const Finished = struct {
    build: u32,
    branch: []const u8,
    passed: bool,

    /// What a subscriber asks for: every build, or one branch's.
    pub const Filter = struct { branch: ?[]const u8 = null };

    pub fn forSubscription(event: Finished, filter: Filter) ?Finished {
        const branch = filter.branch orelse return event;
        return if (std.mem.eql(u8, branch, event.branch)) event else null;
    }
};

pub const Ci = struct {
    gpa: std.mem.Allocator,
    mutex: std.Io.Mutex = .init,
    /// Every finished build, oldest first. A cursor is a position in it.
    finished: std.ArrayList(Finished) = .empty,
    /// How long clients wait between polls when nothing is new.
    poll_ms: u64 = 2_000,

    pub const Report = struct { branch: []const u8, passed: bool };

    pub fn deinit(self: *Ci) void {
        for (self.finished.items) |build| self.gpa.free(build.branch);
        self.finished.deinit(self.gpa);
    }

    pub fn report(self: *Ci, ctx: *Context, args: Report) !u32 {
        const branch = try self.gpa.dupe(u8, args.branch);
        errdefer self.gpa.free(branch);
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);
        const build: u32 = @intCast(self.finished.items.len + 1);
        try self.finished.append(self.gpa, .{ .build = build, .branch = branch, .passed = args.passed });
        return build;
    }

    pub fn readFinished(self: *Ci, ctx: *Context, poll: fastmcp.EventPoll(Finished)) !fastmcp.EventBatch(Finished) {
        try self.mutex.lock(ctx.io);
        defer self.mutex.unlock(ctx.io);
        const end = self.finished.items.len;
        const from = if (poll.cursor) |cursor|
            std.fmt.parseInt(usize, cursor, 10) catch return ctx.reject(.invalid_params, "not a cursor from this server")
        else
            end;
        if (from > end) return ctx.reject(.invalid_params, "not a cursor from this server");
        const to = @min(end, from + (poll.max_events orelse 50));

        const events = try ctx.arena.alloc(fastmcp.Event(Finished), to - from);
        for (events, self.finished.items[from..to]) |*event, build| event.* = .{
            .data = .{ .build = build.build, .branch = try ctx.arena.dupe(u8, build.branch), .passed = build.passed },
            .event_id = try ctx.print("build-{d}", .{build.build}),
        };
        return .{
            .events = events,
            .cursor = try ctx.print("{d}", .{to}),
            .has_more = to < end,
            .next_poll_ms = self.poll_ms,
        };
    }
};

pub const Server = fastmcp.Server(Ci, .{
    .name = "ci",
    .version = "0.1.0",
    .tools = .{ .report = .{ .description = "Record a finished build. Returns its number." } },
    .events = .{
        .@"ci.build_finished" = .{ .payload = Finished, .read = "readFinished", .description = "A build passed or failed." },
    },
});

pub fn main(init: std.process.Init) !void {
    var ci: Ci = .{ .gpa = init.gpa };
    defer ci.deinit();
    try Server.run(&ci, init, .{});
}

const testing = std.testing;
const overlapping = @import("overlap.zig");
const json = std.json;

test "a subscriber to one branch hears of its builds, from where it left off" {
    var ci: Ci = .{ .gpa = testing.allocator, .poll_ms = 0 };
    defer ci.deinit();
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &ci);
    defer h.stop();
    var events: fastmcp.events.Client(@TypeOf(h.client)) = .init(testing.allocator, &h.client);
    defer events.deinit();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    _ = try h.callText(a, "report", .{ .branch = "main", .passed = true });

    var main_only: json.ObjectMap = .empty;
    try main_only.put(a, "branch", .{ .string = "main" });
    var sub: fastmcp.events.Subscription = try .init(testing.allocator, "ci.build_finished", .{ .arguments = main_only, .min_poll_ms = 0 });
    defer sub.deinit();

    // A new subscription starts from now: build 1 is history.
    try testing.expectEqual(0, (try events.next(a, &sub)).batch.events.len);

    _ = try h.callText(a, "report", .{ .branch = "fix-login", .passed = false });
    _ = try h.callText(a, "report", .{ .branch = "main", .passed = false });
    const heard = (try events.next(a, &sub)).batch.events;
    try testing.expectEqual(1, heard.len);
    try testing.expectEqualStrings("build-3", heard[0].get("eventId").?.string);
    try testing.expectEqual(false, heard[0].get("data").?.object.get("passed").?.bool);

    // A client that kept its cursor resumes there after a restart.
    const kept = try a.dupe(u8, sub.cursor.?);
    _ = try h.callText(a, "report", .{ .branch = "main", .passed = true });
    var resumed: fastmcp.events.Subscription = try .init(testing.allocator, "ci.build_finished", .{ .arguments = main_only, .cursor = kept, .min_poll_ms = 0 });
    defer resumed.deinit();
    try testing.expectEqualStrings("build-4", (try events.next(a, &resumed)).batch.events[0].get("eventId").?.string);
}

test "runners reporting at once each get a build number of their own" {
    var pausing: overlapping.Pausing = .{ .io = testing.io, .child = testing.allocator };
    var ci: Ci = .{ .gpa = pausing.allocator() };
    defer ci.deinit();
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &ci);
    defer h.stop();

    const each = 100;
    try overlapping.overlap(testing.io, &h, struct {
        fn call(harness: *fastmcp.testing.Harness(Server), arena: std.mem.Allocator, _: usize) !void {
            for (0..each) |_| _ = try harness.callText(arena, "report", .{ .branch = "main", .passed = true });
        }
    }.call);
    try testing.expectEqual(each * overlapping.callers, ci.finished.items.len);
    for (ci.finished.items, 1..) |build, number| try testing.expectEqual(number, build.build);
}

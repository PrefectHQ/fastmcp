//! The events extension (SEP-3415, `io.modelcontextprotocol/events`): a CI
//! server that reports finished builds, and a client that follows them.
//!
//!     fastmcp-events            # serve on stdio; a build finishes every 2 s
//!     fastmcp-events --check    # follow the builds with an in-memory client
//!
//! ## Server
//!
//! An event type is a descriptor (`build.finished`, its argument and payload
//! schemas) plus a check function. The server keeps no state between polls:
//! every `events/poll` calls the check function with the subscription's
//! arguments and the cursor the client sent, and the check function answers
//! "what happened since then". The library validates the arguments against
//! `inputSchema`, answers unknown event names with `NotFound` and caps the
//! batch at the client's `maxEvents`.
//!
//! Here the cursor is the number of the next build. A client that saved its
//! cursor resumes where it left off after a restart. The server keeps only
//! the last 32 builds, so a client that fell further behind is told it
//! missed some (`truncated`) instead of silently skipping them.
//!
//! ## Client
//!
//! An `events.Subscription` is the client's side of one subscription: it keeps
//! the cursor, drops events it already delivered and waits as long as the
//! server asks between polls. `events.Client.next` runs one turn of that
//! loop: right away while the server has more, otherwise after
//! `nextPollMs`.

const std = @import("std");
const Io = std.Io;
const json = std.json;
const mcp = @import("mcp");
const fastmcp = @import("fastmcp");
const events = fastmcp.events;

/// One finished build.
const Build = struct {
    number: u64,
    branch: []const u8,
    passed: bool,
    /// When it finished, in milliseconds since the Unix epoch.
    at_ms: i64,
};

/// The CI server's record of finished builds: a ring of the last `kept`.
const CI = struct {
    mutex: Io.Mutex = .init,
    /// Build `n` is at `ring[n % kept]` while it is one of the last `kept`.
    ring: [kept]Build = undefined,
    /// How many builds have finished: the number of the next one.
    finished: u64 = 0,

    const kept = 32;

    fn finish(ci: *CI, io: Io, branch: []const u8, passed: bool) Io.Cancelable!void {
        try ci.mutex.lock(io);
        defer ci.mutex.unlock(io);
        ci.ring[ci.finished % kept] = .{ .number = ci.finished, .branch = branch, .passed = passed, .at_ms = nowMs(io) };
        ci.finished += 1;
    }

    fn eventTypes(ci: *CI) [1]events.EventType {
        return .{.{
            .name = "build.finished",
            .description = "A CI build finished, passing or failing",
            .inputSchema = .{ .raw =
            \\{"type":"object","properties":{"branch":{"type":"string","description":"Only builds of this branch"}},"additionalProperties":false}
            },
            .payloadSchema = .{ .raw =
            \\{"type":"object","properties":{"number":{"type":"integer"},"branch":{"type":"string"},"passed":{"type":"boolean"}},"required":["number","branch","passed"]}
            },
            .check = buildsFinished,
            .state = ci,
            .next_poll_ms = 500,
        }};
    }
};

/// The check function of `build.finished`: the builds since `cursor`.
fn buildsFinished(ctx: *events.Context, arguments: ?json.ObjectMap, cursor: ?[]const u8) !events.Batch {
    const ci: *CI = @ptrCast(@alignCast(ctx.event.state.?));
    const a = ctx.req.arena;
    try ci.mutex.lock(ctx.req.io);
    defer ci.mutex.unlock(ctx.req.io);

    // No cursor: start from now, with no events.
    const since = cursor orelse return .{ .cursor = try std.fmt.allocPrint(a, "{d}", .{ci.finished}) };
    var next = std.fmt.parseInt(u64, since, 10) catch return ctx.req.reject(.invalid_params, "Invalid cursor");
    if (next > ci.finished) return ctx.req.reject(.invalid_params, "Invalid cursor");

    // Builds that fell out of the ring, or are older than the client's
    // `maxAgeMs`, are not replayed: start after them and say so.
    var truncated = false;
    const oldest = ci.finished -| CI.kept;
    if (next < oldest) {
        next = oldest;
        truncated = true;
    }
    if (ctx.max_age_ms) |max_age| {
        const cutoff = nowMs(ctx.req.io) -| @as(i64, @intCast(@min(max_age, std.math.maxInt(i64))));
        while (next < ci.finished and ci.ring[next % CI.kept].at_ms < cutoff) : (next += 1) truncated = true;
    }

    // The input schema guarantees `branch` is a string when present.
    const branch: ?[]const u8 = if (arguments) |args| if (args.get("branch")) |b| b.string else null else null;
    const limit = ctx.max_events orelse 10;
    var found: std.ArrayList(events.Occurrence) = .empty;
    while (next < ci.finished and found.items.len < limit) : (next += 1) {
        const build = ci.ring[next % CI.kept];
        if (branch) |only| if (!std.mem.eql(u8, only, build.branch)) continue;
        try found.append(a, .{
            // Stable ids let the client drop an event it has already seen.
            .event_id = try std.fmt.allocPrint(a, "build-{d}", .{build.number}),
            .timestamp = try isoTimestamp(a, build.at_ms),
            .data = .{ .raw = try json.Stringify.valueAlloc(a, .{
                .number = build.number,
                .branch = build.branch,
                .passed = build.passed,
            }, .{}) },
        });
    }
    return .{
        .events = found.items,
        .cursor = try std.fmt.allocPrint(a, "{d}", .{next}),
        .truncated = truncated,
        .has_more = next < ci.finished,
    };
}

/// The server answers no methods of its own; the events come from the
/// registry in `Options.extensions`.
const Handler = struct {};

pub fn main(init: std.process.Init) !void {
    const io = init.io;
    const gpa = init.gpa;
    var check = false;
    var args = try init.minimal.args.iterateAllocator(init.arena.allocator());
    _ = args.skip();
    while (args.next()) |arg| {
        if (std.mem.eql(u8, arg, "--check")) check = true else return error.UnknownArgument;
    }

    var ci: CI = .{};
    const event_types = ci.eventTypes();
    const registry: events.Registry = .{ .types = &event_types };
    var handler: Handler = .{};
    var server: mcp.Server(Handler) = try .init(io, gpa, &handler, .{
        .info = .{ .name = "ci", .version = "0.1.0" },
        // Advertises `io.modelcontextprotocol/events` in the discover result
        // and answers `events/list` and `events/poll`.
        .extensions = &.{registry.extension()},
    });
    if (check) return follow(&server, &ci, io, gpa);

    var producing = try io.concurrent(produce, .{ &ci, io });
    defer producing.cancel(io) catch {};
    var in_buf: [64 * 1024]u8 = undefined;
    var out_buf: [64 * 1024]u8 = undefined;
    var stdin = Io.File.stdin().readerStreaming(io, &in_buf);
    var stdout = Io.File.stdout().writerStreaming(io, &out_buf);
    return mcp.stdio.serve(&server, io, gpa, &stdin.interface, &stdout.interface, .{});
}

/// While the server runs, a build finishes every 2 s, alternating branches;
/// every fifth fails.
fn produce(ci: *CI, io: Io) Io.Cancelable!void {
    var n: u64 = 0;
    while (true) : (n += 1) {
        try io.sleep(.fromSeconds(2), .awake);
        try ci.finish(io, if (n % 2 == 0) "main" else "dev", n % 5 != 4);
    }
}

/// What a client does: discover the extension, list the event types, follow
/// `main`'s builds, then resume a subscription from a saved cursor.
fn follow(server: *mcp.Server(Handler), ci: *CI, io: Io, gpa: std.mem.Allocator) !void {
    var link: mcp.memory.Link = undefined;
    try link.start(server, io, gpa);
    defer link.close();
    const Host = struct {};
    var host: Host = .{};
    var client: mcp.Client(Host) = undefined;
    try client.initStream(gpa, io, &host, link.clientReader(), link.clientWriter(), .{
        .info = .{ .name = "ci-watcher", .version = "0.1.0" },
        .capabilities = "{\"extensions\":{\"" ++ events.extension_id ++ "\":{}}}",
    });
    defer client.deinit();
    var watcher: events.Client(mcp.Client(Host)) = .init(gpa, &client);
    defer watcher.deinit();
    var arena: std.heap.ArenaAllocator = .init(gpa);
    defer arena.deinit();
    const a = arena.allocator();

    const discovered = try client.connect(a);
    const extensions = discovered.result.get("capabilities").?.object.get("extensions").?.object;
    if (!extensions.contains(events.extension_id)) return error.ExtensionNotAdvertised;

    const listed = (try watcher.list(a, null)).result.get("events").?.array.items;
    const listed_name = listed[0].object.get("name").?.string;
    if (!std.mem.eql(u8, listed_name, "build.finished")) return error.WrongEventType;
    std.debug.print("listed {s} (delivery: {s})\n", .{ listed_name, listed[0].object.get("delivery").?.array.items[0].string });

    // Follow main. The first poll has no cursor: no events, just "from here".
    var only_main: json.ObjectMap = .empty;
    try only_main.put(a, "branch", .{ .string = "main" });
    var sub: events.Subscription = try .init(gpa, "build.finished", .{ .arguments = only_main });
    defer sub.deinit();
    var batch = try expectBatch(try watcher.next(a, &sub));
    if (batch.events.len != 0) return error.UnexpectedEvents;
    std.debug.print("subscribed to main at cursor {s}\n", .{batch.cursor.?});

    try ci.finish(io, "main", true);
    try ci.finish(io, "dev", false);
    try ci.finish(io, "main", false);
    // Waits the server's `nextPollMs` (500 ms), then polls.
    batch = try expectBatch(try watcher.next(a, &sub));
    if (batch.events.len != 2) return error.WrongEventCount;
    for (batch.events) |event| std.debug.print("  {s} at {s}: {s}\n", .{
        event.get("eventId").?.string,
        event.get("timestamp").?.string,
        try json.Stringify.valueAlloc(a, event.get("data").?, .{}),
    });
    // Persist this to resume after a restart.
    const saved = try a.dupe(u8, batch.cursor.?);

    // 40 more builds while the watcher was away: more than the server keeps.
    for (0..40) |i| try ci.finish(io, if (i % 2 == 0) "main" else "dev", true);

    // A new subscription from the saved cursor, 10 builds per poll. The
    // first batch is truncated: builds 3..10 fell out of the ring. While
    // the server has more, the loop polls again without waiting.
    var resumed: events.Subscription = try .init(gpa, "build.finished", .{ .cursor = saved, .max_events = 10 });
    defer resumed.deinit();
    var caught_up: usize = 0;
    var polls: usize = 0;
    var truncated = false;
    while (true) {
        batch = try expectBatch(try watcher.next(a, &resumed));
        polls += 1;
        caught_up += batch.events.len;
        truncated = truncated or batch.truncated;
        if (resumed.wait_ms != 0) break; // no `hasMore`: caught up
    }
    if (!truncated or caught_up != CI.kept) return error.WrongCatchUp;
    std.debug.print("resumed from cursor {s}: truncated, caught up on the last {d} builds in {d} polls, now at {s}\n", .{ saved, caught_up, polls, batch.cursor.? });

    // The library's own answers: an unknown event type, and arguments that
    // break the input schema.
    const unknown = (try watcher.poll(a, "deploy.finished", .{})).failure;
    if (unknown.code != -32023) return error.WrongErrorCode;
    var bad: json.ObjectMap = .empty;
    try bad.put(a, "branch", .{ .integer = 1 });
    const invalid = (try watcher.poll(a, "build.finished", .{ .arguments = bad })).failure;
    if (invalid.code != -32602) return error.WrongErrorCode;
    std.debug.print("deploy.finished: {d} {s}; branch=1: {d} {s}\n", .{ unknown.code, unknown.message, invalid.code, invalid.message });
    std.debug.print("ok\n", .{});
}

fn expectBatch(polled: events.Polled) !events.Delivered {
    return switch (polled) {
        .batch => |batch| batch,
        .failure => |f| {
            std.debug.print("poll failed: {d} {s}\n", .{ f.code, f.message });
            return error.PollFailed;
        },
    };
}

fn nowMs(io: Io) i64 {
    return @intCast(@divFloor(Io.Clock.real.now(io).nanoseconds, std.time.ns_per_ms));
}

/// `ms` since the Unix epoch as ISO 8601, in the arena.
fn isoTimestamp(a: std.mem.Allocator, ms: i64) ![]const u8 {
    const seconds: u64 = @intCast(@divFloor(ms, std.time.ms_per_s));
    const at = std.time.epoch.EpochSeconds{ .secs = seconds };
    const year_day = at.getEpochDay().calculateYearDay();
    const month_day = year_day.calculateMonthDay();
    const day_seconds = at.getDaySeconds();
    return std.fmt.allocPrint(a, "{d}-{d:0>2}-{d:0>2}T{d:0>2}:{d:0>2}:{d:0>2}Z", .{
        year_day.year,                 month_day.month.numeric(),        month_day.day_index + 1,
        day_seconds.getHoursIntoDay(), day_seconds.getMinutesIntoHour(), day_seconds.getSecondsIntoMinute(),
    });
}

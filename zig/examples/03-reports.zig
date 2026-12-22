//! Reports over a slow ledger: background tasks, progress, cancellation and
//! time limits.
//!
//! Adding up a month reads the ledger one day at a time, and each day takes
//! a while. `.task = .optional` lets a client that speaks the tasks
//! extension start the report and pick up the result later; any other
//! client waits for it as for any tool. Either way the tool is the same
//! code: it says how far it got with `ctx.progress`, and stops when the
//! caller gives up, or when the call runs past `.timeout_ms`.
//!
//!     zig build run-reports -- --stdio

const std = @import("std");
const Io = std.Io;
const fastmcp = @import("fastmcp");
const Context = fastmcp.Context;

pub const Reports = struct {
    ledger: []const Entry,
    /// How long reading one day of the ledger takes.
    day_delay: Io.Duration = .fromMilliseconds(1),

    pub const Entry = struct {
        /// `YYYY-MM-DD`.
        day: []const u8,
        customer: []const u8,
        cents: i64,
    };

    pub const Month = struct {
        month: []const u8,

        pub const json_schema = .{ .fields = .{ .month = .{ .description = "YYYY-MM", .pattern = "^[0-9]{4}-[0-9]{2}$" } } };
    };

    pub const Summary = struct {
        month: []const u8,
        entries: usize,
        total_cents: i64,
        largest_customer: ?[]const u8,
    };

    pub fn month(reports: *Reports, ctx: *Context, asked: Month) !Summary {
        var by_customer: std.StringArrayHashMapUnmanaged(i64) = .empty;
        var entries: usize = 0;
        var total: i64 = 0;
        const days = 31;
        for (1..days + 1) |d| {
            try ctx.io.sleep(reports.day_delay, .awake);
            const day = try ctx.print("{s}-{d:0>2}", .{ asked.month, d });
            for (reports.ledger) |entry| {
                if (!std.mem.eql(u8, entry.day, day)) continue;
                entries += 1;
                total += entry.cents;
                const sum = try by_customer.getOrPutValue(ctx.arena, entry.customer, 0);
                sum.value_ptr.* += entry.cents;
            }
            try ctx.progress(@floatFromInt(d), days, day);
        }

        var largest: ?[]const u8 = null;
        var most: i64 = 0;
        for (by_customer.keys(), by_customer.values()) |customer, cents| {
            if (cents > most) {
                largest = customer;
                most = cents;
            }
        }
        return .{ .month = asked.month, .entries = entries, .total_cents = total, .largest_customer = largest };
    }
};

pub const Server = fastmcp.Server(Reports, .{
    .name = "reports",
    .version = "0.1.0",
    .tools = .{
        .month = .{
            .description = "Add up a month of the ledger, and name the customer who paid the most.",
            .annotations = .{ .readOnlyHint = true },
            .task = .optional,
            .timeout_ms = 2_000,
        },
    },
});

pub fn main(init: std.process.Init) !void {
    var reports: Reports = .{ .ledger = &ledger, .day_delay = .fromMilliseconds(50) };
    try Server.run(&reports, init, .{});
}

const ledger = [_]Reports.Entry{
    .{ .day = "2026-11-03", .customer = "Ferrante & Sons", .cents = 120_00 },
    .{ .day = "2026-11-03", .customer = "Okafor Design", .cents = 89_50 },
    .{ .day = "2026-11-17", .customer = "Ferrante & Sons", .cents = 300_00 },
    .{ .day = "2026-11-28", .customer = "Lindqvist AB", .cents = 410_00 },
    .{ .day = "2026-12-01", .customer = "Okafor Design", .cents = 15_00 },
};

const testing = std.testing;
const json = std.json;
const mcp = @import("mcp");

test "a client without tasks waits for the report" {
    var reports: Reports = .{ .ledger = &ledger };
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &reports);
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    try testing.expectEqualStrings(
        "{\"month\":\"2026-11\",\"entries\":4,\"total_cents\":91950,\"largest_customer\":\"Ferrante & Sons\"}",
        try h.callText(a, "month", .{ .month = "2026-11" }),
    );
    try testing.expectError(error.ToolError, h.callText(a, "month", .{ .month = "November" }));
}

/// A client that declares the tasks extension.
const TaskClient = struct {
    pub const capabilities = "{\"extensions\":{\"" ++ mcp.tasks.extension_id ++ "\":{}}}";
};

test "a client with tasks starts the report and collects it later" {
    var reports: Reports = .{ .ledger = &ledger };
    var h: fastmcp.testing.HarnessWith(Server, TaskClient) = undefined;
    try h.start(testing.io, testing.allocator, &reports);
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    const started = try h.call(a, "month", .{ .month = "2026-12" });
    const task = mcp.client.taskIdOf(started) orelse return error.TestExpectedTask;
    const done = switch (try h.client.awaitTask(a, task, .{ .timeout = .fromSeconds(5) })) {
        .result => |r| r,
        .failure => return error.TestUnexpectedResult,
    };
    try testing.expectEqualStrings("completed", done.get("status").?.string);
    const report = done.get("result").?.object.get("structuredContent").?.object;
    try testing.expectEqualStrings("Okafor Design", report.get("largest_customer").?.string);
}

test "a report that runs past its time limit is stopped" {
    var reports: Reports = .{ .ledger = &ledger, .day_delay = .fromMilliseconds(100) };
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &reports);
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();

    try testing.expectError(error.ToolError, h.callText(arena.allocator(), "month", .{ .month = "2026-11" }));
}

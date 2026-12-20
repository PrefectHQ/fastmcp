//! A tool seen through `transforms.ToolChanges`, with its three arguments
//! renamed, hidden, given defaults or made required at random: what it lists
//! and what it answers must be what a model says.

const std = @import("std");
const hegel = @import("hegel");
const fastmcp = @import("fastmcp");

const json = std.json;
const Allocator = std.mem.Allocator;
const TestCase = hegel.TestCase;
const eql = std.mem.eql;
const gpa = std.heap.smp_allocator;

const App = struct {
    pub fn digits(args: struct { a: i64, b: i64 = 2, c: i64 = 3 }) i64 {
        return args.a * 100 + args.b * 10 + args.c;
    }
    const Server = fastmcp.Server(App, .{ .name = "digits", .version = "0", .tools = .{ .digits = .{} } });
};

const own_names = [_][]const u8{ "a", "b", "c" };
const own_defaults = [_]?i64{ null, 2, 3 };
const spellings = [_][]const u8{ "a", "b", "c", "x" };

/// One argument as clients should see it.
const Seen = struct { name: []const u8, hidden: bool, required: bool, default: ?i64 };

fn changed(_: void, case: *TestCase) anyerror!void {
    var state: std.heap.ArenaAllocator = .init(gpa);
    defer state.deinit();
    const arena = state.allocator();
    const io = std.testing.io;

    var changes: std.ArrayList(fastmcp.transforms.ArgumentChange) = .empty;
    var seen: [3]Seen = undefined;
    var fits = true;
    for (own_names, own_defaults, &seen) |own, own_default, *s| {
        s.* = .{ .name = own, .hidden = false, .required = own_default == null, .default = own_default };
        if (try case.boolean()) continue;
        var change: fastmcp.transforms.ArgumentChange = .{ .argument = own };
        if (try case.boolean()) {
            s.name = spellings[try case.index(spellings.len)];
            change.name = s.name;
        }
        switch (try case.index(4)) {
            0 => {
                const value = try case.int(i64, 4, 9);
                change.default = .{ .integer = value };
                s.default = value;
                s.required = false;
            },
            1 => {
                change.required = true;
                s.required = true;
                s.default = null;
            },
            else => {},
        }
        if (try case.int(u8, 0, 2) == 0) {
            change.hide = true;
            s.hidden = true;
            if (s.required) fits = false;
        }
        try changes.append(arena, change);
    }
    for (seen, 0..) |s, i| for (seen[0..i]) |other| {
        if (!s.hidden and !other.hidden and eql(u8, s.name, other.name)) fits = false;
    };

    const transform: fastmcp.transforms.ToolChanges = .{ .changes = &.{.{ .tool = "digits", .name = "number", .arguments = changes.items }} };
    var app: App = .{};
    var h: fastmcp.testing.Harness(App.Server) = undefined;
    try h.start(io, gpa, &app);
    defer h.stop();
    try h.server.addTransform(.of(&transform));

    const tools = (try h.client.listTools(arena, null)).result.get("tools").?.array.items;
    if (!fits) {
        case.event("changes that do not fit the tool");
        if (tools.len != 0) return case.fail("a tool whose changes do not fit is listed");
        return;
    }
    if (tools.len != 1) return case.fail("a changed tool is not listed");
    try checkSchema(case, tools[0].object.get("inputSchema").?.object, &seen);
    for (0..try case.int(usize, 1, 4)) |_| try checkCall(case, &h, arena, &seen);
}

fn checkSchema(case: *TestCase, input: json.ObjectMap, seen: []const Seen) !void {
    const properties = input.get("properties").?.object;
    const required = input.get("required").?.array.items;
    var shown: usize = 0;
    var needed: usize = 0;
    for (seen) |s| {
        if (s.hidden) continue;
        const property = properties.get(s.name) orelse return case.fail("an argument is missing from the schema");
        shown += 1;
        const default = property.object.get("default");
        if (s.default) |value| {
            if (default == null or default.? != .integer or default.?.integer != value) return case.fail("the schema has another default");
        } else if (default != null) return case.fail("a required argument has a default");
        if (!s.required) continue;
        if (needed == required.len or !eql(u8, required[needed].string, s.name)) return case.fail("the schema does not require what it should");
        needed += 1;
    }
    if (shown != properties.count()) return case.fail("a hidden argument is in the schema");
    if (needed != required.len) return case.fail("the schema requires too much");
}

fn checkCall(case: *TestCase, h: anytype, arena: Allocator, seen: []const Seen) !void {
    var given: json.ObjectMap = .empty;
    for (spellings) |name| if (try case.int(u8, 0, 3) != 0) {
        const shown = for (seen) |s| {
            if (!s.hidden and eql(u8, s.name, name)) break true;
        } else false;
        // Mostly calls that could succeed.
        if (!shown and try case.int(u8, 0, 5) != 0) continue;
        try given.put(arena, name, .{ .integer = try case.int(i64, 0, 9) });
    };
    var unknown = false;
    for (given.keys()) |name| {
        for (seen) |s| {
            if (!s.hidden and eql(u8, s.name, name)) break;
        } else unknown = true;
    }
    var missing = false;
    var values: [3]i64 = undefined;
    for (seen, own_defaults, &values) |s, own_default, *value| {
        const sent = if (s.hidden) null else given.get(s.name);
        if (sent == null and s.required and !s.hidden) missing = true;
        value.* = if (sent) |v| v.integer else s.default orelse own_default orelse 0;
    }

    const result = (try h.client.callTool(arena, "number", .{ .object = given })).result;
    const text = fastmcp.testing.firstText(result).?;
    const prefix = if (unknown) "Got unexpected keyword argument(s): " else if (missing) "Missing required argument(s): " else {
        const expected = try std.fmt.allocPrint(arena, "{d}", .{values[0] * 100 + values[1] * 10 + values[2]});
        if (!eql(u8, text, expected)) return case.fail("the tool got other arguments");
        for (seen) |s| if (s.hidden) return case.event("a call with a hidden argument");
        return;
    };
    if (!std.mem.startsWith(u8, text, prefix)) return case.fail("a call with the wrong arguments is not refused as such");
    case.event("a call with the wrong arguments");
}

pub fn run() error{PropertyFailed}!void {
    return hegel.run(.{ .key = "tool-changes" }, {}, changed);
}

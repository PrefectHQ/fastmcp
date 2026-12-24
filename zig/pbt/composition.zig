//! A server with another mounted on it, tools added and removed while it
//! runs, and some components hidden: what it lists
//! and what it answers come from different code, and both must be what a model
//! says, also when responses are cached. The model is a flat table of (name, version, who answers); it shares
//! no code with the server.

const std = @import("std");
const hegel = @import("hegel");
const fastmcp = @import("fastmcp");

const json = std.json;
const Allocator = std.mem.Allocator;
const TestCase = hegel.TestCase;
const Selector = fastmcp.transforms.Selector;
const gpa = std.heap.smp_allocator;

const Child = struct {
    pub fn a1() []const u8 {
        return "child a@1";
    }
    pub fn a2() []const u8 {
        return "child a@2";
    }
    pub fn a10() []const u8 {
        return "child a@10";
    }
    pub fn b1() []const u8 {
        return "child b@1";
    }
    const Server = fastmcp.Server(Child, .{ .name = "child", .version = "0", .tools = .{
        .a1 = .{ .name = "a", .version = "1", .tags = &.{"x"} },
        .a2 = .{ .name = "a", .version = "2", .tags = &.{ "x", "y" } },
        .a10 = .{ .name = "a", .version = "10" },
        .b1 = .{ .name = "b", .version = "1", .tags = &.{"y"} },
    } });
};

const Parent = struct {
    cache: fastmcp.middleware.ResponseCache,

    pub fn a3() []const u8 {
        return "parent a@3";
    }
    pub fn b2() []const u8 {
        return "parent b@2";
    }
    const Server = fastmcp.Server(Parent, .{ .name = "parent", .version = "0", .middleware = .{"cache"}, .tools = .{
        .a3 = .{ .name = "a", .version = "3", .tags = &.{"y"} },
        .b2 = .{ .name = "b", .version = "2", .tags = &.{"x"} },
    } });
};

/// A tool for the registry: it answers with its own name and version.
const Added = struct {
    answer: []const u8,

    pub fn run(added: *const Added, ctx: *fastmcp.Context, _: fastmcp.mcp.schema.CallToolParams) anyerror!fastmcp.mcp.ToolOutcome {
        return .{ .complete = .{ .content = try ctx.arena.dupe(fastmcp.mcp.schema.Content, &.{.fromText(added.answer)}) } };
    }
};

const Row = struct { name: []const u8, version: u8, tags: []const []const u8, answer: []const u8, shown: bool = true };

const child_rows = [_]Row{
    .{ .name = "a", .version = 1, .tags = &.{"x"}, .answer = "child a@1" },
    .{ .name = "a", .version = 2, .tags = &.{ "x", "y" }, .answer = "child a@2" },
    .{ .name = "a", .version = 10, .tags = &.{}, .answer = "child a@10" },
    .{ .name = "b", .version = 1, .tags = &.{"y"}, .answer = "child b@1" },
};
const parent_rows = [_]Row{
    .{ .name = "a", .version = 3, .tags = &.{"y"}, .answer = "parent a@3" },
    .{ .name = "b", .version = 2, .tags = &.{"x"}, .answer = "parent b@2" },
};

const names = [_][]const u8{ "a", "b", "k_a", "k_b" };
const wanted = [_]?u8{ null, 1, 2, 3, 10, 7 };

/// One rule, as the server is told it and as the model reads it.
const Rule = struct {
    enabled: bool,
    name: ?[]const u8 = null,
    tag: ?[]const u8 = null,
    from: ?u8 = null,
    below: ?u8 = null,

    fn draw(case: *TestCase) !Rule {
        const what = try case.index(5);
        var rule: Rule = .{ .enabled = try case.int(u8, 0, 2) == 0 };
        const edges = [_]u8{ 2, 3, 10 };
        if (what == 0 or what == 1) rule.name = names[try case.index(names.len)];
        if (what == 2) rule.tag = if (try case.boolean()) "x" else "y";
        if (what == 1 or what == 3) rule.from = edges[try case.index(edges.len)];
        if (what == 4) rule.below = edges[try case.index(edges.len)];
        return rule;
    }

    fn apply(rule: Rule, rows: []Row) void {
        if (rule.name == null and rule.tag == null and rule.from == null and rule.below == null) return;
        for (rows) |*row| {
            if (rule.name) |n| if (!std.mem.eql(u8, n, row.name)) continue;
            if (rule.tag) |t| for (row.tags) |tag| {
                if (std.mem.eql(u8, t, tag)) break;
            } else continue;
            if (rule.from) |v| if (row.version < v) continue;
            if (rule.below) |v| if (row.version >= v) continue;
            row.shown = rule.enabled;
        }
    }

    fn tell(rule: Rule, arena: Allocator, server: anytype) !void {
        const of: Selector = .{
            .names = if (rule.name) |n| try arena.dupe([]const u8, &.{n}) else null,
            .tags = if (rule.tag) |t| try arena.dupe([]const u8, &.{t}) else null,
            .version = if (rule.from != null or rule.below != null) .{
                .gte = if (rule.from) |v| .parse(try std.fmt.allocPrint(arena, "{d}", .{v})) else null,
                .lt = if (rule.below) |v| .parse(try std.fmt.allocPrint(arena, "{d}", .{v})) else null,
            } else null,
        };
        if (rule.enabled) try server.enable(std.testing.io, of) else try server.disable(std.testing.io, of);
    }
};

fn best(rows: []const Row, name: []const u8, version: ?u8) ?Row {
    var found: ?Row = null;
    for (rows) |row| {
        if (!row.shown or !std.mem.eql(u8, row.name, name)) continue;
        if (version) |v| if (row.version != v) continue;
        if (found == null or row.version > found.?.version) found = row;
    }
    return found;
}

fn composed(_: void, case: *TestCase) anyerror!void {
    var state: std.heap.ArenaAllocator = .init(gpa);
    defer state.deinit();
    const arena = state.allocator();
    const io = std.testing.io;

    var child_app: Child = .{};
    var child: Child.Server = undefined;
    try child.init(io, gpa, &child_app);
    defer child.deinit();
    const cached = try case.boolean();
    var parent_app: Parent = .{ .cache = .init(gpa, if (cached) .{} else .{ .list_tools_ms = 0, .call_tool_ms = 0 }) };
    defer parent_app.cache.deinit();
    var registry: fastmcp.Registry = .init(gpa, .replace);
    defer registry.deinit();
    var h: fastmcp.testing.Harness(Parent.Server) = undefined;
    try h.start(io, gpa, &parent_app);
    defer h.stop();

    var below = child_rows;
    var rows: std.ArrayList(Row) = .empty;
    try rows.appendSlice(arena, &parent_rows);
    for (0..try case.int(usize, 0, 2)) |_| {
        const rule = try Rule.draw(case);
        rule.apply(&below);
        try rule.tell(arena, &child);
    }
    for (0..try case.int(usize, 1, 2)) |_| {
        const namespaced = try case.boolean();
        try h.server.mount(&child, .{ .namespace = if (namespaced) "k" else null });
        for (below) |row| if (row.shown) {
            var here = row;
            if (namespaced) here.name = try std.fmt.allocPrint(arena, "k_{s}", .{row.name});
            try rows.append(arena, here);
        };
    }
    try h.server.addProvider(.of(&registry), .{});
    var added: std.ArrayList(Row) = .empty;
    for (0..try case.int(usize, 0, 5)) |step| {
        const name = names[try case.index(2)];
        const version = wanted[try case.index(wanted.len)];
        const exact = version orelse {
            if (registry.remove(io, .tool, name, null) != removeRows(&added, name, null)) return case.fail("removing says the wrong thing");
            continue;
        };
        const text = try std.fmt.allocPrint(arena, "{d}", .{exact});
        if (try case.int(u8, 0, 2) == 0) {
            if (registry.remove(io, .tool, name, .parse(text)) != removeRows(&added, name, exact)) return case.fail("removing says the wrong thing");
            for (added.items) |row| if (std.mem.eql(u8, row.name, name)) case.event("one version of several removed");
            continue;
        }
        const tool = try arena.create(Added);
        tool.* = .{ .answer = try std.fmt.allocPrint(arena, "added {s}@{d} in step {d}", .{ name, exact, step }) };
        try registry.add(io, .tool, .{
            .info = .{ .name = name, .inputSchema = .{ .raw = "{\"type\":\"object\"}" } },
            .version = .parse(text),
            .tags = &.{"x"},
            .handler = .of(tool),
        });
        const row: Row = .{ .name = name, .version = exact, .tags = &.{"x"}, .answer = tool.answer };
        for (added.items) |*old| {
            if (!std.mem.eql(u8, old.name, name) or old.version != exact) continue;
            old.* = row;
            break;
        } else try added.append(arena, row);
    }
    try rows.appendSlice(arena, added.items);
    for (0..try case.int(usize, 0, 3)) |_| {
        const rule = try Rule.draw(case);
        rule.apply(rows.items);
        try rule.tell(arena, &h.server);
    }

    for (0..try case.int(usize, 1, 3)) |round| {
        if (round > 0) {
            if (try case.boolean()) {
                const rule = try Rule.draw(case);
                rule.apply(rows.items);
                try rule.tell(arena, &h.server);
            } else {
                const name = names[try case.index(2)];
                if (registry.remove(io, .tool, name, null) != removeRows(&added, name, null)) return case.fail("removing says the wrong thing");
                var i: usize = 0;
                while (i < rows.items.len) {
                    const row = rows.items[i];
                    if (std.mem.startsWith(u8, row.answer, "added") and std.mem.eql(u8, row.name, name)) _ = rows.orderedRemove(i) else i += 1;
                }
            }
            if (cached) case.event("a change after answers were cached");
        }
        try checkList(case, &h, arena, rows.items);
        for (0..try case.int(usize, 1, 4)) |_| {
            const name = names[try case.index(names.len)];
            try checkCall(case, &h, arena, rows.items, name, wanted[try case.index(wanted.len)]);
        }
    }
    if (parent_app.cache.statistics(.call_tool).hits > 0) case.event("a call answered from the cache");
}

fn removeRows(rows: *std.ArrayList(Row), name: []const u8, version: ?u8) bool {
    var i: usize = 0;
    const before = rows.items.len;
    while (i < rows.items.len) {
        const row = rows.items[i];
        if (std.mem.eql(u8, row.name, name) and (version == null or row.version == version.?)) _ = rows.orderedRemove(i) else i += 1;
    }
    return rows.items.len < before;
}

fn checkList(case: *TestCase, h: anytype, arena: Allocator, rows: []const Row) !void {
    const tools = (try h.client.listTools(arena, null)).result.get("tools").?.array.items;
    var seen: usize = 0;
    for (rows, 0..) |row, i| {
        if (!row.shown) continue;
        const again = for (rows[0..i]) |earlier| {
            if (earlier.shown and std.mem.eql(u8, earlier.name, row.name)) break true;
        } else false;
        if (again) continue;
        if (seen == tools.len) return case.fail("a tool that is shown is not listed");
        const tool = tools[seen].object;
        seen += 1;
        if (!std.mem.eql(u8, tool.get("name").?.string, row.name)) return case.fail("the list is out of order or has the wrong tool");
        const listed = tool.get("_meta").?.object.get("fastmcp").?.object;
        const top = best(rows, row.name, null).?;
        if (!std.mem.eql(u8, listed.get("version").?.string, try std.fmt.allocPrint(arena, "{d}", .{top.version})))
            return case.fail("the version listed is not the highest shown");
        var left = listed.get("versions").?.array.items;
        var v: u8 = 10;
        while (v > 0) : (v -= 1) if (best(rows, row.name, v) != null) {
            if (left.len == 0 or !std.mem.eql(u8, left[0].string, try std.fmt.allocPrint(arena, "{d}", .{v})))
                return case.fail("the versions listed are not those shown, highest first");
            left = left[1..];
        };
        if (left.len != 0) return case.fail("a hidden version is listed");
        if (top.version == 10) case.event("version 10 is the highest listed");
    }
    if (seen != tools.len) return case.fail("a tool that is hidden is listed");
}

fn checkCall(case: *TestCase, h: anytype, arena: Allocator, rows: []const Row, name: []const u8, version: ?u8) !void {
    var params: json.ObjectMap = .empty;
    try params.put(arena, "name", .{ .string = name });
    if (version) |v| {
        var version_meta: json.ObjectMap = .empty;
        try version_meta.put(arena, "version", .{ .string = try std.fmt.allocPrint(arena, "{d}", .{v}) });
        var meta: json.ObjectMap = .empty;
        try meta.put(arena, "fastmcp", .{ .object = version_meta });
        try params.put(arena, "_meta", .{ .object = meta });
    }
    case.note("call {s} version {?d}", .{ name, version });
    const expected = best(rows, name, version);
    switch (try h.client.request(arena, "tools/call", params)) {
        .failure => |f| {
            if (expected != null) return case.fail("a tool that is shown does not answer");
            if (f.code != -32602) return case.fail("a hidden tool is not an unknown tool");
            for (rows) |row| if (!row.shown and std.mem.eql(u8, row.name, name)) return case.event("a call of a hidden tool");
        },
        .result => |r| {
            const row = expected orelse return case.fail("a tool that is hidden answers");
            if (!std.mem.eql(u8, fastmcp.testing.firstText(r).?, row.answer)) return case.fail("another version or server answered");
            if (version == null) for (rows) |other| if (!other.shown and std.mem.eql(u8, other.name, name) and other.version > row.version)
                return case.event("a call that falls back from a hidden version");
        },
    }
}

pub fn run() error{PropertyFailed}!void {
    return hegel.run(.{ .key = "composition" }, {}, composed);
}

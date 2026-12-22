//! The transforms fastmcp ships (`fastmcp.Transform`): a namespace, new tool
//! names, and which components are shown.

const std = @import("std");
const Io = std.Io;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const mcp = @import("mcp");
const schema = mcp.schema;
const components = @import("components.zig");
const Version = @import("Version.zig");
const Context = @import("Context.zig");
const Kind = components.Kind;
const Component = components.Component;
const tool_changes = @import("tool_changes.zig");

pub const ToolChanges = tool_changes.ToolChanges;
pub const ToolChange = tool_changes.ToolChange;
pub const ArgumentChange = tool_changes.ArgumentChange;
pub const Forward = tool_changes.Forward;

/// Puts everything under a prefix, as python FastMCP does: tool and prompt
/// `add` becomes `prefix_add`, and `data://x` becomes `data://prefix/x`. A URI
/// without `://` stays as it is. Links to resources in what tools and prompts
/// answer are rewritten too, so that a client can follow them.
pub const Namespace = struct {
    prefix: []const u8,

    pub fn changeComponent(ns: *const Namespace, comptime kind: Kind, ctx: *Context, item: Component(kind)) Allocator.Error!?Component(kind) {
        var out = item;
        try ns.wrap(kind, ctx.arena, &out);
        return out;
    }

    pub fn originals(ns: *const Namespace, kind: Kind, arena: Allocator, id: []const u8) Allocator.Error![]const []const u8 {
        return switch (kind) {
            inline else => |k| arena.dupe([]const u8, &.{try ns.remove(k, arena, id) orelse return &.{}}),
        };
    }

    /// `id` with the prefix.
    pub fn add(ns: *const Namespace, comptime kind: Kind, arena: Allocator, id: []const u8) Allocator.Error![]const u8 {
        switch (kind) {
            .tool, .prompt => return std.mem.concat(arena, u8, &.{ ns.prefix, "_", id }),
            .resource, .template => {
                const path = pathStart(id) orelse return id;
                return std.mem.concat(arena, u8, &.{ id[0..path], ns.prefix, "/", id[path..] });
            },
        }
    }

    /// `id` without the prefix, or null when it has none.
    pub fn remove(ns: *const Namespace, comptime kind: Kind, arena: Allocator, id: []const u8) Allocator.Error!?[]const u8 {
        switch (kind) {
            .tool, .prompt => {
                const rest = std.mem.cutPrefix(u8, id, ns.prefix) orelse return null;
                return std.mem.cutPrefix(u8, rest, "_");
            },
            .resource, .template => {
                const path = pathStart(id) orelse return id;
                const rest = std.mem.cutPrefix(u8, id[path..], ns.prefix) orelse return null;
                return try std.mem.concat(arena, u8, &.{ id[0..path], std.mem.cutPrefix(u8, rest, "/") orelse return null });
            },
        }
    }

    /// Where the path of `uri` starts, after `://`.
    fn pathStart(uri: []const u8) ?usize {
        const colon = std.mem.indexOfScalar(u8, uri, ':') orelse return null;
        return if (colon > 0 and std.mem.startsWith(u8, uri[colon..], "://")) colon + 3 else null;
    }

    fn wrap(ns: *const Namespace, comptime kind: Kind, arena: Allocator, item: *Component(kind)) Allocator.Error!void {
        const Call = struct {
            ns: *const Namespace,
            inner: components.Handler(kind),
            id: []const u8,

            pub fn run(call: *const @This(), ctx: *Context, given: kind.Params()) anyerror!kind.Reply() {
                var params = given;
                switch (kind) {
                    .tool, .prompt => params.name = call.id,
                    .resource, .template => params.uri = try call.ns.remove(kind, ctx.arena, given.uri) orelse given.uri,
                }
                var reply = try call.inner.run(ctx, params);
                switch (kind) {
                    .tool => if (reply == .complete) {
                        reply.complete.content = try call.ns.links(ctx.arena, reply.complete.content);
                    },
                    .prompt => {
                        const messages = try ctx.arena.dupe(schema.PromptMessage, reply.messages);
                        for (messages) |*message| message.content = try call.ns.link(ctx.arena, message.content);
                        reply.messages = messages;
                    },
                    .resource, .template => {
                        const contents = try ctx.arena.dupe(schema.ResourceContents, reply.contents);
                        for (contents) |*content| switch (content.*) {
                            inline else => |*c| if (eql(u8, c.uri, params.uri)) {
                                c.uri = given.uri;
                            },
                        };
                        reply.contents = contents;
                    },
                }
                return reply;
            }
        };
        const call = try arena.create(Call);
        call.* = .{ .ns = ns, .inner = item.handler, .id = item.id() };
        item.handler = .of(call);
        item.setId(try ns.add(kind, arena, item.id()));
    }

    fn links(ns: *const Namespace, arena: Allocator, content: []const schema.Content) Allocator.Error![]const schema.Content {
        for (content) |c| {
            if (c == .resource_link) break;
        } else return content;
        const out = try arena.dupe(schema.Content, content);
        for (out) |*c| c.* = try ns.link(arena, c.*);
        return out;
    }

    fn link(ns: *const Namespace, arena: Allocator, content: schema.Content) Allocator.Error!schema.Content {
        var out = content;
        if (out == .resource_link) out.resource_link.uri = try ns.add(.resource, arena, out.resource_link.uri);
        return out;
    }
};

/// Gives tools other names. A tool's old name no longer finds it.
pub const Rename = struct {
    names: []const Pair,

    pub const Pair = struct { from: []const u8, to: []const u8 };

    pub fn changeTool(r: *const Rename, ctx: *Context, tool: components.Tool) Allocator.Error!?components.Tool {
        var out = tool;
        for (r.names) |pair| if (eql(u8, pair.from, tool.info.name)) {
            try rename(ctx.arena, &out, pair.to);
            break;
        };
        return out;
    }

    pub fn originals(r: *const Rename, kind: Kind, arena: Allocator, id: []const u8) Allocator.Error![]const []const u8 {
        var out: std.ArrayList([]const u8) = .empty;
        if (kind == .tool) for (r.names) |pair| if (eql(u8, pair.to, id)) try out.append(arena, pair.from);
        try out.append(arena, id);
        return out.items;
    }

    fn rename(arena: Allocator, tool: *components.Tool, name: []const u8) Allocator.Error!void {
        const Call = struct {
            inner: components.Handler(.tool),
            name: []const u8,

            pub fn run(call: *const @This(), ctx: *Context, given: schema.CallToolParams) anyerror!mcp.ToolOutcome {
                var params = given;
                params.name = call.name;
                return call.inner.run(ctx, params);
            }
        };
        const call = try arena.create(Call);
        call.* = .{ .inner = tool.handler, .name = tool.info.name };
        tool.handler = .of(call);
        tool.info.name = name;
    }
};

/// Which components a rule is about: those that fit everything given. With
/// nothing given it is about none.
pub const Selector = struct {
    /// Names, or the URIs of resources and templates.
    names: ?[]const []const u8 = null,
    /// Exactly these: one without a version is not any version of it.
    keys: ?[]const components.Key = null,
    /// Any one of these.
    tags: ?[]const []const u8 = null,
    /// Only components with a version in this range.
    version: ?Version.Range = null,
    kinds: ?[]const Kind = null,
    /// Every component, whatever else is given.
    all: bool = false,

    /// Whether nothing was given to pick by.
    pub fn picksNothing(s: Selector) bool {
        return !s.all and s.names == null and s.keys == null and s.tags == null and s.version == null and s.kinds == null;
    }

    /// Whether there could be a component of `kind` that it matches.
    pub fn mayPick(s: Selector, kind: Kind) bool {
        if (s.all) return true;
        if (s.picksNothing()) return false;
        if (s.kinds) |kinds| if (std.mem.indexOfScalar(Kind, kinds, kind) == null) return false;
        const keys = s.keys orelse return true;
        for (keys) |key| if (key.kind == kind) return true;
        return false;
    }

    pub fn matches(s: Selector, comptime kind: Kind, c: *const Component(kind)) bool {
        if (s.all) return true;
        if (s.picksNothing()) return false;
        if (s.kinds) |kinds| if (std.mem.indexOfScalar(Kind, kinds, kind) == null) return false;
        if (s.names) |names| if (!contains(names, c.id()) and !contains(names, c.info.name)) return false;
        if (s.keys) |keys| for (keys) |key| {
            if (key.eql(c.key())) break;
        } else return false;
        if (s.version) |range| if (!range.matches(c.version, false)) return false;
        if (s.tags) |tags| for (tags) |tag| {
            if (c.hasTag(tag)) break;
        } else return false;
        return true;
    }

    /// Whether both are written alike, and so match the same components.
    fn same(a: Selector, b: Selector) bool {
        if (a.all or b.all) return a.all == b.all;
        return sameList([]const u8, a.names, b.names) and
            sameList(components.Key, a.keys, b.keys) and
            sameList([]const u8, a.tags, b.tags) and
            sameList(Kind, a.kinds, b.kinds) and
            (a.version == null) == (b.version == null) and
            (a.version == null or a.version.?.eql(b.version.?));
    }

    fn sameList(comptime T: type, a: ?[]const T, b: ?[]const T) bool {
        const x = a orelse return b == null;
        const y = b orelse return false;
        if (x.len != y.len) return false;
        for (x, y) |i, j| if (!switch (T) {
            []const u8 => eql(u8, i, j),
            components.Key => i.eql(j),
            else => i == j,
        }) return false;
        return true;
    }

    fn contains(list: []const []const u8, text: []const u8) bool {
        for (list) |item| if (eql(u8, item, text)) return true;
        return false;
    }

    fn copy(s: Selector, arena: Allocator) Allocator.Error!Selector {
        var out = s;
        inline for (.{ "names", "tags" }) |field| if (@field(s, field)) |list| {
            const owned = try arena.alloc([]const u8, list.len);
            for (list, owned) |text, *o| o.* = try arena.dupe(u8, text);
            @field(out, field) = owned;
        };
        if (s.kinds) |kinds| out.kinds = try arena.dupe(Kind, kinds);
        if (s.keys) |keys| {
            const owned = try arena.alloc(components.Key, keys.len);
            for (keys, owned) |key, *o| o.* = try key.clone(arena);
            out.keys = owned;
        }
        if (s.version) |range| out.version = try range.clone(arena);
        return out;
    }
};

/// Shows and hides components. Of the rules that match one, the last wins;
/// one that no rule matches keeps what it had. Rules may be added while
/// requests are served.
pub const Visibility = struct {
    gpa: Allocator,
    lock: Io.Mutex = .init,
    rules: std.ArrayList(Kept) = .empty,
    changes: std.atomic.Value(u64) = .init(0),

    pub const Rule = struct { enabled: bool, of: Selector };

    const Kept = struct { rule: Rule, arena: std.heap.ArenaAllocator.State };

    pub fn init(gpa: Allocator) Visibility {
        return .{ .gpa = gpa };
    }

    pub fn deinit(v: *Visibility) void {
        for (v.rules.items) |kept| kept.arena.promote(v.gpa).deinit();
        v.rules.deinit(v.gpa);
        v.* = undefined;
    }

    /// Adds `rules` at the end, together. They are copied. Those before them
    /// that no longer decide anything go, so that turning one thing on and
    /// off again does not add up.
    pub fn add(v: *Visibility, io: Io, rules: []const Rule) Allocator.Error!void {
        v.lock.lockUncancelable(io);
        defer v.lock.unlock(io);
        const before = v.rules.items.len;
        try v.rules.ensureUnusedCapacity(v.gpa, rules.len);
        errdefer {
            for (v.rules.items[before..]) |kept| kept.arena.promote(v.gpa).deinit();
            v.rules.shrinkRetainingCapacity(before);
        }
        for (rules) |rule| {
            var arena: std.heap.ArenaAllocator = .init(v.gpa);
            errdefer arena.deinit();
            const of = try rule.of.copy(arena.allocator());
            v.rules.appendAssumeCapacity(.{ .rule = .{ .enabled = rule.enabled, .of = of }, .arena = arena.state });
        }
        v.dropOverruled();
        _ = v.changes.fetchAdd(1, .release);
    }

    /// Drops every rule that a later one overrules for all it matches.
    fn dropOverruled(v: *Visibility) void {
        const all = v.rules.items;
        var kept: usize = 0;
        for (all, 0..) |one, i| {
            const overruled = for (all[i + 1 ..]) |later| {
                if (later.rule.of.all or later.rule.of.same(one.rule.of)) break true;
            } else false;
            if (overruled) {
                one.arena.promote(v.gpa).deinit();
            } else {
                all[kept] = one;
                kept += 1;
            }
        }
        v.rules.shrinkRetainingCapacity(kept);
    }

    pub fn generation(v: *const Visibility) u64 {
        return v.changes.load(.acquire);
    }

    pub fn changeComponent(v: *Visibility, comptime kind: Kind, ctx: *Context, item: Component(kind)) error{}!?Component(kind) {
        var out = item;
        v.apply(kind, ctx.io, (&out)[0..1]);
        return out;
    }

    pub fn originals(_: *const Visibility, _: Kind, arena: Allocator, id: []const u8) Allocator.Error![]const []const u8 {
        return arena.dupe([]const u8, &.{id});
    }

    /// Marks `items` as the rules have them, all by the same rules.
    pub fn apply(v: *Visibility, comptime kind: Kind, io: Io, items: []Component(kind)) void {
        v.lock.lockUncancelable(io);
        defer v.lock.unlock(io);
        for (items) |*item| v.mark(kind, item);
    }

    fn mark(v: *const Visibility, comptime kind: Kind, item: *Component(kind)) void {
        for (v.rules.items) |kept| if (kept.rule.of.matches(kind, item)) {
            item.enabled = kept.rule.enabled;
        };
    }
};

/// Shows only the versions in a range, as python FastMCP's `VersionFilter`:
/// `.{ .range = .{ .gte = .parse("2.0") } }`.
pub const VersionFilter = struct {
    range: Version.Range,
    /// Whether components without a version are shown.
    unversioned: bool = true,

    pub fn changeComponent(f: *const VersionFilter, comptime kind: Kind, _: *Context, item: Component(kind)) error{}!?Component(kind) {
        return if (f.range.matches(item.version, f.unversioned)) item else null;
    }

    pub fn originals(_: *const VersionFilter, _: Kind, arena: Allocator, id: []const u8) Allocator.Error![]const []const u8 {
        return arena.dupe([]const u8, &.{id});
    }
};

const testing = std.testing;

fn shownBy(v: *const Visibility, name: []const u8, tags: []const []const u8) bool {
    var tool: components.Tool = .{ .info = .{ .name = name, .inputSchema = .{ .raw = "{}" } }, .tags = tags, .handler = .{ .ptr = undefined, .runFn = undefined } };
    v.mark(.tool, &tool);
    return tool.enabled;
}

test "turning things on and off does not add up, and the last rule still wins" {
    const io = testing.io;
    var v: Visibility = .init(testing.allocator);
    defer v.deinit();
    const internal: Selector = .{ .tags = &.{"internal"} };
    const add: Selector = .{ .names = &.{"add"} };
    for (0..100) |_| {
        try v.add(io, &.{.{ .enabled = false, .of = internal }});
        try testing.expect(!shownBy(&v, "add", &.{"internal"}));
        try v.add(io, &.{.{ .enabled = true, .of = add }});
        try testing.expect(shownBy(&v, "add", &.{"internal"}));
        try testing.expect(!shownBy(&v, "sub", &.{"internal"}));
        try v.add(io, &.{.{ .enabled = true, .of = internal }});
        try testing.expect(shownBy(&v, "sub", &.{"internal"}));
    }
    try testing.expectEqual(2, v.rules.items.len);
    try v.add(io, &.{ .{ .enabled = false, .of = .{ .all = true } }, .{ .enabled = true, .of = add } });
    try testing.expectEqual(2, v.rules.items.len);
    try testing.expect(shownBy(&v, "add", &.{}));
    try testing.expect(!shownBy(&v, "sub", &.{}));
}

test "rules that cannot all be added are not added" {
    const Run = struct {
        fn run(gpa: Allocator) !void {
            var v: Visibility = .init(gpa);
            defer v.deinit();
            try v.add(testing.io, &.{.{ .enabled = false, .of = .{ .names = &.{"add"} } }});
            v.add(testing.io, &.{
                .{ .enabled = true, .of = .{ .names = &.{"add"} } },
                .{ .enabled = false, .of = .{ .keys = &.{.{ .kind = .tool, .id = "sub", .version = .parse("1") }}, .version = .{ .gte = .parse("1") }, .kinds = &.{.tool} } },
            }) catch |err| {
                try testing.expect(!shownBy(&v, "add", &.{}));
                try testing.expectEqual(1, v.generation());
                return err;
            };
            try testing.expect(shownBy(&v, "add", &.{}));
        }
    };
    try testing.checkAllAllocationFailures(testing.allocator, Run.run, .{});
}

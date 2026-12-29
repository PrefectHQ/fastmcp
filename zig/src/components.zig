//! Tools, resources, resource templates and prompts as values: what clients
//! are told about each, what the server knows beyond that (version, tags,
//! whether it is shown), and how to run it. Middleware, providers and
//! transforms all pass these around; a list becomes what the protocol sends
//! only at the very end.

const std = @import("std");
const json = std.json;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const mcp = @import("mcp");
const schema = mcp.schema;
const Version = @import("Version.zig");
const Context = @import("Context.zig");
const Check = @import("access.zig").Check;
const SkillFile = @import("catalog.zig").SkillFile;

pub const Kind = enum {
    tool,
    resource,
    template,
    prompt,

    /// What clients are told about one, as `mcp` sends it.
    pub fn Info(comptime kind: Kind) type {
        return switch (kind) {
            .tool => schema.Tool,
            .resource => schema.Resource,
            .template => schema.ResourceTemplate,
            .prompt => schema.Prompt,
        };
    }

    /// What running one takes. A template is read by a URI it matches.
    pub fn Params(comptime kind: Kind) type {
        return switch (kind) {
            .tool => schema.CallToolParams,
            .resource, .template => schema.ReadResourceParams,
            .prompt => schema.GetPromptParams,
        };
    }

    /// What running one gives.
    pub fn Reply(comptime kind: Kind) type {
        return switch (kind) {
            .tool => mcp.ToolOutcome,
            .resource, .template => schema.ReadResourceResult,
            .prompt => schema.GetPromptResult,
        };
    }

    /// The field of `Info` that names one to clients.
    fn idField(comptime kind: Kind) []const u8 {
        return switch (kind) {
            .tool, .prompt => "name",
            .resource => "uri",
            .template => "uriTemplate",
        };
    }
};

pub const Tool = Component(.tool);
pub const Resource = Component(.resource);
pub const Template = Component(.template);
pub const Prompt = Component(.prompt);

/// Runs a component. `ptr` and what it points at outlive the request.
pub fn Handler(comptime kind: Kind) type {
    return struct {
        ptr: *anyopaque,
        runFn: *const fn (ptr: *anyopaque, ctx: *Context, params: kind.Params()) anyerror!kind.Reply(),

        pub fn run(h: @This(), ctx: *Context, params: kind.Params()) anyerror!kind.Reply() {
            return h.runFn(h.ptr, ctx, params);
        }

        /// The handler that calls `ptr.run(ctx, params)`.
        pub fn of(ptr: anytype) @This() {
            const P = @TypeOf(ptr);
            return .{ .ptr = @ptrCast(@constCast(ptr)), .runFn = struct {
                fn run(p: *anyopaque, ctx: *Context, params: kind.Params()) anyerror!kind.Reply() {
                    return @as(P, @ptrCast(@alignCast(p))).run(ctx, params);
                }
            }.run };
        }
    };
}

/// What tells one component from another. In text it is `tool:add@1.0`, as
/// python FastMCP writes it: the kind, the name or URI, and the version after
/// an `@` that is always there.
pub const Key = struct {
    kind: Kind,
    /// The name, or the URI of a resource or template.
    id: []const u8,
    version: ?Version = null,

    /// Null when `text` is no key. The key borrows it.
    pub fn parse(text: []const u8) ?Key {
        const colon = std.mem.indexOfScalar(u8, text, ':') orelse return null;
        const at = std.mem.lastIndexOfScalar(u8, text, '@') orelse return null;
        if (at < colon) return null;
        const version = text[at + 1 ..];
        return .{
            .kind = std.meta.stringToEnum(Kind, text[0..colon]) orelse return null,
            .id = text[colon + 1 .. at],
            .version = if (version.len > 0) .parse(version) else null,
        };
    }

    pub fn format(key: Key, w: *std.Io.Writer) std.Io.Writer.Error!void {
        try w.print("{t}:{s}@", .{ key.kind, key.id });
        if (key.version) |v| try w.writeAll(v.text);
    }

    pub fn eql(a: Key, b: Key) bool {
        return a.kind == b.kind and std.mem.eql(u8, a.id, b.id) and Version.same(a.version, b.version);
    }

    pub fn clone(key: Key, arena: Allocator) Allocator.Error!Key {
        return .{ .kind = key.kind, .id = try arena.dupe(u8, key.id), .version = if (key.version) |v| try v.clone(arena) else null };
    }
};

/// One tool, resource, resource template or prompt.
pub fn Component(comptime component_kind: Kind) type {
    return struct {
        const Self = @This();
        pub const kind = component_kind;

        /// What clients are told, except `_meta.fastmcp`, which is filled in
        /// from the fields below.
        info: kind.Info(),
        /// Several versions of one component may exist side by side: lists
        /// show the highest, and a request may name another.
        version: ?Version = null,
        tags: []const []const u8 = &.{},
        /// A component that is not enabled is neither listed nor found.
        enabled: bool = true,
        /// Who may see and use it: whoever passes all of these.
        auth: []const Check = &.{},
        /// Set on one whose `auth` the caller did not pass, whatever a
        /// transform makes of it.
        refused: bool = false,
        /// Set on a resource that is a file of a skill, which is how
        /// `skills/list` finds it.
        skill: if (kind == .resource) ?SkillFile else void = if (kind == .resource) null else {},
        handler: Handler(kind),

        /// The name or URI clients use.
        pub fn id(c: *const Self) []const u8 {
            return @field(c.info, kind.idField());
        }

        pub fn setId(c: *Self, value: []const u8) void {
            @field(c.info, kind.idField()) = value;
        }

        /// Borrows the name and version.
        pub fn key(c: *const Self) Key {
            return .{ .kind = kind, .id = c.id(), .version = c.version };
        }

        pub fn hasTag(c: *const Self, tag: []const u8) bool {
            for (c.tags) |t| if (eql(u8, t, tag)) return true;
            return false;
        }

        /// Whether a request for `wanted` is for this: its name or URI, or
        /// for a template a URI that fits it.
        pub fn answers(c: *const Self, arena: Allocator, wanted: []const u8) Allocator.Error!bool {
            if (kind != .template) return eql(u8, c.id(), wanted);
            return try matchTemplate(arena, c.id(), wanted) != null;
        }

        /// What clients see: a title for a tool without one, and tags and
        /// version in `_meta.fastmcp`, as python FastMCP sends them.
        pub fn wire(c: *const Self, arena: Allocator, all_versions: []const []const u8) Allocator.Error!kind.Info() {
            var info = c.info;
            if (kind == .tool and info.title == null) info.title = try titleOf(arena, info.name);

            var meta = try c.metaObject(arena);
            var fastmcp: json.ObjectMap = .empty;
            if (meta.get("fastmcp")) |given| if (given == .object) {
                // Names that start with `_` are python's notes to itself.
                var it = given.object.iterator();
                while (it.next()) |e| if (!std.mem.startsWith(u8, e.key_ptr.*, "_"))
                    try fastmcp.put(arena, e.key_ptr.*, e.value_ptr.*);
            };
            const sorted = try arena.dupe([]const u8, c.tags);
            std.mem.sort([]const u8, sorted, {}, lessThan);
            try fastmcp.put(arena, "tags", try strings(arena, sorted));
            if (c.version) |v| try fastmcp.put(arena, "version", .{ .string = v.text });
            if (all_versions.len > 0) try fastmcp.put(arena, "versions", try strings(arena, all_versions));
            try meta.put(arena, "fastmcp", .{ .object = fastmcp });
            info._meta = .{ .value = .{ .object = meta } };
            return info;
        }

        /// A copy that shares nothing with `c` but what `handler` and checks
        /// of one's own point at.
        pub fn clone(c: *const Self, arena: Allocator) Allocator.Error!Self {
            const checks = try arena.alloc(Check, c.auth.len);
            for (c.auth, checks) |from, *to| to.* = try from.clone(arena);
            return .{
                .info = try copy(kind.Info(), arena, c.info),
                .version = if (c.version) |v| try v.clone(arena) else null,
                .tags = try copy([]const []const u8, arena, c.tags),
                .enabled = c.enabled,
                .auth = checks,
                .refused = c.refused,
                .skill = if (kind == .resource) try copy(?SkillFile, arena, c.skill) else {},
                .handler = c.handler,
            };
        }

        /// A copy of the component's own `_meta`.
        pub fn metaObject(c: *const Self, arena: Allocator) Allocator.Error!json.ObjectMap {
            const given = c.info._meta orelse return .empty;
            const value = switch (given) {
                .value => |v| v,
                .raw => |text| json.parseFromSliceLeaky(json.Value, arena, text, .{}) catch |err| switch (err) {
                    error.OutOfMemory => |e| return e,
                    else => return .empty,
                },
            };
            return if (value == .object) value.object.clone(arena) else .empty;
        }
    };
}

/// `value` with everything it points at copied into `arena`.
pub fn copy(comptime T: type, arena: Allocator, value: T) Allocator.Error!T {
    if (T == json.Value) return copyJson(arena, value);
    switch (@typeInfo(T)) {
        .optional => |o| return if (value) |v| try copy(o.child, arena, v) else null,
        .pointer => |p| {
            comptime std.debug.assert(p.size == .slice);
            if (p.child == u8) return arena.dupe(u8, value);
            const out = try arena.alloc(p.child, value.len);
            for (value, out) |from, *to| to.* = try copy(p.child, arena, from);
            return out;
        },
        .@"struct" => |s| {
            var out: T = undefined;
            inline for (s.field_names, s.field_types) |name, F| @field(out, name) = try copy(F, arena, @field(value, name));
            return out;
        },
        .@"union" => switch (value) {
            inline else => |v, tag| return @unionInit(T, @tagName(tag), try copy(@TypeOf(v), arena, v)),
        },
        .int, .float, .bool, .@"enum", .void => return value,
        else => comptime unreachable,
    }
}

fn copyJson(arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    switch (value) {
        .null, .bool, .integer, .float => return value,
        .number_string => |text| return .{ .number_string = try arena.dupe(u8, text) },
        .string => |text| return .{ .string = try arena.dupe(u8, text) },
        .array => |from| {
            var to: json.Array = try .initCapacity(arena, from.items.len);
            for (from.items) |item| to.appendAssumeCapacity(try copyJson(arena, item));
            return .{ .array = to };
        },
        .object => |from| {
            var to: json.ObjectMap = .empty;
            try to.ensureTotalCapacity(arena, from.count());
            for (from.keys(), from.values()) |name, item| to.putAssumeCapacity(try arena.dupe(u8, name), try copyJson(arena, item));
            return .{ .object = to };
        },
    }
}

/// Refuses, at compile time, components that clients could not tell apart:
/// the same name and version twice, or one name with and without a version.
pub fn checkKeys(comptime kind: Kind, comptime items: []const Component(kind)) void {
    for (items, 0..) |a, i| {
        if (a.version) |v| if (std.mem.indexOfScalar(u8, v.text, '@') != null)
            @compileError(@tagName(kind) ++ " " ++ a.id() ++ ": a version cannot contain @");
        for (items[0..i]) |b| if (eql(u8, a.id(), b.id())) {
            if (a.key().eql(b.key())) @compileError("two of the app's " ++ @tagName(kind) ++ "s are " ++ a.id() ++ "; give each its own .version");
            if ((a.version == null) != (b.version == null)) @compileError(@tagName(kind) ++ " " ++ a.id() ++ " has a .version on one method and none on another");
        };
    }
}

/// The cursor for the page that starts at `offset`, as python FastMCP
/// writes it.
pub fn cursorAt(arena: Allocator, offset: usize) Allocator.Error![]const u8 {
    const text = try std.fmt.allocPrint(arena, "{{\"o\": {d}}}", .{offset});
    const encoder = std.base64.url_safe.Encoder;
    return encoder.encode(try arena.alloc(u8, encoder.calcSize(text.len)), text);
}

/// Where the page of `cursor` starts, or null when it is not a cursor.
pub fn offsetOf(arena: Allocator, cursor: []const u8) Allocator.Error!?usize {
    const decoder = std.base64.url_safe.Decoder;
    const text = try arena.alloc(u8, decoder.calcSizeForSlice(cursor) catch return null);
    decoder.decode(text, cursor) catch return null;
    const value = json.parseFromSliceLeaky(struct { o: usize }, arena, text, .{}) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        else => return null,
    };
    return value.o;
}

fn lessThan(_: void, a: []const u8, b: []const u8) bool {
    return std.mem.lessThan(u8, a, b);
}

fn strings(arena: Allocator, list: []const []const u8) Allocator.Error!json.Value {
    var array: json.Array = try .initCapacity(arena, list.len);
    for (list) |s| array.appendAssumeCapacity(.{ .string = s });
    return .{ .array = array };
}

/// The variables of `uri` as `template` reads them, or null when it does not
/// fit (or is no template).
pub fn matchTemplate(arena: Allocator, template: []const u8, uri: []const u8) Allocator.Error!?mcp.uri_template.Match {
    const parsed = mcp.uri_template.Template.parse(arena, template) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        error.InvalidTemplate => return null,
    };
    return parsed.match(arena, uri, .{}) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        else => null,
    };
}

/// The highest version among `items` that answers to `id` and fits `spec`.
/// Of two that are equal, the first.
pub fn highest(comptime kind: Kind, arena: Allocator, items: []const Component(kind), id: []const u8, spec: ?Version.Range) Allocator.Error!?Component(kind) {
    var best: ?*const Component(kind) = null;
    for (items) |*item| {
        if (spec) |s| if (!s.matches(item.version, true)) continue;
        if (best) |b| if (Version.orderStable(item.version, b.version) != .gt) continue;
        if (try item.answers(arena, id)) best = item;
    }
    return if (best) |b| b.* else null;
}

/// `items` as a list sends them: of each name or URI the highest version,
/// where the first of them stood, saying which versions there are.
pub fn listed(comptime kind: Kind, arena: Allocator, items: []const Component(kind)) Allocator.Error![]const kind.Info() {
    const Group = struct { best: *const Component(kind), versioned: bool, members: std.ArrayList(*const Component(kind)) };
    var groups: std.StringArrayHashMapUnmanaged(Group) = .empty;
    try groups.ensureTotalCapacity(arena, items.len);
    for (items) |*item| {
        const entry = groups.getOrPutAssumeCapacity(item.id());
        if (!entry.found_existing) {
            entry.value_ptr.* = .{ .best = item, .versioned = false, .members = .empty };
        } else if (Version.orderStable(item.version, entry.value_ptr.best.version) == .gt) {
            entry.value_ptr.best = item;
        }
        if (item.version != null) entry.value_ptr.versioned = true;
        try entry.value_ptr.members.append(arena, item);
    }
    const out = try arena.alloc(kind.Info(), groups.count());
    for (groups.values(), out) |group, *info| {
        info.* = try group.best.wire(arena, if (group.versioned) try versionsOf(kind, arena, group.members.items) else &.{});
    }
    return out;
}

/// Every version of one component, the highest first, with those a proxied
/// server said it has.
fn versionsOf(comptime kind: Kind, arena: Allocator, members: []const *const Component(kind)) Allocator.Error![]const []const u8 {
    var found: std.StringArrayHashMapUnmanaged(void) = .empty;
    for (members) |member| {
        if (member.version) |v| try found.put(arena, v.text, {});
        const meta = try member.metaObject(arena);
        const fastmcp = meta.get("fastmcp") orelse continue;
        if (fastmcp != .object) continue;
        const advertised = fastmcp.object.get("versions") orelse continue;
        if (advertised != .array) continue;
        for (advertised.array.items) |v| if (v == .string) try found.put(arena, v.string, {});
    }
    const all = try arena.dupe([]const u8, found.keys());
    std.mem.sort([]const u8, all, {}, struct {
        fn higher(_: void, a: []const u8, b: []const u8) bool {
            return Version.orderStable(.parse(a), .parse(b)) == .gt;
        }
    }.higher);
    return all;
}

/// A display title from a tool's name, as python FastMCP derives one
/// (`name.replace("_", " ").replace("-", " ").title()`): some clients drop a
/// tool with no title instead of falling back to its name.
pub fn titleOf(arena: Allocator, name: []const u8) Allocator.Error![]const u8 {
    const out = try arena.alloc(u8, name.len);
    var after_letter = false;
    for (name, out) |c, *o| {
        const ch = if (c == '_' or c == '-') ' ' else c;
        o.* = if (!std.ascii.isAlphabetic(ch)) ch else if (after_letter) std.ascii.toLower(ch) else std.ascii.toUpper(ch);
        after_letter = std.ascii.isAlphabetic(ch);
    }
    return out;
}

test titleOf {
    var arena: std.heap.ArenaAllocator = .init(std.testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    try std.testing.expectEqualStrings("Add", try titleOf(a, "add"));
    try std.testing.expectEqualStrings("Search Notes", try titleOf(a, "search_notes"));
    try std.testing.expectEqualStrings("Get Http Status", try titleOf(a, "get-HTTP_status"));
    try std.testing.expectEqualStrings("V2Sync", try titleOf(a, "v2sync"));
}

test Key {
    const plain: Key = .{ .kind = .resource, .id = "mail://a@b" };
    const second: Key = .{ .kind = .resource, .id = "mail://a@b", .version = .parse("2") };
    var buffer: [64]u8 = undefined;
    for ([_]Key{ plain, second }, [_][]const u8{ "resource:mail://a@b@", "resource:mail://a@b@2" }) |key, text| {
        try std.testing.expectEqualStrings(text, try std.fmt.bufPrint(&buffer, "{f}", .{key}));
        try std.testing.expect(key.eql(Key.parse(text).?));
    }
    try std.testing.expect(!plain.eql(second));
    try std.testing.expect(!second.eql(Key.parse("tool:mail://a@b@2").?));
    for ([_][]const u8{ "", "tool", "tool:add", "tol:add@", "a@tool:add" }) |text| try std.testing.expectEqual(null, Key.parse(text));
}

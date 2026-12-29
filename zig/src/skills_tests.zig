//! Which skills each caller is told of, when servers mount, hide, shadow and
//! guard their files, held against what python FastMCP 4.2 answers
//! (`testdata/skills.json`, written by `testdata/skills.py`).

const std = @import("std");
const json = std.json;
const testing = std.testing;
const eql = std.mem.eql;
const fastmcp = @import("root.zig");
const mcp = fastmcp.mcp;
const Context = fastmcp.Context;
const Check = fastmcp.Check;
const Skill = fastmcp.Skill;
const Authorize = fastmcp.middleware.Authorize;
const Served = @import("access_tests.zig").Served;

const review = Skill.fromFiles("review", .{
    .@"SKILL.md" = "---\nname: review\ndescription: Review changes\n---\nRead notes.md.\n",
    .@"notes.md" = "line one\n",
});
const deploy = Skill.fromFiles("deploy", .{
    .@"SKILL.md" = "---\nname: deploy\ndescription: Ship it\nlicense: MIT\n---\nShip.\n",
    .@"refs/list.md" = "- tests\n",
});
const solo = Skill.fromFiles("solo", .{ .@"SKILL.md" = "---\nname: solo\ndescription: Alone\n---\nAlone.\n" });

/// Keeps `uri` from callers without `scope`.
const Only = struct {
    uri: []const u8,
    scope: []const u8,

    pub fn check(o: *const Only, ctx: *Context, subject: fastmcp.Subject) !bool {
        if (!eql(u8, subject.id(), o.uri)) return true;
        return (ctx.auth() orelse return false).hasScope(o.scope);
    }
};

fn only(comptime uri: []const u8, comptime scope: []const u8) []const Check {
    const o: Only = .{ .uri = uri, .scope = scope };
    return &.{.with(&o)};
}

/// A server with nothing but skills.
fn Kid(comptime skills: []const Skill, comptime checks: []const Check, comptime off: []const fastmcp.Key) type {
    return struct {
        guard: Authorize = .{ .checks = checks },
        const Server = fastmcp.Server(@This(), .{
            .name = "kid",
            .version = "0",
            .skills = skills,
            .middleware = .{"guard"},
            .visibility = &.{fastmcp.transforms.Visibility.Rule{ .enabled = false, .of = .{ .keys = off } }},
        });
    };
}

const Pair = Kid(&.{ review, deploy }, &.{}, &.{});
const Other = Kid(&.{ review, solo }, &.{}, &.{});

/// `one` and `two` mounted side by side.
fn Both(comptime One: type, comptime one: anytype, comptime Two: type, comptime checks: []const Check, comptime skills: []const Skill, comptime page_size: ?usize) type {
    return struct {
        one: One = .{},
        two: Two = .{},
        guard: Authorize = .{ .checks = checks },
        const Server = fastmcp.Server(@This(), .{
            .name = "top",
            .version = "0",
            .skills = skills,
            .middleware = .{"guard"},
            .list_page_size = page_size,
            .mount = .{ .one = one, .two = .{ .server = Two.Server } },
        });
    };
}
const None = Kid(&.{}, &.{}, &.{});

fn Over(comptime auth: []const Check) type {
    return struct {
        kid: Pair = .{},
        pub fn other() []const u8 {
            return "other bytes";
        }
        const Server = fastmcp.Server(@This(), .{
            .name = "top",
            .version = "0",
            .resources = .{ .other = .{ .uri = "skill://review/notes.md", .auth = auth } },
            .mount = .{ .kid = .{ .server = Pair.Server } },
        });
    };
}

const servers = .{
    .own = Kid(&.{ review, deploy }, only("skill://review/notes.md", "write"), &.{}),
    .flat = Both(Pair, .{ .server = Pair.Server }, None, &.{}, &.{}, null),
    .nested = blk: {
        const R = Kid(&.{review}, &.{}, &.{});
        const Middle = Both(R, .{ .server = R.Server, .namespace = "team" }, None, &.{}, &.{}, null);
        break :blk Both(Middle, .{ .server = Middle.Server, .namespace = "org" }, None, &.{}, &.{solo}, null);
    },
    .guarded = Both(Pair, .{ .server = Pair.Server, .namespace = "team" }, None, only("skill://team/review/notes.md", "write"), &.{}, null),
    .within = blk: {
        const K = Kid(&.{ review, deploy }, only("skill://deploy/refs/list.md", "read"), &.{});
        break :blk Both(K, .{ .server = K.Server, .namespace = "team" }, None, &.{}, &.{}, null);
    },
    .shadow = Over(&.{}),
    .hidden = Over(&.{.{ .scopes = &.{"admin"} }}),
    .collide = Both(Pair, .{ .server = Pair.Server }, Other, &.{}, &.{}, null),
    .deeper = blk: {
        const Middle = Both(Pair, .{ .server = Pair.Server }, Other, &.{}, &.{}, null);
        break :blk Both(Middle, .{ .server = Middle.Server, .namespace = "in" }, None, &.{}, &.{}, null);
    },
    .veiled = Both(Pair, .{ .server = Pair.Server }, Kid(&.{ review, solo }, only("skill://review/SKILL.md", "admin"), &.{}), &.{}, &.{}, null),
    .moved = blk: {
        const R = Kid(&.{review}, &.{}, &.{});
        break :blk Both(R, .{ .server = R.Server }, None, &.{}, &.{solo}, null);
    },
    .off = blk: {
        const K = Kid(&.{ review, deploy, solo }, &.{}, &.{});
        break :blk struct {
            kid: K = .{},
            const Server = fastmcp.Server(@This(), .{
                .name = "top",
                .version = "0",
                .mount = .{ .kid = .{ .server = K.Server, .namespace = "team" } },
                .visibility = &.{fastmcp.transforms.Visibility.Rule{ .enabled = false, .of = .{ .keys = &.{.{ .kind = .resource, .id = "skill://team/deploy/refs/list.md" }} } }},
            });
        };
    },
    .off_within = blk: {
        const K = Kid(&.{ review, deploy, solo }, &.{}, &.{.{ .kind = .resource, .id = "skill://review/SKILL.md" }});
        break :blk Both(K, .{ .server = K.Server }, None, &.{}, &.{}, null);
    },
    .off_twin = blk: {
        const K = Kid(&.{ review, solo }, &.{}, &.{.{ .kind = .resource, .id = "skill://review/SKILL.md" }});
        const Middle = Both(Pair, .{ .server = Pair.Server }, K, &.{}, &.{}, null);
        break :blk Both(Middle, .{ .server = Middle.Server }, None, &.{}, &.{}, null);
    },
    .paged = Both(Pair, .{ .server = Pair.Server }, Kid(&.{solo}, &.{}, &.{}), &.{}, &.{}, 2),
};

fn same(a: json.Value, b: json.Value) bool {
    if (std.meta.activeTag(a) != std.meta.activeTag(b)) return false;
    switch (a) {
        .object => |o| {
            if (o.count() != b.object.count()) return false;
            for (o.keys(), o.values()) |key, value| if (!same(value, b.object.get(key) orelse return false)) return false;
            return true;
        },
        .array => |list| {
            if (list.items.len != b.array.items.len) return false;
            for (list.items, b.array.items) |x, y| if (!same(x, y)) return false;
            return true;
        },
        .string => |s| return eql(u8, s, b.string),
        .integer => |i| return i == b.integer,
        .bool => |x| return x == b.bool,
        .null => return true,
        else => return false,
    }
}

const Case = struct { s: []const u8, t: []const u8, m: []const u8, p: json.Value, a: json.Value };
const all: fastmcp.transforms.Namespace = .{ .prefix = "all" };

test "callers are told of the skills that python tells them of" {
    testing.log_level = .err;
    defer testing.log_level = .warn;
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const cases = try json.parseFromSliceLeaky([]const Case, a, @embedFile("testdata/skills.json"), .{});
    var ran: usize = 0;
    var wrong: usize = 0;
    inline for (@typeInfo(@TypeOf(servers)).@"struct".field_names) |name| {
        const Top = @field(servers, name);
        var app: Top = .{};
        var served: Served(Top.Server) = undefined;
        try served.start(a, &app);
        defer served.stop();
        if (comptime eql(u8, name, "moved")) try served.server.addTransform(.of(&all));
        for (cases) |case| {
            if (!eql(u8, case.s, name)) continue;
            var request: std.heap.ArenaAllocator = .init(testing.allocator);
            defer request.deinit();
            const answer = try served.ask(request.allocator(), case.t, case.m, case.p, null);
            ran += 1;
            var got = answer.get("result") orelse json.Value{ .object = answer };
            if (got == .object) for ([_][]const u8{ "_meta", "jsonrpc", "id" }) |key| {
                _ = got.object.orderedRemove(key);
            };
            if (same(case.a, got)) continue;
            // `mcp` turns down what cannot be a skill's URI, in its own words.
            if (eql(u8, case.m, "skills/get") and mcp.skills.rootOf(case.p.object.get("uri").?.string) == null) {
                try testing.expectEqual(case.a.object.get("error").?.object.get("code").?.integer, got.object.get("error").?.object.get("code").?.integer);
                continue;
            }
            wrong += 1;
            std.debug.print("{s} {s} {s} {f}\n  python: {f}\n  zig:    {f}\n", .{ name, case.t, case.m, json.fmt(case.p, .{}), json.fmt(case.a, .{}), json.fmt(got, .{}) });
        }
    }
    try testing.expectEqual(cases.len, ran);
    try testing.expectEqual(0, wrong);
}

const Harness = fastmcp.testing.Harness;

/// Its skills are made for each request, one of them unlisted.
const Loader = struct {
    loads: usize = 0,

    pub fn load(app: *Loader, _: *Context, catalog: *fastmcp.skills.Catalog) !void {
        app.loads += 1;
        try catalog.add(.{ .path = "ops/daily", .files = &.{
            .{ .path = "SKILL.md", .content = "---\nname: daily\ndescription: Each day\n---\n" },
            .{ .path = "my refs/a.md", .content = "a" },
        } });
        try catalog.add(.{ .path = "ops/quiet", .listed = false, .files = &.{
            .{ .path = "SKILL.md", .content = "---\nname: quiet\ndescription: Not told of\n---\n" },
            .{ .path = "refs/b.md", .content = "b" },
        } });
    }

    const Server = fastmcp.Server(Loader, .{ .name = "loader", .version = "0", .load_skills = "load" });
};

/// Has no skills of its own.
const Bare = struct {
    pub fn ping() void {}
    const Server = fastmcp.Server(Bare, .{
        .name = "bare",
        .version = "0",
        .tools = .{ .ping = .{} },
        .skill_options = .{ .directory_read = true },
    });
};

fn directory(h: anytype, a: std.mem.Allocator, uri: []const u8) ![]const u8 {
    const reply = try mcp.skills.readDirectory(&h.client, a, uri, null);
    if (reply == .failure) return reply.failure.message;
    var out: std.ArrayList(u8) = .empty;
    for (reply.result.get("resources").?.array.items) |item| try out.print(a, "{s}={s};", .{ item.object.get("uri").?.string, item.object.get("name").?.string });
    return out.items;
}

fn offered(h: anytype, a: std.mem.Allocator) !bool {
    const capabilities = (try h.client.connect(a)).result.get("capabilities").?.object;
    const extensions = capabilities.get("extensions") orelse return false;
    return extensions.object.contains(mcp.skills.extension_id);
}

test "a server offers skills once one that has some is mounted on it" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var bare: Bare = .{};
    {
        var h: Harness(Bare.Server) = undefined;
        try h.start(testing.io, testing.allocator, &bare);
        defer h.stop();
        try testing.expect(!try offered(&h, a));
    }
    var app: Loader = .{};
    var kid: Loader.Server = undefined;
    try kid.init(testing.io, testing.allocator, &app);
    defer kid.deinit();
    var h: Harness(Bare.Server) = undefined;
    try h.start(testing.io, testing.allocator, &bare);
    defer h.stop();
    try h.server.mount(&kid, .{ .namespace = "team" });
    try testing.expect(try offered(&h, a));

    app.loads = 0;
    const listing = (try mcp.skills.list(&h.client, a)).skills;
    try testing.expectEqual(1, app.loads);
    try testing.expectEqual(1, listing.len);
    try testing.expectEqualStrings("skill://team/ops/daily/SKILL.md", listing[0].uri);
    _ = (try mcp.skills.load(&h.client, a, listing[0])).loaded;
    const quiet = (try mcp.skills.get(&h.client, a, "skill://team/ops/quiet/SKILL.md")).skill;
    try testing.expectEqualStrings("quiet", quiet.name);

    try testing.expectEqualStrings("skill://team/ops/daily=daily;", try directory(&h, a, "skill://team/ops"));
    try testing.expectEqualStrings("skill://team/ops/daily/SKILL.md=daily;skill://team/ops/daily/my%20refs=my refs;", try directory(&h, a, "skill://team/ops/daily"));
    try testing.expectEqualStrings("skill://team/ops/daily/my%20refs/a.md=a.md;", try directory(&h, a, "skill://team/ops/daily/my%20refs"));
    try testing.expectEqualStrings("skill://team/ops/quiet/refs/b.md=b.md;", try directory(&h, a, "skill://team/ops/quiet/refs"));
    try testing.expectEqualStrings("Not a directory", try directory(&h, a, "skill://team/ops/daily/SKILL.md"));
    try testing.expectEqualStrings("Resource not found", try directory(&h, a, "skill://ops"));

    // A directory has no more than the caller may read.
    try h.server.disable(testing.io, .{ .keys = &.{.{ .kind = .resource, .id = "skill://team/ops/quiet/refs/b.md" }} });
    try testing.expectEqualStrings("Resource not found", try directory(&h, a, "skill://team/ops/quiet/refs"));
}

const Keeping = struct {
    app: Loader = .{},
    cache: fastmcp.middleware.ResponseCache,

    const Server = fastmcp.Server(Keeping, .{
        .name = "keeping",
        .version = "0",
        .mount = .{ .app = .{ .server = Loader.Server } },
        .middleware = .{"cache"},
    });
};

test "a cached resource list does not hide skills" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var app: Keeping = .{ .cache = .init(testing.allocator, .{}) };
    defer app.cache.deinit();
    var h: Harness(Keeping.Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    for (0..2) |_| {
        _ = try h.client.listResources(a, null);
        try testing.expectEqual(1, (try mcp.skills.list(&h.client, a)).skills.len);
    }
    try testing.expectEqual(1, app.cache.statistics(.list_resources).hits);
}

/// One skill of one file, for those who pass `auth`.
const Single = struct {
    auth: []const Check = &.{},
    /// What its file is said to be in the list of files.
    told: []const u8 = digest,

    const digest = "sha256:" ++ &@as([64]u8, @splat('0'));

    pub fn servesSkills(_: *const Single) bool {
        return true;
    }

    pub fn listResources(s: *const Single, ctx: *Context, _: ?[]const u8) ![]const fastmcp.Resource {
        return ctx.arena.dupe(fastmcp.Resource, &.{.{
            .info = .{ .uri = "skill://one/SKILL.md", .name = "one" },
            .auth = s.auth,
            .skill = .{ .digest = digest, .size = 1, .skill = .{
                .frontmatter = "{\"name\":\"one\",\"description\":\"d\"}",
                .files = try ctx.arena.dupe(fastmcp.skills.SkillFile.Part, &.{.{ .path = "SKILL.md", .digest = s.told, .size = 1 }}),
            } },
            .handler = .{ .ptr = undefined, .runFn = unread },
        }});
    }

    fn unread(_: *anyopaque, _: *Context, _: mcp.schema.ReadResourceParams) anyerror!mcp.schema.ReadResourceResult {
        return error.Unread;
    }
};

const Singles = struct {
    open: Single = .{},
    kept: Single,
    const Server = fastmcp.Server(Singles, .{ .name = "singles", .version = "0", .mount = .{ .open = .{}, .kept = .{} } });
};
const OverSingles = struct {
    singles: Singles,
    const Server = fastmcp.Server(OverSingles, .{ .name = "over", .version = "0", .mount = .{ .singles = .{ .server = Singles.Server } } });
};

test "whether two skills collide does not depend on who asks" {
    testing.log_level = .err;
    defer testing.log_level = .warn;
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var app: OverSingles = .{ .singles = .{ .kept = .{ .auth = &.{.{ .scopes = &.{"admin"} }} } } };
    var served: Served(OverSingles.Server) = undefined;
    try served.start(a, &app);
    defer served.stop();
    for ([_][]const u8{ "none", "admin" }) |token| {
        const answer = try served.ask(a, token, "skills/list", .{ .object = .empty }, null);
        try testing.expectEqual(0, answer.get("result").?.object.get("skills").?.array.items.len);
    }
}

test "a skill whose file is not what it says is not offered" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    for ([_][]const u8{ Single.digest, "sha256:" ++ &@as([64]u8, @splat('1')) }, [_]usize{ 1, 0 }) |told, offers| {
        const single: Single = .{ .told = told };
        var bare: Bare = .{};
        var h: Harness(Bare.Server) = undefined;
        try h.start(testing.io, testing.allocator, &bare);
        defer h.stop();
        try h.server.addProvider(.of(&single), .{});
        try testing.expectEqual(offers, (try mcp.skills.list(&h.client, a)).skills.len);
    }
}

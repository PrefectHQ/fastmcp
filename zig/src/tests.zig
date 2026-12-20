//! Servers declared with `fastmcp.Server`, driven through the real protocol
//! in memory.

const std = @import("std");
const mcp = @import("mcp");
const fastmcp = @import("root.zig");
const testing_mod = @import("testing.zig");

const testing = std.testing;
const schema = mcp.schema;
const json = std.json;

const Notes = struct {
    calls: usize = 0,
    notes: std.ArrayList([]const u8) = .empty,
    gpa: std.mem.Allocator,

    pub fn add(app: *Notes, args: struct { a: i64, b: i64 }) i64 {
        app.calls += 1;
        return args.a + args.b;
    }

    pub fn greet(ctx: *fastmcp.Context, args: struct {
        name: []const u8,
        shout: bool = false,

        pub const json_schema = .{ .fields = .{ .name = .{ .description = "who to greet" } } };
    }) ![]const u8 {
        const text = try ctx.print("hello, {s}", .{args.name});
        if (args.shout) for (text) |*c| {
            c.* = std.ascii.toUpper(c.*);
        };
        return text;
    }

    pub fn remember(app: *Notes, ctx: *fastmcp.Context, args: struct { text: []const u8 }) !struct { count: usize } {
        if (args.text.len == 0) return ctx.fail("nothing to remember", .{});
        try app.notes.append(app.gpa, try app.gpa.dupe(u8, args.text));
        return .{ .count = app.notes.items.len };
    }

    pub fn whoami(ctx: *fastmcp.Context) []const u8 {
        return ctx.header("x-actor") orelse "nobody";
    }

    pub fn explode() !void {
        return error.DiskOnFire;
    }

    pub fn readme() []const u8 {
        return "notes, kept in memory";
    }

    pub fn note(app: *Notes, ctx: *fastmcp.Context, args: struct { index: []const u8 }) ![]const u8 {
        const i = std.fmt.parseInt(usize, args.index, 10) catch return ctx.fail("not an index: {s}", .{args.index});
        if (i >= app.notes.items.len) return ctx.fail("no note {d}", .{i});
        return app.notes.items[i];
    }

    pub fn summarize(args: struct { topic: []const u8, tone: ?[]const u8 = null }) []const schema.PromptMessage {
        _ = args;
        return &summary;
    }

    const summary = [_]schema.PromptMessage{.{ .role = .user, .content = .{ .text = .{ .text = "summarize my notes" } } }};

    fn deinit(app: *Notes) void {
        for (app.notes.items) |n| app.gpa.free(n);
        app.notes.deinit(app.gpa);
    }
};

const NotesServer = fastmcp.Server(Notes, .{
    .name = "notes",
    .version = "0.1.0",
    .website_url = "https://example.test/notes",
    .icons = &[_]mcp.schema.Icon{.{ .src = "https://example.test/notes.png", .mimeType = "image/png" }},
    .instructions = "Keeps notes.",
    .tools = .{
        .add = .{ .description = "Add two integers.", .annotations = .{ .readOnlyHint = true } },
        .greet = .{ .description = "Say hello." },
        .remember = .{ .description = "Keep a note." },
        .whoami = .{},
        .explode = .{},
    },
    .resources = .{
        .readme = .{ .uri = "notes://readme", .description = "What this is." },
        .note = .{ .uri = "notes://note/{index}" },
    },
    .prompts = .{
        .summarize = .{ .description = "Summarize the notes." },
    },
});

const Fixture = struct {
    app: Notes,
    harness: testing_mod.Harness(NotesServer),
    arena: std.heap.ArenaAllocator,

    fn start(f: *Fixture) !void {
        f.app = .{ .gpa = testing.allocator };
        f.arena = .init(testing.allocator);
        try f.harness.start(testing.io, testing.allocator, &f.app);
    }

    fn stop(f: *Fixture) void {
        f.harness.stop();
        f.arena.deinit();
        f.app.deinit();
    }
};

fn object(value: json.Value) json.ObjectMap {
    return value.object;
}

test "tools list carries derived schemas" {
    var f: Fixture = undefined;
    try f.start();
    defer f.stop();
    const a = f.arena.allocator();
    const listed = (try f.harness.client.listTools(a, null)).result;
    const tools = listed.get("tools").?.array.items;
    try testing.expectEqual(@as(usize, 5), tools.len);
    // a list may depend on who asks: shared caching is opt-in.
    try testing.expectEqualStrings("private", listed.get("cacheScope").?.string);

    const add = tools[0].object;
    try testing.expectEqualStrings("add", add.get("name").?.string);
    try testing.expectEqualStrings("Add", add.get("title").?.string);
    const add_input = add.get("inputSchema").?.object;
    try testing.expectEqual(@as(usize, 2), add_input.get("required").?.array.items.len);
    const add_output = add.get("outputSchema").?.object;
    try testing.expect(add_output.get("x-fastmcp-wrap-result").?.bool);
    try testing.expect(add.get("annotations").?.object.get("readOnlyHint").?.bool);

    const greet = tools[1].object;
    const greet_output = greet.get("outputSchema").?.object;
    try testing.expectEqualStrings("string", greet_output.get("properties").?.object.get("result").?.object.get("type").?.string);
    try testing.expect(greet_output.get("x-fastmcp-wrap-result").?.bool);
    const name = greet.get("inputSchema").?.object.get("properties").?.object.get("name").?.object;
    try testing.expectEqualStrings("who to greet", name.get("description").?.string);
}

test "server metadata rides on serverInfo" {
    var f: Fixture = undefined;
    try f.start();
    defer f.stop();
    const a = f.arena.allocator();
    const discovered = (try f.harness.client.connect(a)).result;
    try testing.expectEqualStrings("private", discovered.get("cacheScope").?.string);
    const info = discovered.get("_meta").?.object.get("io.modelcontextprotocol/serverInfo").?.object;
    try testing.expectEqualStrings("https://example.test/notes", info.get("websiteUrl").?.string);
    try testing.expectEqualStrings("https://example.test/notes.png", info.get("icons").?.array.items[0].object.get("src").?.string);
}

test "calling tools" {
    var f: Fixture = undefined;
    try f.start();
    defer f.stop();
    const a = f.arena.allocator();

    const added = (try f.harness.call(a, "add", .{ .a = 2, .b = 40 })).result;
    try testing.expectEqual(@as(i64, 42), added.get("structuredContent").?.object.get("result").?.integer);
    // the text is the value; only structuredContent wraps it.
    try testing.expectEqualStrings("42", testing_mod.firstText(added).?);
    try testing.expectEqual(@as(usize, 1), f.app.calls);

    try testing.expectEqualStrings("HELLO, NATE", try f.harness.callText(a, "greet", .{ .name = "nate", .shout = true }));
    try testing.expectEqualStrings("hello, kai", try f.harness.callText(a, "greet", .{ .name = "kai" }));
    const greeted = (try f.harness.call(a, "greet", .{ .name = "kai" })).result;
    try testing.expectEqualStrings("hello, kai", greeted.get("structuredContent").?.object.get("result").?.string);

    const kept = (try f.harness.call(a, "remember", .{ .text = "bufo" })).result;
    try testing.expectEqual(@as(i64, 1), kept.get("structuredContent").?.object.get("count").?.integer);

    // stdio-like transport: no headers.
    try testing.expectEqualStrings("nobody", try f.harness.callText(a, "whoami", .{}));
}

test "failures: ctx.fail, stray errors and invalid arguments are isError; unknown tools are protocol errors" {
    var f: Fixture = undefined;
    try f.start();
    defer f.stop();
    const a = f.arena.allocator();

    const failed = (try f.harness.call(a, "remember", .{ .text = "" })).result;
    try testing.expect(failed.get("isError").?.bool);
    try testing.expectEqualStrings("nothing to remember", testing_mod.firstText(failed).?);

    const exploded = (try f.harness.call(a, "explode", .{})).result;
    try testing.expect(exploded.get("isError").?.bool);
    try testing.expectEqualStrings("Error calling tool 'explode': DiskOnFire", testing_mod.firstText(exploded).?);

    // Invalid arguments are a tool execution error the model can read, not a
    // protocol error.
    const invalid = (try f.harness.call(a, "add", .{ .a = "two", .b = 2 })).result;
    try testing.expect(invalid.get("isError").?.bool);
    try testing.expect(std.mem.indexOf(u8, testing_mod.firstText(invalid).?, "Invalid arguments for tool add") != null);

    switch (try f.harness.call(a, "nope", .{})) {
        .failure => |e| try testing.expectEqual(@as(i64, -32602), e.code),
        .result => return error.TestUnexpectedResult,
    }
}

test "resources and templates" {
    var f: Fixture = undefined;
    try f.start();
    defer f.stop();
    const a = f.arena.allocator();

    const listed = (try f.harness.client.listResources(a, null)).result;
    try testing.expectEqual(@as(usize, 1), listed.get("resources").?.array.items.len);

    const readme = (try f.harness.client.readResource(a, "notes://readme")).result;
    const contents = readme.get("contents").?.array.items[0].object;
    try testing.expectEqualStrings("notes, kept in memory", contents.get("text").?.string);
    try testing.expectEqualStrings("text/plain", contents.get("mimeType").?.string);

    _ = try f.harness.call(a, "remember", .{ .text = "first" });
    const first = (try f.harness.client.readResource(a, "notes://note/0")).result;
    try testing.expectEqualStrings("first", first.get("contents").?.array.items[0].object.get("text").?.string);

    switch (try f.harness.client.readResource(a, "notes://note/9")) {
        .failure => |e| try testing.expectEqualStrings("no note 9", e.message),
        .result => return error.TestUnexpectedResult,
    }
    switch (try f.harness.client.readResource(a, "notes://elsewhere")) {
        .failure => |e| try testing.expectEqual(@as(i64, -32602), e.code),
        .result => return error.TestUnexpectedResult,
    }
}

test "prompts" {
    var f: Fixture = undefined;
    try f.start();
    defer f.stop();
    const a = f.arena.allocator();

    const listed = (try f.harness.client.listPrompts(a, null)).result;
    const prompt = listed.get("prompts").?.array.items[0].object;
    const args = prompt.get("arguments").?.array.items;
    try testing.expectEqual(@as(usize, 2), args.len);
    try testing.expect(args[0].object.get("required").?.bool);
    try testing.expect(!args[1].object.get("required").?.bool);

    var arguments: json.ObjectMap = .empty;
    try arguments.put(a, "topic", .{ .string = "frogs" });
    const got = (try f.harness.client.getPrompt(a, "summarize", arguments)).result;
    try testing.expectEqual(@as(usize, 1), got.get("messages").?.array.items.len);
}

const Guide = struct {
    pub fn readme() []const u8 {
        return "a guide";
    }
};

const guide_skill =
    \\---
    \\name: tour
    \\description: How to take the tour.
    \\---
    \\Start at the readme, then read references/stops.md.
    \\
;

const GuideServer = fastmcp.Server(Guide, .{
    .name = "guide",
    .version = "0.1.0",
    .resources = .{ .readme = .{ .uri = "guide://readme" } },
    .skills = &.{
        fastmcp.Skill.fromFiles("tour", .{ .@"SKILL.md" = guide_skill, .@"references/stops.md" = "1. readme\n" }),
        fastmcp.Skill.define(.{
            .name = "release-notes",
            .description = "Write release notes from merged pull requests.",
            .instructions = "# Release notes\n\nFollow template.md.\n",
            .frontmatter = .{ .license = "MIT" },
            .files = .{ .@"template.md" = "## Highlights\n" },
        }).at("team/release-notes").unlisted(),
    },
});

test "skills are listed, loaded and verified beside the app's resources" {
    var app: Guide = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(GuideServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const listing = (try mcp.skills.list(&h.client, a)).skills;
    try testing.expectEqual(@as(usize, 1), listing.len);
    try testing.expectEqualStrings("tour", listing[0].name);
    try testing.expectEqualStrings("skill://tour/SKILL.md", listing[0].uri);

    const loaded = (try mcp.skills.load(&h.client, a, listing[0])).loaded;
    try testing.expectEqualStrings(guide_skill, loaded.content);

    // The unlisted skill is served by URI, and its SKILL.md was written
    // from the definition.
    const hidden = (try mcp.skills.get(&h.client, a, "skill://team/release-notes/SKILL.md")).skill;
    try testing.expectEqualStrings("release-notes", hidden.name);
    const written = (try mcp.skills.load(&h.client, a, hidden)).loaded;
    try testing.expect(std.mem.endsWith(u8, written.content, "---\n# Release notes\n\nFollow template.md.\n"));
    try testing.expectEqualStrings("MIT", hidden.frontmatter.get("license").?.string);

    const resources = (try h.client.listResources(a, null)).result.get("resources").?.array.items;
    var uris: [3][]const u8 = undefined;
    try testing.expectEqual(@as(usize, 3), resources.len);
    for (resources, &uris) |r, *u| u.* = r.object.get("uri").?.string;
    try testing.expectEqualStrings("guide://readme", uris[0]);
    for (uris[1..]) |u| try testing.expect(std.mem.startsWith(u8, u, "skill://tour/"));

    const readme = (try h.client.readResource(a, "guide://readme")).result;
    try testing.expectEqualStrings("a guide", readme.get("contents").?.array.items[0].object.get("text").?.string);
}

const BadSkill = fastmcp.Server(Guide, .{
    .name = "bad",
    .version = "0.1.0",
    .skills = &.{fastmcp.Skill.fromFiles("tour", .{ .@"SKILL.md" = "---\nname: other\ndescription: d\n---\n" })},
});

test "a skill whose name is not its path is refused at init" {
    var app: Guide = .{};
    var s: BadSkill = undefined;
    try testing.expectError(error.NameMismatch, s.init(testing.io, testing.allocator, &app));
}

const Catalog = struct {
    searches: u32 = 0,

    pub fn search(app: *Catalog, ctx: *fastmcp.Context, args: struct { q: []const u8, limit: u8 = 2 }) !struct { hits: []const []const u8, searches: u32 } {
        if (args.q.len == 0) return ctx.fail("nothing to search for", .{});
        app.searches += 1;
        var hits: std.ArrayList([]const u8) = .empty;
        for (0..args.limit) |i| try hits.append(ctx.arena, try ctx.print("{s}-{d}", .{ args.q, i }));
        return .{ .hits = hits.items, .searches = app.searches };
    }

    pub fn ping() void {}
};

const CatalogServer = fastmcp.Server(Catalog, .{
    .name = "catalog",
    .version = "0.1.0",
    .skills = &.{fastmcp.Skill.define(.{ .name = "find", .description = "Find things.", .instructions = "Use catalog/search.\n" })},
    .extensions = .{
        .@"io.modelcontextprotocol/ui" = .{},
        .@"com.example/catalog" = .{
            .settings = .{ .version = 2, .modes = .{"prefix"} },
            .methods = .{
                .@"catalog/search" = .{ .method = "search", .name_param = "q" },
                .@"catalog/ping" = "ping",
            },
        },
    },
});

test "custom extensions are advertised and their methods served by app methods" {
    var app: Catalog = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(CatalogServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const discovered = (try h.client.connect(a)).result;
    const extensions = discovered.get("capabilities").?.object.get("extensions").?.object;
    // Skills first, without directoryRead: directory reads are opt-in.
    try testing.expectEqualStrings(mcp.skills.extension_id, extensions.keys()[0]);
    try testing.expectEqual(@as(usize, 0), extensions.values()[0].object.count());
    try testing.expect(extensions.contains("io.modelcontextprotocol/ui"));
    const settings = extensions.get("com.example/catalog").?.object;
    try testing.expectEqual(@as(i64, 2), settings.get("version").?.integer);
    try testing.expectEqualStrings("prefix", settings.get("modes").?.array.items[0].string);

    var params: json.ObjectMap = .empty;
    try params.put(a, "q", .{ .string = "zig" });
    const found = (try h.client.request(a, "catalog/search", params)).result;
    try testing.expectEqual(@as(usize, 2), found.get("hits").?.array.items.len);
    try testing.expectEqualStrings("zig-1", found.get("hits").?.array.items[1].string);
    try testing.expectEqual(@as(i64, 1), found.get("searches").?.integer);
    try testing.expect((try h.client.request(a, "catalog/ping", null)) == .result);

    // Params that do not fit are -32602; a failure is a JSON-RPC error.
    var wrong: json.ObjectMap = .empty;
    try wrong.put(a, "q", .{ .integer = 1 });
    try testing.expectEqual(@as(i64, -32602), (try h.client.request(a, "catalog/search", wrong)).failure.code);
    var empty: json.ObjectMap = .empty;
    try empty.put(a, "q", .{ .string = "" });
    const failed = (try h.client.request(a, "catalog/search", empty)).failure;
    try testing.expectEqualStrings("nothing to search for", failed.message);
    try testing.expectEqual(@as(u32, 1), app.searches);

    // Directory reads are off by default, so nobody serves them.
    var dir: json.ObjectMap = .empty;
    try dir.put(a, "uri", .{ .string = "skill://find" });
    try testing.expectEqual(@as(i64, -32601), (try h.client.request(a, "resources/directory/read", dir)).failure.code);
}

/// Skills per request: the fixed `guide` and one for the current team (as
/// a store would hand it over).
const Teams = struct {
    loads: u32 = 0,
    team: []const u8 = "solo",
    store_down: bool = false,

    pub fn loadSkills(app: *Teams, ctx: *fastmcp.Context, catalog: *fastmcp.skills.Catalog) !void {
        app.loads += 1;
        if (app.store_down) return ctx.fail("the skill store is down", .{});
        const team = app.team;
        const md = try ctx.print("---\nname: {s}\ndescription: The {s} team's runbook.\n---\nAsk {s}.\n", .{ team, team, team });
        try catalog.add(.{ .path = team, .files = &.{.{ .path = "SKILL.md", .content = md }} });
    }
};

const TeamsServer = fastmcp.Server(Teams, .{
    .name = "teams",
    .version = "0.1.0",
    .skills = &.{fastmcp.Skill.define(.{ .name = "guide", .description = "How to use this server.", .instructions = "Read it.\n" })},
    .load_skills = "loadSkills",
    .skill_options = .{ .directory_read = true },
});

test "load_skills adds the skills of each request to the fixed ones" {
    var app: Teams = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(TeamsServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const discovered = (try h.client.connect(a)).result;
    const settings = discovered.get("capabilities").?.object.get("extensions").?.object.get(mcp.skills.extension_id).?.object;
    try testing.expect(settings.get("directoryRead").?.bool);

    const before = app.loads;
    const listing = (try mcp.skills.list(&h.client, a)).skills;
    try testing.expectEqual(before + 1, app.loads); // once per request
    try testing.expectEqual(@as(usize, 2), listing.len);
    try testing.expectEqualStrings("skill://guide/SKILL.md", listing[0].uri);
    try testing.expectEqualStrings("skill://solo/SKILL.md", listing[1].uri);
    // The request's skill is a resource too, read and verified.
    const loaded = (try mcp.skills.load(&h.client, a, listing[1])).loaded;
    try testing.expect(std.mem.endsWith(u8, loaded.content, "Ask solo.\n"));
    var dir: json.ObjectMap = .empty;
    try dir.put(a, "uri", .{ .string = "skill://solo" });
    try testing.expect((try h.client.request(a, "resources/directory/read", dir)) == .result);

    // The next request sees the store as it is then; a failing load is a
    // JSON-RPC error, not a silently shorter catalog.
    app.team = "ops";
    try testing.expectEqualStrings("skill://ops/SKILL.md", (try mcp.skills.list(&h.client, a)).skills[1].uri);
    app.store_down = true;
    const failed = (try h.client.request(a, "skills/list", null)).failure;
    try testing.expectEqualStrings("the skill store is down", failed.message);
}

const Shelf = struct {};

const ShelfServer = fastmcp.Server(Shelf, .{
    .name = "shelf",
    .version = "0.1.0",
    .skill_dirs = &.{".zig-cache/fastmcp-test-shelf"},
});

test "skill_dirs are read at init" {
    const io = testing.io;
    const cwd = std.Io.Dir.cwd();
    const root = ".zig-cache/fastmcp-test-shelf";
    cwd.deleteTree(io, root) catch {};
    defer cwd.deleteTree(io, root) catch {};
    try cwd.createDirPath(io, root ++ "/deploy");
    try cwd.createDirPath(io, root ++ "/acme/refunds");
    try cwd.writeFile(io, .{ .sub_path = root ++ "/deploy/SKILL.md", .data = "---\nname: deploy\ndescription: Ship it.\n---\n" });
    try cwd.writeFile(io, .{ .sub_path = root ++ "/acme/refunds/SKILL.md", .data = "---\nname: refunds\ndescription: Refund it.\n---\n" });

    var app: Shelf = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(ShelfServer) = undefined;
    try h.start(io, testing.allocator, &app);
    defer h.stop();
    const listing = (try mcp.skills.list(&h.client, a)).skills;
    try testing.expectEqual(@as(usize, 2), listing.len);
    try testing.expectEqualStrings("skill://acme/refunds/SKILL.md", listing[0].uri);
    try testing.expectEqualStrings("skill://deploy/SKILL.md", listing[1].uri);
}

const Search = struct {
    pub fn find(ctx: *fastmcp.Context, args: struct {
        q: []const u8,
        limit: ?u32,
        filter: ?struct { tag: ?[]const u8 } = null,
        pairs: []const struct { k: ?i64 } = &.{},
    }) ![]const u8 {
        const tag = if (args.filter) |f| f.tag orelse "none" else "nofilter";
        var keys: usize = 0;
        for (args.pairs) |p| keys += @intFromBool(p.k != null);
        return ctx.print("{s} limit={?d} tag={s} pairs={d}/{d}", .{ args.q, args.limit, tag, keys, args.pairs.len });
    }

    pub fn ask(args: struct { topic: []const u8, tone: ?[]const u8 }) []const schema.PromptMessage {
        return if (args.tone == null) &plain else &toned;
    }

    const plain = [_]schema.PromptMessage{.{ .role = .user, .content = .{ .text = .{ .text = "plain" } } }};
    const toned = [_]schema.PromptMessage{.{ .role = .user, .content = .{ .text = .{ .text = "toned" } } }};
};

const SearchServer = fastmcp.Server(Search, .{
    .name = "search",
    .version = "0.1.0",
    .tools = .{ .find = .{} },
    .prompts = .{ .ask = .{} },
});

test "a ?T field without a default may be left out, at any depth" {
    var app: Search = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(SearchServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    // The schema says only `q` is required...
    const tools = (try h.client.listTools(a, null)).result.get("tools").?.array.items;
    const required = tools[0].object.get("inputSchema").?.object.get("required").?.array.items;
    try testing.expectEqual(@as(usize, 1), required.len);
    try testing.expectEqualStrings("q", required[0].string);

    // ...so the decoder must take input without the others.
    try testing.expectEqualStrings("x limit=null tag=nofilter pairs=0/0", try h.callText(a, "find", .{ .q = "x" }));
    const nested = try json.parseFromSliceLeaky(json.Value, a,
        \\{"q":"x","limit":3,"filter":{},"pairs":[{},{"k":1}]}
    , .{});
    try testing.expectEqualStrings("x limit=3 tag=none pairs=1/2", try h.callText(a, "find", nested));
    try testing.expectEqualStrings("x limit=null tag=t pairs=0/0", try h.callText(a, "find", .{ .q = "x", .limit = null, .filter = .{ .tag = "t" } }));

    var arguments: json.ObjectMap = .empty;
    try arguments.put(a, "topic", .{ .string = "frogs" });
    const got = (try h.client.getPrompt(a, "ask", arguments)).result;
    const text = got.get("messages").?.array.items[0].object.get("content").?.object.get("text").?.string;
    try testing.expectEqualStrings("plain", text);
}

const Bytes = struct {
    pub fn scale(args: struct { n: u8, k: i8 }) i64 {
        return @as(i64, args.n) * args.k;
    }
};

const BytesServer = fastmcp.Server(Bytes, .{
    .name = "bytes",
    .version = "0.1.0",
    .tools = .{ .scale = .{} },
});

test "an integer's schema carries its type's range" {
    var app: Bytes = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(BytesServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const tools = (try h.client.listTools(a, null)).result.get("tools").?.array.items;
    const props = tools[0].object.get("inputSchema").?.object.get("properties").?.object;
    try testing.expectEqual(@as(i64, 255), props.get("n").?.object.get("maximum").?.integer);
    try testing.expectEqual(@as(i64, -128), props.get("k").?.object.get("minimum").?.integer);

    // Out of range is the schema's refusal (isError, naming the field), not
    // a decoder failure claiming the arguments break a schema they satisfy.
    const result = (try h.call(a, "scale", .{ .n = 256, .k = 1 })).result;
    try testing.expect(result.get("isError").?.bool);
    try testing.expect(std.mem.indexOf(u8, testing_mod.firstText(result).?, "/n") != null);
    const ok = (try h.call(a, "scale", .{ .n = 255, .k = -128 })).result;
    try testing.expectEqual(@as(i64, -32640), ok.get("structuredContent").?.object.get("result").?.integer);
}

const Cut = struct {
    /// The first `n` bytes of `s`, which can end inside a character.
    pub fn head(args: struct { s: []const u8, n: usize }) struct { head: []const u8 } {
        return .{ .head = args.s[0..@min(args.n, args.s.len)] };
    }

    pub fn blob() struct { bytes: []const u8 } {
        return .{ .bytes = "\xff\xfe" };
    }
};

const CutServer = fastmcp.Server(Cut, .{
    .name = "cut",
    .version = "0.1.0",
    .tools = .{ .head = .{} },
    .resources = .{ .blob = .{ .uri = "cut://blob" } },
});

test "a result string that is not UTF-8 is still a JSON string" {
    var app: Cut = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(CutServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    // std.json writes such bytes as an array of numbers, which breaks the
    // tool's own output schema.
    const result = (try h.call(a, "head", .{ .s = "\u{1f438}!", .n = 1 })).result;
    try testing.expect(result.get("isError") == null);
    try testing.expectEqualStrings("\u{fffd}", result.get("structuredContent").?.object.get("head").?.string);

    const read = (try h.client.readResource(a, "cut://blob")).result;
    const text = read.get("contents").?.array.items[0].object.get("text").?.string;
    try testing.expectEqualStrings("{\"bytes\":\"\u{fffd}\u{fffd}\"}", text);
}

const Booking = struct {
    /// How many times the tool ran, across rounds.
    runs: usize = 0,

    pub fn book(app: *Booking, ctx: *fastmcp.Context, args: struct { passengers: u8 = 1 }) ![]const u8 {
        app.runs += 1;
        const city = switch (try ctx.elicit("where", struct { city: []const u8 }, "Where would you like to fly?")) {
            .accept => |a| a.city,
            .decline, .cancel => return "no booking",
        };
        const when = switch (try ctx.elicit("when", struct { date: []const u8, flexible: ?bool = null }, try ctx.print("When would you like to fly to {s}?", .{city}))) {
            .accept => |a| a,
            .decline, .cancel => return "no booking",
        };
        return ctx.print("{d} to {s} on {s}{s}", .{ args.passengers, city, when.date, if (when.flexible orelse false) " (flexible)" else "" });
    }
};

const BookingServer = fastmcp.Server(Booking, .{
    .name = "booking",
    .version = "0.1.0",
    .tools = .{ .book = .{ .description = "Book a flight, asking where and when." } },
});

/// Answers each form by the first property it asks for.
const Traveller = struct {
    asked: usize = 0,
    decline_date: bool = false,

    pub fn elicit(t: *Traveller, arena: std.mem.Allocator, params: ?json.ObjectMap) !json.Value {
        t.asked += 1;
        const props = params.?.get("requestedSchema").?.object.get("properties").?.object;
        const answer = if (props.contains("city"))
            \\{"action":"accept","content":{"city":"Lisbon"}}
        else if (t.decline_date)
            \\{"action":"decline"}
        else
            \\{"action":"accept","content":{"date":"2027-03-30","flexible":true}}
        ;
        return json.parseFromSliceLeaky(json.Value, arena, answer, .{});
    }
};

test "elicit: straight-line questions across rounds, earlier answers carried in sealed state" {
    var app: Booking = .{};
    var h: testing_mod.HarnessWith(BookingServer, Traveller) = undefined;
    try h.startWith(testing.io, testing.allocator, &app, .{});
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    // The client drives the rounds: city, then date, then the result.
    try testing.expectEqualStrings("2 to Lisbon on 2027-03-30 (flexible)", try h.callText(a, "book", .{ .passengers = 2 }));
    try testing.expectEqual(@as(usize, 2), h.input.asked);
    try testing.expectEqual(@as(usize, 3), app.runs);

    // A decline is an answer the tool handles, not an error.
    h.input = .{ .decline_date = true };
    try testing.expectEqualStrings("no booking", try h.callText(a, "book", .{}));
}

test "elicit: the first round is input_required with the form derived from the type" {
    var app: Booking = .{};
    var h: testing_mod.HarnessWith(BookingServer, Traveller) = undefined;
    try h.startWith(testing.io, testing.allocator, &app, .{});
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    var params: json.ObjectMap = .empty;
    try params.put(a, "name", .{ .string = "book" });
    try params.put(a, "arguments", .{ .object = .empty });
    const first = (try h.client.request(a, "tools/call", params)).result;
    try testing.expectEqualStrings("input_required", first.get("resultType").?.string);
    const form = first.get("inputRequests").?.object.get("where").?.object;
    try testing.expectEqualStrings("elicitation/create", form.get("method").?.string);
    const requested = form.get("params").?.object.get("requestedSchema").?.object;
    try testing.expectEqualStrings("string", requested.get("properties").?.object.get("city").?.object.get("type").?.string);
    // Sealed: the client cannot read (or forge) what the server carries.
    const state = first.get("requestState").?.string;
    try testing.expect(std.mem.indexOf(u8, state, "fastmcp/answers") == null);

    // A forged state is refused before the tool runs.
    testing.log_level = .err;
    defer testing.log_level = .warn;
    var answers: json.ObjectMap = .empty;
    try answers.put(a, "where", try json.parseFromSliceLeaky(json.Value, a, "{\"action\":\"accept\",\"content\":{\"city\":\"Oslo\"}}", .{}));
    try params.put(a, "inputResponses", .{ .object = answers });
    try params.put(a, "requestState", .{ .string = "{\"fastmcp/answers\":{\"when\":{\"action\":\"accept\",\"content\":{\"date\":\"x\"}}}}" });
    const runs = app.runs;
    try testing.expect((try h.client.request(a, "tools/call", params)) == .failure);
    try testing.expectEqual(runs, app.runs);
}

/// An extension method and a form, whose input no tool schema checks.
const Counter = struct {
    pub fn set(args: struct { n: i64 }) struct { n: i64 } {
        return .{ .n = args.n };
    }

    const Form = struct { n: i64, color: ?enum { red, green } = null };

    pub fn apply(args: struct { op: union(enum) { to: i64, clear } }) struct { n: i64 } {
        return .{ .n = if (args.op == .to) args.op.to else 0 };
    }

    /// The error set is explicit: `elicit` may add nothing to it.
    pub fn ask(ctx: *fastmcp.Context) error{ OutOfMemory, InputRequired, Rejected, ToolFailed }!Form {
        return switch (try ctx.elicit("form", Form, "?")) {
            .accept => |form| form,
            .decline, .cancel => ctx.fail("no", .{}),
        };
    }
};

const CounterServer = fastmcp.Server(Counter, .{
    .name = "counter",
    .version = "0.1.0",
    .tools = .{ .ask = .{} },
    .extensions = .{ .@"com.example/counter" = .{ .methods = .{ .@"counter/set" = "set", .@"counter/apply" = "apply" } } },
});

/// `text` with its numbers sent as they are spelled; a parsed float would
/// be sent as an integer.
fn exactly(a: std.mem.Allocator, text: []const u8) !json.ObjectMap {
    return (try json.parseFromSliceLeaky(json.Value, a, text, .{ .parse_numbers = false })).object;
}

/// Calls `ask` with `content` as the form's answer.
fn answerForm(h: *testing_mod.Harness(CounterServer), a: std.mem.Allocator, comptime content: []const u8) !mcp.client.Response {
    return h.client.request(a, "tools/call", try exactly(a,
        \\{"name":"ask","inputResponses":{"form":{"action":"accept","content":
    ++ content ++ "}}}"));
}

test "a number one past an integer's range is invalid params, not a crash" {
    var app: Counter = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(CounterServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const past = try exactly(a, "{\"n\":9223372036854775808.0}");
    try testing.expectEqual(@as(i64, -32602), (try h.client.request(a, "counter/set", past)).failure.code);
    try testing.expectEqual(@as(i64, -32602), (try answerForm(&h, a, "{\"n\":9223372036854775808.0}")).failure.code);
    const op = try exactly(a, "{\"op\":{\"to\":9223372036854775808.0}}");
    try testing.expectEqual(@as(i64, -32602), (try h.client.request(a, "counter/apply", op)).failure.code);
    const lowest = try exactly(a, "{\"n\":-9223372036854775808.0}");
    try testing.expectEqual(@as(i64, std.math.minInt(i64)), (try h.client.request(a, "counter/set", lowest)).result.get("n").?.integer);
}

test "elicit: an answer outside the form is invalid params" {
    var app: Counter = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(CounterServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    inline for (.{ "{\"n\":\"5\"}", "{\"n\":5,\"color\":0}", "{\"n\":null}", "{}" }) |content|
        try testing.expectEqual(@as(i64, -32602), (try answerForm(&h, a, content)).failure.code);
    const ok = (try answerForm(&h, a, "{\"n\":5.0,\"color\":\"green\"}")).result.get("structuredContent").?.object;
    try testing.expectEqual(@as(i64, 5), ok.get("n").?.integer);
    try testing.expectEqualStrings("green", ok.get("color").?.string);
    // The form allows members it does not name, and null is no answer.
    _ = (try answerForm(&h, a, "{\"n\":5,\"other\":1,\"color\":null}")).result.get("structuredContent").?;
}

test "elicit: every field of a form has a type the spec allows" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var app: Counter = .{};
    var h: testing_mod.HarnessWith(CounterServer, Traveller) = undefined;
    try h.startWith(testing.io, testing.allocator, &app, .{});
    defer h.stop();
    // What go-sdk's client checks before it shows a form.
    const asked = (try h.client.request(a, "tools/call", try exactly(a, "{\"name\":\"ask\"}"))).result;
    const request = asked.get("inputRequests").?.object.get("form").?.object;
    const form = request.get("params").?.object.get("requestedSchema").?;
    for (form.object.get("properties").?.object.values()) |field| {
        const kind = field.object.get("type").?.string;
        for ([_][]const u8{ "string", "number", "integer", "boolean", "array" }) |allowed| {
            if (std.mem.eql(u8, kind, allowed)) break;
        } else return error.TestUnexpectedResult;
    }
    for (form.object.keys()) |key| {
        for ([_][]const u8{ "type", "properties", "required" }) |allowed| {
            if (std.mem.eql(u8, key, allowed)) break;
        } else return error.TestUnexpectedResult;
    }
}

/// Results holding floats JSON cannot represent.
const Floats = struct {
    const Reading = struct { label: []const u8, values: []const f32, extra: ?json.Value = null };

    pub fn scalar(args: struct { kind: enum { nan, inf, fine } }) f64 {
        return switch (args.kind) {
            .nan => std.math.nan(f64),
            .inf => -std.math.inf(f64),
            .fine => 1.5,
        };
    }

    pub fn nested(args: struct { dynamic: bool }) Reading {
        return if (args.dynamic)
            .{ .label = "a", .values = &.{1}, .extra = .{ .float = std.math.inf(f64) } }
        else
            .{ .label = "a", .values = &.{ 1, std.math.nan(f32) } };
    }

    pub fn reading() Reading {
        return .{ .label = "a", .values = &.{std.math.inf(f32)} };
    }

    pub fn map(ctx: *fastmcp.Context) !struct { m: json.ArrayHashMap(f64) } {
        var out: json.ArrayHashMap(f64) = .{};
        try out.map.put(ctx.arena, "a", std.math.nan(f64));
        return .{ .m = out };
    }

    pub fn vector() struct { v: @Vector(2, f32) } {
        return .{ .v = .{ 1, std.math.inf(f32) } };
    }

    pub fn dynamic() struct { j: schema.Json } {
        return .{ .j = .{ .value = .{ .float = std.math.nan(f64) } } };
    }
};

const FloatsServer = fastmcp.Server(Floats, .{
    .name = "floats",
    .version = "0.1.0",
    .tools = .{ .scalar = .{}, .nested = .{} },
    .resources = .{
        .reading = .{ .uri = "floats://reading" },
        .map = .{ .uri = "floats://map" },
        .vector = .{ .uri = "floats://vector" },
        .dynamic = .{ .uri = "floats://dynamic" },
    },
    .extensions = .{ .@"com.example/floats" = .{ .methods = .{ .@"floats/read" = "reading" } } },
});

test "a NaN or infinity in a result is an error that says where" {
    var app: Floats = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(FloatsServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const suffix = "; JSON cannot represent NaN or Infinity";
    inline for (.{
        .{ "scalar", .{ .kind = "nan" }, "(nan) at $" },
        .{ "scalar", .{ .kind = "inf" }, "(-inf) at $" },
        .{ "nested", .{ .dynamic = false }, "(nan) at $.values[1]" },
        .{ "nested", .{ .dynamic = true }, "(inf) at $.extra" },
    }) |case| {
        const result = (try h.call(a, case[0], case[1])).result;
        try testing.expect(result.get("isError").?.bool);
        try testing.expectEqualStrings("Tool result contains a non-finite float " ++ case[2] ++ suffix, testing_mod.firstText(result).?);
    }
    try testing.expectEqualStrings("1.5", try h.callText(a, "scalar", .{ .kind = "fine" }));

    const resource = (try h.client.readResource(a, "floats://reading")).failure;
    try testing.expectEqualStrings("Resource contains a non-finite float (inf) at $.values[0]" ++ suffix, resource.message);
    inline for (.{
        .{ "floats://map", "(nan) at $.m.a" },
        .{ "floats://vector", "(inf) at $.v[1]" },
        .{ "floats://dynamic", "(nan) at $.j" },
    }) |case| try testing.expectEqualStrings(
        "Resource contains a non-finite float " ++ case[1] ++ suffix,
        (try h.client.readResource(a, case[0])).failure.message,
    );
    const extension = (try h.client.request(a, "floats/read", null)).failure;
    try testing.expectEqual(@as(i64, -32603), extension.code);
    try testing.expectEqualStrings("Result contains a non-finite float (inf) at $.values[0]" ++ suffix, extension.message);
}

/// Forms whose answers and defaults are easy to get wrong.
const Forms = struct {
    pub fn limits(ctx: *fastmcp.Context) !struct { max: f64, count: ?i64 } {
        return switch (try ctx.elicit("limits", struct { max: ?f64 = null, count: ?i64 = 3 }, "?")) {
            .accept => |a| .{ .max = a.max orelse -1, .count = a.count },
            .decline, .cancel => ctx.fail("no", .{}),
        };
    }

    /// Asks twice, so the first answer is carried in the request state.
    pub fn twice(ctx: *fastmcp.Context) !struct { n: i64 } {
        const first = switch (try ctx.elicit("first", struct { n: i64 }, "?")) {
            .accept => |a| a.n,
            .decline, .cancel => return ctx.fail("no", .{}),
        };
        _ = try ctx.elicit("second", struct { ok: bool }, "?");
        return .{ .n = first };
    }
};

const FormsServer = fastmcp.Server(Forms, .{
    .name = "forms",
    .version = "0.1.0",
    .tools = .{ .limits = .{}, .twice = .{} },
});

test "elicit: omitted limit and null for a default" {
    var app: Forms = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(FormsServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    // The client was not sent this form, and may answer it anyway.
    inline for (.{ "{\"max\":1}", "{\"max\":1,\"count\":null}" }) |content| {
        const result = (try h.client.request(a, "tools/call", try exactly(a,
            \\{"name":"limits","inputResponses":{"limits":{"action":"accept","content":
        ++ content ++ "}}}"))).result.get("structuredContent").?.object;
        try testing.expectEqual(@as(i64, 3), result.get("count").?.integer);
    }
}

test "elicit: a large float answer is the same in every round" {
    var app: Forms = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.HarnessWith(FormsServer, Traveller) = undefined;
    try h.startWith(testing.io, testing.allocator, &app, .{});
    defer h.stop();
    inline for (.{ "-9223372036854775808.0", "9223372036854774784.0" }, .{ std.math.minInt(i64), 9223372036854774784 }) |text, want| {
        const asked = (try h.client.request(a, "tools/call", try exactly(a,
            \\{"name":"twice","inputResponses":{"first":{"action":"accept","content":{"n":
        ++ text ++ "}}}}"))).result;
        try testing.expectEqualStrings("input_required", asked.get("resultType").?.string);
        var again = try exactly(a,
            \\{"name":"twice","inputResponses":{"second":{"action":"accept","content":{"ok":true}}}}
        );
        try again.put(a, "requestState", asked.get("requestState").?);
        const result = (try h.client.request(a, "tools/call", again)).result;
        try testing.expectEqual(@as(i64, want), result.get("structuredContent").?.object.get("n").?.integer);
    }
}

const Board = struct {
    count: usize = 0,

    pub fn post(app: *Board, ctx: *fastmcp.Context) !usize {
        app.count += 1;
        try ctx.notifyResourceUpdated("board://posts");
        return app.count;
    }

    pub fn posts(app: *Board) usize {
        return app.count;
    }
};

fn BoardServer(comptime subscriptions: bool) type {
    return fastmcp.Server(Board, .{
        .name = "board",
        .version = "0",
        .subscriptions = subscriptions,
        .tools = .{ .post = .{} },
        .resources = .{ .posts = .{ .uri = "board://posts" } },
    });
}

test "subscriptions: a tool's resource update reaches a listener, and so does one from outside a request" {
    var app: Board = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(BoardServer(true)) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const capabilities = (try h.client.connect(a)).result.get("capabilities").?.object;
    try testing.expect(capabilities.get("resources").?.object.get("subscribe").?.bool);
    try testing.expect(capabilities.get("resources").?.object.get("listChanged").?.bool);
    try testing.expect(capabilities.get("tools").?.object.get("listChanged").?.bool);

    const sub = (try h.client.listen(a, .{ .resource_subscriptions = &.{"board://posts"}, .resources_list_changed = true })).subscription;
    defer sub.close();
    const wait: std.Io.Timeout = .{ .duration = .{ .raw = .fromMilliseconds(2000), .clock = .awake } };

    _ = try h.callText(a, "post", .{});
    const updated = (try sub.next(a, wait)) orelse return error.TestUnexpectedResult;
    try testing.expectEqualStrings("board://posts", updated.resource_updated);

    try h.server.notifyResourcesChanged(testing.io);
    try testing.expect(((try sub.next(a, wait)) orelse return error.TestUnexpectedResult) == .resources_list_changed);
}

test "subscriptions: off, listen is not served and nothing is advertised" {
    var app: Board = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(BoardServer(false)) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const capabilities = (try h.client.connect(a)).result.get("capabilities").?.object;
    try testing.expect(capabilities.get("resources").?.object.get("subscribe") == null);
    try testing.expectEqual(@as(i64, -32601), (try h.client.listen(a, .{ .resources_list_changed = true })).failure.code);
    // Publishing with no listen served is harmless.
    try testing.expectEqualStrings("1", try h.callText(a, "post", .{}));
}

const Loose = struct {
    pub fn mix(args: struct { n: i64, big: u64 = 0, ratio: f64 = 0, on: bool = false, ids: []const u8 = &.{}, inner: ?struct { k: i32 } = null }) !struct { n: i64, big: u64, ratio: f64, on: bool, ids: usize, k: ?i32 } {
        return .{ .n = args.n, .big = args.big, .ratio = args.ratio, .on = args.on, .ids = args.ids.len, .k = if (args.inner) |i| i.k else null };
    }

    pub fn count(args: struct { ids: []const u16 }) usize {
        var total: usize = 0;
        for (args.ids) |id| total += id;
        return total;
    }
};

fn LooseServer(comptime strict: bool) type {
    return fastmcp.Server(Loose, .{
        .name = "loose",
        .version = "0",
        .strict_input_validation = strict,
        .tools = .{ .mix = .{}, .count = .{} },
    });
}

test "lax arguments: stringified scalars are read as the schema asks; booleans are not numbers" {
    var app: Loose = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(LooseServer(false)) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const got = (try h.client.request(a, "tools/call", try exactly(a,
        \\{"name":"mix","arguments":{"n":" -3 ","big":"18446744073709551615","ratio":"2.5e0","on":"TRUE","inner":{"k":"7"}}}
    ))).result.get("structuredContent").?.object;
    try testing.expectEqual(@as(i64, -3), got.get("n").?.integer);
    try testing.expectEqualStrings("18446744073709551615", got.get("big").?.number_string);
    try testing.expectEqual(@as(f64, 2.5), got.get("ratio").?.float);
    try testing.expect(got.get("on").?.bool);
    try testing.expectEqual(@as(i64, 7), got.get("k").?.integer);

    try testing.expectEqualStrings("6", try h.callText(a, "count", .{ .ids = .{ "1", 2, " 3" } }));

    inline for (.{
        \\{"n":true}
        ,
        \\{"n":"3.5"}
        ,
        \\{"n":"three"}
        ,
        \\{"n":1,"ratio":"nan"}
        ,
        \\{"n":1,"ratio":"0x1p3"}
        ,
        \\{"n":1,"on":" true "}
        ,
        \\{"n":1,"on":"2"}
        ,
        \\{"n":"1__0"}
        ,
        \\{"n":"3."}
        ,
        \\{"n":".0"}
        ,
        \\{"n":"1.0_0"}
        ,
        \\{"n":"1e2"}
        ,
        \\{"n":1,"ratio":""}
        ,
        \\{"n":"18446744073709551616"}
    }) |arguments| {
        const refused = (try h.client.request(a, "tools/call", try exactly(a, "{\"name\":\"mix\",\"arguments\":" ++ arguments ++ "}"))).result;
        try testing.expect(refused.get("isError").?.bool);
        try testing.expect(std.mem.startsWith(u8, testing_mod.firstText(refused).?, "Input validation error: Invalid arguments for tool mix: "));
    }
    // A u16 past its range is caught by the schema after coercion.
    const past = (try h.call(a, "count", .{ .ids = .{"70000"} })).result;
    try testing.expect(past.get("isError").?.bool);
}

test "lax arguments: the spellings pydantic reads" {
    var app: Loose = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(LooseServer(false)) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    for ([_]struct { []const u8, i64 }{ .{ "3.0", 3 }, .{ "-3.00", -3 }, .{ "+3", 3 }, .{ "1_000", 1000 }, .{ "1_0.0", 10 }, .{ "007", 7 }, .{ "\x0b3\n", 3 } }) |case| {
        const got = (try h.call(a, "mix", .{ .n = case[0] })).result.get("structuredContent").?.object;
        try testing.expectEqual(case[1], got.get("n").?.integer);
    }
    for ([_]struct { []const u8, f64 }{ .{ ".5", 0.5 }, .{ "3.5", 3.5 }, .{ "1_0.5", 10.5 }, .{ "5.e1", 50 }, .{ " 25e-2 ", 0.25 } }) |case| {
        const got = (try h.call(a, "mix", .{ .n = 1, .ratio = case[0] })).result.get("structuredContent").?.object;
        const ratio = got.get("ratio").?;
        try testing.expectEqual(case[1], if (ratio == .integer) @as(f64, @floatFromInt(ratio.integer)) else ratio.float);
    }
    for ([_]struct { []const u8, bool }{ .{ "yes", true }, .{ "ON", true }, .{ "t", true }, .{ "Y", true }, .{ "1", true }, .{ "no", false }, .{ "Off", false }, .{ "f", false }, .{ "n", false }, .{ "0", false } }) |case| {
        const got = (try h.call(a, "mix", .{ .n = 1, .on = case[0] })).result.get("structuredContent").?.object;
        try testing.expectEqual(case[1], got.get("on").?.bool);
    }
}

test "strict arguments: a string for an integer is refused as sent" {
    var app: Loose = .{};
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var h: testing_mod.Harness(LooseServer(true)) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();

    const refused = (try h.call(a, "mix", .{ .n = "3" })).result;
    try testing.expect(refused.get("isError").?.bool);
    try testing.expectEqualStrings("Input validation error: Invalid arguments for tool mix: /n: expected \"integer\", got string", testing_mod.firstText(refused).?);
    try testing.expectEqualStrings("{\"n\":3,\"big\":0,\"ratio\":0,\"on\":false,\"ids\":0,\"k\":null}", try h.callText(a, "mix", .{ .n = 3 }));
}

const Jobs = struct {
    runs: std.atomic.Value(u32) = .init(0),

    pub fn double(app: *Jobs, ctx: *fastmcp.Context, args: struct { n: i64 }) !struct { total: i64 } {
        _ = app.runs.fetchAdd(1, .monotonic);
        try ctx.progress(1, 2, null);
        return .{ .total = args.n * 2 };
    }

    pub fn export_all(ctx: *fastmcp.Context) ![]const u8 {
        return if (ctx.task != null) "exported in the background" else "exported";
    }

    pub fn confirm(ctx: *fastmcp.Context) ![]const u8 {
        return switch (try ctx.elicit("ok", struct { sure: bool }, "Really?")) {
            .accept => |a| if (a.sure) "confirmed" else "not sure",
            .decline, .cancel => "stopped",
        };
    }

    pub fn refuse(ctx: *fastmcp.Context) !void {
        return ctx.reject(.invalid_params, "no such export");
    }

    pub fn explode(ctx: *fastmcp.Context) !void {
        return ctx.fail("disk on fire", .{});
    }
};

const JobsServer = fastmcp.Server(Jobs, .{
    .name = "jobs",
    .version = "0.1.0",
    .tools = .{
        .double = .{ .task = .optional },
        .export_all = .{ .task = .required },
        .confirm = .{ .task = .required },
        .refuse = .{ .task = .required },
        .explode = .{ .task = .required },
    },
    .task_options = .{ .poll_interval_ms = 5 },
});

/// A client that declares the tasks extension and form elicitation, and
/// answers every form with `sure: true`.
const TaskClient = struct {
    pub const capabilities = "{\"extensions\":{\"io.modelcontextprotocol/tasks\":{}},\"elicitation\":{\"form\":{}}}";

    pub fn elicit(_: *TaskClient, arena: std.mem.Allocator, _: ?json.ObjectMap) !json.Value {
        return json.parseFromSliceLeaky(json.Value, arena, "{\"action\":\"accept\",\"content\":{\"sure\":true}}", .{});
    }
};

test "tasks: a .task tool runs in the background for a client that declared the extension" {
    var app: Jobs = .{};
    var h: testing_mod.HarnessWith(JobsServer, TaskClient) = undefined;
    try h.startWith(testing.io, testing.allocator, &app, .{});
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    _ = try h.client.connect(a);
    try testing.expect(try h.client.serverExtension(a, mcp.tasks.extension_id, null) != null);

    // The call answers with a task handle; the result arrives through it.
    const created = try h.call(a, "double", .{ .n = 21 });
    try testing.expect(mcp.client.taskIdOf(created) != null);
    const await_options: mcp.Client(TaskClient).AwaitOptions = .{ .timeout = .fromSeconds(5) };
    const doubled = switch (try h.client.callToolResolved(a, "double", try json.parseFromSliceLeaky(json.Value, a, "{\"n\":21}", .{}), await_options)) {
        .result => |r| r,
        .failure => return error.TestUnexpectedResult,
    };
    try testing.expectEqual(@as(i64, 42), doubled.get("structuredContent").?.object.get("total").?.integer);

    // The context knows it is a task; elicit becomes a task input request.
    const exported = switch (try h.client.callToolResolved(a, "export_all", null, await_options)) {
        .result => |r| r,
        .failure => return error.TestUnexpectedResult,
    };
    try testing.expectEqualStrings("exported in the background", testing_mod.firstText(exported).?);
    const confirmed = switch (try h.client.callToolResolved(a, "confirm", null, await_options)) {
        .result => |r| r,
        .failure => return error.TestUnexpectedResult,
    };
    try testing.expectEqualStrings("confirmed", testing_mod.firstText(confirmed).?);

    // ctx.fail completes the task with an isError result; ctx.reject fails it.
    const exploded = switch (try h.client.callToolResolved(a, "explode", null, await_options)) {
        .result => |r| r,
        .failure => return error.TestUnexpectedResult,
    };
    try testing.expect(exploded.get("isError").?.bool);
    try testing.expectEqualStrings("disk on fire", testing_mod.firstText(exploded).?);
    const refused = try h.client.callToolResolved(a, "refuse", null, await_options);
    try testing.expect(refused == .failure);
    try testing.expectEqual(@as(i64, -32602), refused.failure.code);
}

test "tasks: without the extension an optional tool runs as a call and a required one is refused" {
    var app: Jobs = .{};
    var h: testing_mod.Harness(JobsServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    const doubled = switch (try h.call(a, "double", .{ .n = 4 })) {
        .result => |r| r,
        .failure => return error.TestUnexpectedResult,
    };
    try testing.expectEqual(@as(i64, 8), doubled.get("structuredContent").?.object.get("total").?.integer);
    const refused = try h.call(a, "export_all", .{});
    try testing.expect(refused == .failure);
    try testing.expectEqual(@as(i64, -32021), refused.failure.code);
    // Bad arguments are caught when the call comes in, task or not.
    const bad = switch (try h.call(a, "double", .{ .n = "four" })) {
        .result => |r| r,
        .failure => return error.TestUnexpectedResult,
    };
    try testing.expect(bad.get("isError").?.bool);
}

// Events: an app reads an in-memory log; cursors are log positions.

const Notification = struct {
    source: []const u8,
    text: []const u8,

    pub fn forSubscription(event: Notification, args: struct { source: ?[]const u8 = null }) ?Notification {
        const want = args.source orelse return event;
        return if (std.mem.eql(u8, want, event.source)) event else null;
    }
};

const Tick = struct { n: u32 };

const Feed = struct {
    log: []const Notification = &.{
        .{ .source = "bluesky", .text = "liked your post" },
        .{ .source = "tangled", .text = "starred mcp" },
        .{ .source = "bluesky", .text = "followed you" },
    },

    pub fn readNotifications(self: *Feed, ctx: *fastmcp.Context, poll: fastmcp.EventPoll(Notification)) !fastmcp.EventBatch(Notification) {
        const end = try std.fmt.allocPrint(ctx.arena, "{d}", .{self.log.len});
        const from = std.fmt.parseInt(usize, poll.cursor orelse return .{ .cursor = end }, 10) catch return ctx.reject(.invalid_params, "bad cursor");
        const limit: usize = @intCast(@min(poll.max_events orelse 100, 100));
        const to = @min(self.log.len, from + limit);
        var events: std.ArrayList(fastmcp.Event(Notification)) = .empty;
        for (self.log[@min(from, to)..to], from..) |n, i| try events.append(ctx.arena, .{
            .data = n,
            .event_id = try std.fmt.allocPrint(ctx.arena, "n{d}", .{i}),
        });
        return .{
            .events = events.items,
            .cursor = try std.fmt.allocPrint(ctx.arena, "{d}", .{to}),
            .has_more = to < self.log.len,
        };
    }

    pub fn readTicks(_: *Feed, poll: fastmcp.EventPoll(Tick)) fastmcp.EventBatch(Tick) {
        _ = poll;
        return .{ .events = &.{.{ .data = .{ .n = 1 } }}, .cursor = "t", .next_poll_ms = 500 };
    }
};

const FeedServer = fastmcp.Server(Feed, .{
    .name = "feed",
    .version = "0.0.1",
    .events = .{
        .@"feed.notification" = .{ .payload = Notification, .read = "readNotifications", .description = "a new notification" },
        .@"feed.tick" = .{ .payload = Tick, .read = "readTicks" },
    },
    .event_poll_ms = 5_000,
});

fn pollResult(response: mcp.client.Response) !json.ObjectMap {
    return switch (response) {
        .result => |r| r,
        .failure => |f| {
            std.debug.print("poll failed: {d} {s}\n", .{ f.code, f.message });
            return error.TestUnexpectedResult;
        },
    };
}

test "events: event types list their schemas and polls walk the reader's cursor" {
    var app: Feed = .{};
    var h: testing_mod.Harness(FeedServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    var client: fastmcp.events.Client(@TypeOf(h.client)) = .init(testing.allocator, &h.client);
    defer client.deinit();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    const listed = try pollResult(try client.list(a, null));
    const types = listed.get("events").?.array.items;
    try testing.expectEqual(@as(usize, 2), types.len);
    const note = types[0].object;
    try testing.expectEqualStrings("feed.notification", note.get("name").?.string);
    try testing.expectEqualStrings("a new notification", note.get("description").?.string);
    try testing.expect(note.get("inputSchema").?.object.get("properties").?.object.get("source") != null);
    try testing.expect(note.get("payloadSchema").?.object.get("properties").?.object.get("text") != null);
    try testing.expect(types[1].object.get("inputSchema") == null);

    // No cursor: start from now.
    const now = try pollResult(try client.poll(a, "feed.notification", .{}));
    try testing.expectEqual(@as(usize, 0), now.get("events").?.array.items.len);
    try testing.expectEqualStrings("3", now.get("cursor").?.string);
    try testing.expectEqual(@as(i64, 5000), now.get("nextPollMs").?.integer);

    // From the start, two at a time.
    const first = try pollResult(try client.poll(a, "feed.notification", .{ .cursor = "0", .max_events = 2 }));
    const events = first.get("events").?.array.items;
    try testing.expectEqual(@as(usize, 2), events.len);
    try testing.expectEqualStrings("n0", events[0].object.get("eventId").?.string);
    try testing.expectEqualStrings("liked your post", events[0].object.get("data").?.object.get("text").?.string);
    try testing.expect(first.get("hasMore").?.bool);
    const rest = try pollResult(try client.poll(a, "feed.notification", .{ .cursor = first.get("cursor").?.string }));
    try testing.expectEqual(@as(usize, 1), rest.get("events").?.array.items.len);
    try testing.expect(!rest.get("hasMore").?.bool);

    // forSubscription filters per subscriber.
    var only: json.ObjectMap = .empty;
    try only.put(a, "source", .{ .string = "bluesky" });
    const filtered = try pollResult(try client.poll(a, "feed.notification", .{ .cursor = "0", .arguments = only }));
    const kept = filtered.get("events").?.array.items;
    try testing.expectEqual(@as(usize, 2), kept.len);
    for (kept) |e| try testing.expectEqualStrings("bluesky", e.object.get("data").?.object.get("source").?.string);

    // A reader's own nextPollMs wins.
    const ticks = try pollResult(try client.poll(a, "feed.tick", .{ .cursor = "t" }));
    try testing.expectEqual(@as(i64, 500), ticks.get("nextPollMs").?.integer);
    try testing.expectEqual(@as(i64, 1), ticks.get("events").?.array.items[0].object.get("data").?.object.get("n").?.integer);
}

test "events: bad arguments and reader rejections are protocol errors" {
    var app: Feed = .{};
    var h: testing_mod.Harness(FeedServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    var client: fastmcp.events.Client(@TypeOf(h.client)) = .init(testing.allocator, &h.client);
    defer client.deinit();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    var stray: json.ObjectMap = .empty;
    try stray.put(a, "source", .{ .string = "bluesky" });
    const no_args = try client.poll(a, "feed.tick", .{ .cursor = "t", .arguments = stray });
    try testing.expect(no_args == .failure);
    try testing.expectEqual(@as(i64, -32602), no_args.failure.code);

    var wrong: json.ObjectMap = .empty;
    try wrong.put(a, "source", .{ .integer = 7 });
    const bad = try client.poll(a, "feed.notification", .{ .cursor = "0", .arguments = wrong });
    try testing.expect(bad == .failure);
    try testing.expectEqual(@as(i64, -32602), bad.failure.code);

    const rejected = try client.poll(a, "feed.notification", .{ .cursor = "nope" });
    try testing.expect(rejected == .failure);
    try testing.expectEqual(@as(i64, -32602), rejected.failure.code);
    try testing.expectEqualStrings("bad cursor", rejected.failure.message);
}

// Field constraints and open-object results, as pydantic Field(...) and a
// python `-> dict[str, Any]` tool.

const Inbox = struct {
    pub fn list(ctx: *fastmcp.Context, args: struct {
        limit: u16 = 100,
        note: ?[]const u8 = null,

        pub const json_schema = .{ .fields = .{ .limit = .{ .minimum = 1, .maximum = 500 }, .note = .{ .maxLength = 4 } } };
    }) !json.ArrayHashMap(json.Value) {
        var out: json.ArrayHashMap(json.Value) = .{};
        try out.map.put(ctx.arena, "limit", .{ .integer = args.limit });
        try out.map.put(ctx.arena, "anything", .{ .string = "goes" });
        return out;
    }
};

const InboxServer = fastmcp.Server(Inbox, .{ .name = "inbox", .version = "0.0.1", .tools = .{ .list = .{} } });

test "tools: field constraints are enforced and a json map result is an open object" {
    var app: Inbox = .{};
    var h: testing_mod.Harness(InboxServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    const listed = switch (try h.client.listTools(a, null)) {
        .result => |r| r,
        .failure => return error.TestUnexpectedResult,
    };
    const tool = listed.get("tools").?.array.items[0].object;
    try testing.expect(tool.get("outputSchema").?.object.get("additionalProperties").?.bool);
    try testing.expect(tool.get("outputSchema").?.object.get("properties") == null);

    const ok = switch (try h.call(a, "list", .{ .limit = 7 })) {
        .result => |r| r,
        .failure => return error.TestUnexpectedResult,
    };
    try testing.expectEqualStrings("goes", ok.get("structuredContent").?.object.get("anything").?.string);
    for ([_][]const u8{ "{\"limit\":0}", "{\"limit\":501}", "{\"note\":\"too long\"}" }) |bad| {
        const refused = switch (try h.client.callTool(a, "list", try json.parseFromSliceLeaky(json.Value, a, bad, .{}))) {
            .result => |r| r,
            .failure => return error.TestUnexpectedResult,
        };
        try testing.expect(refused.get("isError").?.bool);
    }
}

const BadPattern = struct {
    pub fn find(_: *fastmcp.Context, args: struct {
        query: []const u8,

        pub const json_schema = .{ .fields = .{ .query = .{ .pattern = "(" } } };
    }) ![]const u8 {
        return args.query;
    }
};

const BadPatternServer = fastmcp.Server(BadPattern, .{ .name = "bad", .version = "0.0.1", .tools = .{ .find = .{} } });

test "tools: a pattern in the type's own metadata that cannot be applied is -32603, not the caller's fault" {
    var app: BadPattern = .{};
    var h: testing_mod.Harness(BadPatternServer) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    const answer = try h.call(a, "find", .{ .query = "x" });
    try testing.expect(answer == .failure);
    try testing.expectEqual(@as(i64, -32603), answer.failure.code);
}

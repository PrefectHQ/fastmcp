//! Checks on components and on whole servers, against what python FastMCP
//! 4.2 answers (`testdata/access.json`, written by `testdata/access.py`).

const std = @import("std");
const Io = std.Io;
const json = std.json;
const testing = std.testing;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const fastmcp = @import("root.zig");
const fetching = @import("fetch.zig");
const mcp = fastmcp.mcp;
const Context = fastmcp.Context;
const Check = fastmcp.Check;
const Authorize = fastmcp.middleware.Authorize;

fn boom(_: *Context, _: fastmcp.Subject) !bool {
    return error.SecretDetail;
}
fn said(ctx: *Context, _: fastmcp.Subject) !bool {
    return ctx.fail("only on tuesdays", .{});
}
const Tenant = struct {
    barred: []const u8,

    pub fn check(t: *const Tenant, ctx: *Context, _: fastmcp.Subject) !bool {
        const token = ctx.auth() orelse return false;
        return !eql(u8, token.client_id.?, t.barred);
    }
};
const others: Tenant = .{ .barred = "read" };
const tenant: Check = .with(&others);
const write: []const Check = &.{.{ .scopes = &.{"write"} }};
const admin: []const Check = &.{.{ .scopes = &.{"admin"} }};

fn secret(comptime scopes: []const []const u8) Check {
    return .{ .tagged = .{ .tag = "secret", .scopes = scopes } };
}

fn App(comptime guards: []const []const Check) type {
    return struct {
        const Self = @This();
        one: Authorize = .{ .checks = if (guards.len > 0) guards[0] else &.{} },
        two: Authorize = .{ .checks = if (guards.len > 1) guards[1] else &.{} },
        three: Authorize = .{ .checks = if (guards.len > 2) guards[2] else &.{} },

        fn Says(comptime text: []const u8) type {
            return struct {
                fn say() []const u8 {
                    return text;
                }
            };
        }
        pub const open = Says("open").say;
        pub const writes = Says("write").say;
        pub const two_scopes = Says("two").say;
        pub const booms = Says("boom").say;
        pub const says = Says("said").say;
        pub const for_tenant = Says("tenant").say;
        pub const role = Says("role").say;
        pub const tagged = Says("tagged").say;
        pub const limited = Says("limited").say;
        pub const v1 = Says("v1").say;
        pub const v2 = Says("v2").say;
        pub const v3 = Says("v3").say;
        pub const w1 = Says("w1").say;
        pub const w2 = Says("w2").say;
        pub fn t(ctx: *Context, args: struct { x: []const u8 }) ![]const u8 {
            return ctx.print("t{s}", .{args.x});
        }
        pub fn any(ctx: *Context, args: struct { x: []const u8 }) ![]const u8 {
            return ctx.print("any{s}", .{args.x});
        }
        pub fn suggest(_: fastmcp.CompletionRequest) []const []const u8 {
            return &.{"one"};
        }

        const Server = fastmcp.Server(Self, .{
            .name = "t",
            .version = "0",
            .tools = .{
                .open = .{},
                .writes = .{ .name = "write", .auth = write },
                .two_scopes = .{ .name = "two", .auth = &.{ Check{ .scopes = &.{"read"} }, Check{ .scopes = &.{"admin"} } } },
                .booms = .{ .name = "boom", .auth = &.{Check{ .call = boom }} },
                .says = .{ .name = "said", .auth = &.{Check{ .call = said }} },
                .for_tenant = .{ .name = "tenant", .auth = &.{ tenant, Check{ .scopes = &.{"write"} } } },
                .role = .{ .auth = &.{Check{ .roles = .{ .all = &.{"boss"}, .claim = &.{"roles"} } }} },
                .tagged = .{ .tags = &.{"secret"} },
                .limited = .{ .tags = &.{"secret"}, .auth = &.{secret(&.{"admin"})} },
                .v1 = .{ .name = "v", .version = "1" },
                .v2 = .{ .name = "v", .version = "2", .auth = write },
                .v3 = .{ .name = "v", .version = "3", .auth = admin },
                .w1 = .{ .name = "w", .version = "1" },
                .w2 = .{ .name = "w", .version = "2", .tags = &.{"secret"} },
            },
            .resources = .{
                .open = .{ .uri = "data://open" },
                .writes = .{ .uri = "data://write", .auth = write },
                .t = .{ .uri = "data://{x}/t" },
                .any = .{ .uri = "data://{x}", .auth = admin },
                .tagged = .{ .uri = "data://tagged", .tags = &.{"secret"} },
            },
            .prompts = .{ .open = .{}, .writes = .{ .name = "write", .auth = write }, .tagged = .{ .tags = &.{"secret"} } },
            .completion = "suggest",
            .middleware = switch (guards.len) {
                0 => .{},
                1 => .{"one"},
                2 => .{ "one", "two" },
                else => .{ "one", "two", "three" },
            },
        });
    };
}

const servers = .{
    .plain = App(&.{}),
    .api = App(&.{&.{.{ .scopes = &.{"read"} }}}),
    .chain = App(&.{ &.{secret(&.{"write"})}, &.{secret(&.{ "admin", "write" })} }),
    .gated = App(&.{ &.{secret(&.{"write"})}, &.{tenant}, &.{secret(&.{"admin"})} }),
    .@"opaque" = App(&.{&.{ secret(&.{"admin"}), tenant }}),
    .said = App(&.{&.{.{ .call = said }}}),
    .boom = App(&.{&.{.{ .call = boom }}}),
};

const tokens = blk: {
    const Token = fastmcp.auth.StaticTokens.Token;
    var all: [5]Token = undefined;
    for (&all, [_]struct { []const u8, []const []const u8 }{
        .{ "none", &.{} },
        .{ "read", &.{"read"} },
        .{ "write", &.{"write"} },
        .{ "rw", &.{ "read", "write" } },
        .{ "admin", &.{ "read", "write", "admin" } },
    }) |*t, given| t.* = .{ .token = given[0], .client_id = given[0], .scopes = given[1] };
    break :blk all;
};

/// A server on a port of its own, which asks for one of `tokens`.
pub fn Served(comptime Server: type) type {
    return struct {
        const Self = @This();
        server: Server,
        tokens: [tokens.len]fastmcp.auth.StaticTokens.Token,
        fixed: fastmcp.auth.StaticTokens,
        listener: Io.net.Server,
        serving: Io.Future(Io.Cancelable!void),
        http: fetching.Client,
        url: []const u8,

        pub fn start(s: *Self, a: Allocator, app: anytype) !void {
            const io = testing.io;
            try s.server.init(io, testing.allocator, app);
            errdefer s.server.deinit();
            s.tokens = tokens;
            for (&s.tokens) |*t| t.claims = try json.parseFromSliceLeaky(json.Value, a, if (eql(u8, t.token, "admin"))
                "{\"roles\":[\"boss\"]}"
            else if (eql(u8, t.token, "rw"))
                "{\"roles\":\"boss\"}"
            else
                "{\"roles\":3}", .{});
            s.fixed = .{ .tokens = &s.tokens };
            const address = try Io.net.IpAddress.parse("127.0.0.1", 0);
            s.listener = try address.listen(io, .{ .reuse_address = true });
            errdefer s.listener.deinit(io);
            s.url = try std.fmt.allocPrint(a, "http://127.0.0.1:{d}/mcp", .{s.listener.socket.address.getPort()});
            s.http = .init(testing.allocator, io);
            s.serving = try io.concurrent(run, .{ &s.server.mcp, &s.listener, s.url, s.fixed.verifier() });
        }

        fn run(server: *Server.Mcp, listener: *Io.net.Server, url: []const u8, verifier: fastmcp.auth.Verifier) Io.Cancelable!void {
            return mcp.http.serveListener(server, testing.io, testing.allocator, listener, .{ .auth = .{ .verifier = verifier, .resource = url, .authorization_servers = &.{} } });
        }

        pub fn stop(s: *Self) void {
            s.http.deinit();
            s.serving.cancel(testing.io) catch {};
            s.listener.deinit(testing.io);
            s.server.deinit();
        }

        pub fn ask(s: *Self, a: Allocator, token: []const u8, method: []const u8, given: json.Value, version: ?[]const u8) !json.ObjectMap {
            var params = try given.object.clone(a);
            var meta = (try json.parseFromSliceLeaky(json.Value, a,
                \\{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}}
            , .{})).object;
            if (version) |v| try meta.put(a, "fastmcp", try json.parseFromSliceLeaky(json.Value, a, try std.fmt.allocPrint(a, "{{\"version\":\"{s}\"}}", .{v}), .{}));
            try params.put(a, "_meta", .{ .object = meta });
            const name = params.get("name") orelse params.get("uri");
            var headers: std.ArrayList(std.http.Header) = .empty;
            try headers.appendSlice(a, &.{
                .{ .name = "authorization", .value = try std.mem.concat(a, u8, &.{ "Bearer ", token }) },
                .{ .name = "content-type", .value = "application/json" },
                .{ .name = "accept", .value = "application/json, text/event-stream" },
                .{ .name = "mcp-protocol-version", .value = "2026-07-28" },
                .{ .name = "mcp-method", .value = method },
            });
            if (name) |n| try headers.append(a, .{ .name = "mcp-name", .value = n.string });
            const body = try json.Stringify.valueAlloc(a, .{ .jsonrpc = "2.0", .id = 1, .method = method, .params = json.Value{ .object = params } }, .{});
            const response = try s.http.fetcher().fetch(a, testing.io, .{ .method = .POST, .url = s.url, .headers = headers.items, .body = body, .timeout = .fromSeconds(30) });
            return (try json.parseFromSliceLeaky(json.Value, a, response.body, .{})).object;
        }
    };
}

/// An answer as the recording writes it.
fn brief(a: Allocator, method: []const u8, answer: json.ObjectMap) ![]const u8 {
    if (answer.get("error")) |e| {
        const message = e.object.get("message").?.string;
        // To python an unknown tool is a tool that failed.
        if (std.mem.startsWith(u8, message, "Unknown tool: ")) return std.mem.concat(a, u8, &.{ "! ", message });
        return std.fmt.allocPrint(a, "{d} {s}", .{ e.object.get("code").?.integer, message });
    }
    const result = answer.get("result").?.object;
    if (eql(u8, method, "tools/call")) {
        const text = fastmcp.testing.firstText(result).?;
        const failed = if (result.get("isError")) |e| e.bool else false;
        return if (failed) std.mem.concat(a, u8, &.{ "! ", text }) else text;
    }
    if (eql(u8, method, "resources/read")) return result.get("contents").?.array.items[0].object.get("text").?.string;
    if (eql(u8, method, "prompts/get")) return result.get("messages").?.array.items[0].object.get("content").?.object.get("text").?.string;
    var names: std.ArrayList([]const u8) = .empty;
    if (eql(u8, method, "completion/complete")) {
        for (result.get("completion").?.object.get("values").?.array.items) |v| try names.append(a, v.string);
    } else for ([_][]const u8{ "tools", "resources", "resourceTemplates", "prompts" }) |key| {
        for ((result.get(key) orelse continue).array.items) |item| {
            const o = item.object;
            const id = (if (o.get("uri")) |v| v else if (o.get("uriTemplate")) |v| v else o.get("name").?).string;
            const version = o.get("_meta").?.object.get("fastmcp").?.object.get("version");
            try names.append(a, if (version) |v| try std.mem.concat(a, u8, &.{ id, "@", v.string }) else id);
        }
    }
    return std.mem.join(a, " ", names.items);
}

const Case = struct { s: []const u8, t: []const u8, m: []const u8, p: json.Value, v: ?[]const u8, a: []const u8 };

test "checks on components and servers answer as python's do" {
    try replay(servers, @embedFile("testdata/access.json"));
}

fn replay(comptime all: anytype, recorded: []const u8) !void {
    testing.log_level = .err;
    defer testing.log_level = .warn;
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const cases = try json.parseFromSliceLeaky([]const Case, a, recorded, .{});
    var ran: usize = 0;
    var wrong: usize = 0;
    inline for (@typeInfo(@TypeOf(all)).@"struct".field_names) |name| {
        const Guarded = @field(all, name);
        var app: Guarded = .{};
        var served: Served(Guarded.Server) = undefined;
        try served.start(a, &app);
        defer served.stop();
        for (cases) |case| {
            if (!eql(u8, case.s, name)) continue;
            var request: std.heap.ArenaAllocator = .init(testing.allocator);
            defer request.deinit();
            const r = request.allocator();
            const got = try brief(r, case.m, try served.ask(r, case.t, case.m, case.p, case.v));
            ran += 1;
            if (eql(u8, got, case.a)) continue;
            wrong += 1;
            std.debug.print("{s} {s} {s} {f} {?s}\n  python: {s}\n  zig:    {s}\n", .{ name, case.t, case.m, json.fmt(case.p, .{}), case.v, case.a, got });
        }
    }
    try testing.expectEqual(cases.len, ran);
    try testing.expectEqual(0, wrong);
}

/// `top` versions of everything on a server, and one on a server mounted on it.
fn Twins(comptime top: anytype, comptime kid: anytype) type {
    const Says = struct {
        fn Of(comptime text: []const u8) type {
            return struct {
                fn one() []const u8 {
                    return text;
                }
                fn any(_: struct { x: []const u8 }) []const u8 {
                    return text;
                }
            };
        }
        fn options(comptime T: type, comptime given: anytype, comptime base: T) T {
            var o = base;
            if (@hasField(@TypeOf(given), "version")) o.version = given.version;
            if (@hasField(@TypeOf(given), "auth")) o.auth = given.auth;
            if (@hasField(@TypeOf(given), "tags")) o.tags = given.tags;
            return o;
        }
    };
    const Kid = struct {
        pub const say = Says.Of("kid").one;
        pub const any = Says.Of("kid").any;
        const Server = fastmcp.Server(@This(), .{
            .name = "kid",
            .version = "0",
            .tools = .{ .say = Says.options(fastmcp.ToolOptions, kid, .{ .name = "same" }) },
            .resources = .{ .say = Says.options(fastmcp.ResourceOptions, kid, .{ .uri = "data://same" }), .any = Says.options(fastmcp.ResourceOptions, kid, .{ .uri = "data://same/{x}" }) },
            .prompts = .{ .say = Says.options(fastmcp.PromptOptions, kid, .{ .name = "same" }) },
        });
    };
    const label = struct {
        fn of(comptime i: usize) []const u8 {
            return "top" ++ if (@hasField(@TypeOf(top[i]), "version")) top[i].version else "";
        }
    }.of;
    const off = &.{fastmcp.transforms.Visibility.Rule{ .enabled = false, .of = .{ .tags = &.{"off"} } }};
    return if (top.len == 1) struct {
        kid: Kid = .{},
        pub const say = Says.Of(label(0)).one;
        pub const any = Says.Of(label(0)).any;
        const Server = fastmcp.Server(@This(), .{
            .name = "top",
            .version = "0",
            .tools = .{ .say = Says.options(fastmcp.ToolOptions, top[0], .{ .name = "same" }) },
            .resources = .{ .say = Says.options(fastmcp.ResourceOptions, top[0], .{ .uri = "data://same" }), .any = Says.options(fastmcp.ResourceOptions, top[0], .{ .uri = "data://same/{x}" }) },
            .prompts = .{ .say = Says.options(fastmcp.PromptOptions, top[0], .{ .name = "same" }) },
            .mount = .{ .kid = .{ .server = Kid.Server } },
            .visibility = off,
        });
    } else struct {
        kid: Kid = .{},
        pub const say = Says.Of(label(0)).one;
        pub const any = Says.Of(label(0)).any;
        pub const say1 = Says.Of(label(1)).one;
        pub const any1 = Says.Of(label(1)).any;
        const Server = fastmcp.Server(@This(), .{
            .name = "top",
            .version = "0",
            .tools = .{ .say = Says.options(fastmcp.ToolOptions, top[0], .{ .name = "same" }), .say1 = Says.options(fastmcp.ToolOptions, top[1], .{ .name = "same" }) },
            .resources = .{
                .say = Says.options(fastmcp.ResourceOptions, top[0], .{ .uri = "data://same" }),
                .any = Says.options(fastmcp.ResourceOptions, top[0], .{ .uri = "data://same/{x}" }),
                .say1 = Says.options(fastmcp.ResourceOptions, top[1], .{ .uri = "data://same" }),
                .any1 = Says.options(fastmcp.ResourceOptions, top[1], .{ .uri = "data://same/{x}" }),
            },
            .prompts = .{ .say = Says.options(fastmcp.PromptOptions, top[0], .{ .name = "same" }), .say1 = Says.options(fastmcp.PromptOptions, top[1], .{ .name = "same" }) },
            .mount = .{ .kid = .{ .server = Kid.Server } },
            .visibility = off,
        });
    };
}

const off_tag: []const []const u8 = &.{"off"};
const twins = .{
    .kept = Twins(.{.{ .auth = admin }}, .{}),
    .off = Twins(.{.{ .tags = off_tag }}, .{}),
    .off_kept = Twins(.{.{ .tags = off_tag }}, .{ .auth = admin }),
    .older = Twins(.{.{ .version = "2", .auth = admin }}, .{ .version = "1" }),
    .equal = Twins(.{ .{ .version = "2", .auth = admin }, .{ .version = "1" } }, .{ .version = "2" }),
    .off_older = Twins(.{.{ .version = "2", .tags = off_tag }}, .{ .version = "1" }),
    .off_equal = Twins(.{ .{ .version = "2", .tags = off_tag }, .{ .version = "1" } }, .{ .version = "2" }),
};

test "a mounted server's component stands in for one turned off, not for one kept from the caller" {
    try replay(twins, @embedFile("testdata/twins.json"));
}

const list_all = "tools/list";
const nothing: json.Value = .{ .object = .empty };

const Inner = struct {
    guard: Authorize = .{ .checks = &.{secret(&.{"write"})} },
    pub fn plain() []const u8 {
        return "plain";
    }
    pub fn kept() []const u8 {
        return "kept";
    }
    pub fn tagged() []const u8 {
        return "tagged";
    }
    const Server = fastmcp.Server(Inner, .{
        .name = "inner",
        .version = "0",
        .tools = .{ .plain = .{ .auth = &.{secret(&.{"admin"})} }, .kept = .{ .auth = admin }, .tagged = .{ .tags = &.{"secret"} } },
        .middleware = .{"guard"},
    });
};

/// Mounts a guarded server, changes tags that checks look at, and has tools
/// added at run time.
const Outer = struct {
    inner: Inner = .{},
    added: fastmcp.Registry,

    pub fn untagged() []const u8 {
        return "untagged";
    }
    pub fn marked() []const u8 {
        return "marked";
    }

    const tag_check: []const Check = &.{secret(&.{"admin"})};
    const changes: fastmcp.transforms.ToolChanges = .{
        .changes = &.{
            // The check is on the tool as it was, and on what becomes of it.
            .{ .tool = "untagged", .tags = &.{} },
            .{ .tool = "marked", .tags = &.{"secret"} },
            // That of a mounted server's tool is on the tool as it is there.
            .{ .tool = "in_plain", .tags = &.{"secret"} },
        },
    };
    const Server = fastmcp.Server(Outer, .{
        .name = "outer",
        .version = "0",
        .tools = .{
            .untagged = .{ .tags = &.{"secret"}, .auth = tag_check },
            .marked = .{ .auth = tag_check },
        },
        .mount = .{
            .inner = .{ .namespace = "in", .server = Inner.Server },
            .added = .{},
        },
        .visibility = &.{fastmcp.transforms.Visibility.Rule{ .enabled = true, .of = .{ .all = true } }},
    });
};

fn added(_: *anyopaque, ctx: *Context, _: mcp.schema.CallToolParams) anyerror!mcp.ToolOutcome {
    return .{ .complete = .{ .content = try ctx.arena.dupe(mcp.schema.Content, &.{.fromText("added")}) } };
}

test "checks hold in mounted servers, around transforms and on tools added later" {
    testing.log_level = .err;
    defer testing.log_level = .warn;
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var app: Outer = .{ .added = .init(testing.allocator, .replace) };
    defer app.added.deinit();
    {
        // What is added is copied, its checks too.
        var brief_arena: std.heap.ArenaAllocator = .init(testing.allocator);
        defer brief_arena.deinit();
        const b = brief_arena.allocator();
        const scope = try b.dupe(u8, "write");
        const role = try b.dupe(u8, "boss");
        const checks = try b.dupe(Check, &.{
            .{ .scopes = try b.dupe([]const u8, &.{scope}) },
            .{ .tagged = .{ .tag = try b.dupe(u8, "late"), .scopes = try b.dupe([]const u8, &.{scope}) } },
            .{ .roles = .{ .all = try b.dupe([]const u8, &.{role}), .claim = try b.dupe([]const u8, &.{try b.dupe(u8, "roles")}) } },
        });
        try app.added.add(testing.io, .tool, .{
            .info = .{ .name = "added", .inputSchema = .{ .raw = "{\"type\":\"object\"}" } },
            .tags = &.{"late"},
            .auth = checks,
            .handler = .{ .ptr = undefined, .runFn = added },
        });
        for (checks) |*c| c.* = undefined;
        @memset(scope, 'x');
        @memset(role, 'x');
    }
    var served: Served(Outer.Server) = undefined;
    try served.start(a, &app);
    defer served.stop();
    try served.server.addTransform(.of(&Outer.changes));
    for ([_][2][]const u8{
        .{ "none", "in_plain" },
        .{ "write", "in_plain in_tagged" },
        .{ "rw", "in_plain in_tagged added" },
        .{ "admin", "untagged marked in_plain in_kept in_tagged added" },
    }) |case| {
        const listed = try brief(a, list_all, try served.ask(a, case[0], list_all, nothing, null));
        try testing.expectEqualStrings(case[1], listed);
        // What is not listed cannot be called either.
        var names = std.mem.tokenizeScalar(u8, "untagged marked in_plain in_kept in_tagged added", ' ');
        while (names.next()) |name| {
            const params = try json.parseFromSliceLeaky(json.Value, a, try std.fmt.allocPrint(a, "{{\"name\":\"{s}\",\"arguments\":{{}}}}", .{name}), .{});
            const got = try brief(a, "tools/call", try served.ask(a, case[0], "tools/call", params, null));
            var each = std.mem.tokenizeScalar(u8, listed, ' ');
            const seen = while (each.next()) |one| {
                if (eql(u8, one, name)) break true;
            } else false;
            if (seen)
                try testing.expectEqualStrings(if (std.mem.startsWith(u8, name, "in_")) name[3..] else name, got)
            else if (eql(u8, name, "in_tagged"))
                // Its own middleware refuses, and says why, as in python.
                try testing.expectEqualStrings("! Authorization failed for tool 'tagged': insufficient scope (required: write)", got)
            else
                try testing.expectEqualStrings(try std.fmt.allocPrint(a, "! Unknown tool: '{s}'", .{name}), got);
        }
    }
}

const Versions = struct {
    outer: Authorize = .{ .checks = &.{.{ .tagged = .{ .tag = "a", .scopes = &.{"admin"} } }} },
    inner: Authorize = .{ .checks = &.{.{ .tagged = .{ .tag = "b", .scopes = &.{"write"} } }} },

    pub fn x1(ctx: *Context) ![]const u8 {
        return if (ctx.version) |v| v.text else "none";
    }
    pub fn y1() ![]const u8 {
        return error.ToolFailed;
    }
    const Server = fastmcp.Server(Versions, .{
        .name = "versions",
        .version = "0",
        .tools = .{
            .x1 = .{ .name = "x", .version = "1" },
            .x2 = .{ .name = "x", .version = "2", .tags = &.{"b"} },
            .x3 = .{ .name = "x", .version = "3", .tags = &.{"a"} },
            .y1 = .{ .name = "y", .version = "1" },
            .y2 = .{ .name = "y", .version = "2", .auth = &.{Check{ .call = said }} },
        },
        .middleware = .{ "outer", "inner" },
    });
    pub const x2 = x1;
    pub const x3 = x1;
    pub const y2 = y1;
};

test "each check has its say in which version runs, and what it said is forgotten" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    var app: Versions = .{};
    var served: Served(Versions.Server) = undefined;
    try served.start(a, &app);
    defer served.stop();
    for ([_][3][]const u8{
        .{ "none", "x", "1" },
        .{ "write", "x", "2" },
        .{ "admin", "x", "none" },
        .{ "none", "y", "! Error calling tool 'y': ToolFailed" },
    }) |case| {
        const params = try json.parseFromSliceLeaky(json.Value, a, try std.fmt.allocPrint(a, "{{\"name\":\"{s}\",\"arguments\":{{}}}}", .{case[1]}), .{});
        try testing.expectEqualStrings(case[2], try brief(a, "tools/call", try served.ask(a, case[0], "tools/call", params, null)));
    }
}

test "a client in this process passes every check" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const Guarded = servers.boom;
    var app: Guarded = .{};
    var h: fastmcp.testing.Harness(Guarded.Server) = undefined;
    try h.start(testing.io, testing.allocator, &app);
    defer h.stop();
    for ([_][]const u8{ "open", "write", "two", "boom", "said", "role" }) |name|
        try testing.expectEqualStrings(name, try h.callText(arena.allocator(), name, .{}));
    try testing.expectEqualStrings("v3", try h.callText(arena.allocator(), "v", .{}));
}

test "roles, wherever the claims have them" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const hasRoles = @import("access.zig").hasRoles;
    const claims = try json.parseFromSliceLeaky(json.Value, a,
        \\{"realm_access":{"roles":["a","b",1]},"one":"admin","keys":{"a":{},"b":null},"n":3,"none":null}
    , .{});
    for ([_]struct { []const []const u8, []const []const u8, bool }{
        .{ &.{"a"}, &.{ "realm_access", "roles" }, true },
        .{ &.{ "b", "a" }, &.{ "realm_access", "roles" }, true },
        .{ &.{ "a", "c" }, &.{ "realm_access", "roles" }, false },
        .{ &.{"admin"}, &.{"one"}, true },
        .{ &.{"a"}, &.{"one"}, false },
        .{ &.{ "a", "b" }, &.{"keys"}, true },
        .{ &.{"c"}, &.{"keys"}, false },
        .{ &.{"a"}, &.{"n"}, false },
        .{ &.{"a"}, &.{"none"}, false },
        .{ &.{"a"}, &.{"missing"}, false },
        .{ &.{"a"}, &.{ "one", "deeper" }, false },
        // Asking for no role is taken for a mistake.
        .{ &.{}, &.{"one"}, false },
    }) |case| try testing.expectEqual(case[2], hasRoles(.{ .all = case[0], .claim = case[1] }, claims));
    try testing.expect(!hasRoles(.{ .all = &.{"a"}, .claim = &.{"one"} }, null));
}

//! The verifiers of auth.zig, against what python FastMCP's made of the same
//! tokens. testdata/jwt.json and testdata/introspection.json are the
//! recordings of fastmcp-go (its auth/testdata, made by
//! interop/testdata/jwt_vectors.py), with python's version in them.

const std = @import("std");
const testing = std.testing;
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;
const auth = @import("auth.zig");
const fetching = @import("fetch.zig");
const fastmcp = @import("root.zig");
const mcp = @import("mcp");

const Expected = struct {
    client_id: []const u8,
    scopes: []const []const u8,
    expires_at: ?i64,
    subject: ?[]const u8,
    resource: ?[]const u8 = null,
    claims: json.Value,
};

/// Answers requests with what it was given, and counts them.
const Canned = struct {
    body: []const u8,
    status: std.http.Status = .ok,
    calls: std.atomic.Value(u32) = .init(0),
    last: ?fetching.Request = null,
    /// When set, an answer waits for it.
    gate: ?*Io.Event = null,
    arrived: Io.Event = .unset,
    sleep: ?Io.Duration = null,

    fn fetcher(c: *Canned) auth.Fetcher {
        return .{ .ptr = c, .fetchFn = fetch };
    }

    fn fetch(ptr: *anyopaque, arena: Allocator, io: Io, request: fetching.Request) auth.Fetcher.Error!fetching.Response {
        const c: *Canned = @ptrCast(@alignCast(ptr));
        _ = c.calls.fetchAdd(1, .monotonic);
        c.last = request;
        c.arrived.set(io);
        if (c.gate) |gate| try gate.wait(io);
        if (c.sleep) |d| try io.sleep(d, .awake);
        return .{ .status = c.status, .body = try arena.dupe(u8, c.body) };
    }
};

fn expectVerdict(a: Allocator, want: ?Expected, got: auth.Verdict) !void {
    const expected = want orelse {
        try testing.expect(got == .invalid);
        return testing.expectEqualStrings(auth.refusal, got.invalid);
    };
    if (got == .invalid) return error.Refused;
    const info = got.valid;
    try testing.expectEqualStrings(expected.client_id, info.client_id.?);
    try testing.expectEqualDeep(expected.scopes, info.scopes);
    try testing.expectEqualDeep(expected.subject, info.subject);
    try testing.expectEqual(if (expected.expires_at == 0) null else expected.expires_at, info.expires_at);
    try testing.expectEqualStrings(
        try json.Stringify.valueAlloc(a, expected.claims, .{}),
        try json.Stringify.valueAlloc(a, info.extra.?, .{}),
    );
}

fn strings(a: Allocator, value: ?json.Value) ![]const []const u8 {
    switch (value orelse .null) {
        .null => return &.{},
        .string => |s| return a.dupe([]const u8, &.{s}),
        .array => |list| {
            const out = try a.alloc([]const u8, list.items.len);
            for (out, list.items) |*o, item| o.* = item.string;
            return out;
        },
        else => unreachable,
    }
}

fn audience(list: []const []const u8) auth.Audience {
    return if (list.len == 0) .any else .{ .one_of = list };
}

fn among(name: []const u8, list: []const []const u8) bool {
    for (list) |x| if (std.mem.eql(u8, x, name)) return true;
    return false;
}

test "signed tokens, as python judged them" {
    const io = testing.io;
    const gpa = testing.allocator;
    var arena: std.heap.ArenaAllocator = .init(gpa);
    defer arena.deinit();
    const a = arena.allocator();
    const Case = struct { name: []const u8, verifier: json.Value, token: []const u8, expect: ?Expected };
    const recorded = try json.parseFromSliceLeaky(json.Value, a, @embedFile("testdata/jwt.json"), .{});
    const keys = recorded.object.get("keys").?.object;
    const cases = try json.parseFromValueLeaky([]const Case, a, recorded.object.get("cases").?, .{});
    try testing.expect(cases.len > 170);

    for (cases) |case| {
        errdefer std.debug.print("case: {s}\n", .{case.name});
        // Python's client ID for these is "['a']" and "{'a': 1}".
        const unnamed = among(case.name, &.{ "client id list", "client id object" });
        const setup = case.verifier.object;
        var canned: Canned = .{ .body = "" };
        const algorithm = if (setup.get("algorithm")) |alg| std.meta.stringToEnum(auth.Algorithm, alg.string).? else .RS256;
        var options: auth.Jwt.Options = .{
            .key = undefined,
            .algorithm = algorithm,
            .issuers = try strings(a, setup.get("issuer")),
            .audience = audience(try strings(a, setup.get("audience"))),
            .required_scopes = try strings(a, setup.get("required_scopes")),
            .fetcher = canned.fetcher(),
        };
        if (setup.get("jwks")) |name| {
            options.key = .{ .jwks_url = "https://idp.example.com/jwks" };
            canned.body = if (recorded.object.get("jwks_raw").?.object.get(name.string)) |raw|
                raw.string
            else
                try json.Stringify.valueAlloc(a, recorded.object.get("jwks").?.object.get(name.string).?, .{});
        } else {
            const key = keys.get(setup.get("public_key").?.string).?.string;
            options.key = if (algorithm.symmetric()) .{ .secret = key } else .{ .public_key = key };
        }
        var jwt = auth.Jwt.init(gpa, io, options) catch |err| {
            try testing.expectEqual(error.InvalidKey, err);
            try testing.expect(case.expect == null);
            continue;
        };
        defer jwt.deinit();
        const verdict = try jwt.verifier().verify(a, io, case.token, "https://other.example.com");
        if (unnamed) try testing.expect(verdict == .invalid) else try expectVerdict(a, case.expect, verdict);
    }
}

test "introspected tokens, as python judged them" {
    const io = testing.io;
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const Case = struct {
        name: []const u8,
        verifier: json.Value,
        status: u16,
        body: json.Value,
        raw: ?[]const u8,
        request: struct { method: []const u8, url: []const u8, authorization: ?[]const u8, content_type: []const u8, accept: []const u8, form: []const u8 },
        expect: ?Expected,
    };
    const recorded = try json.parseFromSliceLeaky(struct { cases: []const Case, generated_with: json.Value }, a, @embedFile("testdata/introspection.json"), .{});
    try testing.expect(recorded.cases.len > 40);
    for (recorded.cases) |case| {
        errdefer std.debug.print("case: {s}\n", .{case.name});
        var canned: Canned = .{
            .body = case.raw orelse try json.Stringify.valueAlloc(a, case.body, .{}),
            .status = @fromBackingInt(@intCast(case.status)),
        };
        var v: auth.Introspection = .init(testing.allocator, io, .{
            .url = "https://idp.example.com/introspect",
            .client_id = "resource-server",
            .client_secret = "s3cret:with/odd chars",
            .client_auth = if (case.verifier.object.contains("client_auth_method")) .post else .basic,
            .required_scopes = try strings(a, case.verifier.object.get("required_scopes")),
            .audience = audience(try strings(a, case.verifier.object.get("audience"))),
            .fetcher = canned.fetcher(),
        });
        defer v.deinit();
        const verdict = try v.verifier().verify(a, io, "opaque-token", "https://other.example.com");
        const request = canned.last.?;
        try testing.expectEqualStrings(case.request.method, @tagName(request.method));
        try testing.expectEqualStrings(case.request.url, request.url);
        try testing.expectEqualStrings(case.request.form, request.body.?);
        try testing.expectEqualDeep(case.request.authorization, header(request, "authorization"));
        try testing.expectEqualDeep(@as(?[]const u8, case.request.content_type), header(request, "content-type"));
        try testing.expectEqualDeep(@as(?[]const u8, case.request.accept), header(request, "accept"));
        // Python takes any `active` that is not empty for yes, even the text
        // "false", and spells out lists (see auth.zig's `text`).
        if (among(case.name, &.{ "active as a string", "client id list", "scope list with a list" })) {
            try testing.expect(verdict == .invalid);
        } else try expectVerdict(a, case.expect, verdict);
    }
}

fn header(request: fetching.Request, name: []const u8) ?[]const u8 {
    for (request.headers) |h| if (std.mem.eql(u8, h.name, name)) return h.value;
    return null;
}

const Ed25519 = std.crypto.sign.Ed25519;

/// An authorization server's signing key.
const Signer = struct {
    kid: []const u8,
    pair: Ed25519.KeyPair,

    fn init(kid: []const u8) !Signer {
        var seed: [32]u8 = @splat(0);
        @memcpy(seed[0..kid.len], kid);
        return .{ .kid = kid, .pair = try .generateDeterministic(seed) };
    }

    fn encode(a: Allocator, bytes: []const u8) ![]const u8 {
        const encoder = std.base64.url_safe_no_pad.Encoder;
        return encoder.encode(try a.alloc(u8, encoder.calcSize(bytes.len)), bytes);
    }

    fn token(s: Signer, a: Allocator, claims: []const u8) ![]const u8 {
        const head = try std.fmt.allocPrint(a, "{{\"alg\":\"EdDSA\",\"kid\":\"{s}\"}}", .{s.kid});
        const message = try std.mem.join(a, ".", &.{ try encode(a, head), try encode(a, claims) });
        const signature = try s.pair.sign(message, null);
        return std.mem.join(a, ".", &.{ message, try encode(a, &signature.toBytes()) });
    }
};

fn keySet(a: Allocator, signers: []const Signer) ![]const u8 {
    var out: std.ArrayList(u8) = .empty;
    try out.appendSlice(a, "{\"keys\":[");
    for (signers, 0..) |s, i| try out.print(a, "{s}{{\"kty\":\"OKP\",\"crv\":\"Ed25519\",\"kid\":\"{s}\",\"x\":\"{s}\"}}", .{
        if (i > 0) "," else "",
        s.kid,
        try Signer.encode(a, &s.pair.public_key.toBytes()),
    });
    try out.appendSlice(a, "]}");
    return out.items;
}

const here = "https://api.example.com/mcp";

fn jwtFor(canned: *Canned, interval: Io.Duration) !auth.Jwt {
    return .init(testing.allocator, testing.io, .{
        .key = .{ .jwks_url = "https://idp.example.com/jwks" },
        .algorithm = .EdDSA,
        .audience = .any,
        .refresh_interval = interval,
        .fetcher = canned.fetcher(),
    });
}

fn passes(a: Allocator, v: auth.Verifier, token: []const u8) anyerror!bool {
    return try v.verify(a, testing.io, token, here) == .valid;
}

test "a token is for this server unless the server says otherwise" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const signer: Signer = try .init("one");
    var canned: Canned = .{ .body = try keySet(a, &.{signer}) };
    for ([_]struct { []const u8, bool, bool }{
        .{ "\"" ++ here ++ "\"", true, false },
        .{ "\"https://API.example.com/mcp/\"", true, false },
        .{ "[\"y\",\"" ++ here ++ "\"]", true, false },
        .{ "\"https://other.example.com/mcp\"", false, false },
        .{ "\"x\"", false, true },
        .{ "[1,\"x\"]", false, true },
        .{ "null", false, false },
    }) |case| {
        const aud, const resource, const listed = case;
        errdefer std.debug.print("aud: {s}\n", .{aud});
        const token = try signer.token(a, try std.fmt.allocPrint(a, "{{\"sub\":\"u\",\"aud\":{s}}}", .{aud}));
        for ([_]auth.Audience{ .resource, .{ .one_of = &.{"x"} }, .any }, [_]bool{ resource, listed, true }) |given, want| {
            var jwt: auth.Jwt = try .init(testing.allocator, testing.io, .{
                .key = .{ .jwks_url = "https://idp.example.com/jwks" },
                .algorithm = .EdDSA,
                .audience = given,
                .fetcher = canned.fetcher(),
            });
            defer jwt.deinit();
            try testing.expectEqual(want, try passes(a, jwt.verifier(), token));
        }
    }
}

test "a new key is fetched, but not on every token that asks for one" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const old: Signer = try .init("old");
    const new: Signer = try .init("new");
    var canned: Canned = .{ .body = try keySet(a, &.{old}) };
    for ([_]Io.Duration{ .fromSeconds(3600), .zero }, [_]bool{ false, true }) |interval, again| {
        canned.body = try keySet(a, &.{old});
        canned.calls = .init(0);
        var jwt = try jwtFor(&canned, interval);
        defer jwt.deinit();
        const v = jwt.verifier();
        for (0..3) |_| try testing.expect(try passes(a, v, try old.token(a, "{}")));
        try testing.expectEqual(1, canned.calls.load(.monotonic));
        // The issuer moves on to another key.
        canned.body = try keySet(a, &.{new});
        try testing.expectEqual(again, try passes(a, v, try new.token(a, "{}")));
        try testing.expectEqual(!again, try passes(a, v, try old.token(a, "{}")));
        try testing.expectEqual(if (again) @as(u32, 3) else 1, canned.calls.load(.monotonic));
        // What cannot be used leaves the keys there were.
        canned.body = "no keys";
        for (0..2) |_| try testing.expect(!try passes(a, v, try (try Signer.init("made up")).token(a, "{}")));
        try testing.expect(try passes(a, v, try (if (again) new else old).token(a, "{}")));
    }
}

test "a fetch that failed is not tried again at once" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const signer: Signer = try .init("one");
    var canned: Canned = .{ .body = try keySet(a, &.{signer}), .status = .bad_gateway };
    var jwt = try jwtFor(&canned, .fromSeconds(3600));
    defer jwt.deinit();
    for (0..3) |_| try testing.expect(!try passes(a, jwt.verifier(), try signer.token(a, "{}")));
    try testing.expectEqual(1, canned.calls.load(.monotonic));
}

test "tokens that come together wait for one fetch, which outlives the request that began it" {
    const io = testing.io;
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const signer: Signer = try .init("one");
    const token = try signer.token(a, "{}");
    var gate: Io.Event = .unset;
    var canned: Canned = .{ .body = try keySet(a, &.{signer}), .gate = &gate };
    var jwt = try jwtFor(&canned, .fromSeconds(3600));
    defer jwt.deinit();

    const Caller = struct {
        fn run(v: auth.Verifier, t: []const u8) anyerror!bool {
            var own: std.heap.ArenaAllocator = .init(testing.allocator);
            defer own.deinit();
            return passes(own.allocator(), v, t);
        }
    };
    var first = try io.concurrent(Caller.run, .{ jwt.verifier(), token });
    try canned.arrived.wait(io);
    try testing.expectError(error.Canceled, first.cancel(io));
    var others: [4]@TypeOf(first) = undefined;
    for (&others) |*other| other.* = try io.concurrent(Caller.run, .{ jwt.verifier(), token });
    gate.set(io);
    for (&others) |*other| try testing.expect(try other.await(io));
    try testing.expectEqual(1, canned.calls.load(.monotonic));
}

test "a server that goes away while keys are fetched does not wait for them" {
    const io = testing.io;
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const signer: Signer = try .init("one");
    var never: Io.Event = .unset;
    var canned: Canned = .{ .body = "", .gate = &never };
    var jwt = try jwtFor(&canned, .fromSeconds(3600));
    const v = jwt.verifier();
    var caller = try io.concurrent(passes, .{ a, v, try signer.token(a, "{}") });
    try canned.arrived.wait(io);
    try testing.expectError(error.Canceled, caller.cancel(io));
    jwt.deinit();
}

test "a request that takes too long is given up" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    var canned: Canned = .{ .body = "", .sleep = .fromSeconds(3600) };
    try testing.expectError(error.Timeout, canned.fetcher().fetch(arena.allocator(), testing.io, .{ .url = "", .timeout = .fromMilliseconds(5) }));
}

test "keys that an algorithm cannot use are refused at once" {
    const io = testing.io;
    const gpa = testing.allocator;
    const J = auth.Jwt;
    try testing.expectError(error.PublicKeyAsSecret, J.init(gpa, io, .{ .key = .{ .jwks_url = "https://x" }, .algorithm = .HS256 }));
    try testing.expectError(error.PublicKeyAsSecret, J.init(gpa, io, .{ .key = .{ .secret = "-----BEGIN PUBLIC KEY-----" }, .algorithm = .HS256 }));
    try testing.expectError(error.PublicKeyAsSecret, J.init(gpa, io, .{ .key = .{ .public_key = "-----BEGIN PUBLIC KEY-----" }, .algorithm = .HS256 }));
    try testing.expectError(error.InvalidKey, J.init(gpa, io, .{ .key = .{ .secret = "" }, .algorithm = .HS256 }));
    try testing.expectError(error.InvalidKey, J.init(gpa, io, .{ .key = .{ .secret = "s" } }));
    try testing.expectError(error.InvalidKey, J.init(gpa, io, .{ .key = .{ .public_key = "no key" } }));
}

test "an answer about a token is kept only when asked to, and not past the token's end" {
    const io = testing.io;
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const now = Io.Timestamp.now(io, .real).toSeconds();
    const lasting = "{\"active\":true,\"client_id\":\"c\",\"sub\":\"s\",\"scope\":\"a b\",\"x\":[1,{\"y\":2.5}]}";
    for ([_]struct { body: []const u8, status: std.http.Status = .ok, ttl: ?Io.Duration = .fromSeconds(3600), calls: u32 }{
        .{ .body = lasting, .calls = 1 },
        .{ .body = lasting, .ttl = null, .calls = 3 },
        .{ .body = lasting, .ttl = .fromNanoseconds(1), .calls = 3 },
        .{ .body = "{\"active\":false}", .calls = 3 },
        .{ .body = lasting, .status = .bad_gateway, .calls = 3 },
        .{ .body = try std.fmt.allocPrint(a, "{{\"active\":true,\"client_id\":\"c\",\"exp\":{d}}}", .{now + 1000}), .calls = 1 },
    }) |case| {
        errdefer std.debug.print("body: {s}\n", .{case.body});
        var canned: Canned = .{ .body = case.body, .status = case.status };
        var v: auth.Introspection = .init(testing.allocator, io, .{
            .url = "https://idp.example.com/introspect",
            .client_id = "me",
            .client_secret = "secret",
            .cache_ttl = case.ttl,
            .fetcher = canned.fetcher(),
        });
        defer v.deinit();
        const first = try v.verifier().verify(a, io, "t", here);
        for (0..2) |_| try testing.expectEqualStrings(
            try json.Stringify.valueAlloc(a, first, .{}),
            try json.Stringify.valueAlloc(a, try v.verifier().verify(a, io, "t", here), .{}),
        );
        try testing.expectEqual(case.calls, canned.calls.load(.monotonic));
        _ = try v.verifier().verify(a, io, "another", here);
        try testing.expectEqual(case.calls + 1, canned.calls.load(.monotonic));
    }
}

test "fixed tokens" {
    const io = testing.io;
    const a = testing.allocator;
    const v: auth.StaticTokens = .{ .required_scopes = &.{"read"}, .tokens = &.{
        .{ .token = "good", .client_id = "c", .scopes = &.{ "read", "write" }, .subject = "s", .expires_at = 4_102_444_800 },
        .{ .token = "narrow", .client_id = "c", .scopes = &.{"write"} },
        .{ .token = "stale", .client_id = "c", .scopes = &.{"read"}, .expires_at = 946_684_800 },
    } };
    const good = (try v.verifier().verify(a, io, "good", here)).valid;
    try testing.expectEqualStrings("c", good.client_id.?);
    try testing.expectEqualStrings("s", good.subject.?);
    for ([_][]const u8{ "narrow", "stale", "goo", "" }) |token|
        try testing.expectEqualStrings(auth.refusal, (try v.verifier().verify(a, io, token, here)).invalid);
}

/// An authorization server and an MCP server in one, over real HTTP.
const Site = struct {
    keys: []const u8,

    pub fn jwks(site: *Site, _: *fastmcp.HttpRequest) fastmcp.HttpResponse {
        return .{ .body = site.keys };
    }
    pub fn moved(_: *fastmcp.HttpRequest) fastmcp.HttpResponse {
        return .{ .status = .found, .headers = &.{.{ .name = "location", .value = "/jwks" }} };
    }
    pub fn introspect(request: *fastmcp.HttpRequest) !fastmcp.HttpResponse {
        const form = try request.body(1024);
        const active = std.mem.eql(u8, form, "token=opaque&token_type_hint=access_token");
        return .fromJson(request.arena, .{ .active = active, .client_id = "c", .sub = "from introspection" });
    }
    pub fn whoami(ctx: *fastmcp.Context) ![]const u8 {
        return ctx.auth().?.subject orelse "nobody";
    }

    const Server = fastmcp.Server(Site, .{
        .name = "site",
        .version = "0",
        .tools = .{ .whoami = .{} },
        .routes = .{
            .jwks = .{ .path = "/jwks" },
            .moved = .{ .path = "/moved" },
            .introspect = .{ .path = "/introspect", .methods = &.{.POST} },
        },
    });

    fn serve(server: *Server.Mcp, listener: *Io.net.Server, route: mcp.http.Route, verifier: ?auth.Verifier) Io.Cancelable!void {
        return mcp.http.serveListener(server, testing.io, testing.allocator, listener, .{
            .fallback = route,
            .auth = if (verifier) |v| .{ .verifier = v, .resource = here } else null,
        });
    }
};

test "tokens over HTTP, with keys and answers fetched over HTTP" {
    const io = testing.io;
    const gpa = testing.allocator;
    var arena: std.heap.ArenaAllocator = .init(gpa);
    defer arena.deinit();
    const a = arena.allocator();
    const signer: Signer = try .init("one");
    var site: Site = .{ .keys = try keySet(a, &.{signer}) };
    var server: Site.Server = undefined;
    try server.init(io, gpa, &site);
    defer server.deinit();
    var router = try server.router(a, "/mcp", null);
    const address = try Io.net.IpAddress.parse("127.0.0.1", 0);

    var issuer = try address.listen(io, .{ .reuse_address = true });
    defer issuer.deinit(io);
    var issuing = try io.concurrent(Site.serve, .{ &server.mcp, &issuer, router.route(), null });
    defer issuing.cancel(io) catch {};
    const base = try std.fmt.allocPrint(a, "http://127.0.0.1:{d}", .{issuer.socket.address.getPort()});

    const claims = "{\"sub\":\"from a signed token\",\"aud\":\"" ++ here ++ "\"}";
    for ([_]struct { []const u8, []const u8, ?[]const u8 }{
        .{ "/jwks", try signer.token(a, claims), "from a signed token" },
        .{ "/jwks", "opaque", null },
        .{ "/moved", try signer.token(a, claims), null },
        .{ "/introspect", "opaque", "from introspection" },
        .{ "/introspect", "other", null },
    }) |case| {
        const path, const token, const want = case;
        errdefer std.debug.print("{s} {s}\n", .{ path, token });
        const url = try std.mem.concat(a, u8, &.{ base, path });
        var jwt: auth.Jwt = try .init(gpa, io, .{ .key = .{ .jwks_url = url }, .algorithm = .EdDSA });
        defer jwt.deinit();
        var introspection: auth.Introspection = .init(gpa, io, .{ .url = url, .client_id = "me", .client_secret = "s" });
        defer introspection.deinit();
        const verifier = if (std.mem.eql(u8, path, "/introspect")) introspection.verifier() else jwt.verifier();

        var listener = try address.listen(io, .{ .reuse_address = true });
        defer listener.deinit(io);
        var serving = try io.concurrent(Site.serve, .{ &server.mcp, &listener, router.route(), verifier });
        defer serving.cancel(io) catch {};
        var none: struct {} = .{};
        var client = try mcp.Client(@TypeOf(none)).init(gpa, io, &none, try std.fmt.allocPrint(a, "http://127.0.0.1:{d}/mcp", .{listener.socket.address.getPort()}), .{
            .info = .{ .name = "t", .version = "0" },
            .headers = &.{.{ .name = "Authorization", .value = try std.fmt.allocPrint(a, "Bearer {s}", .{token}) }},
        });
        defer client.deinit();
        const answer = client.callTool(a, "whoami", .{ .object = .empty });
        if (want) |subject| {
            try testing.expectEqualStrings(subject, fastmcp.testing.firstText((try answer).result).?);
        } else try testing.expectError(error.Unauthorized, answer);
    }
}

test "running out of memory is not a refusal, and leaks nothing" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const signer: Signer = try .init("one");
    const token = try signer.token(a, "{\"sub\":\"u\",\"scope\":\"a b\",\"x\":[1,{\"y\":2.5}]}");
    // The key of RFC 8410: an algorithm's name, then the bytes.
    const der = "\x30\x2a\x30\x05\x06\x03\x2b\x65\x70\x03\x21\x00".* ++ signer.pair.public_key.toBytes();
    const base64 = std.base64.standard.Encoder;
    var text: [base64.calcSize(der.len)]u8 = undefined;
    const pem = try std.fmt.allocPrint(a, "-----BEGIN PUBLIC KEY-----\n{s}\n-----END PUBLIC KEY-----\n", .{base64.encode(&text, &der)});

    const Run = struct {
        fn signed(gpa: Allocator, key: []const u8, given: []const u8) !void {
            var jwt: auth.Jwt = try .init(gpa, testing.io, .{ .key = .{ .public_key = key }, .algorithm = .EdDSA, .audience = .any });
            defer jwt.deinit();
            try valid(gpa, jwt.verifier(), given);
        }
        fn introspected(gpa: Allocator) !void {
            var canned: Canned = .{ .body = "{\"active\":true,\"client_id\":\"c\",\"sub\":\"s\",\"scope\":\"a b\",\"x\":[1,{\"y\":2.5}]}" };
            var v: auth.Introspection = .init(gpa, testing.io, .{
                .url = "https://idp.example.com/introspect",
                .client_id = "me",
                .client_secret = "secret",
                .cache_ttl = .fromSeconds(3600),
                .fetcher = canned.fetcher(),
            });
            defer v.deinit();
            for (0..2) |_| try valid(gpa, v.verifier(), "t");
        }
        fn valid(gpa: Allocator, v: auth.Verifier, given: []const u8) !void {
            var request: std.heap.ArenaAllocator = .init(gpa);
            defer request.deinit();
            try testing.expect(try v.verify(request.allocator(), testing.io, given, here) == .valid);
        }
    };
    try testing.checkAllAllocationFailures(testing.allocator, Run.signed, .{ pem, token });
    try testing.checkAllAllocationFailures(testing.allocator, Run.introspected, .{});
}

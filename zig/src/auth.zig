//! Checking bearer tokens: signed ones (`Jwt`), opaque ones the
//! authorization server is asked about (`Introspection`), and fixed ones
//! for development (`StaticTokens`). Each gives a `verifier()` for
//! `RunOptions.auth`, and a tool reads what it learned with `ctx.auth()`.

const std = @import("std");
const mcp = @import("mcp");
const jose = @import("jose.zig");
const fetching = @import("fetch.zig");
const store = @import("store.zig");
const Io = std.Io;
const json = std.json;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const log = std.log.scoped(.fastmcp);

pub const Algorithm = jose.Algorithm;
pub const Fetcher = fetching.Fetcher;
pub const Verifier = mcp.resource_server.Verifier;
pub const Verdict = mcp.resource_server.Verdict;
pub const TokenInfo = mcp.resource_server.TokenInfo;

/// What a client is told about any token that does not pass. Why it did not
/// is for the server's log.
pub const refusal = "Authentication failed. The provided bearer token is invalid, expired, or no longer recognized by the server. To resolve: clear authentication tokens in your MCP client and reconnect. Your client should automatically re-register and obtain new tokens.";

/// Which tokens are meant for this server, by their `aud`.
pub const Audience = union(enum) {
    /// Those for `auth.resource`, the server's own address, as the MCP
    /// authorization specification demands.
    resource,
    /// Those for at least one of these.
    one_of: []const []const u8,
    /// All, also those issued for another server.
    any,
};

/// Checks JSON Web Tokens against a key, or the keys a server publishes.
/// Keep it where it is after `init`, until `deinit`.
pub const Jwt = struct {
    gpa: Allocator,
    options: Options,
    keys: union(enum) { one: struct { key: jose.Key, arena: std.heap.ArenaAllocator }, published: *KeySet },

    /// Borrowed until `deinit`.
    pub const Options = struct {
        key: union(enum) {
            /// A PEM public key or certificate.
            public_key: []const u8,
            /// The secret shared with the issuer, for the HS algorithms.
            secret: []const u8,
            /// The address of the issuer's JSON Web Key Set.
            jwks_url: []const u8,
        },
        /// The only one accepted, whatever a token says.
        algorithm: Algorithm = .RS256,
        /// The accepted `iss`. Empty accepts any.
        issuers: []const []const u8 = &.{},
        audience: Audience = .resource,
        /// A token without these is refused as invalid (401), as python
        /// does. `auth.required_scopes` tells a client which scopes it lacks
        /// (403), which lets it ask for them.
        required_scopes: []const []const u8 = &.{},
        /// The least time between two fetches of the key set.
        refresh_interval: Io.Duration = .fromSeconds(30),
        /// Fetches the key set. Null uses std's HTTP client.
        fetcher: ?Fetcher = null,
    };

    pub const InitError = Allocator.Error || error{
        /// The key does not parse, or is of another kind than the algorithm.
        InvalidKey,
        /// An HS algorithm with keys that are public: anyone could sign.
        PublicKeyAsSecret,
    };

    pub fn init(gpa: Allocator, io: Io, options: Options) InitError!Jwt {
        const symmetric = options.algorithm.symmetric();
        switch (options.key) {
            .jwks_url => |url| {
                if (symmetric) return error.PublicKeyAsSecret;
                return .{ .gpa = gpa, .options = options, .keys = .{ .published = try .create(gpa, io, url, options) } };
            },
            .secret => |secret| {
                if (!symmetric or secret.len == 0) return error.InvalidKey;
                for ([_][]const u8{ "-----BEGIN", "ssh-", "ecdsa-" }) |mark|
                    if (std.mem.indexOf(u8, secret, mark) != null) return error.PublicKeyAsSecret;
                return .{ .gpa = gpa, .options = options, .keys = .{ .one = .{ .key = .{ .secret = secret }, .arena = .init(gpa) } } };
            },
            .public_key => |pem| {
                if (symmetric) return error.PublicKeyAsSecret;
                var arena: std.heap.ArenaAllocator = .init(gpa);
                errdefer arena.deinit();
                const key: jose.Key = try .fromPem(arena.allocator(), pem);
                const fits = switch (options.algorithm) {
                    .HS256, .HS384, .HS512 => unreachable,
                    .RS256, .RS384, .RS512, .PS256, .PS384, .PS512 => key == .rsa,
                    .ES256 => key == .p256,
                    .ES384 => key == .p384,
                    .ES512 => key == .p521,
                    .EdDSA => key == .ed25519 or key == .ed448,
                    .Ed25519 => key == .ed25519,
                    .Ed448 => key == .ed448,
                };
                if (!fits) return error.InvalidKey;
                return .{ .gpa = gpa, .options = options, .keys = .{ .one = .{ .key = key, .arena = arena } } };
            },
        }
    }

    pub fn deinit(v: *Jwt) void {
        switch (v.keys) {
            .one => |*one| one.arena.deinit(),
            .published => |set| set.destroy(),
        }
        v.* = undefined;
    }

    pub fn verifier(v: *Jwt) Verifier {
        return .{ .ptr = v, .verifyFn = verify };
    }

    fn verify(ptr: *anyopaque, arena: Allocator, io: Io, token: []const u8, resource: []const u8) anyerror!Verdict {
        const v: *Jwt = @ptrCast(@alignCast(ptr));
        const info = v.check(arena, io, token, resource) catch |err| switch (err) {
            error.OutOfMemory, error.Canceled => |e| return e,
            else => {
                log.info("token refused: {s}", .{@errorName(err)});
                return .{ .invalid = refusal };
            },
        };
        return .{ .valid = info };
    }

    fn check(v: *Jwt, arena: Allocator, io: Io, token: []const u8, resource: []const u8) !TokenInfo {
        const jws: jose.Jws = try .parse(arena, token);
        if (!eql(u8, jws.string("alg").?, @tagName(v.options.algorithm))) return error.WrongAlgorithm;
        const key = switch (v.keys) {
            .one => |one| one.key,
            .published => |set| try set.find(io, jws.string("kid") orelse "") orelse return error.UnknownKey,
        };
        try jose.verify(v.options.algorithm, &key, jws.message, jws.signature);
        const claims = try jose.parseObject(arena, jws.payload);

        const now = unixNow(io);
        const exp = get(claims, "exp");
        if (exp) |e| if ((number(e) orelse return error.Malformed) < now) return error.Expired;
        if (get(claims, "nbf")) |e| if ((number(e) orelse return error.Malformed) > now + 30) return error.NotValidYet;
        if (v.options.issuers.len > 0) {
            const iss = get(claims, "iss") orelse return error.WrongIssuer;
            if (iss != .string or !contains(v.options.issuers, iss.string)) return error.WrongIssuer;
        }
        if (!forUs(v.options.audience, get(claims, "aud") orelse .null, resource)) return error.WrongAudience;

        const scopes = try jwtScopes(arena, claims);
        for (v.options.required_scopes) |scope| if (!contains(scopes, scope)) return error.ScopeMissing;
        const client = for ([_][]const u8{ "client_id", "azp", "sub" }) |name| {
            const value = get(claims, name) orelse continue;
            if (truthy(value)) break try text(arena, value);
        } else "unknown";
        return .{
            .token = token,
            .client_id = client,
            .subject = try subject(claims),
            .scopes = scopes,
            .expires_at = if (exp) |e| seconds(number(e).?) else null,
            .extra = .{ .object = claims },
        };
    }

    fn forUs(audience: Audience, aud: json.Value, resource: []const u8) bool {
        const accepted: []const []const u8 = switch (audience) {
            .any => return true,
            .one_of => |list| list,
            .resource => &.{resource},
        };
        const given = switch (aud) {
            .array => |a| a.items,
            else => &.{aud},
        };
        for (given) |item| if (item == .string) {
            if (contains(accepted, item.string)) return true;
            if (audience == .resource and mcp.resource_server.sameResource(item.string, resource)) return true;
        };
        return false;
    }

    fn jwtScopes(arena: Allocator, claims: json.ObjectMap) ![]const []const u8 {
        for ([_][]const u8{ "scope", "scp" }) |name| switch (get(claims, name) orelse continue) {
            .string => |s| return words(arena, s),
            .array => |a| {
                const scopes = try arena.alloc([]const u8, a.items.len);
                for (scopes, a.items) |*scope, item| scope.* = if (item == .string) item.string else return error.Malformed;
                return scopes;
            },
            else => {},
        };
        return &.{};
    }
};

/// The keys at an address. A set serves for an hour. A token with a key it
/// does not have fetches it again, but not more often than `interval`, also
/// after a fetch that failed, so that made-up tokens cannot turn the server
/// against its issuer.
const KeySet = struct {
    gpa: Allocator,
    io: Io,
    url: []const u8,
    key_type: []const u8,
    interval: Io.Duration,
    client: fetching.Client,
    fetcher: ?Fetcher,
    /// The fetch under way. It belongs to no request: one that hangs up
    /// would otherwise take with it what the others wait for, and the next
    /// try would have to wait for `interval`.
    group: Io.Group = .init,
    mutex: Io.Mutex = .init,
    ended: Io.Condition = .init,
    /// Guarded by `mutex`, which is not held while fetching.
    state: struct {
        fetching: bool = false,
        /// How many fetches have ended.
        rounds: u64 = 0,
        tried: ?Io.Timestamp = null,
        fetched: ?Io.Timestamp = null,
        keys: Keys = .{},
    } = .{},

    const lifetime: Io.Duration = .fromSeconds(60 * 60);
    /// Files the key without a `kid`. A token may name it so, as in python.
    const unnamed = "_default";

    const Keys = struct {
        arena: std.heap.ArenaAllocator.State = .{},
        map: std.StringArrayHashMapUnmanaged(jose.Key) = .empty,
    };

    fn create(gpa: Allocator, io: Io, url: []const u8, options: Jwt.Options) Allocator.Error!*KeySet {
        const set = try gpa.create(KeySet);
        set.* = .{
            .gpa = gpa,
            .io = io,
            .url = url,
            .key_type = options.algorithm.keyType(),
            .interval = options.refresh_interval,
            .client = .init(gpa, io),
            .fetcher = options.fetcher,
        };
        return set;
    }

    fn destroy(set: *KeySet) void {
        set.group.cancel(set.io);
        set.client.deinit();
        set.state.keys.arena.promote(set.gpa).deinit();
        set.gpa.destroy(set);
    }

    /// The key named `kid`, or the only one when a token names none.
    fn find(set: *KeySet, io: Io, kid: []const u8) Io.Cancelable!?jose.Key {
        try set.mutex.lock(io);
        defer set.mutex.unlock(io);
        var asked = false;
        while (true) {
            const state = &set.state;
            if (state.fetched) |at| if (at.untilNow(io, .boot).toNanoseconds() < lifetime.toNanoseconds()) {
                if (kid.len == 0 and state.keys.map.count() == 1) return state.keys.map.values()[0];
                if (kid.len > 0) if (state.keys.map.get(kid)) |key| return key;
            };
            if (!state.fetching) {
                if (asked) return null;
                if (state.tried) |at| if (at.untilNow(io, .boot).toNanoseconds() < set.interval.toNanoseconds()) return null;
                asked = true;
                state.tried = .now(io, .boot);
                state.fetching = true;
                set.group.concurrent(io, refresh, .{set}) catch |err| {
                    log.warn("cannot fetch the key set: {s}", .{@errorName(err)});
                    state.fetching = false;
                    return null;
                };
            }
            const round = state.rounds;
            while (state.rounds == round) try set.ended.wait(io, &set.mutex);
        }
    }

    fn refresh(set: *KeySet) Io.Cancelable!void {
        const io = set.io;
        var keys: ?Keys = set.load() catch |err| failed: {
            log.warn("the key set at {s} cannot be used: {s}", .{ set.url, @errorName(err) });
            break :failed null;
        };
        set.mutex.lockUncancelable(io);
        if (keys) |*new| {
            std.mem.swap(Keys, &set.state.keys, new);
            set.state.fetched = .now(io, .boot);
        }
        set.state.fetching = false;
        set.state.rounds += 1;
        set.mutex.unlock(io);
        set.ended.broadcast(io);
        if (keys) |old| old.arena.promote(set.gpa).deinit();
    }

    /// The usable keys of the set. One of another type, or with a flaw, is
    /// left out (RFC 7517 section 5).
    fn load(set: *KeySet) !Keys {
        var scratch: std.heap.ArenaAllocator = .init(set.gpa);
        defer scratch.deinit();
        const temporary = scratch.allocator();
        const fetcher = set.fetcher orelse set.client.fetcher();
        const response = try fetcher.fetch(set.io, temporary, .{
            .url = set.url,
            .headers = &.{.{ .name = "accept", .value = "application/json" }},
        });
        if (response.status.class() != .success) return error.UnexpectedStatus;
        const document = try jose.parseObject(temporary, response.body);

        var arena: std.heap.ArenaAllocator = .init(set.gpa);
        errdefer arena.deinit();
        const a = arena.allocator();
        var map: std.StringArrayHashMapUnmanaged(jose.Key) = .empty;
        const entries: []const json.Value = switch (document.get("keys") orelse json.Value{ .string = "" }) {
            .array => |list| list.items,
            .string, .object => &.{},
            else => return error.Malformed,
        };
        for (entries) |entry| {
            if (entry != .object) continue;
            const kid = entry.object.get("kid") orelse json.Value{ .string = "" };
            // Python gives up on a set with such a key.
            if ((kid == .array or kid == .object) and truthy(kid)) return error.Malformed;
            const kty = entry.object.get("kty") orelse continue;
            if (kty != .string or !eql(u8, kty.string, set.key_type)) continue;
            const key = jose.Key.fromJwk(entry.object) catch continue;
            const name = if (kid == .string and kid.string.len > 0) kid.string else unnamed;
            try map.put(a, try a.dupe(u8, name), key);
        }
        return .{ .arena = arena.state, .map = map };
    }
};

/// Asks the authorization server about each token (RFC 7662), for opaque
/// tokens and for ones that can be revoked. Keep it where it is after
/// `init`, until `deinit`.
pub const Introspection = struct {
    options: Options,
    client: fetching.Client,
    cache: store.Memory,

    /// Borrowed until `deinit`.
    pub const Options = struct {
        url: []const u8,
        /// This server's credentials at the authorization server.
        client_id: []const u8,
        client_secret: []const u8,
        /// Whether they go in the `Authorization` header or in the form.
        client_auth: enum { basic, post } = .basic,
        timeout: Io.Duration = .fromSeconds(10),
        /// See `Jwt.Options.required_scopes`.
        required_scopes: []const []const u8 = &.{},
        /// `any` trusts the authorization server, which was told who asks,
        /// to call a token for another server inactive.
        audience: Audience = .any,
        /// How long to believe an answer about a valid token. Null asks
        /// every time, so that a revoked token stops working at once.
        cache_ttl: ?Io.Duration = null,
        max_cached: usize = 10_000,
        /// Null uses std's HTTP client.
        fetcher: ?Fetcher = null,
    };

    pub fn init(gpa: Allocator, io: Io, options: Options) Introspection {
        return .{
            .options = options,
            .client = .init(gpa, io),
            .cache = .{ .gpa = gpa, .max_entries = options.max_cached },
        };
    }

    pub fn deinit(v: *Introspection) void {
        v.client.deinit();
        v.cache.deinit();
        v.* = undefined;
    }

    pub fn verifier(v: *Introspection) Verifier {
        return .{ .ptr = v, .verifyFn = verify };
    }

    /// What is kept of a valid token.
    const Known = struct {
        client_id: []const u8,
        subject: ?[]const u8,
        scopes: []const []const u8,
        expires_at: ?i64,
        claims: json.Value,
    };

    const collection = "introspection";

    fn verify(ptr: *anyopaque, arena: Allocator, io: Io, token: []const u8, resource: []const u8) anyerror!Verdict {
        const v: *Introspection = @ptrCast(@alignCast(ptr));
        const known = v.lookUp(arena, io, token, resource) catch |err| switch (err) {
            error.OutOfMemory, error.Canceled => |e| return e,
            error.Inactive, error.Expired, error.WrongAudience, error.ScopeMissing => {
                log.info("token refused: {s}", .{@errorName(err)});
                return .{ .invalid = refusal };
            },
            else => {
                log.warn("cannot ask {s} about a token: {s}", .{ v.options.url, @errorName(err) });
                return .{ .invalid = refusal };
            },
        };
        return .{ .valid = .{
            .token = token,
            .client_id = known.client_id,
            .subject = known.subject,
            .scopes = known.scopes,
            .expires_at = known.expires_at,
            .extra = known.claims,
        } };
    }

    fn lookUp(v: *Introspection, arena: Allocator, io: Io, token: []const u8, resource: []const u8) !Known {
        const ttl = v.options.cache_ttl orelse return v.ask(arena, io, token, resource);
        // Only a digest is kept, not a token someone could use.
        var digest: [32]u8 = undefined;
        std.crypto.hash.sha2.Sha256.hash(token, &digest, .{});
        const key = std.fmt.bytesToHex(digest, .lower);
        const cache = v.cache.store();
        if (try cache.get(io, arena, collection, &key)) |found|
            return json.parseFromSliceLeaky(Known, arena, found, .{});

        const answer = try v.ask(arena, io, token, resource);
        var lasts = ttl.toNanoseconds();
        if (answer.expires_at) |at| {
            const left = @as(f64, @floatFromInt(at)) - unixNow(io);
            lasts = @min(lasts, std.math.lossyCast(@TypeOf(lasts), left * std.time.ns_per_s));
        }
        if (lasts > 0) _ = try cache.put(io, collection, &key, try json.Stringify.valueAlloc(arena, answer, .{}), .{
            .ttl = .fromNanoseconds(lasts),
        });
        return answer;
    }

    fn ask(v: *Introspection, arena: Allocator, io: Io, token: []const u8, resource: []const u8) !Known {
        const o = v.options;
        var fields: std.ArrayList([2][]const u8) = .empty;
        try fields.appendSlice(arena, &.{ .{ "token", token }, .{ "token_type_hint", "access_token" } });
        var headers: std.ArrayList(std.http.Header) = .empty;
        try headers.appendSlice(arena, &.{
            .{ .name = "content-type", .value = "application/x-www-form-urlencoded" },
            .{ .name = "accept", .value = "application/json" },
        });
        switch (o.client_auth) {
            .basic => {
                const pair = try std.mem.concat(arena, u8, &.{ o.client_id, ":", o.client_secret });
                const encoder = std.base64.standard.Encoder;
                const encoded = encoder.encode(try arena.alloc(u8, encoder.calcSize(pair.len)), pair);
                try headers.append(arena, .{ .name = "authorization", .value = try std.mem.concat(arena, u8, &.{ "Basic ", encoded }) });
            },
            .post => try fields.appendSlice(arena, &.{ .{ "client_id", o.client_id }, .{ "client_secret", o.client_secret } }),
        }
        const fetcher = o.fetcher orelse v.client.fetcher();
        const response = try fetcher.fetch(io, arena, .{
            .url = o.url,
            .method = .POST,
            .headers = headers.items,
            .body = try fetching.form(arena, fields.items),
            .timeout = o.timeout,
        });
        if (response.status != .ok) return error.UnexpectedStatus;
        const data = try jose.parseObject(arena, response.body);

        const active = data.get("active") orelse return error.Inactive;
        if (active != .bool or !active.bool) return error.Inactive;
        const exp: ?f64 = if (get(data, "exp")) |e| number(e) orelse return error.Malformed else null;
        if (exp) |e| if (e != 0 and e < unixNow(io)) return error.Expired;
        const aud = data.get("aud") orelse .null;
        if (o.audience != .any) {
            if (aud == .array) for (aud.array.items) |item| if (item != .string or item.string.len == 0) return error.WrongAudience;
            if (!Jwt.forUs(o.audience, aud, resource)) return error.WrongAudience;
        }
        const scopes: []const []const u8 = switch (data.get("scope") orelse .null) {
            .string => |s| try words(arena, s),
            .array => |list| scopes: {
                var scopes: std.ArrayList([]const u8) = .empty;
                for (list.items) |item| if (truthy(item)) try scopes.append(arena, try text(arena, item));
                break :scopes scopes.items;
            },
            else => &.{},
        };
        for (o.required_scopes) |scope| if (!contains(scopes, scope)) return error.ScopeMissing;
        const client = data.get("client_id") orelse .null;
        return .{
            .client_id = try text(arena, if (truthy(client)) client else data.get("sub") orelse .{ .string = "unknown" }),
            .subject = try subject(data),
            .scopes = scopes,
            // Zero says that it does not expire.
            .expires_at = if (exp) |e| if (seconds(e) == 0) null else seconds(e) else null,
            .claims = .{ .object = data },
        };
    }
};

/// Accepts fixed tokens. For development and tests: they are in the
/// program, and they do not expire by themselves.
pub const StaticTokens = struct {
    tokens: []const Token,
    /// See `Jwt.Options.required_scopes`.
    required_scopes: []const []const u8 = &.{},

    pub const Token = struct {
        token: []const u8,
        client_id: []const u8,
        scopes: []const []const u8 = &.{},
        subject: ?[]const u8 = null,
        /// In Unix seconds.
        expires_at: ?i64 = null,
        claims: ?json.Value = null,
    };

    pub fn verifier(v: *const StaticTokens) Verifier {
        return .{ .ptr = @constCast(v), .verifyFn = verify };
    }

    fn verify(ptr: *anyopaque, _: Allocator, io: Io, token: []const u8, _: []const u8) anyerror!Verdict {
        const v: *const StaticTokens = @ptrCast(@alignCast(ptr));
        const found = for (v.tokens) |t| {
            if (eql(u8, t.token, token)) break t;
        } else return .{ .invalid = refusal };
        if (found.expires_at) |at| if (@as(f64, @floatFromInt(at)) < unixNow(io)) return .{ .invalid = refusal };
        for (v.required_scopes) |scope| if (!contains(found.scopes, scope)) return .{ .invalid = refusal };
        return .{ .valid = .{
            .token = token,
            .client_id = found.client_id,
            .subject = found.subject,
            .scopes = found.scopes,
            .expires_at = found.expires_at,
            .extra = found.claims,
        } };
    }
};

fn unixNow(io: Io) f64 {
    return @as(f64, @floatFromInt(Io.Timestamp.now(io, .real).toNanoseconds())) / std.time.ns_per_s;
}

fn contains(list: []const []const u8, item: []const u8) bool {
    for (list) |x| if (eql(u8, x, item)) return true;
    return false;
}

/// A claim that is there and not null.
fn get(claims: json.ObjectMap, name: []const u8) ?json.Value {
    const value = claims.get(name) orelse return null;
    return if (value == .null) null else value;
}

fn subject(claims: json.ObjectMap) error{Malformed}!?[]const u8 {
    const sub = get(claims, "sub") orelse return null;
    return if (sub == .string) sub.string else error.Malformed;
}

/// A claim as python compares it with a time, where `true` is 1.
fn number(value: json.Value) ?f64 {
    return switch (value) {
        .integer => |i| @floatFromInt(i),
        .float => |f| f,
        .number_string => |s| std.fmt.parseFloat(f64, s) catch null,
        .bool => |b| @floatFromInt(@intFromBool(b)),
        else => null,
    };
}

fn seconds(n: f64) i64 {
    return std.math.lossyCast(i64, n);
}

fn truthy(value: json.Value) bool {
    return switch (value) {
        .null => false,
        .bool => |b| b,
        .string => |s| s.len > 0,
        .array => |a| a.items.len > 0,
        .object => |o| o.count() > 0,
        .integer, .float, .number_string => number(value) != 0,
    };
}

/// What python's `str` makes of a claim that should have been a string. It
/// would spell out a list or an object, which names no one: those are
/// refused here.
fn text(arena: Allocator, value: json.Value) (Allocator.Error || error{Malformed})![]const u8 {
    return switch (value) {
        .null => "None",
        .bool => |b| if (b) "True" else "False",
        .string, .number_string => |s| s,
        .integer => |i| std.fmt.allocPrint(arena, "{d}", .{i}),
        .float => |f| {
            const size = @abs(f);
            if (size != 0 and (size < 1e-4 or size >= 1e16)) {
                const short = try std.fmt.allocPrint(arena, "{e}", .{f});
                const at = std.mem.indexOfScalar(u8, short, 'e').?;
                const negative = short[at + 1] == '-';
                const digits = short[at + 1 + @intFromBool(negative) ..];
                return std.fmt.allocPrint(arena, "{s}e{c}{s}{s}", .{
                    short[0..at],
                    @as(u8, if (negative) '-' else '+'),
                    if (digits.len < 2) "0" else "",
                    digits,
                });
            }
            return std.fmt.allocPrint(arena, "{d}{s}", .{ f, if (f == @trunc(f)) ".0" else "" });
        },
        .array, .object => error.Malformed,
    };
}

/// The text between whitespace, in python's sense of it.
fn words(arena: Allocator, s: []const u8) (Allocator.Error || error{Malformed})![]const []const u8 {
    var list: std.ArrayList([]const u8) = .empty;
    var start: ?usize = null;
    var i: usize = 0;
    while (i < s.len) {
        const length = std.unicode.utf8ByteSequenceLength(s[i]) catch return error.Malformed;
        const space = switch (std.unicode.utf8Decode(s[i..][0..length]) catch return error.Malformed) {
            0x09...0x0d, 0x1c...0x20, 0x85, 0xa0, 0x1680, 0x2000...0x200a, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000 => true,
            else => false,
        };
        if (space) {
            if (start) |from| try list.append(arena, s[from..i]);
            start = null;
        } else if (start == null) start = i;
        i += length;
    }
    if (start) |from| try list.append(arena, s[from..]);
    return list.items;
}

test {
    _ = @import("auth_tests.zig");
}

//! Middleware that answers from what was answered before.

const std = @import("std");
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;

const mcp = @import("mcp");
const mw = @import("../middleware.zig");
const components = @import("../components.zig");
const wire = @import("../wire.zig");
const Store = @import("../store.zig").Store;
const Memory = @import("../store.zig").Memory;
const Context = @import("../root.zig").Context;
const ClientOf = @import("limits.zig").ClientOf;
const log = std.log.scoped(.fastmcp);

const minute = 60_000;

/// Answers a repeated `tools/call`, `resources/read`, `prompts/get` or list
/// from the first answer, as python FastMCP's `ResponseCachingMiddleware`.
/// Make one with `init`; `deinit` frees what it holds.
///
/// A tool whose calls have effects, or whose answer depends on more than its
/// arguments, must not be cached: see `only_tools` and `except_tools`.
///
/// An answer is kept for the caller it was given to: their token, the version
/// asked for and the arguments are part of its name. Errors, questions to the
/// user, the answers to those, and background tasks are never kept.
///
/// Unlike python's, it forgets lists and answers when what the server shows
/// changes: after `Server.disable`, a `Registry` change, `notifyToolsChanged`
/// and its like, also in mounted servers, and what it read after
/// `notifyResourceUpdated`.
pub const ResponseCache = struct {
    options: Options,
    memory: Memory,
    counts: std.EnumArray(Cached, Counts) = .initFill(.{}),
    lock: Io.Mutex = .init,
    /// Only for `shared`.
    replica: ?Replica = null,

    /// How a server differs from the replicas it shares answers with.
    const Replica = struct {
        /// What had changed by the first request, so while it was set up.
        generation: u64,
        updated: u64,
        id: [16]u8,
    };

    pub const Options = struct {
        /// How long each method's answers are kept. Zero does not keep them.
        list_tools_ms: u64 = 5 * minute,
        list_resources_ms: u64 = 5 * minute,
        list_prompts_ms: u64 = 5 * minute,
        call_tool_ms: u64 = 60 * minute,
        read_resource_ms: u64 = 60 * minute,
        get_prompt_ms: u64 = 60 * minute,
        /// When not empty, the only tools whose calls are cached.
        only_tools: []const []const u8 = &.{},
        except_tools: []const []const u8 = &.{},
        /// A longer answer, as JSON, is given but not kept.
        max_item_bytes: usize = 1024 * 1024,
        /// The most answers kept in memory; a new one takes the place of the
        /// oldest. Not for `shared`.
        max_entries: usize = 10_000,
        /// Keeps answers elsewhere than in this server's memory.
        shared: ?Shared = null,
        /// Names what else an answer depends on, such as a tenant in a
        /// header.
        partition: ?ClientOf = null,
        /// Resources that are read every time.
        live: *const fn (uri: []const u8) bool = isSkill,
    };

    pub const Shared = struct {
        store: Store,
        /// Servers that share a store and a name share answers, so give it to
        /// replicas of one server, set up alike. One that changes after its
        /// first request keeps its answers to itself from then on.
        name: []const u8,
    };

    pub const Cached = enum {
        list_tools,
        list_resources,
        list_prompts,
        call_tool,
        read_resource,
        get_prompt,

        fn op(comptime cached: Cached) mw.Op {
            return @field(mw.Op, @tagName(cached));
        }
    };

    const Counts = struct {
        hits: std.atomic.Value(u64) = .init(0),
        misses: std.atomic.Value(u64) = .init(0),
        kept: std.atomic.Value(u64) = .init(0),
    };

    pub const Statistics = struct { hits: u64, misses: u64, kept: u64 };

    pub fn init(gpa: Allocator, options: Options) ResponseCache {
        return .{ .options = options, .memory = .{ .gpa = gpa, .max_entries = options.max_entries } };
    }

    pub fn deinit(c: *ResponseCache) void {
        c.memory.deinit();
    }

    /// What the cache did for one method so far.
    pub fn statistics(c: *const ResponseCache, of: Cached) Statistics {
        const counts = c.counts.getPtrConst(of);
        return .{ .hits = counts.hits.load(.monotonic), .misses = counts.misses.load(.monotonic), .kept = counts.kept.load(.monotonic) };
    }

    pub fn onListTools(c: *ResponseCache, ctx: *Context, params: void, next: mw.Next(.list_tools)) anyerror!mw.Reply(.list_tools) {
        return c.through(.list_tools, ctx, params, next);
    }
    pub fn onListResources(c: *ResponseCache, ctx: *Context, params: void, next: mw.Next(.list_resources)) anyerror!mw.Reply(.list_resources) {
        return c.through(.list_resources, ctx, params, next);
    }
    pub fn onListPrompts(c: *ResponseCache, ctx: *Context, params: void, next: mw.Next(.list_prompts)) anyerror!mw.Reply(.list_prompts) {
        return c.through(.list_prompts, ctx, params, next);
    }
    pub fn onCallTool(c: *ResponseCache, ctx: *Context, params: mw.Params(.call_tool), next: mw.Next(.call_tool)) anyerror!mw.Reply(.call_tool) {
        return c.through(.call_tool, ctx, params, next);
    }
    pub fn onReadResource(c: *ResponseCache, ctx: *Context, params: mw.Params(.read_resource), next: mw.Next(.read_resource)) anyerror!mw.Reply(.read_resource) {
        return c.through(.read_resource, ctx, params, next);
    }
    pub fn onGetPrompt(c: *ResponseCache, ctx: *Context, params: mw.Params(.get_prompt), next: mw.Next(.get_prompt)) anyerror!mw.Reply(.get_prompt) {
        return c.through(.get_prompt, ctx, params, next);
    }

    fn through(c: *ResponseCache, comptime of: Cached, ctx: *Context, params: mw.Params(of.op()), next: mw.Next(of.op())) anyerror!mw.Reply(of.op()) {
        const ttl = @field(c.options, @tagName(of) ++ "_ms");
        if (ttl == 0 or !c.cacheable(of, params)) return next.run(ctx, params);
        // Worked out first: a change made while the answer is being found
        // must leave the answer under the old name.
        const key = try c.keyOf(of, ctx, params);
        const counts = c.counts.getPtr(of);
        if (try c.read(of, ctx, &key)) |kept| {
            _ = counts.hits.fetchAdd(1, .monotonic);
            return kept;
        }
        _ = counts.misses.fetchAdd(1, .monotonic);
        const reply = try next.run(ctx, params);
        if (try c.keep(of, ctx, &key, reply, ttl)) _ = counts.kept.fetchAdd(1, .monotonic);
        return reply;
    }

    fn cacheable(c: *const ResponseCache, comptime of: Cached, params: mw.Params(of.op())) bool {
        switch (of) {
            .list_tools, .list_resources, .list_prompts => return true,
            .call_tool => {
                const only = c.options.only_tools;
                if (only.len > 0 and !contains(only, params.name)) return false;
                if (contains(c.options.except_tools, params.name)) return false;
            },
            .read_resource => if (c.options.live(params.uri)) return false,
            .get_prompt => {},
        }
        // The user's answers are not part of the name, so neither this
        // round's result nor an earlier call's fits it.
        return params.inputResponses == null and params.requestState == null;
    }

    fn backend(c: *ResponseCache) Store {
        return if (c.options.shared) |shared| shared.store else c.memory.store();
    }

    /// What a list entry is kept as.
    fn Kept(comptime kind: components.Kind) type {
        return struct { info: kind.Info(), version: ?[]const u8 = null, tags: []const []const u8 = &.{} };
    }

    fn listKind(comptime of: Cached) ?components.Kind {
        return switch (of) {
            .list_tools => .tool,
            .list_resources => .resource,
            .list_prompts => .prompt,
            else => null,
        };
    }

    fn Stored(comptime of: Cached) type {
        return switch (of) {
            .call_tool => mcp.schema.CallToolResult,
            .read_resource => mcp.schema.ReadResourceResult,
            .get_prompt => mcp.schema.GetPromptResult,
            else => struct { items: []const Kept(listKind(of).?) },
        };
    }

    /// The answer under `key`. A store that fails is one without an answer.
    fn read(c: *ResponseCache, comptime of: Cached, ctx: *Context, key: []const u8) (Allocator.Error || Io.Cancelable)!?mw.Reply(of.op()) {
        const text = c.backend().get(ctx.arena, ctx.io, comptime of.op().method(), key) catch |err| switch (err) {
            error.OutOfMemory, error.Canceled => |e| return e,
            else => {
                log.warn("the response cache could not read, so it is passed over: {s}", .{@errorName(err)});
                return null;
            },
        } orelse return null;
        const stored = wire.parse(Stored(of), ctx.arena, text) catch |err| switch (err) {
            error.OutOfMemory => |e| return e,
            error.Malformed => {
                log.warn("the response cache holds something that is no answer to {s}, so it is passed over", .{comptime of.op().method()});
                return null;
            },
        };
        if (comptime listKind(of) == null) return if (of == .call_tool) .{ .complete = stored } else stored;
        const kind = comptime listKind(of).?;
        const out = try ctx.arena.alloc(components.Component(kind), stored.items.len);
        for (stored.items, out) |item, *to| to.* = .{
            .info = item.info,
            .version = if (item.version) |v| .parse(v) else null,
            .tags = item.tags,
            .handler = .{ .ptr = undefined, .runFn = NotHere(kind).run },
        };
        return out;
    }

    /// Of a cached list, only what it tells is there. Nothing runs a
    /// component it finds in a list: a call looks it up.
    fn NotHere(comptime kind: components.Kind) type {
        return struct {
            fn run(_: *anyopaque, _: *Context, _: kind.Params()) anyerror!kind.Reply() {
                return error.ComponentFromCache;
            }
        };
    }

    fn keep(c: *ResponseCache, comptime of: Cached, ctx: *Context, key: []const u8, reply: mw.Reply(of.op()), ttl_ms: u64) (Allocator.Error || Io.Cancelable)!bool {
        const stored: Stored(of) = if (comptime listKind(of)) |kind| blk: {
            const items = try ctx.arena.alloc(Kept(kind), reply.len);
            for (reply, items) |item, *to| to.* = .{ .info = item.info, .version = if (item.version) |v| v.text else null, .tags = item.tags };
            break :blk .{ .items = items };
        } else if (of == .call_tool) switch (reply) {
            .complete => |result| if (result.isError orelse false) return false else result,
            .input_required, .extension => return false,
        } else reply;
        const text = try mcp.json_text.valueAlloc(ctx.arena, stored, .{ .emit_null_optional_fields = false });
        if (text.len > c.options.max_item_bytes) return false;
        const ttl: Io.Duration = .fromMilliseconds(std.math.lossyCast(i64, ttl_ms));
        return c.backend().put(ctx.io, comptime of.op().method(), key, text, .{ .ttl = ttl }) catch |err| switch (err) {
            error.OutOfMemory, error.Canceled => |e| return e,
            else => {
                log.warn("the response cache could not keep an answer: {s}", .{@errorName(err)});
                return false;
            },
        };
    }

    const Sha256 = std.crypto.hash.sha2.Sha256;
    const Key = [2 * Sha256.digest_length]u8;

    /// A name for everything the answer depends on. Each part is hashed with
    /// its length, so that no two lists of parts hash alike.
    fn keyOf(c: *ResponseCache, comptime of: Cached, ctx: *Context, params: mw.Params(of.op())) Allocator.Error!Key {
        var h: Sha256 = .init(.{});
        const generation = ctx.at.here.news.generation();
        const updated = ctx.at.here.news.updated(ctx.io);
        if (c.options.shared) |shared| {
            part(&h, shared.name);
            const replica = c.identify(ctx.io, generation, updated);
            // Replicas that changed equally often did not change alike.
            const alike = replica.generation == generation and (of != .read_resource or replica.updated == updated);
            part(&h, if (alike) "" else &replica.id);
        } else {
            // One app may be served twice, and changed in one place only.
            number(&h, @intFromPtr(ctx.at.here));
        }
        number(&h, generation);
        if (of == .read_resource) number(&h, updated);
        if (ctx.auth()) |token| {
            number(&h, 1);
            // Scopes and claims too: a later check of the same token may
            // find others.
            part(&h, try mcp.json_text.valueAlloc(ctx.arena, token.*, .{}));
        } else number(&h, 0);
        part(&h, if (c.options.partition) |f| f(ctx) else "");
        switch (of) {
            .list_tools, .list_resources, .list_prompts => {},
            .call_tool, .read_resource, .get_prompt => {
                optional(&h, if (ctx.version) |v| v.text else null);
                part(&h, if (of == .read_resource) params.uri else params.name);
            },
        }
        if (of == .call_tool) {
            // The same call may become a background task for one client and
            // not for another.
            const tasks = if (ctx.request) |req| req.clientExtension(mcp.tasks.extension_id) != null else false;
            number(&h, @intFromBool(tasks));
        }
        if (of == .call_tool or of == .get_prompt) {
            if (params.arguments) |given| {
                number(&h, 1);
                try hashJson(&h, ctx.arena, if (@TypeOf(given) == json.Value) given else .{ .object = given });
            } else number(&h, 0);
        }
        return std.fmt.bytesToHex(h.finalResult(), .lower);
    }

    fn identify(c: *ResponseCache, io: Io, generation: u64, updated: u64) Replica {
        c.lock.lockUncancelable(io);
        defer c.lock.unlock(io);
        if (c.replica == null) {
            c.replica = .{ .generation = generation, .updated = updated, .id = undefined };
            io.random(&c.replica.?.id);
        }
        return c.replica.?;
    }

    fn part(h: *Sha256, bytes: []const u8) void {
        number(h, bytes.len);
        h.update(bytes);
    }

    fn number(h: *Sha256, n: u64) void {
        h.update(&std.mem.toBytes(std.mem.nativeToLittle(u64, n)));
    }

    fn optional(h: *Sha256, bytes: ?[]const u8) void {
        number(h, @intFromBool(bytes != null));
        if (bytes) |b| part(h, b);
    }

    /// Objects that differ only in the order of their members hash alike. 1
    /// and 1.0 do not, as in python.
    fn hashJson(h: *Sha256, arena: Allocator, value: json.Value) Allocator.Error!void {
        number(h, @backingInt(std.meta.activeTag(value)));
        switch (value) {
            .null => {},
            .bool => |b| number(h, @intFromBool(b)),
            .integer => |i| number(h, @bitCast(i)),
            .float => |f| number(h, @bitCast(f)),
            .number_string, .string => |s| part(h, s),
            .array => |a| {
                number(h, a.items.len);
                for (a.items) |item| try hashJson(h, arena, item);
            },
            .object => |o| {
                const names = try arena.dupe([]const u8, o.keys());
                std.mem.sort([]const u8, names, {}, struct {
                    fn lessThan(_: void, a: []const u8, b: []const u8) bool {
                        return std.mem.lessThan(u8, a, b);
                    }
                }.lessThan);
                number(h, names.len);
                for (names) |name| {
                    part(h, name);
                    try hashJson(h, arena, o.get(name).?);
                }
            },
        }
    }

    test hashJson {
        const a = std.testing.allocator;
        const digest = struct {
            fn digest(text: []const u8) ![32]u8 {
                const parsed = try json.parseFromSlice(json.Value, a, text, .{});
                defer parsed.deinit();
                var arena: std.heap.ArenaAllocator = .init(a);
                defer arena.deinit();
                var h: Sha256 = .init(.{});
                try hashJson(&h, arena.allocator(), parsed.value);
                return h.finalResult();
            }
        }.digest;
        const texts = [_][]const u8{ "1", "1.0", "\"1\"", "true", "null", "[]", "{}", "[1]", "[[1]]", "[1,2]", "[2,1]", "{\"a\":1}", "{\"a\":[1]}", "{\"a\":1,\"b\":2}", "{\"a\":2,\"b\":1}", "{\"ab\":\"\"}", "{\"a\":\"b\"}" };
        for (texts, 0..) |x, i| for (texts, 0..) |y, j|
            try std.testing.expectEqual(i == j, std.mem.eql(u8, &try digest(x), &try digest(y)));
        try std.testing.expectEqual(try digest("{\"a\":{\"x\":1,\"y\":2},\"b\":2}"), try digest("{\"b\":2,\"a\":{\"y\":2,\"x\":1}}"));
    }

    /// Skills are read from disk, so that an edited one is seen at once.
    fn isSkill(uri: []const u8) bool {
        return std.mem.startsWith(u8, uri, "skill://");
    }

    fn contains(names: []const []const u8, name: []const u8) bool {
        for (names) |n| if (std.mem.eql(u8, n, name)) return true;
        return false;
    }
};

test {
    _ = ResponseCache;
}

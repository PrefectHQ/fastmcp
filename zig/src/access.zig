//! Who may use a component: checks on a tool, resource, template or prompt
//! (`.auth`), or on all of a server's (`middleware.Authorize`). They look at
//! the access token the HTTP endpoint verified (`RunOptions.auth`).

const std = @import("std");
const json = std.json;
const Allocator = std.mem.Allocator;
const mcp = @import("mcp");
const components = @import("components.zig");
const Context = @import("root.zig").Context;
const log = std.log.scoped(.fastmcp);

/// The component a check is about.
pub const Subject = union(components.Kind) {
    tool: *const components.Tool,
    resource: *const components.Resource,
    template: *const components.Template,
    prompt: *const components.Prompt,

    pub fn of(component: anytype) Subject {
        return @unionInit(Subject, @tagName(@typeInfo(@TypeOf(component)).pointer.child.kind), component);
    }

    /// The name or URI clients use.
    pub fn id(s: Subject) []const u8 {
        return switch (s) {
            inline else => |c| c.id(),
        };
    }

    pub fn hasTag(s: Subject, tag: []const u8) bool {
        return switch (s) {
            inline else => |c| c.hasTag(tag),
        };
    }
};

/// One condition on the caller. All of a list must hold. Whoever a check
/// turns down does not see the component either: it is neither listed nor
/// found. A request without a token passes no check that asks something of
/// one.
///
/// Checks do not run for a client on stdin and stdout, or one in this
/// process, which have no tokens.
pub const Check = union(enum) {
    /// The token has all of these scopes.
    scopes: []const []const u8,
    /// The same, for components with the tag. Others pass.
    tagged: struct { tag: []const u8, scopes: []const []const u8 },
    /// The token's claims name all of these roles.
    roles: Roles,
    /// Code of your own.
    call: *const fn (ctx: *Context, subject: Subject) anyerror!bool,
    /// The same with something to work with. See `with`.
    bound: Bound,

    pub const Roles = struct {
        /// At least one, or nobody passes.
        all: []const []const u8,
        /// Where the claims have them, since every identity provider has its
        /// own place: `&.{ "realm_access", "roles" }` for Keycloak,
        /// `&.{"roles"}` for Entra, `&.{"cognito:groups"}` for Cognito.
        /// What is there may be a list of strings, one string, or an object
        /// with the roles as its keys.
        claim: []const []const u8,
    };

    pub const Bound = struct {
        ptr: *const anyopaque,
        callFn: *const fn (ptr: *const anyopaque, ctx: *Context, subject: Subject) anyerror!bool,
    };

    /// The check that calls `ptr.check(ctx, subject)`, which returns
    /// `!bool`. `ptr` is borrowed for as long as the component exists.
    ///
    /// To refuse with a message of one's own, `return ctx.fail(...)`; only
    /// `middleware.Authorize` shows it to the client. Any other error is
    /// logged and refuses.
    pub fn with(ptr: anytype) Check {
        const P = @TypeOf(ptr);
        return .{ .bound = .{ .ptr = ptr, .callFn = struct {
            fn call(p: *const anyopaque, ctx: *Context, subject: Subject) anyerror!bool {
                return @as(P, @ptrCast(@alignCast(@constCast(p)))).check(ctx, subject);
            }
        }.call } };
    }

    /// The scopes it wants of whoever uses `subject`, or null when it looks
    /// at something else.
    fn wants(c: Check, subject: Subject) ?[]const []const u8 {
        return switch (c) {
            .scopes => |scopes| scopes,
            .tagged => |t| if (subject.hasTag(t.tag)) t.scopes else &.{},
            .roles, .call, .bound => null,
        };
    }

    fn passes(c: Check, ctx: *Context, subject: Subject) Refusal!bool {
        const token = ctx.auth();
        const answer = switch (c) {
            .scopes, .tagged => {
                if (c == .tagged and !subject.hasTag(c.tagged.tag)) return true;
                const t = token orelse return false;
                for (c.wants(subject).?) |scope| if (!t.hasScope(scope)) return false;
                return true;
            },
            .roles => |r| return hasRoles(r, (token orelse return false).extra),
            .call => |f| f(ctx, subject),
            .bound => |b| b.callFn(b.ptr, ctx, subject),
        };
        return answer catch |err| switch (err) {
            error.OutOfMemory => error.OutOfMemory,
            error.Canceled => error.Canceled,
            error.ToolFailed, error.Rejected => error.Refused,
            else => {
                log.warn("a check on {s} {s} failed, so it refuses: {s}", .{ @tagName(subject), subject.id(), @errorName(err) });
                return false;
            },
        };
    }

    pub fn clone(c: Check, arena: Allocator) Allocator.Error!Check {
        return switch (c) {
            .scopes => |s| .{ .scopes = try cloneStrings(arena, s) },
            .tagged => |t| .{ .tagged = .{ .tag = try arena.dupe(u8, t.tag), .scopes = try cloneStrings(arena, t.scopes) } },
            .roles => |r| .{ .roles = .{ .all = try cloneStrings(arena, r.all), .claim = try cloneStrings(arena, r.claim) } },
            .call, .bound => c,
        };
    }
};

fn cloneStrings(arena: Allocator, strings: []const []const u8) Allocator.Error![]const []const u8 {
    const out = try arena.alloc([]const u8, strings.len);
    for (strings, out) |from, *to| to.* = try arena.dupe(u8, from);
    return out;
}

pub fn hasRoles(r: Check.Roles, claims: ?json.Value) bool {
    if (r.all.len == 0) return false;
    var at = claims orelse return false;
    for (r.claim) |name| {
        if (at != .object) return false;
        at = at.object.get(name) orelse return false;
    }
    for (r.all) |role| {
        const has = switch (at) {
            .string => |s| std.mem.eql(u8, s, role),
            .array => |list| for (list.items) |item| {
                if (item == .string and std.mem.eql(u8, item.string, role)) break true;
            } else false,
            .object => |object| object.contains(role),
            else => false,
        };
        if (!has) return false;
    }
    return true;
}

/// `error.Refused`: a check refused in words of its own, which are in
/// `ctx.call.trouble` or the request's rejection.
pub const Refusal = error{ Refused, OutOfMemory, Canceled };

/// Whether the client is one that checks do not apply to.
pub fn exempt(ctx: *const Context) bool {
    const req = ctx.request orelse return false;
    return req.exchange.headers == null and req.exchange.auth == null;
}

/// Whether the caller passes all of `checks`.
pub fn allows(checks: []const Check, ctx: *Context, subject: Subject) error{ OutOfMemory, Canceled }!bool {
    if (checks.len == 0 or exempt(ctx)) return true;
    // Nobody is told what a check had to say.
    const trouble = ctx.call.trouble;
    const rejection = if (ctx.request) |req| req.rejection else null;
    defer {
        ctx.call.trouble = trouble;
        if (ctx.request) |req| req.rejection = rejection;
    }
    for (checks) |check| if (!(check.passes(ctx, subject) catch |err| switch (err) {
        error.Refused => false,
        else => |e| return e,
    })) return false;
    return true;
}

pub const Verdict = union(enum) {
    allowed,
    refused,
    /// More scopes are all it takes: these, in order.
    lacks: []const []const u8,
};

/// As `allows`, and what a caller who is turned down is missing. That is said
/// only when every check that looks at something other than scopes has
/// passed: another scope would not help, and naming it would give away a
/// component the caller cannot reach.
pub fn decide(checks: []const Check, ctx: *Context, subject: Subject) Refusal!Verdict {
    if (exempt(ctx)) return .allowed;
    var short = false;
    for (checks) |check| {
        if (try check.passes(ctx, subject)) continue;
        if (check.wants(subject) == null) return .refused;
        short = true;
    }
    if (!short) return .allowed;
    var named: Scopes = .empty;
    for (checks) |check| if (check.wants(subject)) |wanted| try addLacking(ctx, &named, wanted);
    return if (named.count() == 0) .refused else .{ .lacks = sorted(&named) };
}

pub const Scopes = std.array_hash_map.String(void);

/// The scopes that `checks` want and the caller lacks, or null when one of
/// them looks at something else, which this does not ask.
pub fn lacking(checks: []const Check, ctx: *Context, subject: Subject) Allocator.Error!?[]const []const u8 {
    var named: Scopes = .empty;
    for (checks) |check| try addLacking(ctx, &named, check.wants(subject) orelse return null);
    return sorted(&named);
}

/// Without a token there is nothing to add scopes to.
fn addLacking(ctx: *Context, named: *Scopes, wanted: []const []const u8) Allocator.Error!void {
    const token = ctx.auth() orelse return;
    for (wanted) |scope| if (!token.hasScope(scope)) try named.put(ctx.arena, scope, {});
}

pub fn sorted(named: *Scopes) []const []const u8 {
    const names = named.keys();
    std.mem.sort([]const u8, names, {}, struct {
        fn less(_: void, a: []const u8, b: []const u8) bool {
            return std.mem.lessThan(u8, a, b);
        }
    }.less);
    return names;
}

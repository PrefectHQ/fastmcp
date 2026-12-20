//! Where a server's components come from. A `Provider` lists components and
//! finds one by name; the app's own methods, mounted servers and anything
//! that makes components up at run time are all providers. A `Transform`
//! changes what a provider shows: new names, some hidden.

const std = @import("std");
const components = @import("components.zig");
const versions = @import("versions.zig");
const mcp = @import("mcp");
const Context = @import("root.zig").Context;
const Kind = components.Kind;
const Component = components.Component;
const Route = @import("routes.zig").Route;
const access = @import("access.zig");
const Authorize = @import("middleware/authorize.zig").Authorize;
const log = std.log.scoped(.fastmcp);

/// The server a request is in, which may be a mounted one.
pub const Here = struct {
    /// Where it announces changes.
    news: *News,
    /// What it shows the caller, before its middleware has a say.
    shown: Provider,
    /// Its `middleware.Authorize`, the outermost first.
    authorizers: []const *const Authorize,
};

/// Where a server announces that a list changed: to its own listeners and to
/// those of every server it is mounted on.
pub const News = struct {
    /// Null when the server has no listeners of its own.
    hub: ?*mcp.hub.Hub = null,
    mutex: std.Io.Mutex = .init,
    /// The servers this one is mounted on.
    above: std.ArrayList(*News) = .empty,
    /// How often this server's lists changed, as far as it was told.
    changes: std.atomic.Value(u64) = .init(0),
    /// The same for the contents of resources.
    updates: std.atomic.Value(u64) = .init(0),
    /// Adds what the server's providers and transforms count.
    generationFn: ?*const fn (n: *News) u64 = null,

    /// A number that is another one once what the server shows has changed.
    pub fn generation(n: *News) u64 {
        return if (n.generationFn) |f| f(n) else n.changes.load(.acquire);
    }

    /// Notes that some resource has new contents, here and wherever this
    /// server is mounted.
    pub fn update(n: *News, io: std.Io) void {
        _ = n.updates.fetchAdd(1, .release);
        n.mutex.lockUncancelable(io);
        defer n.mutex.unlock(io);
        for (n.above.items) |above| above.update(io);
    }

    /// A number that is another one after `update` here, in a server mounted
    /// on this one, or in one this is mounted on.
    pub fn updated(n: *News, io: std.Io) u64 {
        var sum = n.updates.load(.acquire);
        n.mutex.lockUncancelable(io);
        defer n.mutex.unlock(io);
        for (n.above.items) |above| sum +%= above.updated(io);
        return sum;
    }

    pub fn publish(n: *News, io: std.Io, change: mcp.hub.Change) std.mem.Allocator.Error!void {
        // Before anyone is told, since they will ask at once.
        _ = n.changes.fetchAdd(1, .release);
        if (n.hub) |hub| try hub.publish(io, change);
        n.mutex.lockUncancelable(io);
        defer n.mutex.unlock(io);
        for (n.above.items) |above| try above.publish(io, change);
    }

    /// Whether `n` is `other` or mounted somewhere inside it.
    pub fn within(n: *News, io: std.Io, other: *const News) bool {
        if (n == other) return true;
        n.mutex.lockUncancelable(io);
        defer n.mutex.unlock(io);
        for (n.above.items) |above| if (above.within(io, other)) return true;
        return false;
    }

    /// Also tells `above` from now on.
    pub fn follow(n: *News, io: std.Io, gpa: std.mem.Allocator, above: *News) std.mem.Allocator.Error!void {
        n.mutex.lockUncancelable(io);
        defer n.mutex.unlock(io);
        if (std.mem.indexOfScalar(*News, n.above.items, above) == null) try n.above.append(gpa, above);
    }

    pub fn unfollow(n: *News, io: std.Io, above: *News) void {
        n.mutex.lockUncancelable(io);
        defer n.mutex.unlock(io);
        if (std.mem.indexOfScalar(*News, n.above.items, above)) |i| _ = n.above.swapRemove(i);
    }
};

/// A source of components. Make one with `Provider.of(&value)`, where
/// `value`'s type has any of these `pub` methods:
///
/// | method                                   | gives                        |
/// |------------------------------------------|------------------------------|
/// | `listTools(self, ctx)`                   | `![]const fastmcp.Tool`      |
/// | `listResources(self, ctx)`               | `![]const fastmcp.Resource`  |
/// | `listTemplates(self, ctx)`               | `![]const fastmcp.Template`  |
/// | `listPrompts(self, ctx)`                 | `![]const fastmcp.Prompt`    |
/// | `getTool(self, ctx, name, version)`      | `!?fastmcp.Tool`             |
/// | `getResource(self, ctx, uri, version)`   | `!?fastmcp.Resource`         |
/// | `getTemplate(self, ctx, uri, version)`   | `!?fastmcp.Template`         |
/// | `getPrompt(self, ctx, name, version)`    | `!?fastmcp.Prompt`           |
///
/// A list has every version of every component. `version` is a
/// `?fastmcp.versions.Spec`; a `get…` gives the highest version that fits,
/// or null, and when left out picks it from the list. What they return is
/// borrowed for the request, so allocate it from `ctx.arena` or keep it.
///
/// One whose `list…` fails is logged and left out, so that it does not take
/// the others down with it.
///
/// One that changes while the server runs may have `generation(self) u64`,
/// another number after each change, so that cached responses are not used
/// past it. Without, they are until `notifyToolsChanged` or its like.
///
/// One whose resources are files of skills (`Component.skill`) has
/// `servesSkills(self) bool`, so that the server offers the Skills extension.
pub const Provider = struct {
    ptr: *anyopaque,
    vtable: *const VTable,

    const VTable = struct {
        tool: Methods(.tool),
        resource: Methods(.resource),
        template: Methods(.template),
        prompt: Methods(.prompt),
        news: ?*const fn (*anyopaque) ?*News = null,
        generation: ?*const fn (*anyopaque) u64 = null,
        skills: ?*const fn (*anyopaque) bool = null,
        routes: ?*const fn (*anyopaque, std.mem.Allocator, *std.ArrayList(Route)) std.mem.Allocator.Error!void = null,
    };

    fn Methods(comptime kind: Kind) type {
        return struct {
            list: ?*const fn (*anyopaque, *Context) anyerror![]const Component(kind) = null,
            get: ?*const fn (*anyopaque, *Context, []const u8, ?versions.Spec) anyerror!?Component(kind) = null,
        };
    }

    pub fn of(ptr: anytype) Provider {
        const P = @TypeOf(ptr);
        const T = @typeInfo(P).pointer.child;
        if (T == Provider) return ptr.*;
        const vtable = comptime blk: {
            var any = false;
            var v: VTable = .{ .tool = .{}, .resource = .{}, .template = .{}, .prompt = .{} };
            for (std.enums.values(Kind)) |kind| {
                const methods = methodsOf(kind, P, T);
                if (methods.list != null or methods.get != null) any = true;
                @field(v, @tagName(kind)) = methods;
            }
            if (!any) @compileError(@typeName(T) ++ " has no pub listTools, listResources, listTemplates or listPrompts (see fastmcp.Provider)");
            if (@hasDecl(T, "news")) v.news = struct {
                fn news(p: *anyopaque) ?*News {
                    return @as(P, @ptrCast(@alignCast(p))).news();
                }
            }.news;
            v.generation = generationOf(P, T);
            if (@hasDecl(T, "servesSkills")) v.skills = struct {
                fn skills(p: *anyopaque) bool {
                    return @as(P, @ptrCast(@alignCast(p))).servesSkills();
                }
            }.skills;
            if (@hasDecl(T, "addRoutes")) v.routes = struct {
                fn routes(p: *anyopaque, arena: std.mem.Allocator, out: *std.ArrayList(Route)) std.mem.Allocator.Error!void {
                    return @as(P, @ptrCast(@alignCast(p))).addRoutes(arena, out);
                }
            }.routes;
            const final = v;
            break :blk &final;
        };
        return .{ .ptr = @ptrCast(@constCast(ptr)), .vtable = vtable };
    }

    fn methodsOf(comptime kind: Kind, comptime P: type, comptime T: type) Methods(kind) {
        const plural = switch (kind) {
            .tool => "listTools",
            .resource => "listResources",
            .template => "listTemplates",
            .prompt => "listPrompts",
        };
        const single = switch (kind) {
            .tool => "getTool",
            .resource => "getResource",
            .template => "getTemplate",
            .prompt => "getPrompt",
        };
        const all_kinds = @hasDecl(T, "listComponents");
        const Calls = struct {
            fn list(p: *anyopaque, ctx: *Context) anyerror![]const Component(kind) {
                const self: P = @ptrCast(@alignCast(p));
                return if (all_kinds) self.listComponents(kind, ctx) else @field(T, plural)(self, ctx);
            }
            fn get(p: *anyopaque, ctx: *Context, id: []const u8, spec: ?versions.Spec) anyerror!?Component(kind) {
                const self: P = @ptrCast(@alignCast(p));
                return if (all_kinds) self.getComponent(kind, ctx, id, spec) else @field(T, single)(self, ctx, id, spec);
            }
        };
        if (!all_kinds and @hasDecl(T, single) and !@hasDecl(T, plural))
            @compileError(@typeName(T) ++ " has " ++ single ++ " but no pub " ++ plural);
        return .{
            .list = if (all_kinds or @hasDecl(T, plural)) Calls.list else null,
            .get = if (all_kinds or @hasDecl(T, single)) Calls.get else null,
        };
    }

    /// Where the server this provider is announces its changes, if it is one.
    pub fn news(p: Provider) ?*News {
        return if (p.vtable.news) |f| f(p.ptr) else null;
    }

    pub fn generation(p: Provider) u64 {
        return if (p.vtable.generation) |f| f(p.ptr) else 0;
    }

    /// Whether it may have resources that are files of skills.
    pub fn servesSkills(p: Provider) bool {
        return if (p.vtable.skills) |f| f(p.ptr) else false;
    }

    /// Adds the HTTP routes of the server this provider is, if it is one,
    /// and of those mounted on it.
    pub fn addRoutes(p: Provider, arena: std.mem.Allocator, out: *std.ArrayList(Route)) std.mem.Allocator.Error!void {
        if (p.vtable.routes) |f| try f(p.ptr, arena, out);
    }

    pub fn list(p: Provider, comptime kind: Kind, ctx: *Context) anyerror![]const Component(kind) {
        const f = @field(p.vtable, @tagName(kind)).list orelse return &.{};
        return f(p.ptr, ctx);
    }

    /// The highest version of what answers to `id` that fits `spec`.
    pub fn get(p: Provider, comptime kind: Kind, ctx: *Context, id: []const u8, spec: ?versions.Spec) anyerror!?Component(kind) {
        if (@field(p.vtable, @tagName(kind)).get) |f| return f(p.ptr, ctx, id, spec);
        return components.highest(kind, ctx.arena, try p.list(kind, ctx), id, spec);
    }
};

/// Changes what a provider shows. Make one with `Transform.of(&value)`,
/// where `value`'s type has any of these `pub` methods, each with its
/// counterpart for resources, templates and prompts:
///
/// - `listTools(self, ctx, tools: []const Tool) ![]const Tool`
/// - `getTool(self, ctx, name, version: ?versions.Spec, next: Next(.tool)) !?Tool`:
///   `next.run(ctx, name, version)` looks the tool up further in. A tool
///   renamed in the list is asked for by its new name here.
///
/// The two must agree: what is listed under a name is what a request for
/// that name finds. `generation(self) u64` is as for a `Provider`.
pub const Transform = struct {
    ptr: *anyopaque,
    vtable: *const VTable,

    const VTable = struct {
        tool: Methods(.tool),
        resource: Methods(.resource),
        template: Methods(.template),
        prompt: Methods(.prompt),
        generation: ?*const fn (*anyopaque) u64 = null,
    };

    pub fn generation(t: Transform) u64 {
        return if (t.vtable.generation) |f| f(t.ptr) else 0;
    }

    fn Methods(comptime kind: Kind) type {
        return struct {
            list: ?*const fn (*anyopaque, *Context, []const Component(kind)) anyerror![]const Component(kind) = null,
            get: ?*const fn (*anyopaque, *Context, []const u8, ?versions.Spec, Next(kind)) anyerror!?Component(kind) = null,
        };
    }

    pub fn of(ptr: anytype) Transform {
        const P = @TypeOf(ptr);
        const T = @typeInfo(P).pointer.child;
        if (T == Transform) return ptr.*;
        const vtable = comptime blk: {
            var any = false;
            var v: VTable = .{ .tool = .{}, .resource = .{}, .template = .{}, .prompt = .{} };
            for (std.enums.values(Kind)) |kind| {
                const methods = methodsOf(kind, P, T);
                if (methods.list != null) any = true;
                @field(v, @tagName(kind)) = methods;
            }
            if (!any) @compileError(@typeName(T) ++ " has no pub listTools, listResources, listTemplates or listPrompts (see fastmcp.Transform)");
            v.generation = generationOf(P, T);
            const final = v;
            break :blk &final;
        };
        return .{ .ptr = @ptrCast(@constCast(ptr)), .vtable = vtable };
    }

    fn methodsOf(comptime kind: Kind, comptime P: type, comptime T: type) Methods(kind) {
        const name = switch (kind) {
            .tool => "Tool",
            .resource => "Resource",
            .template => "Template",
            .prompt => "Prompt",
        };
        const plural = "list" ++ name ++ "s";
        const single = "get" ++ name;
        const all_kinds = @hasDecl(T, "listComponents");
        const Calls = struct {
            fn list(p: *anyopaque, ctx: *Context, items: []const Component(kind)) anyerror![]const Component(kind) {
                const self: P = @ptrCast(@alignCast(p));
                return if (all_kinds) self.listComponents(kind, ctx, items) else @field(T, plural)(self, ctx, items);
            }
            fn get(p: *anyopaque, ctx: *Context, id: []const u8, spec: ?versions.Spec, next: Next(kind)) anyerror!?Component(kind) {
                const self: P = @ptrCast(@alignCast(p));
                return if (all_kinds) self.getComponent(kind, ctx, id, spec, next) else @field(T, single)(self, ctx, id, spec, next);
            }
        };
        if (!all_kinds and @hasDecl(T, plural) != @hasDecl(T, single))
            @compileError(@typeName(T) ++ " needs both pub " ++ plural ++ " and pub " ++ single);
        if (!all_kinds and !@hasDecl(T, plural)) return .{};
        return .{ .list = Calls.list, .get = Calls.get };
    }
};

fn generationOf(comptime P: type, comptime T: type) ?*const fn (*anyopaque) u64 {
    if (!@hasDecl(T, "generation")) return null;
    return struct {
        fn generation(p: *anyopaque) u64 {
            return @as(P, @ptrCast(@alignCast(p))).generation();
        }
    }.generation;
}

/// The rest of a lookup, as a transform's `get…` receives it.
pub fn Next(comptime kind: Kind) type {
    return struct {
        inner: Provider,
        /// Those still to run, the innermost first.
        transforms: []const Transform,

        pub fn run(n: @This(), ctx: *Context, id: []const u8, spec: ?versions.Spec) anyerror!?Component(kind) {
            if (n.transforms.len == 0) return n.inner.get(kind, ctx, id, spec);
            const outer = n.transforms[n.transforms.len - 1];
            const rest: @This() = .{ .inner = n.inner, .transforms = n.transforms[0 .. n.transforms.len - 1] };
            const f = @field(outer.vtable, @tagName(kind)).get orelse return rest.run(ctx, id, spec);
            return f(outer.ptr, ctx, id, spec, rest);
        }
    };
}

/// A provider seen through transforms, the first of them innermost.
pub const Layered = struct {
    inner: Provider,
    transforms: []const Transform,

    pub fn listComponents(l: *const Layered, comptime kind: Kind, ctx: *Context) anyerror![]const Component(kind) {
        var items = try l.inner.list(kind, ctx);
        for (l.transforms) |t| if (@field(t.vtable, @tagName(kind)).list) |f| {
            items = try f(t.ptr, ctx, items);
        };
        return items;
    }

    pub fn getComponent(l: *const Layered, comptime kind: Kind, ctx: *Context, id: []const u8, spec: ?versions.Spec) anyerror!?Component(kind) {
        const next: Next(kind) = .{ .inner = l.inner, .transforms = l.transforms };
        return next.run(ctx, id, spec);
    }

    pub fn news(l: *const Layered) ?*News {
        return l.inner.news();
    }

    pub fn generation(l: *const Layered) u64 {
        var sum = l.inner.generation();
        for (l.transforms) |t| sum +%= t.generation();
        return sum;
    }

    pub fn servesSkills(l: *const Layered) bool {
        return l.inner.servesSkills();
    }

    pub fn addRoutes(l: *const Layered, arena: std.mem.Allocator, out: *std.ArrayList(Route)) std.mem.Allocator.Error!void {
        return l.inner.addRoutes(arena, out);
    }
};

/// Several providers as one. Lists are joined in order. Of one component,
/// the highest version any of them has is found, and of equal ones the first
/// provider's. The first is the server itself, whose errors are the
/// request's; any other that fails is left out.
pub const Joined = struct {
    providers: []const Provider,

    pub fn generation(j: *const Joined) u64 {
        var sum: u64 = 0;
        for (j.providers) |p| sum +%= p.generation();
        return sum;
    }

    pub fn listComponents(j: *const Joined, comptime kind: Kind, ctx: *Context) anyerror![]const Component(kind) {
        if (j.providers.len == 1) return j.providers[0].list(kind, ctx);
        var all: std.ArrayList(Component(kind)) = .empty;
        for (j.providers, 0..) |p, i| {
            const some = p.list(kind, ctx) catch |err| {
                if (i == 0) return err;
                try skip(ctx, err, "listing the " ++ @tagName(kind) ++ "s of", i);
                continue;
            };
            try all.appendSlice(ctx.arena, some);
        }
        return all.items;
    }

    pub fn getComponent(j: *const Joined, comptime kind: Kind, ctx: *Context, id: []const u8, spec: ?versions.Spec) anyerror!?Component(kind) {
        if (j.providers.len == 1) return j.providers[0].get(kind, ctx, id, spec);
        var best: ?Component(kind) = null;
        for (j.providers, 0..) |p, i| {
            const found = p.get(kind, ctx, id, spec) catch |err| {
                if (i == 0) return err;
                try skip(ctx, err, "finding a " ++ @tagName(kind) ++ " of", i);
                continue;
            } orelse continue;
            if (best) |b| if (versions.compareStable(found.version, b.version) != .gt) continue;
            best = found;
        }
        return best;
    }

    /// Goes on without a provider that failed, unless the request itself
    /// cannot go on.
    fn skip(ctx: *Context, err: anyerror, comptime doing: []const u8, index: usize) error{ OutOfMemory, Canceled }!void {
        switch (err) {
            error.OutOfMemory => return error.OutOfMemory,
            error.Canceled => return error.Canceled,
            else => {},
        }
        log.warn("{s} provider {d} failed, so it is left out: {s}", .{ doing, index, ctx.errorMessage(err) });
        ctx.failure = null;
        if (ctx.request) |req| req.rejection = null;
    }
};

/// Keeps back what the caller does not pass the checks of. The server asks
/// again after its transforms, which may change what the checks look at.
pub const Guarded = struct {
    inner: Provider,

    pub fn generation(g: *const Guarded) u64 {
        return g.inner.generation();
    }

    pub fn listComponents(g: *const Guarded, comptime kind: Kind, ctx: *Context) anyerror![]const Component(kind) {
        const all = try g.inner.list(kind, ctx);
        if (ctx.census) return all;
        var out: std.ArrayList(Component(kind)) = try .initCapacity(ctx.arena, all.len);
        for (all) |*item| if (try access.allows(item.auth, ctx, .of(item))) out.appendAssumeCapacity(item.*);
        return out.items;
    }

    /// One that is kept back is found, but marked: it must not seem missing.
    pub fn getComponent(g: *const Guarded, comptime kind: Kind, ctx: *Context, id: []const u8, spec: ?versions.Spec) anyerror!?Component(kind) {
        var found = try g.inner.get(kind, ctx, id, spec) orelse return null;
        if (ctx.census) return found;
        if (!try access.allows(found.auth, ctx, .of(&found))) found.refused = true;
        return found;
    }
};

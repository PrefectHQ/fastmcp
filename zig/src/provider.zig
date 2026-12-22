//! Where a server's components come from. A `Provider` lists components; the app's own methods, mounted servers and anything
//! that makes components up at run time are all providers. A `Transform`
//! changes what a provider shows: new names, some hidden.

const std = @import("std");
const Allocator = std.mem.Allocator;
const components = @import("components.zig");
const Version = @import("Version.zig");
const mcp = @import("mcp");
const Context = @import("Context.zig");
const Kind = components.Kind;
const Component = components.Component;
const Route = @import("routes.zig").Route;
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
    /// Holds `above`.
    gpa: Allocator,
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

    pub fn publish(n: *News, io: std.Io, change: mcp.hub.Change) Allocator.Error!void {
        // Before anyone is told, since they will ask at once.
        _ = n.changes.fetchAdd(1, .release);
        if (n.hub) |hub| try hub.publish(io, change);
        n.mutex.lockUncancelable(io);
        defer n.mutex.unlock(io);
        for (n.above.items) |above| try above.publish(io, change);
    }

    /// `publish` for a change that is already made, and so stands whether or
    /// not anyone could be told.
    pub fn announce(n: *News, io: std.Io, kind: Kind) void {
        n.publish(io, switch (kind) {
            .tool => .tools_list_changed,
            .resource, .template => .resources_list_changed,
            .prompt => .prompts_list_changed,
        }) catch |err| log.warn("a list of {s}s changed, but not everyone listening was told: {s}", .{ @tagName(kind), @errorName(err) });
    }

    /// What this is mounted on borrows it, so that goes first.
    pub fn deinit(n: *News) void {
        std.debug.assert(n.above.items.len == 0);
        n.above.deinit(n.gpa);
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
    pub fn follow(n: *News, io: std.Io, above: *News) Allocator.Error!void {
        n.mutex.lockUncancelable(io);
        defer n.mutex.unlock(io);
        if (std.mem.indexOfScalar(*News, n.above.items, above) == null) try n.above.append(n.gpa, above);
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
/// | method                                             | gives                       |
/// |----------------------------------------------------|-----------------------------|
/// | `listTools(self, ctx, only: ?[]const u8)`          | `![]const fastmcp.Tool`     |
/// | `listResources(self, ctx, only: ?[]const u8)`      | `![]const fastmcp.Resource` |
/// | `listTemplates(self, ctx, only: ?[]const u8)`      | `![]const fastmcp.Template` |
/// | `listPrompts(self, ctx, only: ?[]const u8)`        | `![]const fastmcp.Prompt`   |
///
/// Each gives every version of every component. With `only`, a name or the
/// URI being read, those that do not answer to it are not needed, so one that
/// can find it faster may leave the others out; one that ignores `only` is
/// right too. What they return is borrowed for the request, so allocate it
/// from `ctx.arena` or keep it.
///
/// One that fails is logged and left out, so that it does not take the others
/// down with it.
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
        tool: List(.tool) = null,
        resource: List(.resource) = null,
        template: List(.template) = null,
        prompt: List(.prompt) = null,
        news: ?*const fn (*anyopaque) ?*News = null,
        generation: ?*const fn (*anyopaque) u64 = null,
        skills: ?*const fn (*anyopaque) bool = null,
        routes: ?*const fn (*anyopaque, Allocator, *std.ArrayList(Route)) Allocator.Error!void = null,
    };

    fn List(comptime kind: Kind) type {
        return ?*const fn (*anyopaque, *Context, ?[]const u8) anyerror![]const Component(kind);
    }

    pub fn of(ptr: anytype) Provider {
        const P = @TypeOf(ptr);
        const T = @typeInfo(P).pointer.child;
        if (T == Provider) return ptr.*;
        const vtable = comptime blk: {
            checkHooks(T, "fastmcp.Provider", &.{list_hooks});
            var any = false;
            var v: VTable = .{};
            for (std.enums.values(Kind)) |kind| {
                const hook = list_hooks.get(kind);
                const every_kind = @hasDecl(T, "listComponents");
                if (!every_kind and !@hasDecl(T, hook)) continue;
                any = true;
                @field(v, @tagName(kind)) = struct {
                    fn list(p: *anyopaque, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
                        const self: P = @ptrCast(@alignCast(p));
                        return if (every_kind) self.listComponents(kind, ctx, only) else @field(T, hook)(self, ctx, only);
                    }
                }.list;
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
                fn routes(p: *anyopaque, arena: Allocator, out: *std.ArrayList(Route)) Allocator.Error!void {
                    return @as(P, @ptrCast(@alignCast(p))).addRoutes(arena, out);
                }
            }.routes;
            const final = v;
            break :blk &final;
        };
        return .{ .ptr = @ptrCast(@constCast(ptr)), .vtable = vtable };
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
    pub fn addRoutes(p: Provider, arena: Allocator, out: *std.ArrayList(Route)) Allocator.Error!void {
        if (p.vtable.routes) |f| try f(p.ptr, arena, out);
    }

    /// Every component, or with `only` at least those that answer to it.
    pub fn listComponents(p: Provider, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
        const f = @field(p.vtable, @tagName(kind)) orelse return &.{};
        return f(p.ptr, ctx, only);
    }

    /// The highest version of what answers to `id` that fits `spec`.
    pub fn find(p: Provider, comptime kind: Kind, ctx: *Context, id: []const u8, spec: ?Version.Range) anyerror!?Component(kind) {
        return components.highest(kind, ctx.arena, try p.listComponents(kind, ctx, id), id, spec);
    }
};

/// Changes what a provider shows. Make one with `Transform.of(&value)`,
/// where `value`'s type has any of these `pub` methods, each with its
/// counterpart for resources, templates and prompts:
///
/// - `changeTool(self, ctx, tool: Tool) !?Tool`: one tool as it is shown, or
///   null when it is not.
/// - `listTools(self, ctx, tools: []const Tool) ![]const Tool`: all of them,
///   for one that adds tools or needs to see the others.
///
/// Whatever a tool is listed as is what finds it. To find one, all are listed,
/// unless `originals(self, kind: fastmcp.Kind, arena, id) ![]const []const u8`
/// says what the one that is now called `id` may have been called before.
/// `generation(self) u64` is as for a `Provider`.
pub const Transform = struct {
    ptr: *anyopaque,
    vtable: *const VTable,

    const VTable = struct {
        tool: Methods(.tool) = .none,
        resource: Methods(.resource) = .none,
        template: Methods(.template) = .none,
        prompt: Methods(.prompt) = .none,
        originals: ?*const fn (*anyopaque, Kind, Allocator, []const u8) Allocator.Error![]const []const u8 = null,
        generation: ?*const fn (*anyopaque) u64 = null,
    };

    fn Methods(comptime kind: Kind) type {
        return union(enum) {
            none,
            change: *const fn (*anyopaque, *Context, Component(kind)) anyerror!?Component(kind),
            list: *const fn (*anyopaque, *Context, []const Component(kind)) anyerror![]const Component(kind),
        };
    }

    pub fn of(ptr: anytype) Transform {
        const P = @TypeOf(ptr);
        const T = @typeInfo(P).pointer.child;
        if (T == Transform) return ptr.*;
        const vtable = comptime blk: {
            checkHooks(T, "fastmcp.Transform", &.{ list_hooks, change_hooks });
            var any = false;
            var v: VTable = .{};
            for (std.enums.values(Kind)) |kind| {
                @field(v, @tagName(kind)) = methodsOf(kind, P, T);
                if (@field(v, @tagName(kind)) != .none) any = true;
            }
            if (!any) @compileError(@typeName(T) ++ " has neither pub changeTool nor listTools, nor one for another kind (see fastmcp.Transform)");
            if (@hasDecl(T, "originals")) v.originals = struct {
                fn originals(p: *anyopaque, kind: Kind, arena: Allocator, id: []const u8) Allocator.Error![]const []const u8 {
                    return @as(P, @ptrCast(@alignCast(p))).originals(kind, arena, id);
                }
            }.originals;
            v.generation = generationOf(P, T);
            const final = v;
            break :blk &final;
        };
        return .{ .ptr = @ptrCast(@constCast(ptr)), .vtable = vtable };
    }

    fn methodsOf(comptime kind: Kind, comptime P: type, comptime T: type) Methods(kind) {
        const change_hook = change_hooks.get(kind);
        const list_hook = list_hooks.get(kind);
        const every_kind = @hasDecl(T, "changeComponent");
        const changes = every_kind or @hasDecl(T, change_hook);
        if (changes and @hasDecl(T, list_hook))
            @compileError(@typeName(T) ++ " has both " ++ change_hook ++ " and " ++ list_hook ++ "; a fastmcp.Transform takes one of them");
        if (changes) return .{ .change = struct {
            fn change(p: *anyopaque, ctx: *Context, item: Component(kind)) anyerror!?Component(kind) {
                const self: P = @ptrCast(@alignCast(p));
                return if (every_kind) self.changeComponent(kind, ctx, item) else @field(T, change_hook)(self, ctx, item);
            }
        }.change };
        if (@hasDecl(T, list_hook)) return .{ .list = struct {
            fn list(p: *anyopaque, ctx: *Context, items: []const Component(kind)) anyerror![]const Component(kind) {
                return @field(T, list_hook)(@as(P, @ptrCast(@alignCast(p))), ctx, items);
            }
        }.list };
        return .none;
    }

    pub fn generation(t: Transform) u64 {
        return if (t.vtable.generation) |f| f(t.ptr) else 0;
    }
};

const Hooks = std.EnumArray(Kind, [:0]const u8);
const list_hooks: Hooks = .init(.{ .tool = "listTools", .resource = "listResources", .template = "listTemplates", .prompt = "listPrompts" });
const change_hooks: Hooks = .init(.{ .tool = "changeTool", .resource = "changeResource", .template = "changeTemplate", .prompt = "changePrompt" });

/// Refuses a method that looks like a hook but is none, such as `listTool`.
fn checkHooks(comptime T: type, comptime what: []const u8, comptime hooks: []const Hooks) void {
    @setEvalBranchQuota(100_000);
    const decls = switch (@typeInfo(T)) {
        inline .@"struct", .@"union", .@"enum" => |info| info.decl_names,
        else => return,
    };
    next: for (decls) |name| {
        for ([_][]const u8{ "list", "get", "change" }) |verb| {
            if (std.mem.startsWith(u8, name, verb) and name.len > verb.len and std.ascii.isUpper(name[verb.len])) break;
        } else continue;
        const F = @TypeOf(@field(T, name));
        if (@typeInfo(F) != .@"fn") continue;
        const params = @typeInfo(F).@"fn".param_types;
        if (params.len < 2 or params[1] != *Context) continue;
        for (hooks) |set| for (set.values) |hook| if (std.mem.eql(u8, name, hook)) continue :next;
        @compileError(@typeName(T) ++ "." ++ name ++ " is not a method of a " ++ what);
    }
}

fn generationOf(comptime P: type, comptime T: type) ?*const fn (*anyopaque) u64 {
    if (!@hasDecl(T, "generation")) return null;
    return struct {
        fn generation(p: *anyopaque) u64 {
            return @as(P, @ptrCast(@alignCast(p))).generation();
        }
    }.generation;
}

/// What `inner` has (its `listComponents(kind, ctx, only)`) as `transforms`
/// leave it, the first of them innermost: everything, or with `only` just
/// what answers to it afterwards.
pub fn transformed(comptime kind: Kind, inner: anytype, transforms: []const Transform, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
    if (transforms.len == 0) return inner.listComponents(kind, ctx, only);
    const outer = transforms[transforms.len - 1];
    const rest = transforms[0 .. transforms.len - 1];
    const arena = ctx.arena;
    var out: std.ArrayList(Component(kind)) = .empty;
    switch (@field(outer.vtable, @tagName(kind))) {
        .none => return transformed(kind, inner, rest, ctx, only),
        .change => |change| {
            const from: []const ?[]const u8 = from: {
                const id = only orelse break :from &.{null};
                const originals = outer.vtable.originals orelse break :from &.{null};
                const ids = try originals(outer.ptr, kind, arena, id);
                const optional = try arena.alloc(?[]const u8, ids.len);
                for (ids, optional) |given, *o| o.* = given;
                break :from optional;
            };
            for (from) |id| for (try transformed(kind, inner, rest, ctx, id)) |item| {
                try out.append(arena, try change(outer.ptr, ctx, item) orelse continue);
            };
        },
        .list => |list| {
            // It is not shown what is kept from the caller, but a request for
            // that must still find that it is there.
            var refused: std.ArrayList(Component(kind)) = .empty;
            var given: std.ArrayList(Component(kind)) = .empty;
            for (try transformed(kind, inner, rest, ctx, null)) |item| {
                try (if (item.refused) &refused else &given).append(arena, item);
            }
            try out.appendSlice(arena, try list(outer.ptr, ctx, given.items));
            try out.appendSlice(arena, refused.items);
        },
    }
    const id = only orelse return out.items;
    var kept: usize = 0;
    for (out.items) |item| if (try item.answers(arena, id)) {
        out.items[kept] = item;
        kept += 1;
    };
    return out.items[0..kept];
}

/// A provider seen through transforms, the first of them innermost.
pub const Layered = struct {
    inner: Provider,
    transforms: []const Transform,

    pub fn listComponents(l: *const Layered, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
        return transformed(kind, l.inner, l.transforms, ctx, only);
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

    pub fn addRoutes(l: *const Layered, arena: Allocator, out: *std.ArrayList(Route)) Allocator.Error!void {
        return l.inner.addRoutes(arena, out);
    }
};

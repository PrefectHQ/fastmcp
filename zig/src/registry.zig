//! Components added and removed while the server runs, as python FastMCP's
//! `add_tool` and `remove_tool`.

const std = @import("std");
const Io = std.Io;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const components = @import("components.zig");
const Version = @import("Version.zig");
const Context = @import("Context.zig");
const News = @import("provider.zig").News;
const Kind = components.Kind;
const Component = components.Component;
const log = std.log.scoped(.fastmcp);

/// A provider (`.mount`, `Server.addProvider`) of whatever was added to it.
/// Safe to change while serving: clients that listen to the list are told, on
/// every server it is mounted on. `deinit` those servers first, and do not
/// move it once it is mounted.
///
/// What a component's `handler` points at stays the caller's: keep it until
/// the server stops, since calls that began before a removal still use it.
/// Everything else is copied.
pub const Registry = struct {
    gpa: Allocator,
    on_duplicate: OnDuplicate,
    lock: Io.Mutex = .init,
    entries: std.ArrayList(Entry) = .empty,
    announcing: News,

    /// What adding a name or URI and version that is there already does.
    pub const OnDuplicate = enum {
        refuse,
        /// Replaces it, and logs that.
        warn,
        replace,
        /// Keeps the one that is there.
        ignore,
    };

    const Entry = struct {
        arena: std.heap.ArenaAllocator.State,
        item: union(Kind) { tool: components.Tool, resource: components.Resource, template: components.Template, prompt: components.Prompt },
    };

    pub fn init(gpa: Allocator, on_duplicate: OnDuplicate) Registry {
        return .{ .gpa = gpa, .on_duplicate = on_duplicate, .announcing = .{ .gpa = gpa } };
    }

    pub fn deinit(r: *Registry) void {
        for (r.entries.items) |entry| entry.arena.promote(r.gpa).deinit();
        r.entries.deinit(r.gpa);
        r.announcing.deinit();
        r.* = undefined;
    }

    pub const AddError = Allocator.Error || error{
        /// One of that name or URI and version is there (`.refuse`).
        Duplicate,
        /// Of one name, either every component has a version or none does.
        MixedVersions,
        /// A version cannot contain `@`.
        InvalidVersion,
    };

    /// Adds a component. `Server.component` gives a method of an app as one.
    pub fn add(r: *Registry, io: Io, comptime kind: Kind, component: Component(kind)) AddError!void {
        if (component.version) |v| if (std.mem.indexOfScalar(u8, v.text, '@') != null) return error.InvalidVersion;
        if (try r.put(io, kind, component)) r.announcing.announce(io, kind);
    }

    /// Whether that changed anything.
    fn put(r: *Registry, io: Io, comptime kind: Kind, component: Component(kind)) AddError!bool {
        r.lock.lockUncancelable(io);
        defer r.lock.unlock(io);

        var replaced: ?*Entry = null;
        for (r.entries.items) |*entry| {
            if (entry.item != kind) continue;
            const old = &@field(entry.item, @tagName(kind));
            if (!eql(u8, old.id(), component.id())) continue;
            if ((old.version == null) != (component.version == null)) return error.MixedVersions;
            if (!old.key().eql(component.key())) continue;
            switch (r.on_duplicate) {
                .refuse => return error.Duplicate,
                .ignore => return false,
                .warn => log.warn("{s} {s} is replaced by another of that name", .{ @tagName(kind), old.id() }),
                .replace => {},
            }
            replaced = entry;
        }

        var arena: std.heap.ArenaAllocator = .init(r.gpa);
        errdefer arena.deinit();
        const item = try component.clone(arena.allocator());
        const entry: Entry = .{ .arena = arena.state, .item = @unionInit(@FieldType(Entry, "item"), @tagName(kind), item) };
        if (replaced) |old| {
            old.arena.promote(r.gpa).deinit();
            old.* = entry;
        } else try r.entries.append(r.gpa, entry);
        return true;
    }

    /// How often it was changed.
    pub fn generation(r: *Registry) u64 {
        return r.announcing.generation();
    }

    pub fn news(r: *Registry) ?*News {
        return &r.announcing;
    }

    /// Removes one version of a component, or with null every version.
    /// Whether there was any.
    pub fn remove(r: *Registry, io: Io, comptime kind: Kind, id: []const u8, version: ?Version) bool {
        const any = r.take(io, kind, id, version);
        if (any) r.announcing.announce(io, kind);
        return any;
    }

    fn take(r: *Registry, io: Io, comptime kind: Kind, id: []const u8, version: ?Version) bool {
        r.lock.lockUncancelable(io);
        defer r.lock.unlock(io);
        var kept: usize = 0;
        for (r.entries.items) |entry| {
            if (entry.item == kind) {
                const item = &@field(entry.item, @tagName(kind));
                if (eql(u8, item.id(), id) and (version == null or Version.same(item.version, version))) {
                    entry.arena.promote(r.gpa).deinit();
                    continue;
                }
            }
            r.entries.items[kept] = entry;
            kept += 1;
        }
        if (kept == r.entries.items.len) return false;
        r.entries.shrinkRetainingCapacity(kept);
        return true;
    }

    pub fn listComponents(r: *Registry, comptime kind: Kind, ctx: *Context, only: ?[]const u8) Allocator.Error![]const Component(kind) {
        r.lock.lockUncancelable(ctx.io);
        defer r.lock.unlock(ctx.io);
        var out: std.ArrayList(Component(kind)) = .empty;
        for (r.entries.items) |*entry| if (entry.item == kind) {
            const item = &@field(entry.item, @tagName(kind));
            if (only) |id| if (!try item.answers(ctx.arena, id)) continue;
            try out.append(ctx.arena, try item.clone(ctx.arena));
        };
        return out.items;
    }
};

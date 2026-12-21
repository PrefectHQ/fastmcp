//! Skills across a server and those mounted on it, for the Skills extension
//! (SEP-2640).

const std = @import("std");
const mcp = @import("mcp");
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const log = std.log.scoped(.fastmcp);
const schema = mcp.schema;
const Context = @import("../Context.zig");
const components = @import("../components.zig");
const failure = @import("../failure.zig");
const skills = @import("../catalog.zig");

pub fn Skills(comptime Core: type, comptime declared: type) type {
    return struct {
        /// A skill the caller may use: all of its files are read, at the
        /// URIs here, as its `SKILL.md` says.
        const Published = struct {
            entry: mcp.skills.Entry,
            files: []const schema.Resource,
        };

        /// What this server says of the skill at `found`, a `SKILL.md`,
        /// or null when the caller would not read all of it: a file is
        /// kept from them, or another resource answers in its place.
        fn publish(h: *Core, ctx: *Context, found: *const components.Resource) !?Published {
            const manifest = (found.skill orelse return null).skill orelse return null;
            const uri = found.info.uri;
            if (!std.mem.endsWith(u8, uri, "/" ++ mcp.skills.skill_file)) return null;
            const root = uri[0 .. uri.len - mcp.skills.skill_file.len];
            const told = try ctx.arena.alloc(mcp.skills.FileDigest, manifest.files.len);
            const files = try ctx.arena.alloc(schema.Resource, manifest.files.len);
            for (manifest.files, told, files) |part, *t, *f| {
                const at = try std.mem.concat(ctx.arena, u8, &.{ root, part.path });
                const served = switch (try h.find(.resource, ctx, at, null)) {
                    .found => |s| s,
                    .hidden, .none => return null,
                };
                const skill = served.skill orelse return null;
                if (!eql(u8, skill.digest, part.digest) or !try h.mayRead(ctx, &served)) return null;
                t.* = .{ .uri = at, .digest = part.digest, .size = part.size };
                f.* = served.info;
            }
            return .{ .entry = .{ .uri = uri, .frontmatter = .{ .raw = manifest.frontmatter }, .resources = .{ .files = told } }, .files = files };
        }

        /// Every `SKILL.md` that is listed here or on a mounted server,
        /// whoever asks, before this server's own transforms: a skill
        /// these move away is not offered. One that two servers have at
        /// one URI is left out, for either could answer.
        fn skillFiles(h: *Core, ctx: *Context) ![]const components.Resource {
            var all = ctx.takingStock();
            var count: std.array_hash_map.String(struct { usize, components.Resource }) = .empty;
            for (try h.gathered(.resource, &all, null)) |resource| {
                if ((resource.skill orelse continue).skill == null) continue;
                const entry = try count.getOrPut(ctx.arena, resource.info.uri);
                entry.value_ptr.* = .{ if (entry.found_existing) entry.value_ptr[0] + 1 else 1, resource };
            }
            var out: std.ArrayList(components.Resource) = .empty;
            for (count.values()) |one| {
                if (one[0] == 1)
                    try out.append(ctx.arena, one[1])
                else
                    log.warn("{s} is on {d} servers, so it is not offered as a skill", .{ one[1].info.uri, one[0] });
            }
            std.mem.sortUnstable(components.Resource, out.items, {}, struct {
                fn less(_: void, a: components.Resource, b: components.Resource) bool {
                    return std.mem.lessThan(u8, a.info.uri, b.info.uri);
                }
            }.less);
            return out.items;
        }

        /// The skill whose `SKILL.md` is `uri`, listed or not.
        fn skillAt(h: *Core, ctx: *Context, uri: []const u8) !?Published {
            var times: usize = 0;
            const found = found: {
                var all = ctx.takingStock();
                const one = try components.highest(.resource, ctx.arena, try h.gathered(.resource, &all, uri), uri, null) orelse return null;
                if ((one.skill orelse return null).skill == null) return null;
                for (try h.gathered(.resource, &all, null)) |resource| {
                    if (eql(u8, resource.info.uri, uri) and resource.skill != null) times += 1;
                }
                break :found one;
            };
            return if (times > 1) null else publish(h, ctx, &found);
        }

        // The Skills extension's methods (`mcp.skills.extension`).
        pub fn listSkills(h: *Core, req: *mcp.Request, params: schema.ListParams) !mcp.skills.ListSkillsResult {
            const ctx = try h.context(req);
            const all = allSkills(h, ctx) catch |err| return failure.protocol(req, ctx, null, err);
            const some, const next = try Core.pageOf(mcp.skills.Entry, req, all, params);
            return .{ .skills = some, .nextCursor = next, .ttlMs = declared.settings.cache_ttl_ms, .cacheScope = declared.settings.cache_scope };
        }

        fn allSkills(h: *Core, ctx: *Context) ![]const mcp.skills.Entry {
            var out: std.ArrayList(mcp.skills.Entry) = .empty;
            for (try skillFiles(h, ctx)) |*file| {
                if (try publish(h, ctx, file)) |skill| try out.append(ctx.arena, skill.entry);
            }
            return out.items;
        }

        pub fn getSkill(h: *Core, req: *mcp.Request, params: mcp.skills.GetSkillParams) !mcp.skills.GetSkillResult {
            const ctx = try h.context(req);
            const skill = skillAt(h, ctx, params.uri) catch |err| return failure.protocol(req, ctx, null, err);
            return .{
                .skill = (skill orelse return req.reject(.invalid_params, try ctx.print("Unknown skill URI: {s}", .{params.uri}))).entry,
                .ttlMs = declared.settings.cache_ttl_ms,
                .cacheScope = declared.settings.cache_scope,
            };
        }

        pub fn readDirectory(h: *Core, req: *mcp.Request, params: mcp.skills.ReadDirectoryParams) !mcp.skills.ReadDirectoryResult {
            const ctx = try h.context(req);
            const files = filesNear(h, ctx, params.uri) catch |err| return failure.protocol(req, ctx, null, err);
            var children: std.ArrayList(schema.Resource) = .empty;
            var dirs: std.array_hash_map.String(void) = .empty;
            for (files) |file| {
                if (eql(u8, file.uri, params.uri)) return noDirectory(req, "Not a directory", params.uri);
                if (!mcp.skills.under(file.uri, params.uri)) continue;
                const rest = file.uri[params.uri.len + 1 ..];
                const slash = std.mem.indexOfScalar(u8, rest, '/') orelse {
                    try children.append(req.arena, file);
                    continue;
                };
                try dirs.put(req.arena, file.uri[0 .. params.uri.len + 1 + slash], {});
            }
            if (children.items.len + dirs.count() == 0) return noDirectory(req, "Resource not found", params.uri);
            if (params.cursor != null) return req.reject(.invalid_params, "Invalid cursor");
            for (dirs.keys()) |dir| try children.append(req.arena, .{
                .uri = dir,
                .name = try skills.percentDecode(req.arena, dir[params.uri.len + 1 ..]),
                .mimeType = mcp.skills.directory_mime_type,
            });
            return .{ .resources = children.items };
        }

        fn noDirectory(req: *mcp.Request, message: []const u8, uri: []const u8) error{ Rejected, OutOfMemory } {
            return req.rejectWithData(.invalid_params, message, .{ .raw = try mcp.json_text.valueAlloc(req.arena, .{ .uri = uri }, .{}) });
        }

        /// The files of every skill the caller may use that is in `uri`,
        /// or that `uri` is in.
        fn filesNear(h: *Core, ctx: *Context, uri: []const u8) ![]const schema.Resource {
            var files: std.array_hash_map.String(schema.Resource) = .empty;
            const add = struct {
                fn add(arena: Allocator, to: *@TypeOf(files), skill: ?Published) !void {
                    for ((skill orelse return).files) |file| try to.put(arena, file.uri, file);
                }
            }.add;
            for (try skillFiles(h, ctx)) |*file| {
                if (mcp.skills.under(file.info.uri, uri)) try add(ctx.arena, &files, try publish(h, ctx, file));
            }
            // Those that are not listed: the app's own, and any around `uri`.
            if (declared.has_skills) for ((try h.catalog(ctx)).skills.items) |*skill| {
                if (!skill.listed and mcp.skills.under(skill.uri, uri)) try add(ctx.arena, &files, try skillAt(h, ctx, skill.uri));
            };
            var above: ?[]const u8 = uri;
            while (above) |dir| : (above = mcp.skills.parentOf(dir)) {
                const at = try std.mem.concat(ctx.arena, u8, &.{ dir, "/" ++ mcp.skills.skill_file });
                if (!files.contains(at)) try add(ctx.arena, &files, try skillAt(h, ctx, at));
            }
            return files.values();
        }
    };
}

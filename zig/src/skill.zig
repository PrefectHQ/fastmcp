//! Agent Skills (SEP-2640) as values: a skill is its files' exact bytes and
//! the path it is served at (`skill://<path>/...`). Where the bytes come
//! from is a loader's business, so a skill embedded from disk and one
//! written in code are the same thing to the server:
//!
//! ```zig
//! .skills = &.{
//!     fastmcp.Skill.fromFiles("lore", .{ .@"SKILL.md" = @embedFile("skills/lore/SKILL.md") }),
//!     fastmcp.Skill.define(.{
//!         .name = "release-notes",
//!         .description = "Write release notes from merged pull requests.",
//!         .instructions = "# Release notes\n\nFollow template.md.\n",
//!         .files = .{ .@"template.md" = "## Highlights\n" },
//!     }).at("team/release-notes"),
//! },
//! ```
//!
//! Both run at compile time. `define` writes the `SKILL.md` and checks the
//! name and description against the Agent Skills rules there, so a bad one
//! is a compile error. `fromFiles` cannot read YAML at compile time; the
//! server checks its frontmatter when it starts (`Server.init`). Folders
//! read at run time are the spec's `.skill_dirs`.

const std = @import("std");
const mcp = @import("mcp");
const catalog = @import("catalog.zig");
const quote = @import("schema_gen.zig").quote;

pub const Skill = struct {
    /// `/`-separated; its last segment is the skill's `name`.
    path: []const u8,
    /// Every file, `SKILL.md` first, with paths relative to the skill root.
    files: []const catalog.File,
    /// Whether `skills/list` and `resources/list` enumerate it. An unlisted
    /// skill is still served by URI and by `skills/get`.
    listed: bool = true,

    /// A skill from bytes you already hold: `files` maps each path (relative
    /// to the skill root) to its content, and must include `SKILL.md`.
    pub fn fromFiles(comptime path: []const u8, comptime files: anytype) Skill {
        comptime {
            const names = @typeInfo(@TypeOf(files)).@"struct".field_names;
            var list: [names.len]catalog.File = undefined;
            var has_skill_md = false;
            for (names, &list) |name, *file| {
                if (std.mem.eql(u8, name, mcp.skills.skill_file)) has_skill_md = true;
                file.* = .{ .path = name, .content = @field(files, name) };
            }
            if (!has_skill_md) @compileError("skill " ++ path ++ " has no SKILL.md");
            checkPath(path);
            const final = list;
            return .{ .path = path, .files = &final };
        }
    }

    /// The fields of a skill written in code.
    pub const Definition = struct {
        /// 1-64 lowercase letters, digits and single hyphens.
        name: []const u8,
        /// What the skill does and when to use it: 1-1024 characters.
        description: []const u8,
        /// The body of `SKILL.md`, after the frontmatter.
        instructions: []const u8,
    };

    /// A skill written in code: `SKILL.md` is rendered from `.name`,
    /// `.description`, the optional `.frontmatter` (more fields, each a
    /// string, or `metadata`: string keys to string values) and
    /// `.instructions`; `.files` (path → content) adds supporting files.
    /// Served at its name; see `at`.
    pub fn define(comptime definition: anytype) Skill {
        comptime {
            const D = @TypeOf(definition);
            const d: Definition = .{ .name = definition.name, .description = definition.description, .instructions = definition.instructions };
            if (!mcp.skills.validName(d.name))
                @compileError("skill name \"" ++ d.name ++ "\" must be 1-64 lowercase letters, digits or single hyphens, not starting or ending with one");
            if (std.mem.trim(u8, d.description, " \t\r\n").len == 0 or d.description.len > 1024)
                @compileError("skill " ++ d.name ++ ": the description must be 1-1024 characters");
            for (@typeInfo(D).@"struct".field_names) |field| {
                const known = for ([_][]const u8{ "name", "description", "instructions", "frontmatter", "files" }) |k| {
                    if (std.mem.eql(u8, k, field)) break true;
                } else false;
                if (!known) @compileError("Skill.define: unknown field " ++ field);
            }
            var md: []const u8 = "---\nname: " ++ d.name ++ "\ndescription: " ++ quote(d.description) ++ "\n";
            if (@hasField(D, "frontmatter")) md = md ++ frontmatterLines(d.name, definition.frontmatter);
            md = md ++ "---\n" ++ d.instructions;
            const extra = if (@hasField(D, "files")) definition.files else .{};
            const names = @typeInfo(@TypeOf(extra)).@"struct".field_names;
            var list: [names.len + 1]catalog.File = undefined;
            list[0] = .{ .path = mcp.skills.skill_file, .content = md };
            for (names, list[1..]) |name, *file| {
                if (std.mem.eql(u8, name, mcp.skills.skill_file)) @compileError("skill " ++ d.name ++ ": SKILL.md is written from .instructions");
                file.* = .{ .path = name, .content = @field(extra, name) };
            }
            const final = list;
            return .{ .path = d.name, .files = &final };
        }
    }

    /// The same skill served at `path` (`acme/billing/refunds`), whose last
    /// segment must still be its name.
    pub fn at(comptime skill: Skill, comptime path: []const u8) Skill {
        comptime {
            checkPath(path);
            const old = skill.path[if (std.mem.lastIndexOfScalar(u8, skill.path, '/')) |i| i + 1 else 0..];
            const new = path[if (std.mem.lastIndexOfScalar(u8, path, '/')) |i| i + 1 else 0..];
            if (!std.mem.eql(u8, old, new)) @compileError("skill path " ++ path ++ " must end in the skill's name, " ++ old);
            var moved = skill;
            moved.path = path;
            return moved;
        }
    }

    /// The same skill, served by URI and `skills/get` but not enumerated.
    pub fn unlisted(comptime skill: Skill) Skill {
        var hidden = skill;
        hidden.listed = false;
        return hidden;
    }

    /// What `skills.Catalog.add` takes.
    pub fn source(skill: Skill) catalog.Source {
        return .{ .path = skill.path, .files = skill.files, .listed = skill.listed };
    }
};

fn checkPath(comptime path: []const u8) void {
    var segments = std.mem.splitScalar(u8, path, '/');
    while (segments.next()) |segment| {
        if (segment.len == 0 or std.mem.eql(u8, segment, ".") or std.mem.eql(u8, segment, ".."))
            @compileError("skill path \"" ++ path ++ "\" has an empty, . or .. segment");
    }
}

/// YAML lines for the extra frontmatter fields: strings, and `metadata` as
/// a map of strings, which is all the Agent Skills spec allows.
fn frontmatterLines(comptime name: []const u8, comptime fields: anytype) []const u8 {
    var out: []const u8 = "";
    for (@typeInfo(@TypeOf(fields)).@"struct".field_names) |key| {
        if (std.mem.eql(u8, key, "name") or std.mem.eql(u8, key, "description"))
            @compileError("skill " ++ name ++ ": pass " ++ key ++ " as its own field, not in .frontmatter");
        const value = @field(fields, key);
        const V = @TypeOf(value);
        if (isString(V)) {
            out = out ++ key ++ ": " ++ quote(value) ++ "\n";
        } else if (@typeInfo(V) == .@"struct") {
            out = out ++ key ++ ":\n";
            for (@typeInfo(V).@"struct".field_names) |k| {
                if (!isString(@TypeOf(@field(value, k)))) @compileError("skill " ++ name ++ ": frontmatter " ++ key ++ "." ++ k ++ " must be a string");
                out = out ++ "  " ++ quote(k) ++ ": " ++ quote(@field(value, k)) ++ "\n";
            }
        } else @compileError("skill " ++ name ++ ": frontmatter " ++ key ++ " must be a string or a map of strings");
    }
    return out;
}

fn isString(comptime T: type) bool {
    if (T == []const u8) return true;
    return switch (@typeInfo(T)) {
        .pointer => |p| p.size == .one and @typeInfo(p.child) == .array and @typeInfo(p.child).array.child == u8,
        else => false,
    };
}

test "define renders a SKILL.md the frontmatter reader agrees with" {
    const skill = comptime Skill.define(.{
        .name = "release-notes",
        .description = "Write release notes: \"group\" by theme.",
        .instructions = "# Release notes\n",
        .frontmatter = .{ .license = "MIT", .metadata = .{ .owner = "docs team" } },
        .files = .{ .@"template.md" = "## Highlights\n" },
    });
    try std.testing.expectEqualStrings("release-notes", skill.path);
    try std.testing.expectEqualStrings(
        \\---
        \\name: release-notes
        \\description: "Write release notes: \"group\" by theme."
        \\license: "MIT"
        \\metadata:
        \\  "owner": "docs team"
        \\---
        \\# Release notes
        \\
    , skill.files[0].content);
    var arena: std.heap.ArenaAllocator = .init(std.testing.allocator);
    defer arena.deinit();
    const fm = try mcp.skills.frontmatter.parse(arena.allocator(), skill.files[0].content);
    try std.testing.expectEqualStrings("Write release notes: \"group\" by theme.", fm.get("description").?.string);
    try std.testing.expectEqualStrings("docs team", fm.get("metadata").?.object.get("owner").?.string);
    try std.testing.expectEqualStrings("template.md", skill.files[1].path);

    const moved = comptime skill.at("team/release-notes").unlisted();
    try std.testing.expectEqualStrings("team/release-notes", moved.path);
    try std.testing.expect(!moved.listed);
}

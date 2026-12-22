//! A release desk: one tool that knows what was merged, and two Agent
//! Skills that teach a model what to do with it.
//!
//! A skill is a folder of instructions an agent loads when it needs them,
//! so they cost nothing until then. `release-notes` lives on disk beside
//! this file and is embedded at compile time; `commit-style` is written in
//! code. To the server they are the same: each is served at
//! `skill://<name>/` and listed by `skills/list`. A bad name or a missing
//! description in `Skill.define` is a compile error.
//!
//!     zig build run-releases -- --stdio

const std = @import("std");
const fastmcp = @import("fastmcp");
const Context = fastmcp.Context;
const Skill = fastmcp.Skill;

pub const Releases = struct {
    history: []const Merge,

    pub const Merge = struct { number: u32, title: []const u8, label: Label, after: []const u8 };
    pub const Label = enum { feature, fix, chore };
    pub const Since = struct { since: []const u8 };

    /// Every pull request merged after the tag `since`, oldest first.
    pub fn merged(self: *const Releases, ctx: *Context, args: Since) ![]const Merge {
        const start = for (self.history, 0..) |merge, i| {
            if (std.mem.eql(u8, merge.after, args.since)) break i;
        } else return ctx.fail("no tag named {s}", .{args.since});
        return self.history[start..];
    }
};

pub const Server = fastmcp.Server(Releases, .{
    .name = "releases",
    .version = "0.1.0",
    .tools = .{ .merged = .{ .description = "Pull requests merged after a tag, oldest first.", .annotations = .{ .readOnlyHint = true } } },
    .skills = &.{
        Skill.fromFiles("release-notes", .{
            .@"SKILL.md" = @embedFile("skills/release-notes/SKILL.md"),
            .@"template.md" = @embedFile("skills/release-notes/template.md"),
        }),
        Skill.define(.{
            .name = "commit-style",
            .description = "How commit messages are written in this repository. Use before committing.",
            .instructions =
            \\# Commit style
            \\
            \\The subject is `scope: what changed`, in the imperative, under 72
            \\characters. The body says why. One logical change per commit.
            \\
            ,
        }),
    },
});

pub fn main(init: std.process.Init) !void {
    var releases: Releases = .{ .history = &history };
    try Server.run(&releases, init, .{});
}

const history = [_]Releases.Merge{
    .{ .number = 41, .title = "Retry uploads on a dropped connection", .label = .fix, .after = "v1.3.0" },
    .{ .number = 44, .title = "Export to CSV", .label = .feature, .after = "v1.3.0" },
    .{ .number = 45, .title = "Bump the toolchain", .label = .chore, .after = "v1.3.0" },
};

const testing = std.testing;

test "a client finds the skills, reads one, and calls the tool it names" {
    var releases: Releases = .{ .history = &history };
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(testing.io, testing.allocator, &releases);
    defer h.stop();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();

    var names: std.ArrayList([]const u8) = .empty;
    const listed = (try h.client.request(a, "skills/list", null)).result;
    for (listed.get("skills").?.array.items) |skill| try names.append(a, skill.object.get("frontmatter").?.object.get("name").?.string);
    try testing.expectEqualDeep(&[_][]const u8{ "commit-style", "release-notes" }, names.items);

    const notes = try h.readText(a, "skill://release-notes/SKILL.md");
    try testing.expect(std.mem.indexOf(u8, notes, "Call the `merged` tool") != null);
    try testing.expectEqualStrings(@embedFile("skills/release-notes/template.md"), try h.readText(a, "skill://release-notes/template.md"));

    const since = (try h.call(a, "merged", .{ .since = "v1.3.0" })).result.get("structuredContent").?;
    try testing.expectEqual(3, since.object.get("result").?.array.items.len);
    try testing.expectError(error.ToolError, h.callText(a, "merged", .{ .since = "v9" }));
}

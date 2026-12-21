const std = @import("std");

pub fn build(b: *std.Build) void {
    const target = b.standardTargetOptions(.{});
    const optimize = b.standardOptimizeOption(.{});
    const mcp = b.dependency("mcp", .{ .target = target, .optimize = optimize }).module("mcp");

    const zs = b.dependency("zschema", .{ .target = target, .optimize = optimize }).module("zschema");
    const mod = b.addModule("fastmcp", .{
        .root_source_file = b.path("src/root.zig"),
        .target = target,
        .optimize = optimize,
        .imports = &.{.{ .name = "mcp", .module = mcp }},
    });

    mod.addImport("zschema", zs);
    const filters = b.option([]const []const u8, "test-filter", "Run only the tests whose name has this") orelse &.{};
    const tests = b.addTest(.{ .root_module = mod, .filters = filters });
    const test_step = b.step("test", "Run the tests");
    test_step.dependOn(&b.addRunArtifact(tests).step);

    const example = b.addExecutable(.{
        .name = "fastmcp-notes",
        .root_module = b.createModule(.{
            .root_source_file = b.path("examples/notes.zig"),
            .target = target,
            .optimize = optimize,
            .imports = &.{ .{ .name = "fastmcp", .module = mod }, .{ .name = "mcp", .module = mcp } },
        }),
    });
    b.installArtifact(example);
    const run = b.addRunArtifact(example);
    run.addPassthruArgs();
    b.step("example", "Run the example server (pass -- --stdio for stdio)").dependOn(&run.step);

    // The events extension without `fastmcp.Server`: a CI server reporting
    // finished builds, followed by an in-memory client (`--check`).
    const events_example = b.addExecutable(.{
        .name = "fastmcp-events",
        .root_module = b.createModule(.{
            .root_source_file = b.path("examples/events.zig"),
            .target = target,
            .optimize = optimize,
            .imports = &.{ .{ .name = "fastmcp", .module = mod }, .{ .name = "mcp", .module = mcp } },
        }),
    });
    b.installArtifact(events_example);
    const events_check = b.addRunArtifact(events_example);
    events_check.addArg("--check");
    b.step("events-check", "Follow the events example's builds with an in-memory client").dependOn(&events_check.step);
    test_step.dependOn(&events_check.step);

    // The agent of the cross-SDK conformance suite in PrefectHQ/fastmcp.
    const agent = b.addExecutable(.{
        .name = "conformance-agent",
        .root_module = b.createModule(.{
            .root_source_file = b.path("conformance-agent/main.zig"),
            .target = target,
            .optimize = optimize,
            .imports = &.{ .{ .name = "fastmcp", .module = mod }, .{ .name = "mcp", .module = mcp } },
        }),
    });
    b.installArtifact(agent);
    test_step.dependOn(&agent.step);

    if (!b.isRoot()) return;
    if (unreachedTestFiles(b)) |message| test_step.dependOn(&b.addFail(message).step);

    // Mistakes in what a server is declared with do not compile.
    for (compile_errors) |case| {
        const wrong = b.addTest(.{ .root_module = b.createModule(.{
            .root_source_file = b.path(b.fmt("compile_errors/{s}.zig", .{case.file})),
            .target = target,
            .optimize = optimize,
            .imports = &.{.{ .name = "fastmcp", .module = mod }},
        }) });
        wrong.expect_errors = .{ .contains = case.says };
        test_step.dependOn(&wrong.step);
    }

    // Property campaigns. Neither consumers nor a plain `zig build` fetch hegel.
    if (!(b.option(bool, "hegel", "build the property tests") orelse false)) return;
    // Most of a run is the engine, so it is built optimized. The library
    // under test keeps `optimize`, and so its safety checks.
    const hegel = b.lazyDependency("hegel", .{ .target = target, .optimize = .safe }) orelse return;
    const pbt = b.addTest(.{ .root_module = b.createModule(.{
        .root_source_file = b.path("pbt/properties.zig"),
        .target = target,
        .optimize = optimize,
        .imports = &.{
            .{ .name = "fastmcp", .module = mod },
            .{ .name = "mcp", .module = mcp },
            .{ .name = "hegel", .module = hegel.module("hegel") },
        },
    }) });
    pbt.root_module.addImport("zschema", zs);
    const run_pbt = b.addRunArtifact(pbt);
    run_pbt.has_side_effects = true;
    b.step("pbt", "run the property tests").dependOn(&run_pbt.step);
    b.step("install-pbt", "build the property tests").dependOn(&b.addInstallArtifact(pbt, .{ .dest_sub_path = "pbt" }).step);
    b.step("install-campaign", "build the pinned campaign runner").dependOn(&b.addInstallArtifact(hegel.artifact("hegel-campaign"), .{}).step);
}

/// Zig runs only the tests of files that the test root names, so a file left
/// out of the list in `src/root.zig` is silently not tested.
fn unreachedTestFiles(b: *std.Build) ?[]const u8 {
    const io = b.graph.io;
    const gpa = b.allocator;
    var src = b.root.openDir(io, "src", .{ .iterate = true }) catch |err| return b.fmt("src: {t}", .{err});
    defer src.close(io);
    // The configure step is cached: it runs again when what it read changes.
    b.dependOnFileContents(b.path("src/root.zig"));
    b.dependOnDirectoryContents(b.path("src"));
    const root = src.readFileAlloc(io, "root.zig", gpa, .unlimited) catch |err| return b.fmt("src/root.zig: {t}", .{err});

    var missing: std.ArrayList(u8) = .empty;
    var walker = src.walk(gpa) catch @panic("OOM");
    defer walker.deinit();
    while (walker.next(io) catch |err| return b.fmt("src: {t}", .{err})) |entry| {
        const path = b.path(b.pathJoin(&.{ "src", entry.path }));
        if (entry.kind == .directory) b.dependOnDirectoryContents(path);
        if (entry.kind != .file or !std.mem.endsWith(u8, entry.path, ".zig") or std.mem.eql(u8, entry.path, "root.zig")) continue;
        b.dependOnFileContents(path);
        const source = src.readFileAlloc(io, entry.path, gpa, .unlimited) catch |err| return b.fmt("src/{s}: {t}", .{ entry.path, err });
        if (!hasTest(source)) continue;
        const listed = b.fmt("    _ = @import(\"{s}\");\n", .{entry.path});
        if (std.mem.indexOf(u8, root, listed) == null) missing.print(gpa, "\n{s}", .{listed}) catch @panic("OOM");
    }
    if (missing.items.len == 0) return null;
    return b.fmt("these tests never run; add their files to the list in src/root.zig:{s}", .{missing.items});
}

fn hasTest(source: []const u8) bool {
    var lines = std.mem.splitScalar(u8, source, '\n');
    while (lines.next()) |line| if (std.mem.startsWith(u8, std.mem.trimStart(u8, line, " "), "test ")) return true;
    return false;
}

const compile_errors = [_]struct { file: []const u8, says: []const u8 }{
    .{ .file = "unknown_setting", .says = "fastmcp.Server has no option .mask_error_detail" },
    .{ .file = "unknown_tool_option", .says = "ToolOptions has no option .descripton" },
    .{ .file = "missing_name", .says = "fastmcp.Server needs .name" },
    .{ .file = "unknown_provider_method", .says = "Source.listPrompt is not a method of a fastmcp.Provider" },
    .{ .file = "unknown_transform_method", .says = "Hide.changeResources is not a method of a fastmcp.Transform" },
};

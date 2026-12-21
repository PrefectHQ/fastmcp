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

const compile_errors = [_]struct { file: []const u8, says: []const u8 }{
    .{ .file = "unknown_setting", .says = "fastmcp.Server has no option .mask_error_detail" },
    .{ .file = "unknown_tool_option", .says = "ToolOptions has no option .descripton" },
    .{ .file = "missing_name", .says = "fastmcp.Server needs .name" },
    .{ .file = "unknown_provider_method", .says = "Source.listPrompt is not a method of a fastmcp.Provider" },
    .{ .file = "unknown_transform_method", .says = "Hide.changeResources is not a method of a fastmcp.Transform" },
};

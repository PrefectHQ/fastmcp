const std = @import("std");

pub fn build(b: *std.Build) void {
    const target = b.standardTargetOptions(.{});
    const optimize = b.standardOptimizeOption(.{});
    const mcp = b.dependency("mcp", .{ .target = target, .optimize = optimize }).module("mcp");

    const mod = b.addModule("fastmzp", .{
        .root_source_file = b.path("src/root.zig"),
        .target = target,
        .optimize = optimize,
        .imports = &.{.{ .name = "mcp", .module = mcp }},
    });

    const tests = b.addTest(.{ .root_module = mod });
    const test_step = b.step("test", "Run the tests");
    test_step.dependOn(&b.addRunArtifact(tests).step);

    const example = b.addExecutable(.{
        .name = "fastmzp-notes",
        .root_module = b.createModule(.{
            .root_source_file = b.path("examples/notes.zig"),
            .target = target,
            .optimize = optimize,
            .imports = &.{ .{ .name = "fastmzp", .module = mod }, .{ .name = "mcp", .module = mcp } },
        }),
    });
    b.installArtifact(example);
    const run = b.addRunArtifact(example);
    run.addPassthruArgs();
    b.step("example", "Run the example server (pass -- --stdio for stdio)").dependOn(&run.step);
}

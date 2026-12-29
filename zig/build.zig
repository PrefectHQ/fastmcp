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

    // Each example is a server you can run (`zig build run-notes`) whose
    // tests drive it through the real protocol, and run with the others.
    const examples_step = b.step("examples", "Run the tests of every example");
    test_step.dependOn(examples_step);
    for (examples) |name| {
        const root = b.createModule(.{
            .root_source_file = b.path(b.fmt("examples/{s}.zig", .{name})),
            .target = target,
            .optimize = optimize,
            .imports = &.{ .{ .name = "fastmcp", .module = mod }, .{ .name = "mcp", .module = mcp } },
        });
        const short = name[std.mem.indexOfScalar(u8, name, '-').? + 1 ..];
        const exe = b.addExecutable(.{ .name = b.fmt("fastmcp-{s}", .{short}), .root_module = root });
        b.installArtifact(exe);
        const run = b.addRunArtifact(exe);
        run.addPassthruArgs();
        b.step(b.fmt("run-{s}", .{short}), b.fmt("Run examples/{s}.zig", .{name})).dependOn(&run.step);
        examples_step.dependOn(&b.addRunArtifact(b.addTest(.{ .root_module = root, .filters = filters })).step);
    }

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

    // The programs in the README compile.
    for (readmePrograms(b)) |program| {
        const exe = b.addExecutable(.{ .name = "readme", .root_module = b.createModule(.{
            .root_source_file = program,
            .target = target,
            .optimize = optimize,
            .imports = &.{.{ .name = "fastmcp", .module = mod }},
        }) });
        test_step.dependOn(&exe.step);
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

/// Every zig block of the README that has a `main`.
fn readmePrograms(b: *std.Build) []const std.Build.LazyPath {
    b.dependOnFileContents(b.path("README.md"));
    const io = b.graph.io;
    var root = b.root.openDir(io, ".", .{}) catch |err| std.debug.panic("{t}", .{err});
    defer root.close(io);
    const readme = root.readFileAlloc(io, "README.md", b.allocator, .unlimited) catch |err| std.debug.panic("README.md: {t}", .{err});
    const files = b.addWriteFiles();
    var programs: std.ArrayList(std.Build.LazyPath) = .empty;
    var blocks = std.mem.splitSequence(u8, readme, "```zig\n");
    _ = blocks.next();
    while (blocks.next()) |block| {
        const source = block[0 .. std.mem.indexOf(u8, block, "```") orelse block.len];
        if (std.mem.indexOf(u8, source, "pub fn main(") == null) continue;
        programs.append(b.allocator, files.add(b.fmt("readme-{d}.zig", .{programs.items.len + 1}), source)) catch @panic("OOM");
    }
    return programs.items;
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

/// In the order to read them: each uses more of fastmcp than the one before.
const examples = [_][]const u8{
    "01-notes",
    "02-library",
    "03-reports",
    "04-workspace",
    "05-standup",
    "06-releases",
    "07-builds",
};

const compile_errors = [_]struct { file: []const u8, says: []const u8 }{
    .{ .file = "unknown_setting", .says = "fastmcp.Server has no option .mask_error_detail" },
    .{ .file = "unknown_tool_option", .says = "ToolOptions has no option .descripton" },
    .{ .file = "missing_name", .says = "fastmcp.Server needs .name" },
    .{ .file = "unknown_provider_method", .says = "Source.listPrompt is not a method of a fastmcp.Provider" },
    .{ .file = "unknown_transform_method", .says = "Hide.changeResources is not a method of a fastmcp.Transform" },
    .{ .file = "state_by_value", .says = "state_by_value.Notebook is taken by value: take *const state_by_value.Notebook, or a caller of the method would supply it" },
    .{ .file = "context_by_value", .says = "the context is taken by value: take *fastmcp.Context" },
    .{ .file = "unknown_route_method", .says = "App has no pub method helth for .routes" },
    .{ .file = "uri_variable_without_field", .says = "{title} in library://book/{title} is not a field of its arguments" },
    .{ .file = "argument_without_uri_variable", .says = "nothing in library://book gives its argument title" },
    .{ .file = "uri_variables_run_together", .says = "nothing in library://{book}{page} separates {book} from {page}" },
    .{ .file = "completion_without_request", .says = ".completion suggest must take a fastmcp.CompletionRequest" },
    .{ .file = "visibility_of_nothing", .says = "a .visibility rule picks nothing; .all = true picks every component" },
    .{ .file = "serial_with_background_tool", .says = ".build has .task, and in the background it would hold up every other call of a .serial server" },
    .{ .file = "tools_as_a_list", .says = ".tools is keyed by name, .{ .<name> = .{ ... } }" },
};

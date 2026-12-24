# fastmcp

a zig library for writing [Model Context Protocol](https://modelcontextprotocol.io)
servers. tools, resources and prompts are methods on your own struct, and
their schemas come from their types at compile time. it builds on
[mcp](https://tangled.org/zzstoatzz.io/mcp), which implements the
specification as written.

## install

zig 0.17.1. each release attaches a tarball of this package to a GitHub release
tagged `zig/vX.Y.Z` (none yet):

```sh
zig fetch --save=fastmcp https://github.com/PrefectHQ/fastmcp/releases/download/zig/vX.Y.Z/fastmcp-zig-X.Y.Z.tar.gz
```

```zig
// build.zig
const fastmcp = b.dependency("fastmcp", .{ .target = target, .optimize = optimize });
exe.root_module.addImport("fastmcp", fastmcp.module("fastmcp"));
```

## use

a server that tells an agent which version of a project is current, since a
model only knows the ones from before it was trained:

```zig
const std = @import("std");
const fastmcp = @import("fastmcp");

const GitHub = struct {
    http: std.http.Client,

    const Project = struct { owner: []const u8, repo: []const u8 };
    const Release = struct { tag_name: []const u8, published_at: []const u8, body: ?[]const u8 };

    pub fn latestRelease(self: *GitHub, ctx: *fastmcp.Context, args: Project) !Release {
        const url = try ctx.print("https://api.github.com/repos/{s}/{s}/releases/latest", .{ args.owner, args.repo });
        var body: std.Io.Writer.Allocating = .init(ctx.arena);
        const response = try self.http.fetch(.{ .location = .{ .url = url }, .response_writer = &body.writer });
        switch (response.status) {
            .ok => {},
            .not_found => return ctx.fail("{s}/{s} has no releases on GitHub", .{ args.owner, args.repo }),
            else => |status| return ctx.fail("GitHub answered {d}", .{@backingInt(status)}),
        }
        return std.json.parseFromSliceLeaky(Release, ctx.arena, body.written(), .{ .ignore_unknown_fields = true });
    }
};

const Server = fastmcp.Server(GitHub, .{
    .name = "github",
    .version = "0.1.0",
    .tools = .{
        .latestRelease = .{ .description = "The newest release of a GitHub repository, with its notes." },
    },
});

pub fn main(init: std.process.Init) !void {
    var github: GitHub = .{ .http = .{ .allocator = init.gpa, .io = init.io } };
    defer github.http.deinit();
    try Server.run(&github, init, .{});
}
```

`latestRelease` is the tool. the agent sends `args` and gets the `Release`
back. the server passes the other two: `self` is the struct from `main`,
shared by every call, and `ctx` belongs to this one call.

what a call makes goes in `ctx.arena`, which is freed once the answer is sent.
what outlives it, like the client's open connections, uses `init.gpa`. calls
run at the same time: `std.http.Client` allows that, and
[state of your own needs a lock or `.serial = true`](docs/guide.md#calls-overlap).

the program serves streamable HTTP at `/mcp` on port 8000 (or `$PORT`), and
stdio with `--stdio`.

clients have to speak MCP 2026-07-28. the python clients do by default, and
the typescript one with `versionNegotiation: { mode: 'auto' }`.

[examples](examples) holds servers that each use more of the library than
the one before, from a notebook up to sign-in, skills and events.

## develop

```sh
zig build test --summary all    # library tests, then every example's
zig build examples              # the examples' tests alone
zig build run-notes             # run one example; --stdio for stdio
zig build --fork=../mcp test    # against a local checkout of mcp
```

## docs

[docs](docs) explains each part of the library.

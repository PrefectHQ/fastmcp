# fastmcp

a zig library for writing [Model Context Protocol](https://modelcontextprotocol.io)
servers, in the spirit of python's [FastMCP](https://gofastmcp.com). tools,
resources and prompts are methods on your own struct, and their schemas come
from the parameter and return types at compile time. it builds on
[mcp](https://tangled.org/zzstoatzz.io/mcp), which implements the
specification as written.

alpha: the API changes between releases while it settles.

## install

zig 0.17.1.

```sh
zig fetch --save https://tangled.org/zzstoatzz.io/fastmzp/archive/v0.1.0-alpha.1.tar.gz
```

```zig
// build.zig
const fastmcp = b.dependency("fastmcp", .{ .target = target, .optimize = optimize });
exe.root_module.addImport("fastmcp", fastmcp.module("fastmcp"));
```

## use

```zig
const std = @import("std");
const fastmcp = @import("fastmcp");

const Notes = struct {
    gpa: std.mem.Allocator,
    notes: std.ArrayList([]const u8) = .empty,

    pub fn deinit(app: *Notes) void {
        for (app.notes.items) |note| app.gpa.free(note);
        app.notes.deinit(app.gpa);
    }

    pub fn remember(app: *Notes, ctx: *fastmcp.Context, args: struct { text: []const u8 }) !struct { count: usize } {
        if (args.text.len == 0) return ctx.fail("nothing to remember", .{});
        try app.notes.append(app.gpa, try app.gpa.dupe(u8, args.text));
        return .{ .count = app.notes.items.len };
    }
};

const Server = fastmcp.Server(Notes, .{
    .name = "notes",
    .version = "0.1.0",
    .tools = .{ .remember = .{ .description = "Keep a note." } },
});

pub fn main(init: std.process.Init) !void {
    var notes: Notes = .{ .gpa = init.gpa };
    defer notes.deinit();
    try Server.run(&notes, init, .{});
}
```

the binary serves streamable HTTP at `/mcp` on port 8000 (or `$PORT`), and
stdio with `--stdio`. an error from `ctx.fail` reaches the model as a failed
tool result; out of memory and `ctx.reject` are protocol errors.

[examples](examples) holds seven servers, each using more than the one
before: tools, resources and prompts; asking the user; background tasks;
servers made of servers; sign-in, scopes and middleware; skills; events.

## develop

```sh
zig build test --summary all    # library tests, then every example's
zig build examples              # the examples' tests alone
zig build run-standup           # run one example; --stdio for stdio
zig build --fork=../mcp test    # against a local checkout of mcp
```

## docs

[docs](docs) explains what each part of the library does and how it maps
to python FastMCP.

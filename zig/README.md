# fastmcp

a zig library for writing [Model Context Protocol](https://modelcontextprotocol.io)
servers. tools, resources and prompts are methods on your own struct, and
their schemas come from their types at compile time. it builds on
[mcp](https://tangled.org/zzstoatzz.io/mcp), which implements the
specification as written.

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
    list: std.ArrayList([]const u8) = .empty,

    const Note = struct { text: []const u8 };

    pub fn remember(notes: *Notes, note: Note) !usize {
        const text = try notes.gpa.dupe(u8, note.text);
        errdefer notes.gpa.free(text);
        try notes.list.append(notes.gpa, text);
        return notes.list.items.len;
    }

    fn deinit(notes: *Notes) void {
        for (notes.list.items) |text| notes.gpa.free(text);
        notes.list.deinit(notes.gpa);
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

`remember` is a tool because `.tools` names it. the struct it takes is its
input schema, and what it returns is its result. the notes outlive any one
request, so they live in the process's allocator; what a request needs
alone goes in the request's arena, which is freed when it ends.

the binary serves streamable HTTP at `/mcp` on port 8000 (or `$PORT`), and
stdio with `--stdio`.

[examples](examples) holds servers that each use more of the library than
the one before, from these notes up to sign-in, skills and events.

## develop

```sh
zig build test --summary all    # library tests, then every example's
zig build examples              # the examples' tests alone
zig build run-notes             # run one example; --stdio for stdio
zig build --fork=../mcp test    # against a local checkout of mcp
```

## docs

[docs](docs) explains each part of the library.

# fastmcp

a zig library for writing [Model Context Protocol](https://modelcontextprotocol.io)
servers. tools, resources and prompts are methods on your own struct, and
their schemas come from their types at compile time. it builds on
[mcp](https://tangled.org/zzstoatzz.io/mcp), which implements the
specification as written.

## install

zig 0.17.1.

```sh
zig fetch --save https://tangled.org/zzstoatzz.io/fastmzp/archive/v0.1.0-alpha.2.tar.gz
```

```zig
// build.zig
const fastmcp = b.dependency("fastmcp", .{ .target = target, .optimize = optimize });
exe.root_module.addImport("fastmcp", fastmcp.module("fastmcp"));
```

## use

a tool is a function. the struct it takes is what the agent sends, and what
it returns is the answer.

```zig
const std = @import("std");
const fastmcp = @import("fastmcp");

const Words = struct {
    const Text = struct { text: []const u8 };

    pub fn count(args: Text) usize {
        var words = std.mem.tokenizeAny(u8, args.text, " \t\r\n");
        var total: usize = 0;
        while (words.next()) |_| total += 1;
        return total;
    }
};

const Server = fastmcp.Server(Words, .{
    .name = "words",
    .version = "0.1.0",
    .tools = .{ .count = .{ .description = "Count the words in a text." } },
});

pub fn main(init: std.process.Init) !void {
    var words: Words = .{};
    try Server.run(&words, init, .{});
}
```

the program serves streamable HTTP at `/mcp` on port 8000 (or `$PORT`), and
stdio with `--stdio`.

a server that remembers things keeps them in the struct's fields. its methods
reach them through `self`, which the server passes. the agent still sends
only `args`.

```zig
const std = @import("std");
const fastmcp = @import("fastmcp");

const Notebook = struct {
    io: std.Io,
    gpa: std.mem.Allocator,
    mutex: std.Io.Mutex = .init,
    notes: std.ArrayList([]const u8) = .empty,

    const Note = struct { text: []const u8 };

    pub fn remember(self: *Notebook, args: Note) !usize {
        try self.mutex.lock(self.io);
        defer self.mutex.unlock(self.io);

        try self.notes.ensureUnusedCapacity(self.gpa, 1);
        self.notes.appendAssumeCapacity(try self.gpa.dupe(u8, args.text));
        return self.notes.items.len;
    }

    fn deinit(self: *Notebook) void {
        for (self.notes.items) |text| self.gpa.free(text);
        self.notes.deinit(self.gpa);
    }
};

const Server = fastmcp.Server(Notebook, .{
    .name = "notebook",
    .version = "0.1.0",
    .tools = .{ .remember = .{ .description = "Keep a note." } },
});

pub fn main(init: std.process.Init) !void {
    var notebook: Notebook = .{ .io = init.io, .gpa = init.gpa };
    defer notebook.deinit();
    try Server.run(&notebook, init, .{});
}
```

calls run at the same time, so what they share needs the mutex. the text is
copied because `args` is freed when the call ends, and the notes stay until
the process does. `init.gpa` suits that: it is safe to use from several calls
at once, and reports leaks in debug builds.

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

//! Answers each JSON command on standard input with one line of JSON.

const std = @import("std");
const fastmcp = @import("fastmcp");
const mcp = @import("mcp");

const json = std.json;
const Allocator = std.mem.Allocator;
const Response = mcp.client.Response;
const eql = std.mem.eql;

const Command = struct {
    do: enum { connect, send },
    url: []const u8 = "",
    method: []const u8 = "",
    params: json.ObjectMap = .empty,

    fn read(arena: Allocator, line: []const u8) !Command {
        const given = (try json.parseFromSliceLeaky(json.Value, arena, line, .{})).object;
        if (eql(u8, given.get("do").?.string, "connect")) return .{ .do = .connect, .url = given.get("url").?.string };
        return .{ .do = .send, .method = given.get("method").?.string, .params = given.get("params").?.object };
    }
};

const Answers = struct {
    pub fn elicit(_: *Answers, arena: Allocator, _: ?json.ObjectMap) !json.Value {
        return fastmcp.testing.accept(arena, .{ .name = "Ada" });
    }
};
const Client = mcp.client.Client(Answers);

/// The progress updates of one call, in the order the client reports them.
const Updates = struct {
    arena: Allocator,
    seen: std.ArrayList(mcp.client.Progress) = .empty,

    fn add(ptr: *anyopaque, progress: mcp.client.Progress) void {
        const updates: *Updates = @ptrCast(@alignCast(ptr));
        var kept = progress;
        if (progress.message) |message| kept.message = updates.arena.dupe(u8, message) catch @panic("out of memory");
        updates.seen.append(updates.arena, kept) catch @panic("out of memory");
    }
};

pub fn run(io: std.Io, gpa: Allocator) !void {
    const in_buffer = try gpa.alloc(u8, 16 * 1024 * 1024);
    defer gpa.free(in_buffer);
    var stdin = std.Io.File.stdin().readerStreaming(io, in_buffer);
    var out_buffer: [64 * 1024]u8 = undefined;
    var stdout = std.Io.File.stdout().writerStreaming(io, &out_buffer);

    // The client borrows its URL, so that lives as long as the connection.
    var connection: std.heap.ArenaAllocator = .init(gpa);
    defer connection.deinit();
    var answers: Answers = .{};
    var client: Client = undefined;
    var open = false;
    defer if (open) client.deinit();

    while (try stdin.interface.takeDelimiter('\n')) |line| {
        var scratch: std.heap.ArenaAllocator = .init(gpa);
        defer scratch.deinit();
        const arena = scratch.allocator();
        const command: Command = try .read(arena, line);

        const reply = switch (command.do) {
            .connect => reply: {
                if (open) client.deinit();
                open = false;
                _ = connection.reset(.free_all);
                const url = try connection.allocator().dupe(u8, command.url);
                client = try .init(gpa, io, &answers, url, .{
                    .info = .{ .name = "conformance-agent", .version = "0.0.0" },
                    .capabilities = "{\"elicitation\":{\"form\":{}},\"extensions\":{\"io.modelcontextprotocol/tasks\":{}}}",
                });
                // Waiting for a Python task leaves the connection idle for 5
                // seconds, which is when uvicorn closes it, and the client
                // doesn't retry on a new one. So use one for each request.
                client.transport.http.client.connection_pool.free_size = 0;
                open = true;
                const connected = client.connect(arena) catch |err| break :reply try raised(arena, err);
                if (connected == .failure) break :reply try replyTo(arena, connected);
                // It connects to nothing older than 2026-07-28.
                break :reply try toValue(arena, .{ .result = .{ .era = "modern" } });
            },
            .send => if (send(&client, arena, command.method, command.params)) |response|
                try replyTo(arena, response)
            else |err|
                try raised(arena, err),
        };
        try json.Stringify.value(reply, .{}, &stdout.interface);
        try stdout.interface.writeByte('\n');
        try stdout.interface.flush();
    }
}

/// Makes the client call that a user would write for an MCP method.
fn send(client: *Client, arena: Allocator, method: []const u8, params: json.ObjectMap) !Response {
    const lists = .{
        .{ "tools/list", "tools" },
        .{ "resources/list", "resources" },
        .{ "resources/templates/list", "resourceTemplates" },
        .{ "prompts/list", "prompts" },
    };
    inline for (lists) |list| if (eql(u8, method, list[0])) switch (try client.listAll(arena, method, list[1])) {
        .failure => |failure| return .{ .failure = failure },
        .items => |items| {
            var all: json.ObjectMap = .empty;
            try all.put(arena, list[1], .{ .array = .fromOwnedSlice(arena, items) });
            return .{ .result = all };
        },
    };
    if (eql(u8, method, "tools/call")) {
        var updates: Updates = .{ .arena = arena };
        var response = try client.callWith(arena, method, params, .{
            .on_progress = .{ .ptr = &updates, .onProgress = Updates.add },
        });
        if (mcp.client.taskIdOf(response)) |id| {
            const task = switch (try client.awaitTask(arena, id, .{})) {
                .result => |task| task,
                .failure => |failure| return .{ .failure = failure },
            };
            response = .{ .result = (task.get("result") orelse return error.TaskFailed).object };
        }
        if (response == .result and updates.seen.items.len > 0)
            try response.result.put(arena, "progress", try toValue(arena, updates.seen.items));
        return response;
    }
    if (eql(u8, method, "resources/read")) return client.readResource(arena, params.get("uri").?.string);
    if (eql(u8, method, "prompts/get")) {
        const arguments: ?json.ObjectMap = if (params.get("arguments")) |given| given.object else null;
        return client.getPrompt(arena, params.get("name").?.string, arguments);
    }
    if (eql(u8, method, "completion/complete")) {
        const argument = params.get("argument").?.object;
        return client.complete(arena, params.get("ref").?, argument.get("name").?.string, argument.get("value").?.string, null);
    }
    return error.NoClientCall;
}

fn replyTo(arena: Allocator, response: Response) !json.Value {
    var reply: json.ObjectMap = .empty;
    switch (response) {
        .result => |result| try reply.put(arena, "result", .{ .object = result }),
        .failure => |f| try reply.put(arena, "error", try toValue(arena, .{ .code = f.code, .message = f.message })),
    }
    return .{ .object = reply };
}

fn raised(arena: Allocator, err: anyerror) !json.Value {
    return toValue(arena, .{ .raised = @errorName(err) });
}

fn toValue(arena: Allocator, value: anytype) !json.Value {
    const text = try json.Stringify.valueAlloc(arena, value, .{});
    return json.parseFromSliceLeaky(json.Value, arena, text, .{});
}

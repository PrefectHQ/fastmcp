//! The Zig agent of FastMCP's cross-SDK conformance suite: `serve --port P`
//! runs the fixture server, `observe --url U` runs every observation against
//! a fixture server and prints one JSON object.

const std = @import("std");
const fastmcp = @import("fastmcp");
const mcp = @import("mcp");

const json = std.json;
const Allocator = std.mem.Allocator;
const Response = mcp.client.Response;

const Fixture = struct {
    pub fn echo(_: *Fixture, args: struct { text: []const u8 }) []const u8 {
        return args.text;
    }

    pub fn add(_: *Fixture, args: struct { a: f64, b: f64 }) f64 {
        return args.a + args.b;
    }

    pub fn fail(_: *Fixture, ctx: *fastmcp.Context) ![]const u8 {
        return ctx.fail("boom", .{});
    }

    pub fn greeting(_: *Fixture) []const u8 {
        return "hello";
    }

    pub fn profile(_: *Fixture, ctx: *fastmcp.Context, args: struct { user_id: []const u8 }) !struct { id: []const u8, name: []const u8 } {
        return .{ .id = args.user_id, .name = try std.fmt.allocPrint(ctx.arena, "user-{s}", .{args.user_id}) };
    }

    pub fn greet(_: *Fixture, ctx: *fastmcp.Context, args: struct { name: []const u8 }) ![]const u8 {
        return std.fmt.allocPrint(ctx.arena, "Say hello to {s}.", .{args.name});
    }
};

const Server = fastmcp.Server(Fixture, .{
    .name = "conformance-fixture",
    .version = "0.0.0",
    .tools = .{
        .echo = .{ .description = "Return the text unchanged." },
        .add = .{ .description = "Add two numbers." },
        .fail = .{ .description = "Always fail." },
    },
    .resources = .{
        .greeting = .{ .uri = "fixture://greeting", .mime_type = "text/plain" },
        .profile = .{ .uri = "fixture://users/{user_id}/profile", .mime_type = "application/json" },
    },
    .prompts = .{ .greet = .{ .description = "Greet someone." } },
});

pub fn main(init: std.process.Init) !void {
    const arena = init.arena.allocator();
    var args = try init.minimal.args.iterateAllocator(arena);
    _ = args.skip();
    const command = args.next() orelse return error.MissingCommand;
    const flag = args.next() orelse return error.MissingOption;
    const value = args.next() orelse return error.MissingValue;

    if (std.mem.eql(u8, command, "serve") and std.mem.eql(u8, flag, "--port")) {
        var fixture: Fixture = .{};
        var server: Server = undefined;
        try server.init(init.io, init.gpa, &fixture);
        defer server.deinit();
        return mcp.http.serve(&server.mcp, init.io, init.gpa, .{
            .address = "127.0.0.1",
            .port = try std.fmt.parseInt(u16, value, 10),
        });
    }
    if (std.mem.eql(u8, command, "observe") and std.mem.eql(u8, flag, "--url")) {
        const seen = try observe(arena, init.io, init.gpa, value);
        var buffer: [4096]u8 = undefined;
        var stdout = std.Io.File.stdout().writerStreaming(init.io, &buffer);
        try json.Stringify.value(json.Value{ .object = seen }, .{}, &stdout.interface);
        try stdout.interface.writeByte('\n');
        return stdout.interface.flush();
    }
    return error.UnknownCommand;
}

const NoInput = struct {};
const Client = mcp.client.Client(NoInput);

fn observe(a: Allocator, io: std.Io, gpa: Allocator, url: []const u8) !json.ObjectMap {
    var handler: NoInput = .{};
    var client: Client = try .init(gpa, io, &handler, url, .{ .info = .{ .name = "conformance-agent", .version = "0.0.0" } });
    defer client.deinit();

    var out: json.ObjectMap = .empty;
    _ = try ok(try client.connect(a));
    try out.put(a, "handshake", try toValue(a, .{ .era = "modern", .protocol_version = client.version }));

    const tools = (try ok(try client.listTools(a, null))).get("tools").?.array.items;
    try out.put(a, "tools-list", try toValue(a, .{ .names = try sorted(a, tools, "name") }));
    var schemas: json.ObjectMap = .empty;
    for (tools) |tool| try schemas.put(a, tool.object.get("name").?.string, try schemaShape(a, tool.object.get("inputSchema").?.object));
    try out.put(a, "tool-schemas", .{ .object = schemas });

    const resources = (try ok(try client.listResources(a, null))).get("resources").?.array.items;
    try out.put(a, "resources-list", try toValue(a, .{ .uris = try sorted(a, resources, "uri") }));
    const templates = (try ok(try client.listResourceTemplates(a, null))).get("resourceTemplates").?.array.items;
    try out.put(a, "templates-list", try toValue(a, .{ .uri_templates = try sorted(a, templates, "uriTemplate") }));

    const prompts = (try ok(try client.listPrompts(a, null))).get("prompts").?.array.items;
    var arguments: json.ObjectMap = .empty;
    for (prompts) |prompt| {
        var list: json.Array = .init(a);
        if (prompt.object.get("arguments")) |declared| for (declared.array.items) |argument| {
            const required = if (argument.object.get("required")) |r| r.bool else false;
            try list.append(try toValue(a, .{ .name = argument.object.get("name").?.string, .required = required }));
        };
        try arguments.put(a, prompt.object.get("name").?.string, .{ .array = list });
    }
    try out.put(a, "prompts-list", try toValue(a, .{ .names = try sorted(a, prompts, "name"), .arguments = json.Value{ .object = arguments } }));

    try out.put(a, "tool-echo", try call(a, &client, "echo", .{ .text = "hi" }));
    try out.put(a, "tool-add-integers", try call(a, &client, "add", .{ .a = 2, .b = 3 }));
    try out.put(a, "tool-add-floats", try call(a, &client, "add", .{ .a = 0.1, .b = 0.2 }));
    try out.put(a, "tool-error", try call(a, &client, "fail", json.ObjectMap.empty));
    try out.put(a, "tool-unknown", try call(a, &client, "no_such_tool", json.ObjectMap.empty));
    try out.put(a, "tool-bad-arguments", try call(a, &client, "add", .{ .a = "two" }));

    const greeting = try firstContent(try client.readResource(a, "fixture://greeting"));
    try out.put(a, "resource-read", try toValue(a, .{ .mime_type = greeting.get("mimeType"), .text = greeting.get("text") }));
    const profile = try firstContent(try client.readResource(a, "fixture://users/42/profile"));
    const parsed = try json.parseFromSliceLeaky(json.Value, a, profile.get("text").?.string, .{});
    try out.put(a, "resource-template", try toValue(a, .{ .mime_type = profile.get("mimeType"), .json = parsed }));
    try out.put(a, "resource-missing", try outcome(a, try client.readResource(a, "fixture://missing")));

    const prompt = try ok(try client.getPrompt(a, "greet", (try toValue(a, .{ .name = "Ada" })).object));
    var messages: json.Array = .init(a);
    for (prompt.get("messages").?.array.items) |message| {
        try messages.append(try toValue(a, .{ .role = message.object.get("role"), .text = message.object.get("content").?.object.get("text") }));
    }
    try out.put(a, "prompt-get", try toValue(a, .{ .messages = json.Value{ .array = messages } }));
    try out.put(a, "prompt-unknown", try outcome(a, try client.getPrompt(a, "no_such_prompt", .empty)));
    try out.put(a, "prompt-missing-argument", try outcome(a, try client.getPrompt(a, "greet", .empty)));
    return out;
}

fn call(a: Allocator, client: *Client, name: []const u8, arguments: anytype) !json.Value {
    const given: json.Value = if (@TypeOf(arguments) == json.ObjectMap) .{ .object = arguments } else try toValue(a, arguments);
    const response = try client.callTool(a, name, given);
    const result = switch (response) {
        .failure => return outcome(a, response),
        .result => |r| r,
    };
    var texts: json.Array = .init(a);
    if (result.get("content")) |content| for (content.array.items) |block| {
        if (std.mem.eql(u8, block.object.get("type").?.string, "text")) try texts.append(block.object.get("text").?);
    };
    const structured: json.Value = result.get("structuredContent") orelse .null;
    const failed = if (result.get("isError")) |e| e.bool else false;
    return toValue(a, .{
        .outcome = if (failed) "tool_error" else "ok",
        .text = json.Value{ .array = texts },
        .value = number(structured, texts.items),
        .structured = structured,
    });
}

/// `structured.result` when it is a number, else the first text that is one.
fn number(structured: json.Value, texts: []const json.Value) json.Value {
    if (structured == .object) if (structured.object.get("result")) |result| switch (result) {
        .integer, .float, .number_string => return result,
        else => {},
    };
    for (texts) |text| return .{ .float = std.fmt.parseFloat(f64, text.string) catch continue };
    return .null;
}

fn outcome(a: Allocator, response: Response) !json.Value {
    return switch (response) {
        .result => toValue(a, .{ .outcome = "ok" }),
        .failure => |f| toValue(a, .{ .outcome = "protocol_error", .code = f.code }),
    };
}

fn ok(response: Response) !json.ObjectMap {
    return switch (response) {
        .result => |r| r,
        .failure => error.RequestRefused,
    };
}

fn firstContent(response: Response) !json.ObjectMap {
    return (try ok(response)).get("contents").?.array.items[0].object;
}

fn schemaShape(a: Allocator, schema: json.ObjectMap) !json.Value {
    var properties: json.ObjectMap = .empty;
    if (schema.get("properties")) |p| {
        var it = p.object.iterator();
        while (it.next()) |entry| try properties.put(a, entry.key_ptr.*, entry.value_ptr.object.get("type") orelse .null);
    }
    const required = if (schema.get("required")) |r| r.array.items else &.{};
    const names = try a.alloc([]const u8, required.len);
    for (names, required) |*name, value| name.* = value.string;
    std.mem.sort([]const u8, names, {}, lessThan);
    return toValue(a, .{ .type = schema.get("type"), .properties = json.Value{ .object = properties }, .required = names });
}

fn sorted(a: Allocator, items: []const json.Value, field: []const u8) ![]const []const u8 {
    const names = try a.alloc([]const u8, items.len);
    for (names, items) |*name, item| name.* = item.object.get(field).?.string;
    std.mem.sort([]const u8, names, {}, lessThan);
    return names;
}

fn lessThan(_: void, a: []const u8, b: []const u8) bool {
    return std.mem.lessThan(u8, a, b);
}

fn toValue(a: Allocator, value: anytype) !json.Value {
    const text = try json.Stringify.valueAlloc(a, value, .{});
    return json.parseFromSliceLeaky(json.Value, a, text, .{});
}

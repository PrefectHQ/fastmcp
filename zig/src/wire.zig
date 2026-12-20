//! Reads the protocol's types back from JSON, which `mcp` only writes.

const std = @import("std");
const json = std.json;
const Allocator = std.mem.Allocator;
const schema = @import("mcp").schema;

pub const Error = Allocator.Error || error{Malformed};

/// `text` as a `T`, in `arena`.
pub fn parse(comptime T: type, arena: Allocator, text: []const u8) Error!T {
    const value = json.parseFromSliceLeaky(json.Value, arena, text, .{ .allocate = .alloc_always }) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        else => return error.Malformed,
    };
    return read(T, arena, value);
}

/// `value` as a `T`. Strings and JSON inside it are borrowed from `value`;
/// slices are allocated in `arena`. Fields `T` does not have are ignored.
pub fn read(comptime T: type, arena: Allocator, value: json.Value) Error!T {
    switch (T) {
        json.Value => return value,
        schema.Json => return .{ .value = value },
        []const u8 => return if (value == .string) value.string else error.Malformed,
        schema.Content => {
            if (value != .object) return error.Malformed;
            const kind = value.object.get("type") orelse return error.Malformed;
            if (kind != .string) return error.Malformed;
            inline for (@typeInfo(T).@"union".field_names) |name| if (std.mem.eql(u8, name, kind.string))
                return @unionInit(T, name, try read(@FieldType(T, name), arena, value));
            return error.Malformed;
        },
        schema.ResourceContents => {
            if (value != .object) return error.Malformed;
            if (value.object.contains("text")) return .{ .text = try read(schema.TextResourceContents, arena, value) };
            return .{ .blob = try read(schema.BlobResourceContents, arena, value) };
        },
        else => {},
    }
    switch (@typeInfo(T)) {
        .optional => |o| return if (value == .null) null else try read(o.child, arena, value),
        .bool => return if (value == .bool) value.bool else error.Malformed,
        .int => return switch (value) {
            .integer => |i| std.math.cast(T, i) orelse error.Malformed,
            .number_string => |s| std.fmt.parseInt(T, s, 10) catch error.Malformed,
            else => error.Malformed,
        },
        .float => return switch (value) {
            .float => |f| @floatCast(f),
            .integer => |i| @floatFromInt(i),
            else => error.Malformed,
        },
        .@"enum" => return if (value == .string) std.meta.stringToEnum(T, value.string) orelse error.Malformed else error.Malformed,
        .pointer => |p| {
            comptime std.debug.assert(p.size == .slice);
            if (value != .array) return error.Malformed;
            const out = try arena.alloc(p.child, value.array.items.len);
            for (value.array.items, out) |item, *to| to.* = try read(p.child, arena, item);
            return out;
        },
        .@"struct" => |s| {
            if (@hasDecl(T, "jsonStringify")) @compileError(@typeName(T) ++ " writes itself, so wire.read must be told how to read it");
            if (value != .object) return error.Malformed;
            var out: T = undefined;
            inline for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| {
                if (value.object.get(name)) |field| {
                    @field(out, name) = try read(F, arena, field);
                } else if (comptime attrs.defaultValue(F)) |default| {
                    @field(out, name) = default;
                } else return error.Malformed;
            }
            return out;
        },
        else => @compileError("wire.read cannot read " ++ @typeName(T)),
    }
}

test "everything a result can hold reads back as it was written" {
    var arena: std.heap.ArenaAllocator = .init(std.testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const json_text = @import("mcp").json_text;
    const meta: schema.Json = .{ .raw = "{\"k\":[1,null,2.5]}" };
    const notes: schema.Annotations = .{ .audience = &.{ .user, .assistant }, .priority = 1, .lastModified = "now" };
    const call: schema.CallToolResult = .{
        .content = &.{
            .{ .text = .{ .text = "t", .annotations = notes } },
            .{ .image = .{ .data = "AAE=", .mimeType = "image/png" } },
            .{ .audio = .{ .data = "AAE=", .mimeType = "audio/wav", ._meta = meta } },
            .{ .resource_link = .{ .uri = "x://1", .name = "one", .size = 18446744073709551615, .icons = &.{.{ .src = "i", .sizes = &.{"8x8"}, .theme = .dark }} } },
            .{ .resource = .{ .resource = .{ .blob = .{ .uri = "x://2", .blob = "" } } } },
            .{ .resource = .{ .resource = .{ .text = .{ .uri = "x://3", .text = "" } } } },
        },
        .structuredContent = meta,
        .isError = false,
        ._meta = meta,
    };
    const prompt: schema.GetPromptResult = .{ .messages = &.{.{ .role = .assistant, .content = .fromText("hi") }} };
    const tool: schema.Tool = .{ .name = "n", .inputSchema = .{ .raw = "{}" }, .annotations = .{ .readOnlyHint = true } };
    inline for (.{ call, prompt, tool }) |value| {
        const text = try json_text.valueAlloc(a, value, .{ .emit_null_optional_fields = false });
        const back = try parse(@TypeOf(value), a, text);
        try std.testing.expectEqualStrings(text, try json_text.valueAlloc(a, back, .{ .emit_null_optional_fields = false }));
    }
    for ([_][]const u8{ "[]", "{", "{\"content\":1}", "{\"content\":[{\"type\":\"smell\"}]}", "{\"content\":[{\"type\":\"text\"}]}" }) |bad|
        try std.testing.expectError(error.Malformed, parse(schema.CallToolResult, a, bad));
}

//! What the app's methods return, as the protocol sends it.

const std = @import("std");
const json = std.json;
const Allocator = std.mem.Allocator;
const mcp = @import("mcp");
const zschema = @import("zschema");
const decode = @import("decode.zig");
const schema = mcp.schema;

pub fn isString(comptime T: type) bool {
    return T == []const u8 or T == []u8 or T == [:0]const u8 or T == [:0]u8;
}

/// Whether a tool returning `R` reports `structuredContent`.
pub fn structured(comptime R: type) bool {
    return !(R == void or R == []const schema.Content or
        R == schema.CallToolResult or R == schema.Outcome(schema.CallToolResult));
}

pub fn outputSchema(comptime R: type) []const u8 {
    if (zschema.isObject(R)) return zschema.schemaOf(R, decode.input_options);
    return "{\"type\":\"object\",\"properties\":{\"result\":" ++ zschema.schemaOf(R, decode.input_options) ++
        "},\"required\":[\"result\"],\"x-fastmcp-wrap-result\":true}";
}

pub fn defaultMime(comptime R: type) []const u8 {
    return if (isString(R)) "text/plain" else "application/json";
}

/// Says that `structuredContent` is the value inside `{"result": ...}`, so
/// that python FastMCP's client takes it out again.
const wrapped_meta = "{\"fastmcp\":{\"wrap_result\":true}}";

pub fn tool(comptime R: type, arena: Allocator, value: R) !schema.Outcome(schema.CallToolResult) {
    if (R == schema.Outcome(schema.CallToolResult)) return value;
    if (R == schema.CallToolResult) return .{ .complete = value };
    if (R == void) return .{ .complete = .{ .content = &.{} } };
    if (R == []const schema.Content) return .{ .complete = .{ .content = value } };
    // A string is its own text, and `{"result": ...}` in structuredContent
    // beside it, as python FastMCP sends for a `str` return.
    if (comptime isString(R)) return .{ .complete = .{
        .content = try arena.dupe(schema.Content, &.{.fromText(value)}),
        .structuredContent = .{ .raw = try mcp.json_text.valueAlloc(arena, .{ .result = value }, .{}) },
        ._meta = .{ .raw = wrapped_meta },
    } };
    if (try nonFinite(arena, value)) |found| return .{ .complete = .{
        .content = try arena.dupe(schema.Content, &.{.fromText(try found.message(arena, "Tool result"))}),
        .isError = true,
    } };
    // The text is the value itself; only structuredContent wraps a
    // non-object, as python FastMCP does.
    const text = try mcp.json_text.valueAlloc(arena, value, .{});
    const structured_text = if (comptime zschema.isObject(R))
        text
    else
        try mcp.json_text.valueAlloc(arena, .{ .result = value }, .{});
    return .{ .complete = .{
        .content = try arena.dupe(schema.Content, &.{.fromText(text)}),
        .structuredContent = .{ .raw = structured_text },
        ._meta = if (comptime zschema.isObject(R)) null else .{ .raw = wrapped_meta },
    } };
}

/// A NaN or infinity in a result, and where it is (`.a[0]`, below `$`).
pub const NonFinite = struct {
    value: f64,
    path: []const u8 = "",

    pub fn message(found: NonFinite, arena: Allocator, what: []const u8) Allocator.Error![]const u8 {
        return std.fmt.allocPrint(arena, "{s} contains a non-finite float ({d}) at ${s}; JSON cannot represent NaN or Infinity", .{ what, found.value, found.path });
    }

    fn under(found: NonFinite, arena: Allocator, comptime fmt: []const u8, args: anytype) Allocator.Error!NonFinite {
        return .{ .value = found.value, .path = try std.mem.concat(arena, u8, &.{ try std.fmt.allocPrint(arena, fmt, args), found.path }) };
    }
};

/// The first float in `value` that JSON cannot represent. A type with its
/// own `jsonStringify` decides for itself how to write its floats, except
/// `std.json.ArrayHashMap` and `schema.Json`, which only hold others.
pub fn nonFinite(arena: Allocator, value: anytype) Allocator.Error!?NonFinite {
    const T = @TypeOf(value);
    if (T == json.Value) {
        switch (value) {
            .float => |f| return nonFinite(arena, f),
            .array => |a| return nonFinite(arena, @as([]const json.Value, a.items)),
            .object => |o| for (o.keys(), o.values()) |key, member| {
                if (try nonFinite(arena, member)) |found| return try found.under(arena, ".{s}", .{key});
            },
            else => {},
        }
        return null;
    }
    if (T == schema.Json) return switch (value) {
        .value => |v| nonFinite(arena, v),
        .raw => null,
    };
    if (comptime isJsonMap(T)) {
        var it = value.map.iterator();
        while (it.next()) |entry| {
            if (try nonFinite(arena, entry.value_ptr.*)) |found| return try found.under(arena, ".{s}", .{entry.key_ptr.*});
        }
        return null;
    }
    if (comptime isString(T)) return null;
    switch (@typeInfo(T)) {
        .vector => |v| return nonFinite(arena, @as([v.len]v.child, value)),
        .float => if (!std.math.isFinite(value)) return .{ .value = @floatCast(value) },
        .optional => if (value) |payload| return nonFinite(arena, payload),
        .pointer => |p| switch (p.size) {
            .one => return nonFinite(arena, value.*),
            .slice => if (p.child != u8) for (value, 0..) |item, i| {
                if (try nonFinite(arena, item)) |found| return try found.under(arena, "[{d}]", .{i});
            },
            else => {},
        },
        .array => |a| if (a.child != u8) for (value, 0..) |item, i| {
            if (try nonFinite(arena, item)) |found| return try found.under(arena, "[{d}]", .{i});
        },
        .@"struct" => |s| if (comptime !std.meta.hasFn(T, "jsonStringify")) {
            inline for (s.field_names, s.field_types, 0..) |name, F, i| {
                if (F == void) continue;
                if (try nonFinite(arena, @field(value, name))) |found|
                    return try if (s.is_tuple) found.under(arena, "[{d}]", .{i}) else found.under(arena, ".{s}", .{name});
            }
        },
        .@"union" => |u| if (u.tag_type != null and comptime !std.meta.hasFn(T, "jsonStringify")) switch (value) {
            inline else => |payload, tag| if (@TypeOf(payload) != void) {
                if (try nonFinite(arena, payload)) |found| return try found.under(arena, ".{s}", .{@tagName(tag)});
            },
        },
        else => {},
    }
    return null;
}

/// Whether `T` is `std.json.ArrayHashMap(V)` for some `V`.
fn isJsonMap(comptime T: type) bool {
    if (@typeInfo(T) != .@"struct" or !@hasField(T, "map")) return false;
    const Map = @FieldType(T, "map");
    if (@typeInfo(Map) != .@"struct" or !@hasDecl(Map, "KV")) return false;
    return @hasField(Map.KV, "value") and T == std.json.ArrayHashMap(@FieldType(Map.KV, "value"));
}

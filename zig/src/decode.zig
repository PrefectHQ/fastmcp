//! What clients send, as the argument structs of the app's methods.

const std = @import("std");
const json = std.json;
const Allocator = std.mem.Allocator;
const mcp = @import("mcp");
const zschema = @import("zschema");
const result = @import("result.zig");

/// Tool and event arguments, and tool results, as python FastMCP derives them
/// from pydantic: a field's description and title sit on the property, beside
/// the `anyOf` of an optional, not inside its value branch.
pub const input_options: zschema.Options = .{ .property_annotations = true };

/// Why `instance` does not match the derived schema `schema_text`, as
/// `mcp` words it, or null when it does.
pub fn problem(comptime Args: type, req: *mcp.Request, instance: json.Value) error{ OutOfMemory, Rejected }!?struct { path: []const u8, message: []const u8 } {
    const arena = req.arena;
    const failure = zschema.Checker(Args, input_options).validate(arena, instance) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        error.TooDeep => return .{ .path = "", .message = "value is nested too deeply to validate" },
        error.PatternTooExpensive => return .{ .path = "", .message = "value is too expensive to match against a pattern" },
        // A `pattern` or `$ref` from the type's own `json_schema` metadata
        // that cannot be applied: the server's fault, not the caller's.
        error.UnresolvedRef, error.UnsupportedPattern, error.InvalidSchema => return req.reject(.internal_error, "the tool's input schema cannot be applied"),
    };
    const f = failure orelse return null;
    return .{ .path = f.instance_path, .message = f.message };
}

/// Decodes `value` (a JSON object, or absent) into `Args`, already checked
/// against the schema by the server for tools.
pub fn arguments(comptime Args: type, req: *mcp.Request, value: ?json.Value, comptime mismatch: []const u8) !Args {
    if (@typeInfo(Args).@"struct".field_names.len == 0) return .{};
    const v = try withNulls(Args, req.arena, value orelse json.Value{ .object = .empty });
    return mcp.json_decode.fromValue(Args, req.arena, v, .{ .ignore_unknown_fields = true }) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        else => return req.reject(.invalid_params, mismatch),
    };
}

/// The required arguments of a prompt that `given` lacks, as python FastMCP
/// writes them (`{'a', 'b'}`), or null.
pub fn missingArguments(comptime Args: type, arena: Allocator, given: ?json.Value) Allocator.Error!?[]const u8 {
    const s = @typeInfo(Args).@"struct";
    var out: std.ArrayList(u8) = .empty;
    inline for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| if (F == []const u8 and attrs.default_value_ptr == null) {
        const has = if (given) |g| g == .object and g.object.contains(name) else false;
        if (!has) try out.print(arena, "{s}'{s}'", .{ if (out.items.len == 0) "{" else ", ", name });
    };
    if (out.items.len == 0) return null;
    try out.append(arena, '}');
    return out.items;
}

/// A form's `content` without the optional fields sent as `null`. A form
/// cannot say that a value may be null, but it means the same as leaving
/// the field out.
pub fn withoutNulls(comptime T: type, arena: Allocator, content: json.Value) Allocator.Error!json.Value {
    var object = try content.object.clone(arena);
    const s = @typeInfo(T).@"struct";
    inline for (s.field_names, s.field_types) |name, F| if (@typeInfo(F) == .optional) {
        if (object.get(name)) |member| if (member == .null) {
            _ = object.orderedRemove(name);
        };
    };
    return .{ .object = object };
}

/// `value` with an explicit `null` for every `?T` field without a default
/// that it leaves out, at any depth. The schema does not require those
/// fields, but `std.json` only fills in absent fields that have a default.
/// Objects and arrays on the way to such a field are copied into `arena`;
/// `value` itself is not changed.
pub fn withNulls(comptime T: type, arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    if (comptime !hasBareOptional(T)) return value;
    switch (@typeInfo(T)) {
        .optional => |o| return if (value == .null) value else withNulls(o.child, arena, value),
        .pointer => |p| return items(p.child, arena, value),
        .array => |a| return items(a.child, arena, value),
        .@"struct" => |s| {
            if (value != .object) return value;
            var object = try value.object.clone(arena);
            inline for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| {
                if (object.getPtr(name)) |member| {
                    member.* = try withNulls(F, arena, member.*);
                } else if (@typeInfo(F) == .optional and attrs.default_value_ptr == null) {
                    try object.put(arena, name, .null);
                }
            }
            return .{ .object = object };
        },
        else => comptime unreachable,
    }
}

fn items(comptime T: type, arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    if (value != .array) return value;
    var array: json.Array = try .initCapacity(arena, value.array.items.len);
    for (value.array.items) |item| array.appendAssumeCapacity(try withNulls(T, arena, item));
    return .{ .array = array };
}

/// Whether `T` has, at any depth, a `?T` struct field with no default.
fn hasBareOptional(comptime T: type) bool {
    if (T == json.Value or result.isString(T)) return false;
    return switch (@typeInfo(T)) {
        .optional => |o| hasBareOptional(o.child),
        .pointer => |p| p.size == .slice and hasBareOptional(p.child),
        .array => |a| hasBareOptional(a.child),
        .@"struct" => |s| for (s.field_types, s.field_attrs) |F, attrs| {
            if (@typeInfo(F) == .optional and attrs.default_value_ptr == null) break true;
            if (hasBareOptional(F)) break true;
        } else false,
        else => false,
    };
}

/// Whether `content` is valid against `form`, a schema from `zschema`.
/// Only running out of memory is an error, so that callers with explicit
/// error sets do not inherit the validator's.
pub fn fits(arena: Allocator, form: []const u8, content: json.Value) Allocator.Error!bool {
    const parsed = json.parseFromSliceLeaky(json.Value, arena, form, .{}) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        else => unreachable, // generated from a type
    };
    const failure = zschema.validate(arena, parsed, content, .{}) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        // Nested too deeply, or a form this validator cannot apply.
        else => return false,
    };
    return failure == null;
}

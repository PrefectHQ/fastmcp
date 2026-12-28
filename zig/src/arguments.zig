//! Tool arguments sent as strings, read as what the tool takes: models often
//! send `"3"` for `3`. The spellings are pydantic's.

const std = @import("std");
const json = std.json;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;

/// `text` as an integer: `"3"`, `" 3 "`, `"3.0"`, `"1_000"`.
pub fn integer(arena: Allocator, text: []const u8) Allocator.Error!?json.Value {
    var trimmed = std.mem.trim(u8, text, &std.ascii.whitespace);
    if (std.mem.lastIndexOfScalar(u8, trimmed, '.')) |dot| {
        const zeros = trimmed[dot + 1 ..];
        if (dot > 0 and zeros.len > 0 and std.mem.allEqual(u8, zeros, '0')) trimmed = trimmed[0..dot];
    }
    const digits = try numeral(arena, trimmed) orelse return null;
    if (std.fmt.parseInt(i64, digits, 10)) |n| return .{ .integer = n } else |_| {}
    if (std.fmt.parseInt(u64, digits, 10)) |n| return .{ .number_string = try std.fmt.allocPrint(arena, "{d}", .{n}) } else |_| {}
    return null;
}

/// `text` as a finite number.
pub fn number(arena: Allocator, text: []const u8) Allocator.Error!?json.Value {
    const digits = try numeral(arena, std.mem.trim(u8, text, &std.ascii.whitespace)) orelse return null;
    const x = std.fmt.parseFloat(f64, digits) catch return null;
    return if (std.math.isFinite(x)) .{ .float = x } else null;
}

/// `text` as a boolean: `"true"`, `"Yes"`, `"1"` and the like.
pub fn boolean(text: []const u8) ?json.Value {
    for ([_][]const u8{ "true", "t", "yes", "y", "on", "1" }) |word| if (std.ascii.eqlIgnoreCase(text, word)) return .{ .bool = true };
    for ([_][]const u8{ "false", "f", "no", "n", "off", "0" }) |word| if (std.ascii.eqlIgnoreCase(text, word)) return .{ .bool = false };
    return null;
}

/// `text` without the underscores python allows between digits, or null when
/// it has anything a decimal number does not.
fn numeral(arena: Allocator, text: []const u8) Allocator.Error!?[]const u8 {
    if (text.len == 0) return null;
    var out: std.ArrayList(u8) = try .initCapacity(arena, text.len);
    for (text, 0..) |c, i| switch (c) {
        '0'...'9', '+', '-', '.', 'e', 'E' => out.appendAssumeCapacity(c),
        '_' => {
            const between = i > 0 and i + 1 < text.len and std.ascii.isDigit(text[i - 1]) and std.ascii.isDigit(text[i + 1]);
            if (!between) return null;
        },
        else => return null,
    };
    return out.items;
}

/// `value` with each string where `T` has an integer, float or boolean read
/// as one, when it reads cleanly. Anything else is left for the schema check
/// to refuse. Objects and arrays on the way are copied into `arena`; `value`
/// itself is not changed.
pub fn forType(comptime T: type, arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    if (T == json.Value or T == []const u8) return value;
    switch (@typeInfo(T)) {
        .int => if (value == .string) return try integer(arena, value.string) orelse value,
        .float => if (value == .string) return try number(arena, value.string) orelse value,
        .bool => if (value == .string) return boolean(value.string) orelse value,
        .optional => |o| return if (value == .null) value else forType(o.child, arena, value),
        .pointer => |p| if (p.size == .slice and p.child != u8) return forItems(p.child, arena, value),
        .array => |a| return forItems(a.child, arena, value),
        .@"struct" => |s| if (value == .object) {
            var object = try value.object.clone(arena);
            inline for (s.field_names, s.field_types) |name, F| {
                if (object.getPtr(name)) |member| member.* = try forType(F, arena, member.*);
            }
            return .{ .object = object };
        },
        else => {},
    }
    return value;
}

fn forItems(comptime T: type, arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    if (value != .array) return value;
    var array: json.Array = try .initCapacity(arena, value.array.items.len);
    for (value.array.items) |item| array.appendAssumeCapacity(try forType(T, arena, item));
    return .{ .array = array };
}

/// `forType` for a JSON Schema known only at run time. `root` is where its
/// `$ref`s point. A value that the schema also allows as a string stays one.
pub fn forSchema(arena: Allocator, root: json.Value, schema: json.Value, value: json.Value) Allocator.Error!json.Value {
    var allowed: Allowed = .{};
    try allowed.add(arena, root, schema, 0);
    switch (value) {
        .string => |text| {
            if (allowed.string or allowed.anything) return value;
            if (allowed.boolean) if (boolean(text)) |read| return read;
            if (allowed.integer or allowed.number) if (try integer(arena, text)) |read| return read;
            if (allowed.number) if (try number(arena, text)) |read| return read;
            return value;
        },
        .object => |given| {
            const properties = propertyOf(allowed.object orelse return value, "properties") orelse return value;
            var object = try given.clone(arena);
            for (object.keys(), object.values()) |name, *member| {
                if (propertyOf(properties, name)) |of| member.* = try forSchema(arena, root, of, member.*);
            }
            return .{ .object = object };
        },
        .array => |given| {
            const items = propertyOf(allowed.array orelse return value, "items") orelse return value;
            var array: json.Array = try .initCapacity(arena, given.items.len);
            for (given.items) |item| array.appendAssumeCapacity(try forSchema(arena, root, items, item));
            return .{ .array = array };
        },
        else => return value,
    }
}

/// The names on the way from the root of a schema to what a `$ref` in it
/// refers to: `#/$defs/a~1b` is `$defs`, then `a/b`. Null for any other `$ref`.
pub fn pointer(arena: Allocator, ref: []const u8) Allocator.Error!?[]const []const u8 {
    const rest = std.mem.cutPrefix(u8, ref, "#/") orelse return null;
    var names: std.ArrayList([]const u8) = .empty;
    var parts = std.mem.splitScalar(u8, std.Uri.percentDecodeInPlace(try arena.dupe(u8, rest)), '/');
    while (parts.next()) |part| {
        const name = try std.mem.replaceOwned(u8, arena, part, "~1", "/");
        try names.append(arena, try std.mem.replaceOwned(u8, arena, name, "~0", "~"));
    }
    return names.items;
}

/// What a schema lets a value be, across its alternatives.
const Allowed = struct {
    anything: bool = false,
    string: bool = false,
    integer: bool = false,
    number: bool = false,
    boolean: bool = false,
    /// The schema that says what is in it. The first, of several.
    object: ?json.Value = null,
    array: ?json.Value = null,

    const max_depth = 32;

    fn add(a: *Allowed, arena: Allocator, root: json.Value, schema: json.Value, depth: usize) Allocator.Error!void {
        if (schema != .object or depth == max_depth) {
            a.anything = true;
            return;
        }
        if (schema.object.get("$ref")) |ref| {
            const names = if (ref == .string) try pointer(arena, ref.string) else null;
            var target = if (names != null) root else .null;
            for (names orelse &.{}) |name| target = switch (target) {
                .object => propertyOf(target, name) orelse .null,
                .array => |list| if (std.fmt.parseInt(usize, name, 10) catch null) |i| (if (i < list.items.len) list.items[i] else .null) else .null,
                else => .null,
            };
            return a.add(arena, root, target, depth + 1);
        }
        for ([_][]const u8{ "anyOf", "oneOf" }) |key| if (schema.object.get(key)) |branches| if (branches == .array) {
            for (branches.array.items) |branch| try a.add(arena, root, branch, depth + 1);
            return;
        };
        switch (schema.object.get("type") orelse .null) {
            .string => |name| a.addType(name, schema),
            .array => |names| for (names.items) |name| if (name == .string) a.addType(name.string, schema),
            else => a.anything = true,
        }
    }

    fn addType(a: *Allowed, name: []const u8, schema: json.Value) void {
        inline for (.{ "string", "integer", "number", "boolean" }) |known| if (eql(u8, name, known)) {
            @field(a, known) = true;
        };
        if (eql(u8, name, "object") and a.object == null) a.object = schema;
        if (eql(u8, name, "array") and a.array == null) a.array = schema;
    }
};

fn propertyOf(value: json.Value, name: []const u8) ?json.Value {
    return if (value == .object) value.object.get(name) else null;
}

test "strings are read as the schema says" {
    var state: std.heap.ArenaAllocator = .init(std.testing.allocator);
    defer state.deinit();
    const a = state.allocator();
    const schema = try json.parseFromSliceLeaky(json.Value, a,
        \\{"type":"object","properties":{
        \\  "i":{"type":"integer"},"n":{"type":"number"},"b":{"type":"boolean"},"s":{"type":"string"},
        \\  "maybe":{"anyOf":[{"type":"integer"},{"type":"null"}]},"either":{"type":["string","integer"]},
        \\  "list":{"type":"array","items":{"$ref":"#/$defs/P"}},"any":{},"lost":{"$ref":"#/$defs/Q"}},
        \\ "$defs":{"P":{"type":"object","properties":{"x":{"type":"integer"},"next":{"$ref":"#/$defs/P"}}}}}
    , .{});
    const given = try json.parseFromSliceLeaky(json.Value, a,
        \\{"i":"3.0","n":"2.5","b":"Yes","s":"3","maybe":"1_0","either":"4","list":[{"x":"5","next":{"x":"6"}},"7"],"any":"8","lost":"9","new":"10"}
    , .{});
    const read = try forSchema(a, schema, schema, given);
    try std.testing.expectEqualStrings(
        \\{"i":3,"n":2.5,"b":true,"s":"3","maybe":10,"either":"4","list":[{"x":5,"next":{"x":6}},"7"],"any":"8","lost":"9","new":"10"}
    , try json.Stringify.valueAlloc(a, read, .{}));
    // What was given is untouched.
    try std.testing.expectEqualStrings("3.0", given.object.get("i").?.string);
}

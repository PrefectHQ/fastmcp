//! JSON Schema derived from Zig types at compile time: the input schema of a
//! tool from its argument struct, the output schema from its return type.
//!
//! | Zig                     | JSON Schema                                   |
//! | ----------------------- | --------------------------------------------- |
//! | `[]const u8`            | `{"type":"string"}`                           |
//! | `bool`                  | `{"type":"boolean"}`                          |
//! | integers                | `{"type":"integer"}` + the type's range        |
//! | floats                  | `{"type":"number"}`                           |
//! | enums                   | `{"type":"string","enum":[...]}`              |
//! | `[]const T`, `[n]T`     | `{"type":"array","items":...}`                |
//! | structs                 | `{"type":"object","properties":...}`          |
//! | `?T`                    | `T` or `null`, not required                   |
//! | `std.json.Value`        | `{}` (anything)                               |
//! | `std.json.ArrayHashMap(V)` | `{"type":"object","additionalProperties":V}` |
//!
//! A struct field is required unless it is optional or has a default. A
//! struct can describe its fields with a `pub const docs` literal mapping
//! field names to strings, which become each property's `description`, and
//! constrain them with `pub const keywords`, mapping field names to JSON
//! Schema keywords (`.{ .limit = .{ .minimum = 1, .maximum = 500 } }`), as
//! pydantic's `Field(ge=..., max_length=...)`. Keywords apply to the value
//! (inside the `anyOf` of an optional), and `minimum`/`maximum` replace an
//! integer's type bounds, which they must lie within. Arguments are checked
//! against the schema, so a keyword is enforced, not only advertised.

const std = @import("std");

/// The schema of `T`, as minified JSON.
pub fn of(comptime T: type) []const u8 {
    return comptime schemaOf(T);
}

/// The schema of `T` as an elicitation form, as minified JSON. The spec
/// restricts forms to an object of strings, numbers, booleans and enums, so
/// an optional field has its value's own schema and is only left out of
/// `required`: a client may refuse a form with `anyOf` in it.
pub fn formOf(comptime T: type) []const u8 {
    return comptime blk: {
        @setEvalBranchQuota(100_000);
        const s = @typeInfo(T).@"struct";
        var props: []const u8 = "";
        var required: []const u8 = "";
        for (s.field_names, s.field_types, s.field_attrs, 0..) |name, F, attrs, i| {
            const optional = @typeInfo(F) == .optional;
            var field = valueSchema(if (optional) @typeInfo(F).optional.child else F, keywordsOf(T, name));
            if (describe(T, name)) |text| field = withMember(field, "description", quote(text));
            if (attrs.default_value_ptr != null) {
                if (literal(F, attrs.defaultValue(F).?)) |default| {
                    if (!std.mem.eql(u8, default, "null")) field = withMember(field, "default", default);
                }
            }
            if (i > 0) props = props ++ ",";
            props = props ++ quote(name) ++ ":" ++ field;
            if (!optional and attrs.default_value_ptr == null)
                required = required ++ (if (required.len > 0) "," else "") ++ quote(name);
        }
        var out: []const u8 = "{\"type\":\"object\",\"properties\":{" ++ props ++ "}";
        if (required.len > 0) out = out ++ ",\"required\":[" ++ required ++ "]";
        break :blk out ++ "}";
    };
}

/// Whether `T` serializes as a JSON object, so it can be `structuredContent`
/// as it is.
pub fn isObject(comptime T: type) bool {
    return switch (@typeInfo(T)) {
        .@"struct" => |s| !s.is_tuple and T != std.json.Value,
        else => false,
    };
}

fn schemaOf(comptime T: type) []const u8 {
    if (T == []const u8 or T == []u8 or T == [:0]const u8) return "{\"type\":\"string\"}";
    if (T == std.json.Value) return "{}";
    if (isJsonMap(T)) {
        const V = @FieldType(@FieldType(T, "map").KV, "value");
        return "{\"type\":\"object\",\"additionalProperties\":" ++ (if (V == std.json.Value) "true" else schemaOf(V)) ++ "}";
    }
    return switch (@typeInfo(T)) {
        .bool => "{\"type\":\"boolean\"}",
        // the type is the bound: the decoder refuses anything outside it.
        .int => std.fmt.comptimePrint("{{\"type\":\"integer\",\"minimum\":{d},\"maximum\":{d}}}", .{ std.math.minInt(T), std.math.maxInt(T) }),
        .comptime_int => "{\"type\":\"integer\"}",
        .float, .comptime_float => "{\"type\":\"number\"}",
        .@"enum" => |e| blk: {
            var out: []const u8 = "{\"type\":\"string\",\"enum\":[";
            for (e.field_names, 0..) |name, i| {
                if (i > 0) out = out ++ ",";
                out = out ++ quote(name);
            }
            break :blk out ++ "]}";
        },
        .optional => |o| "{\"anyOf\":[" ++ schemaOf(o.child) ++ ",{\"type\":\"null\"}]}",
        .pointer => |p| switch (p.size) {
            .slice => "{\"type\":\"array\",\"items\":" ++ schemaOf(p.child) ++ "}",
            .one => switch (@typeInfo(p.child)) {
                // `*const [n]u8`, a string literal's type.
                .array => |a| if (a.child == u8) "{\"type\":\"string\"}" else schemaOf(p.child),
                else => schemaOf(p.child),
            },
            else => @compileError("no JSON schema for " ++ @typeName(T)),
        },
        .array => |a| std.fmt.comptimePrint(
            "{{\"type\":\"array\",\"items\":{s},\"minItems\":{d},\"maxItems\":{d}}}",
            .{ schemaOf(a.child), a.len, a.len },
        ),
        .@"struct" => objectSchema(T),
        else => @compileError("no JSON schema for " ++ @typeName(T)),
    };
}

fn objectSchema(comptime T: type) []const u8 {
    @setEvalBranchQuota(100_000);
    const s = @typeInfo(T).@"struct";
    if (s.is_tuple) @compileError("no JSON schema for tuple " ++ @typeName(T));
    var props: []const u8 = "";
    var required: []const u8 = "";
    for (s.field_names, s.field_types, s.field_attrs, 0..) |name, F, attrs, i| {
        if (i > 0) props = props ++ ",";
        var field = valueSchema(F, keywordsOf(T, name));
        if (describe(T, name)) |text| field = withMember(field, "description", quote(text));
        if (attrs.default_value_ptr != null) {
            if (literal(F, attrs.defaultValue(F).?)) |default| field = withMember(field, "default", default);
        }
        props = props ++ quote(name) ++ ":" ++ field;
        const optional = @typeInfo(F) == .optional or attrs.default_value_ptr != null;
        if (!optional) required = required ++ (if (required.len > 0) "," else "") ++ quote(name);
    }
    var out: []const u8 = "{\"type\":\"object\",\"properties\":{" ++ props ++ "}";
    if (required.len > 0) out = out ++ ",\"required\":[" ++ required ++ "]";
    return out ++ ",\"additionalProperties\":false}";
}

/// The `docs` entry for field `name` of `T`, if any.
fn describe(comptime T: type, comptime name: []const u8) ?[]const u8 {
    if (!@hasDecl(T, "docs")) return null;
    if (!@hasField(@TypeOf(T.docs), name)) return null;
    return @field(T.docs, name);
}

/// The `keywords` entry for field `name` of `T`, or an empty literal.
fn keywordsOf(comptime T: type, comptime name: []const u8) @TypeOf(if (@hasDecl(T, "keywords") and @hasField(@TypeOf(T.keywords), name)) @field(T.keywords, name) else .{}) {
    return if (@hasDecl(T, "keywords") and @hasField(@TypeOf(T.keywords), name)) @field(T.keywords, name) else .{};
}

/// The schema of a field of type `F` with JSON Schema `keywords` applied
/// to its value.
fn valueSchema(comptime F: type, comptime keywords: anytype) []const u8 {
    comptime {
        const names = @typeInfo(@TypeOf(keywords)).@"struct".field_names;
        if (names.len == 0) return schemaOf(F);
        switch (@typeInfo(F)) {
            .optional => |o| return "{\"anyOf\":[" ++ valueSchema(o.child, keywords) ++ ",{\"type\":\"null\"}]}",
            .int => {
                const min = if (@hasField(@TypeOf(keywords), "minimum")) keywords.minimum else std.math.minInt(F);
                const max = if (@hasField(@TypeOf(keywords), "maximum")) keywords.maximum else std.math.maxInt(F);
                if (min < std.math.minInt(F) or max > std.math.maxInt(F))
                    @compileError(std.fmt.comptimePrint("minimum {d} / maximum {d} lie outside {s}; pick a wider integer type", .{ min, max, @typeName(F) }));
                var out = std.fmt.comptimePrint("{{\"type\":\"integer\",\"minimum\":{d},\"maximum\":{d}}}", .{ min, max });
                for (names) |k| if (!std.mem.eql(u8, k, "minimum") and !std.mem.eql(u8, k, "maximum")) {
                    out = withMember(out, k, jsonOf(@field(keywords, k)));
                };
                return out;
            },
            else => {
                var out = schemaOf(F);
                for (names) |k| out = withMember(out, k, jsonOf(@field(keywords, k)));
                return out;
            },
        }
    }
}

/// Whether `T` is `std.json.ArrayHashMap(V)` for some `V`.
pub fn isJsonMap(comptime T: type) bool {
    if (@typeInfo(T) != .@"struct" or !@hasField(T, "map")) return false;
    const Map = @FieldType(T, "map");
    if (@typeInfo(Map) != .@"struct" or !@hasDecl(Map, "KV")) return false;
    return @hasField(Map.KV, "value") and T == std.json.ArrayHashMap(@FieldType(Map.KV, "value"));
}

/// `schema` (an object) with one more member at the end.
fn withMember(comptime schema: []const u8, comptime key: []const u8, comptime value: []const u8) []const u8 {
    const body = schema[0 .. schema.len - 1];
    const sep = if (body.len > 1) "," else "";
    return body ++ sep ++ quote(key) ++ ":" ++ value ++ "}";
}

/// A default value as JSON, for the simple types a schema can show; `null`
/// for anything else (the default still applies, it is just not advertised).
fn literal(comptime F: type, comptime value: F) ?[]const u8 {
    if (F == []const u8) return quote(value);
    return switch (@typeInfo(F)) {
        .bool => if (value) "true" else "false",
        .int => std.fmt.comptimePrint("{d}", .{value}),
        // JSON has no infinity or NaN; such a default is not shown.
        .float => if (std.math.isFinite(value)) std.fmt.comptimePrint("{d}", .{value}) else null,
        .@"enum" => quote(@tagName(value)),
        .optional => if (value) |v| literal(@typeInfo(F).optional.child, v) else "null",
        else => null,
    };
}

/// `s` as a JSON string literal.
pub fn quote(comptime s: []const u8) []const u8 {
    comptime {
        @setEvalBranchQuota(1000 + s.len * 40);
        if (!std.unicode.utf8ValidateSlice(s)) @compileError("a name, description or default in a schema is not valid UTF-8");
        var out: []const u8 = "\"";
        for (s) |c| out = out ++ switch (c) {
            '"' => "\\\"",
            '\\' => "\\\\",
            '\n' => "\\n",
            '\r' => "\\r",
            '\t' => "\\t",
            0...8, 11, 12, 14...0x1f => std.fmt.comptimePrint("\\u{x:0>4}", .{c}),
            else => &[_]u8{c},
        };
        return out ++ "\"";
    }
}

/// `value` (a comptime literal: strings, bools, numbers, enums, null,
/// structs as objects, tuples and arrays) as JSON text.
pub fn jsonOf(comptime value: anytype) []const u8 {
    comptime {
        const T = @TypeOf(value);
        if (T == []const u8) return quote(value);
        switch (@typeInfo(T)) {
            .bool => return if (value) "true" else "false",
            .int, .comptime_int, .float, .comptime_float => return std.fmt.comptimePrint("{d}", .{value}),
            .null => return "null",
            .optional => return if (value) |v| jsonOf(v) else "null",
            .@"enum", .enum_literal => return quote(@tagName(value)),
            .pointer => |p| {
                if (p.size == .one and @typeInfo(p.child) == .array) {
                    if (@typeInfo(p.child).array.child == u8) return quote(value);
                    return jsonOf(value.*);
                }
                if (p.size == .slice) return items(value);
            },
            .array => return items(value),
            .@"struct" => |s| {
                if (s.is_tuple and s.field_names.len > 0) return items(value);
                var out: []const u8 = "{";
                for (s.field_names, 0..) |name, i| out = out ++ (if (i > 0) "," else "") ++ quote(name) ++ ":" ++ jsonOf(@field(value, name));
                return out ++ "}";
            },
            else => {},
        }
        @compileError("cannot write " ++ @typeName(T) ++ " as JSON");
    }
}

fn items(comptime value: anytype) []const u8 {
    var out: []const u8 = "[";
    for (value, 0..) |item, i| out = out ++ (if (i > 0) "," else "") ++ jsonOf(item);
    return out ++ "]";
}

const testing = std.testing;

test "argument structs" {
    const Args = struct {
        project: []const u8,
        limit: u32 = 20,
        mine: ?bool = null,
        order: enum { newest, oldest } = .newest,
        tags: []const []const u8 = &.{},

        pub const docs = .{ .project = "the project's \"key\"" };
    };
    try testing.expectEqualStrings(
        \\{"type":"object","properties":{"project":{"type":"string","description":"the project's \"key\""},"limit":{"type":"integer","minimum":0,"maximum":4294967295,"default":20},"mine":{"anyOf":[{"type":"boolean"},{"type":"null"}],"default":null},"order":{"type":"string","enum":["newest","oldest"],"default":"newest"},"tags":{"type":"array","items":{"type":"string"}}},"required":["project"],"additionalProperties":false}
    , of(Args));
}

test "forms use only what the spec allows" {
    const Form = struct {
        city: []const u8,
        nights: u8 = 2,
        flexible: ?bool = null,
        class: ?enum { economy, first },
        pub const docs = .{ .city = "where to" };
    };
    try testing.expectEqualStrings(
        \\{"type":"object","properties":{"city":{"type":"string","description":"where to"},"nights":{"type":"integer","minimum":0,"maximum":255,"default":2},"flexible":{"type":"boolean"},"class":{"type":"string","enum":["economy","first"]}},"required":["city"]}
    , formOf(Form));
}

test "keywords constrain field values, and json maps are open objects" {
    const Args = struct {
        limit: u16 = 100,
        note: ?[]const u8 = null,
        payload: std.json.ArrayHashMap(std.json.Value),
        counts: std.json.ArrayHashMap(u8),

        pub const keywords = .{ .limit = .{ .minimum = 1, .maximum = 500 }, .note = .{ .maxLength = 280 } };
    };
    try testing.expectEqualStrings(
        \\{"type":"object","properties":{"limit":{"type":"integer","minimum":1,"maximum":500,"default":100},"note":{"anyOf":[{"type":"string","maxLength":280},{"type":"null"}],"default":null},"payload":{"type":"object","additionalProperties":true},"counts":{"type":"object","additionalProperties":{"type":"integer","minimum":0,"maximum":255}}},"required":["payload","counts"],"additionalProperties":false}
    , of(Args));
    try testing.expect(isObject(std.json.ArrayHashMap(std.json.Value)));
}

test "a default JSON cannot hold is left out" {
    const Args = struct { max: f64 = std.math.inf(f64), min: f32 = -std.math.inf(f32), mid: ?f64 = std.math.nan(f64), step: f64 = 0.5 };
    inline for (.{ of(Args), formOf(Args) }) |text| {
        const parsed = try std.json.parseFromSlice(std.json.Value, testing.allocator, text, .{});
        defer parsed.deinit();
        const props = parsed.value.object.get("properties").?.object;
        for ([_][]const u8{ "max", "min", "mid" }) |name| try testing.expect(!props.get(name).?.object.contains("default"));
        try testing.expectEqual(0.5, props.get("step").?.object.get("default").?.float);
    }
}

test "long descriptions" {
    const long: []const u8 = &@as([2000]u8, @splat('x'));
    const Args = struct {
        text: []const u8,
        pub const docs = .{ .text = long };
    };
    try testing.expect(std.mem.indexOf(u8, of(Args), long) != null);
}

test "empty struct and scalars" {
    try testing.expectEqualStrings(
        \\{"type":"object","properties":{},"additionalProperties":false}
    , of(struct {}));
    try testing.expectEqualStrings(
        \\{"type":"number"}
    , of(f64));
    try testing.expect(isObject(struct { a: u8 }));
    try testing.expect(!isObject([]const u8));
    try testing.expect(!isObject(std.json.Value));
}

test "the schemas parse as JSON" {
    const Nested = struct { inner: struct { xs: [2]i64 }, s: ?[]const u8 };
    const parsed = try std.json.parseFromSlice(std.json.Value, testing.allocator, of(Nested), .{});
    defer parsed.deinit();
    try testing.expectEqualStrings("object", parsed.value.object.get("type").?.string);
}

test "jsonOf" {
    try testing.expectEqualStrings(
        \\{"version":2,"tags":["a","b"],"on":true,"mode":"fast","none":null}
    , comptime jsonOf(.{ .version = 2, .tags = .{ "a", "b" }, .on = true, .mode = .fast, .none = null }));
    try testing.expectEqualStrings("{}", comptime jsonOf(.{}));
}

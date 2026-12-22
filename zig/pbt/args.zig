//! Two readers of one input: a tool's published `inputSchema` and the decoder
//! that turns the same JSON into the method's argument struct. The model is
//! the type table in `zschema`'s documentation, written out again
//! here; it shares no code with either reader.

const std = @import("std");
const hegel = @import("hegel");
const mcp = @import("mcp");
const fastmcp = @import("fastmcp");

const json = std.json;
const Allocator = std.mem.Allocator;
const TestCase = hegel.TestCase;
const gpa = std.heap.smp_allocator;

const Color = enum { red, green };

const Scalars = struct { i: i64, u: u8, f: f64, s: []const u8, b: bool };
const Defaults = struct { n: i32 = 7, color: Color = .red, flag: bool = true, note: ?[]const u8 = null };
const Nested = struct {
    maybe: ?i64,
    pair: [2]bool,
    list: []const struct { x: ?u64, tag: Color = .green } = &.{},
};
const Form = struct { n: i64, s: []const u8, ok: bool = false, color: ?Color = null };

const FloatKind = enum { nan, inf, neg_inf, max, zero };

const App = struct {
    calls: usize = 0,

    pub fn scalars(app: *App, args: Scalars) Scalars {
        app.calls += 1;
        return args;
    }
    pub fn defaults(app: *App, args: Defaults) Defaults {
        app.calls += 1;
        return args;
    }
    pub fn nested(app: *App, args: Nested) Nested {
        app.calls += 1;
        return args;
    }
    pub fn float(_: *App, args: struct { kind: FloatKind }) f64 {
        return switch (args.kind) {
            .nan => std.math.nan(f64),
            .inf => std.math.inf(f64),
            .neg_inf => -std.math.inf(f64),
            .max => std.math.floatMax(f64),
            .zero => 0,
        };
    }
    pub fn extensionFloat(app: *App, args: struct { kind: FloatKind }) struct { value: f64 } {
        return .{ .value = app.float(.{ .kind = args.kind }) };
    }
    pub fn form(app: *App, ctx: *fastmcp.Context) !Form {
        const answer = try ctx.elicit("form", Form, "?");
        app.calls += 1;
        return switch (answer) {
            .accept => |a| a,
            else => ctx.fail("declined", .{}),
        };
    }
    pub fn extension(app: *App, args: struct { n: i64 }) struct { n: i64 } {
        app.calls += 1;
        return .{ .n = args.n };
    }
};

const Server = ServerWith(false);

fn ServerWith(comptime strict: bool) type {
    return fastmcp.Server(App, .{
        .name = "pbt",
        .version = "0",
        .strict_input_validation = strict,
        .tools = .{ .scalars = .{}, .defaults = .{}, .nested = .{}, .float = .{}, .form = .{} },
        .extensions = .{ .@"com.example/pbt" = .{ .methods = .{ .@"pbt/n" = "extension", .@"pbt/float" = "extensionFloat" } } },
    });
}

/// Wide enough for 1e400, which is a whole number too.
const Whole = i1536;
const Number = struct { text: []const u8, int: ?Whole = null };

const numbers = [_]Number{
    .{ .text = "0", .int = 0 },
    .{ .text = "-0.0", .int = 0 },
    .{ .text = "1", .int = 1 },
    .{ .text = "1.0", .int = 1 },
    .{ .text = "1e2", .int = 100 },
    .{ .text = "-1", .int = -1 },
    .{ .text = "1.5" },
    .{ .text = "255", .int = 255 },
    .{ .text = "256.0", .int = 256 },
    .{ .text = "2147483648", .int = 2147483648 },
    .{ .text = "9007199254740993", .int = 9007199254740993 },
    .{ .text = "9223372036854775807", .int = std.math.maxInt(i64) },
    .{ .text = "9223372036854775808", .int = std.math.maxInt(i64) + 1 },
    .{ .text = "9223372036854775808.0", .int = std.math.maxInt(i64) + 1 },
    .{ .text = "-9223372036854775808.0", .int = std.math.minInt(i64) },
    .{ .text = "18446744073709551615", .int = std.math.maxInt(u64) },
    .{ .text = "18446744073709551616.0", .int = std.math.maxInt(u64) + 1 },
    .{ .text = "1e30", .int = 1_000_000_000_000_000_000_000_000_000_000 },
    .{ .text = "1e400", .int = std.math.pow(Whole, 10, 400) },
};

fn intOf(text: []const u8) ?Whole {
    for (numbers) |n| if (std.mem.eql(u8, n.text, text)) return n.int;
    unreachable;
}

const strings = [_][]const u8{ "", "a", "red", "green", "0", "1.5", "null", "é😀", "\"\\\n", "abcd", "\x00" };

/// What a string means to a server that reads strings leniently, per target:
/// the spelling (one of `numbers`) of an integer or a float, or a boolean.
const Spelling = struct { text: []const u8, int: ?[]const u8 = null, float: ?[]const u8 = null, boolean: ?bool = null };

const spellings = [_]Spelling{
    .{ .text = "0", .int = "0", .float = "0", .boolean = false },
    .{ .text = "1", .int = "1", .float = "1", .boolean = true },
    .{ .text = " 1 ", .int = "1", .float = "1" },
    .{ .text = "-1.0", .int = "-1", .float = "-1" },
    .{ .text = "2_55", .int = "255", .float = "255" },
    .{ .text = "2__55" },
    .{ .text = "1.5", .float = "1.5" },
    .{ .text = "1e2", .float = "1e2" },
    .{ .text = "9007199254740993", .int = "9007199254740993", .float = "9007199254740993" },
    .{ .text = "18446744073709551615", .int = "18446744073709551615", .float = "18446744073709551615" },
    .{ .text = "18446744073709551616", .float = "18446744073709551616.0" },
    .{ .text = "nan" },
    .{ .text = "True", .boolean = true },
    .{ .text = "off", .boolean = false },
    .{ .text = " true " },
};

/// `v` as a lenient server reads it for a `T`.
fn read(comptime T: type, arena: Allocator, v: json.Value) Allocator.Error!json.Value {
    if (T == []const u8) return v;
    switch (@typeInfo(T)) {
        .int, .float, .bool => {
            if (v != .string) return v;
            const s = for (spellings) |s| {
                if (std.mem.eql(u8, s.text, v.string)) break s;
            } else return v;
            return switch (@typeInfo(T)) {
                .int => if (s.int) |text| .{ .number_string = text } else v,
                .float => if (s.float) |text| .{ .number_string = text } else v,
                else => if (s.boolean) |b| .{ .bool = b } else v,
            };
        },
        .optional => |o| return read(o.child, arena, v),
        .array, .pointer => {
            if (v != .array) return v;
            var out: json.Array = .init(arena);
            for (v.array.items) |item| try out.append(try read(std.meta.Child(T), arena, item));
            return .{ .array = out };
        },
        .@"struct" => |s| {
            if (v != .object) return v;
            var out = try v.object.clone(arena);
            inline for (s.field_names, s.field_types) |name, F| {
                if (out.getPtr(name)) |member| member.* = try read(F, arena, member.*);
            }
            return .{ .object = out };
        },
        else => return v,
    }
}

/// Values are trees of null, bool, string, array, object and
/// `number_string`, the last always the spelling of one of `numbers`.
fn drawAny(case: *TestCase, arena: Allocator) !json.Value {
    return switch (try case.index(6)) {
        0 => .null,
        1 => .{ .bool = try case.boolean() },
        2 => .{ .number_string = numbers[try case.index(numbers.len - 1)].text },
        3 => .{ .string = if (try case.boolean()) strings[try case.index(strings.len)] else spellings[try case.index(spellings.len)].text },
        4 => .{ .array = .init(arena) },
        else => .{ .object = .empty },
    };
}

comptime {
    // `float-overflow` covers it: a number no `f64` holds.
    std.debug.assert(std.mem.eql(u8, numbers[numbers.len - 1].text, "1e400"));
}

/// Mostly a value of `T`'s JSON type (numbers may still be out of range),
/// now and then anything else.
fn draw(comptime T: type, case: *TestCase, arena: Allocator) anyerror!json.Value {
    if (try case.int(u8, 0, 15) == 15) return drawAny(case, arena);
    const scalar = T == bool or @typeInfo(T) == .int or @typeInfo(T) == .float;
    if (scalar and try case.int(u8, 0, 7) == 7) return .{ .string = spellings[try case.index(spellings.len)].text };
    if (T == []const u8) return .{ .string = strings[try case.index(strings.len)] };
    switch (@typeInfo(T)) {
        .bool => return .{ .bool = try case.boolean() },
        .float => return .{ .number_string = numbers[try case.index(numbers.len - 1)].text },
        .int => {
            if (try case.boolean()) return .{ .number_string = numbers[try case.index(4)].text };
            return .{ .number_string = numbers[try case.index(numbers.len)].text };
        },
        .@"enum" => return .{ .string = if (try case.boolean()) "red" else "green" },
        .optional => |o| return if (try case.boolean()) .null else draw(o.child, case, arena),
        .array => |a| {
            var out: json.Array = .init(arena);
            const len: usize = if (try case.int(u8, 0, 7) == 7) a.len + 1 else a.len;
            for (0..len) |_| try out.append(try draw(a.child, case, arena));
            return .{ .array = out };
        },
        .pointer => |p| {
            var out: json.Array = .init(arena);
            for (0..try case.int(usize, 0, 2)) |_| try out.append(try draw(p.child, case, arena));
            return .{ .array = out };
        },
        .@"struct" => |s| {
            var out: json.ObjectMap = .empty;
            inline for (s.field_names, s.field_types) |name, F| {
                if (try case.int(u8, 0, 5) != 5) try out.put(arena, name, try draw(F, case, arena));
            }
            if (try case.int(u8, 0, 15) == 15) try out.put(arena, "unknown", .null);
            return .{ .object = out };
        },
        else => comptime unreachable,
    }
}

/// What refuses an integer outside its type: always the tool, but the
/// schema only when the bound is one that a JSON reader using doubles holds.
const By = enum { schema, tool };

fn bounded(comptime by: By, comptime bound: comptime_int) bool {
    return by == .tool or @abs(bound) < 1 << 53;
}

/// Whether `v` passes for a `T`, by its documented schema or the tool.
fn admits(comptime by: By, comptime T: type, v: json.Value) bool {
    if (T == []const u8) return v == .string;
    return switch (@typeInfo(T)) {
        .bool => v == .bool,
        .int => v == .number_string and if (intOf(v.number_string)) |i|
            (!bounded(by, std.math.minInt(T)) or i >= std.math.minInt(T)) and
                (!bounded(by, std.math.maxInt(T)) or i <= std.math.maxInt(T))
        else
            false,
        .float => v == .number_string,
        .@"enum" => v == .string and (std.mem.eql(u8, v.string, "red") or std.mem.eql(u8, v.string, "green")),
        .optional => |o| v == .null or admits(by, o.child, v),
        .array => |a| v == .array and v.array.items.len == a.len and allAdmitted(by, a.child, v.array.items),
        .pointer => |p| v == .array and allAdmitted(by, p.child, v.array.items),
        .@"struct" => |s| blk: {
            if (v != .object) break :blk false;
            var known: usize = 0;
            inline for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| {
                if (v.object.get(name)) |member| {
                    known += 1;
                    if (!admits(by, F, member)) break :blk false;
                } else if (@typeInfo(F) != .optional and attrs.default_value_ptr == null) break :blk false;
            }
            break :blk known == v.object.count();
        },
        else => comptime unreachable,
    };
}

fn allAdmitted(comptime by: By, comptime T: type, list: []const json.Value) bool {
    for (list) |item| if (!admits(by, T, item)) return false;
    return true;
}

/// Whether `got`, as read back by the client, is the value `sent` decodes
/// to: the same members, with defaults and nulls filled in.
fn same(comptime T: type, sent: json.Value, got: json.Value) bool {
    if (T == []const u8) return got == .string and std.mem.eql(u8, sent.string, got.string);
    switch (@typeInfo(T)) {
        .bool => return got == .bool and got.bool == sent.bool,
        .int => {
            const want = intOf(sent.number_string).?;
            return switch (got) {
                .integer => |i| i == want,
                .number_string => |s| (std.fmt.parseInt(Whole, s, 10) catch return false) == want,
                else => false,
            };
        },
        .float => {
            const want = std.fmt.parseFloat(f64, sent.number_string) catch return false;
            return switch (got) {
                .integer => |i| @as(f64, @floatFromInt(i)) == want,
                .float => |f| f == want,
                .number_string => |s| (std.fmt.parseFloat(f64, s) catch return false) == want,
                else => false,
            };
        },
        .@"enum" => return got == .string and std.mem.eql(u8, sent.string, got.string),
        .optional => |o| return if (sent == .null) got == .null else same(o.child, sent, got),
        .array => |a| return sameItems(a.child, sent, got),
        .pointer => |p| return sameItems(p.child, sent, got),
        .@"struct" => |s| {
            if (got != .object) return false;
            inline for (s.field_names, s.field_types) |name, F| {
                if (sent.object.get(name)) |member| {
                    // A null member may be written as null or left out.
                    if (!same(F, member, got.object.get(name) orelse .null)) return false;
                }
            }
            return true;
        },
        else => comptime unreachable,
    }
}

fn sameItems(comptime T: type, sent: json.Value, got: json.Value) bool {
    if (got != .array or got.array.items.len != sent.array.items.len) return false;
    for (sent.array.items, got.array.items) |a, b| if (!same(T, a, b)) return false;
    return true;
}

/// The verdict of the schema a client is actually given. Refusals alone
/// cannot show it is wrong: the decoder behind it refuses too.
fn published(name: []const u8, h: anytype, arena: Allocator, sent: json.Value) !bool {
    const listed = (try h.client.listTools(arena, null)).result;
    const schema = for (listed.get("tools").?.array.items) |tool| {
        if (std.mem.eql(u8, tool.object.get("name").?.string, name)) break tool.object.get("inputSchema").?;
    } else unreachable;
    // Through text, as the bytes a server would receive.
    const instance = try json.parseFromSliceLeaky(json.Value, arena, try json.Stringify.valueAlloc(arena, sent, .{}), .{});
    return try @import("zschema").validate(arena, schema, instance, .{}) == null;
}

const Outcome = enum { admitted, refused };
var tool_tally: hegel.Tally(Outcome) = .{};

fn checkTool(comptime strict: bool, comptime T: type, comptime name: []const u8, case: *TestCase, h: anytype, app: *App, arena: Allocator) !void {
    const sent = try draw(T, case, arena);
    if (sent != .object) return error.Reject;
    case.note("{s}({s})", .{ name, try json.Stringify.valueAlloc(arena, sent, .{}) });
    if (admits(.schema, T, sent) != try published(name, h, arena, sent)) return case.fail("the published schema disagrees with the documented one");
    const means = if (strict) sent else try read(T, arena, sent);
    const admitted = admits(.tool, T, means);
    if (!strict and admitted and !admits(.tool, T, sent)) case.event("arguments only a lenient server takes");
    tool_tally.step(if (admitted) .admitted else .refused);
    const before = app.calls;
    const response = h.client.callTool(arena, name, sent) catch |err| {
        case.note("client error: {s}", .{@errorName(err)});
        return case.fail("a tool call did not get a readable answer");
    };
    const result = switch (response) {
        .result => |r| r,
        .failure => |f| {
            case.note("{d} {s}", .{ f.code, f.message });
            return case.fail("invalid or valid arguments were a protocol error");
        },
    };
    const failed = if (result.get("isError")) |e| e.bool else false;
    if (!admitted) {
        case.event("arguments outside the schema");
        if (!failed) return case.fail(if (strict) "arguments outside the published schema were accepted" else "arguments with no lenient reading were accepted");
        if (app.calls != before) return case.fail("refused arguments reached the application");
        return;
    }
    case.event("arguments inside the schema");
    if (failed) {
        case.note("{s}", .{fastmcp.testing.firstText(result) orelse ""});
        return case.fail(if (strict) "arguments inside the published schema were refused" else "arguments with a lenient reading were refused");
    }
    if (app.calls != before + 1) return case.fail("a tool did not run exactly once");
    const got = result.get("structuredContent") orelse return case.fail("a structured result is missing");
    if (!same(T, means, got)) {
        case.note("got {s}", .{try json.Stringify.valueAlloc(arena, got, .{})});
        return case.fail("a tool's echoed arguments changed or break its output schema");
    }
}

fn toolArguments(_: void, case: *TestCase) anyerror!void {
    var state: std.heap.ArenaAllocator = .init(gpa);
    defer state.deinit();
    const arena = state.allocator();
    tool_tally.case();
    if (try case.boolean()) try toolCalls(true, case, arena) else try toolCalls(false, case, arena);
}

fn toolCalls(comptime strict: bool, case: *TestCase, arena: Allocator) !void {
    var app: App = .{};
    var h: fastmcp.testing.Harness(ServerWith(strict)) = undefined;
    try h.start(std.testing.io, gpa, &app);
    defer h.stop();
    // Several calls on one connection: each must be unaffected by the
    // refusals before it.
    const calls = try case.int(usize, 1, 4);
    for (0..calls) |_| switch (try case.index(3)) {
        0 => try checkTool(strict, Scalars, "scalars", case, &h, &app, arena),
        1 => try checkTool(strict, Defaults, "defaults", case, &h, &app, arena),
        else => try checkTool(strict, Nested, "nested", case, &h, &app, arena),
    };
    tool_tally.finish(calls);
}

pub fn tools() error{PropertyFailed}!void {
    const outcome = hegel.run(.{ .key = "tool-arguments" }, {}, toolArguments);
    tool_tally.print();
    return outcome;
}

/// An extension method has no schema check in front of its decoder.
fn extensionNumbers(_: void, case: *TestCase) anyerror!void {
    var state: std.heap.ArenaAllocator = .init(gpa);
    defer state.deinit();
    const arena = state.allocator();
    var app: App = .{};
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(std.testing.io, gpa, &app);
    defer h.stop();
    const n = numbers[try case.index(numbers.len)];
    case.note("n={s}", .{n.text});
    if (n.int) |i| if (i == std.math.maxInt(i64) + 1) case.event("one past maxInt(i64)");
    var params: json.ObjectMap = .empty;
    try params.put(arena, "n", .{ .number_string = n.text });
    const response = try h.client.request(arena, "pbt/n", params);
    const want: ?i64 = if (n.int) |i| std.math.cast(i64, i) else null;
    switch (response) {
        .result => |r| {
            if (want == null) return case.fail("a number that is not an i64 was accepted");
            if (r.get("n").?.integer != want.?) return case.fail("an extension param changed");
        },
        .failure => |f| {
            if (want != null) return case.fail("a valid i64 was refused");
            if (f.code != -32602) return case.fail("a bad extension param is not -32602");
        },
    }
}

pub fn extensionParams() error{PropertyFailed}!void {
    return hegel.run(.{ .key = "extension-params" }, {}, extensionNumbers);
}

/// Whatever float a tool returns, the client can read the answer, and any
/// structured result is a number, as the output schema says.
fn floats(_: void, case: *TestCase) anyerror!void {
    var state: std.heap.ArenaAllocator = .init(gpa);
    defer state.deinit();
    const arena = state.allocator();
    var app: App = .{};
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(std.testing.io, gpa, &app);
    defer h.stop();
    const kinds = [_][]const u8{ "zero", "max", "nan", "inf", "neg_inf" };
    const kind = kinds[try case.index(kinds.len)];
    case.note("float({s})", .{kind});
    if (kind[0] == 'n' or kind[0] == 'i') case.event("a non-finite result");
    const response = h.client.callToolWith(arena, "float", (try json.parseFromSliceLeaky(json.Value, arena, try std.fmt.allocPrint(arena, "{{\"kind\":\"{s}\"}}", .{kind}), .{})), .{ .timeout = .fromMilliseconds(2000) }) catch |err| {
        case.note("client error: {s}", .{@errorName(err)});
        return case.fail("a float result did not get a readable answer");
    };
    const result = switch (response) {
        .result => |r| r,
        .failure => |f| {
            case.note("failure {d} {s}", .{ f.code, f.message });
            return;
        },
    };
    case.note("result {s}", .{try json.Stringify.valueAlloc(arena, json.Value{ .object = result }, .{})});
    if (result.get("isError")) |e| if (e.bool) return;
    const got = result.get("structuredContent").?.object.get("result").?;
    if (got != .float and got != .integer and got != .number_string) return case.fail("a float result is not a JSON number");
}

pub fn floatResults() error{PropertyFailed}!void {
    return hegel.run(.{ .key = "float-results" }, {}, floats);
}

/// Extension results have no output schema to check them before they are
/// written, so the bytes themselves have to be JSON.
fn extensionFloats(_: void, case: *TestCase) anyerror!void {
    var state: std.heap.ArenaAllocator = .init(gpa);
    defer state.deinit();
    const arena = state.allocator();
    var app: App = .{};
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(std.testing.io, gpa, &app);
    defer h.stop();
    const kind = std.meta.tags(FloatKind)[try case.index(std.meta.tags(FloatKind).len)];
    case.note("pbt/float({s})", .{@tagName(kind)});
    if (kind == .nan or kind == .inf or kind == .neg_inf) case.event("a non-finite extension result");
    var params: json.ObjectMap = .empty;
    try params.put(arena, "kind", .{ .string = @tagName(kind) });
    const response = h.client.requestWith(arena, "pbt/float", params, .{ .timeout = .fromMilliseconds(2000) }) catch |err| {
        case.note("client error: {s}", .{@errorName(err)});
        return case.fail("an extension float result did not get a readable answer");
    };
    switch (response) {
        .failure => {},
        .result => |r| {
            const got = r.get("value") orelse return case.fail("an extension result lost a member");
            case.note("value is a {s}", .{@tagName(got)});
            if (got != .float and got != .integer and got != .number_string)
                return case.fail("an extension float result is not a JSON number");
        },
    }
}

pub fn extensionFloatResults() error{PropertyFailed}!void {
    return hegel.run(.{ .key = "extension-float-results" }, {}, extensionFloats);
}

/// Whether the form, as the spec lets a server ask for it, admits `v`: like
/// `admits`, but members it does not name are fine.
fn admitsForm(v: json.Value) bool {
    const s = @typeInfo(Form).@"struct";
    inline for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| {
        if (v.object.get(name)) |member| {
            if (!admits(.tool, F, member)) return false;
        } else if (@typeInfo(F) != .optional and attrs.default_value_ptr == null) return false;
    }
    return true;
}

/// An elicitation answer is checked against the form it answers, as tool
/// arguments are against the tool's schema.
fn elicitAnswers(_: void, case: *TestCase) anyerror!void {
    var state: std.heap.ArenaAllocator = .init(gpa);
    defer state.deinit();
    const arena = state.allocator();
    var app: App = .{};
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(std.testing.io, gpa, &app);
    defer h.stop();
    var content: json.Value = .{ .object = .empty };
    if (try case.int(u8, 0, 3) == 3) {
        // What std.json would decode, and the form does not allow.
        case.event("an answer only the form refuses");
        const loose = try case.boolean();
        try content.object.put(arena, "n", if (loose) .{ .string = "0" } else .{ .number_string = "0" });
        try content.object.put(arena, "s", .{ .string = strings[try case.index(strings.len)] });
        if (!loose) try content.object.put(arena, "color", .{ .number_string = if (try case.boolean()) "0" else "1" });
    } else content = try draw(Form, case, arena);
    if (content != .object) return error.Reject;
    case.note("form answer {s}", .{try json.Stringify.valueAlloc(arena, content, .{})});
    var answer: json.ObjectMap = .empty;
    try answer.put(arena, "action", .{ .string = "accept" });
    try answer.put(arena, "content", content);
    var responses: json.ObjectMap = .empty;
    try responses.put(arena, "form", .{ .object = answer });
    var params: json.ObjectMap = .empty;
    try params.put(arena, "name", .{ .string = "form" });
    try params.put(arena, "inputResponses", .{ .object = responses });
    const response = try h.client.request(arena, "tools/call", params);
    const admitted = admitsForm(content);
    if (admitted) case.event("an answer inside the form") else case.event("an answer outside the form");
    switch (response) {
        .failure => if (admitted) return case.fail("an answer inside the form was refused"),
        .result => |r| {
            if (!admitted) return case.fail("an answer outside the form was accepted");
            if (!same(Form, content, r.get("structuredContent") orelse return case.fail("a form result is missing")))
                return case.fail("a form answer changed");
        },
    }
}

pub fn elicitation() error{PropertyFailed}!void {
    return hegel.run(.{ .key = "elicit-answers" }, {}, elicitAnswers);
}

/// A number no `f64` holds either fails like any bad argument, before the
/// tool runs, or reaches the tool; it is never an internal error.
fn floatOverflow(_: void, case: *TestCase) anyerror!void {
    var state: std.heap.ArenaAllocator = .init(gpa);
    defer state.deinit();
    const arena = state.allocator();
    var app: App = .{};
    var h: fastmcp.testing.Harness(Server) = undefined;
    try h.start(std.testing.io, gpa, &app);
    defer h.stop();
    const text = if (try case.boolean()) "1e400" else "-1e400";
    case.note("f={s}", .{text});
    case.event("a number no f64 holds");
    var sent: json.ObjectMap = .empty;
    try sent.put(arena, "i", .{ .integer = 0 });
    try sent.put(arena, "u", .{ .integer = 0 });
    try sent.put(arena, "f", .{ .number_string = text });
    try sent.put(arena, "s", .{ .string = "" });
    try sent.put(arena, "b", .{ .bool = false });
    const response = try h.client.callTool(arena, "scalars", .{ .object = sent });
    case.note("the tool ran {d} times", .{app.calls});
    if (response == .failure) return case.fail("a number no f64 holds was an internal error");
}

pub fn floatOverflows() error{PropertyFailed}!void {
    return hegel.run(.{ .key = "float-overflow" }, {}, floatOverflow);
}

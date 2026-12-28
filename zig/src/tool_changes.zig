//! Other people's tools, changed on the way to the client: new names and
//! descriptions, arguments renamed, described, given defaults or hidden, and
//! code of one's own around the call. Python FastMCP's `ToolTransform`.

const std = @import("std");
const json = std.json;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const mcp = @import("mcp");
const schema = mcp.schema;
const components = @import("components.zig");
const Version = @import("Version.zig");
const Context = @import("Context.zig");
const Handler = components.Handler(.tool);
const log = std.log.scoped(.fastmcp);

/// A `fastmcp.Transform` that changes the tools it names and leaves the rest
/// alone. A change that does not fit its tool (it hides a required argument
/// with no default, say) is logged, and that tool is left out.
pub const ToolChanges = struct {
    changes: []const ToolChange,

    pub fn changeTool(t: *const ToolChanges, ctx: *Context, tool: components.Tool) Allocator.Error!?components.Tool {
        const change = t.of(tool.info.name) orelse return tool;
        var problem: []const u8 = "";
        return apply(change, ctx.arena, &tool, &problem) catch |err| switch (err) {
            error.DoesNotFit => {
                log.warn("the change to tool {s} does not fit, so the tool is left out: {s}", .{ tool.info.name, problem });
                return null;
            },
            else => |e| return e,
        };
    }

    pub fn originals(t: *const ToolChanges, kind: components.Kind, arena: Allocator, id: []const u8) Allocator.Error![]const []const u8 {
        var out: std.ArrayList([]const u8) = .empty;
        if (kind == .tool) for (t.changes) |*change| {
            if (eql(u8, change.name orelse change.tool, id)) try out.append(arena, change.tool);
        };
        if (kind != .tool or t.of(id) == null) try out.append(arena, id);
        return out.items;
    }

    fn of(t: *const ToolChanges, name: []const u8) ?*const ToolChange {
        for (t.changes) |*change| if (eql(u8, change.tool, name)) return change;
        return null;
    }
};

/// What is different about one tool. What is left null stays as it was.
pub const ToolChange = struct {
    /// The tool's own name.
    tool: []const u8,
    name: ?[]const u8 = null,
    version: ?Version = null,
    title: ?[]const u8 = null,
    /// `""` removes it.
    description: ?[]const u8 = null,
    tags: ?[]const []const u8 = null,
    annotations: ?schema.ToolAnnotations = null,
    /// Replaces `_meta`, except that what is under `fastmcp` and `ui` stays
    /// where this does not say otherwise.
    meta: ?schema.Json = null,
    enabled: ?bool = null,
    /// Arguments not named here stay as they are.
    arguments: []const ArgumentChange = &.{},
    /// What clients are told the tool returns.
    output_schema: union(enum) { same, none, set: schema.Json } = .same,
    /// Runs in place of the tool, which it may call with `forward`. It is
    /// given the arguments by their new names.
    call: ?*const fn (ctx: *Context, arguments: json.ObjectMap, forward: Forward) anyerror!mcp.ToolOutcome = null,
    /// More arguments, for `call` only: an object schema.
    extra_arguments: ?schema.Json = null,
};

/// What is different about one argument.
pub const ArgumentChange = struct {
    /// The argument's own name.
    argument: []const u8,
    name: ?[]const u8 = null,
    /// `""` removes it.
    description: ?[]const u8 = null,
    /// Makes the argument optional, with this value when it is left out.
    default: ?json.Value = null,
    /// Clients neither see nor may send the argument. It gets `default`, or
    /// what `make` returns, or the tool's own default.
    hide: bool = false,
    /// Makes the value of a hidden argument anew for every call.
    make: ?*const fn (ctx: *Context) anyerror!json.Value = null,
    /// Takes away the argument's default.
    required: bool = false,
    /// A schema in place of the argument's own. Its description, default and
    /// examples stay. What a client sends has to fit it, and then what the
    /// tool itself takes.
    schema: ?schema.Json = null,
    examples: ?[]const json.Value = null,
};

/// The tool as it was, for `ToolChange.call`.
pub const Forward = struct {
    changed: *const Changed,
    params: schema.CallToolParams,

    /// Calls it with `arguments` by their new names, hidden ones filled in.
    pub fn run(f: Forward, ctx: *Context, arguments: json.ObjectMap) anyerror!mcp.ToolOutcome {
        return f.changed.forward(ctx, f.params, arguments, f.changed.visible);
    }

    /// Calls it with exactly `arguments`, by its own names.
    pub fn raw(f: Forward, ctx: *Context, arguments: json.ObjectMap) anyerror!mcp.ToolOutcome {
        var params = f.params;
        params.name = f.changed.name;
        params.arguments = .{ .object = arguments };
        return f.changed.inner.run(ctx, params);
    }
};

const Argument = struct { old: []const u8, new: []const u8, required: bool, default: ?json.Value };

const Changed = struct {
    change: *const ToolChange,
    inner: Handler,
    /// The tool's own name.
    name: []const u8,
    /// Its own arguments that clients see.
    visible: []const Argument,
    /// Those and the extra ones.
    all: []const Argument,
    /// The schema clients see.
    input: json.Value,
    /// The part of it the tool does not check itself: the arguments with a
    /// schema in place of their own, and what those schemas refer to.
    replaced: ?json.Value = null,

    pub fn run(c: *const Changed, ctx: *Context, params: schema.CallToolParams) anyerror!mcp.ToolOutcome {
        const given = params.arguments orelse json.Value{ .object = .empty };
        if (given != .object) return c.inner.run(ctx, params);
        try check(ctx, given.object, c.all);
        const name = c.change.name orelse c.name;
        const call = c.change.call orelse {
            // Only checked: the tool reads what the client sent its own way.
            if (c.replaced) |replaced| {
                var arguments: json.ObjectMap = .empty;
                for (c.change.arguments) |a| if (a.schema != null) {
                    const new = a.name orelse a.argument;
                    if (given.object.get(new)) |value| try arguments.put(ctx.arena, new, value);
                };
                _ = try ctx.checkArguments(name, replaced, .{ .object = arguments });
            }
            return c.forward(ctx, params, given.object, c.visible);
        };
        const read = try ctx.checkArguments(name, c.input, given);
        var arguments = try read.object.clone(ctx.arena);
        for (c.all) |a| if (a.default) |value| if (!arguments.contains(a.new)) try arguments.put(ctx.arena, a.new, value);
        return call(ctx, arguments, .{ .changed = c, .params = params });
    }

    fn forward(c: *const Changed, ctx: *Context, given: schema.CallToolParams, arguments: json.ObjectMap, known: []const Argument) anyerror!mcp.ToolOutcome {
        try check(ctx, arguments, known);
        var own: json.ObjectMap = .empty;
        for (known) |a| if (arguments.get(a.new) orelse a.default) |value| try own.put(ctx.arena, a.old, value);
        for (c.change.arguments) |a| if (a.hide) {
            const value = if (a.make) |make| try make(ctx) else a.default orelse continue;
            try own.put(ctx.arena, a.argument, value);
        };
        var params = given;
        params.name = c.name;
        params.arguments = .{ .object = own };
        return c.inner.run(ctx, params) catch |err| {
            if (err == error.InvalidArguments) try c.renameProblem(ctx);
            return err;
        };
    }

    fn check(ctx: *Context, arguments: json.ObjectMap, known: []const Argument) !void {
        var names: std.ArrayList([]const u8) = .empty;
        for (arguments.keys()) |name| {
            for (known) |a| {
                if (eql(u8, a.new, name)) break;
            } else try names.append(ctx.arena, name);
        }
        if (names.items.len > 0) return wrong(ctx, "Got unexpected keyword argument(s): ", names.items);
        for (known) |a| if (a.required and !arguments.contains(a.new)) try names.append(ctx.arena, a.new);
        if (names.items.len > 0) return wrong(ctx, "Missing required argument(s): ", names.items);
    }

    fn wrong(ctx: *Context, what: []const u8, names: [][]const u8) error{ OutOfMemory, InvalidArguments } {
        std.mem.sort([]const u8, names, {}, struct {
            fn less(_: void, a: []const u8, b: []const u8) bool {
                return std.mem.lessThan(u8, a, b);
            }
        }.less);
        ctx.call.trouble = .{ .failure = try std.mem.concat(ctx.arena, u8, &.{ what, try std.mem.join(ctx.arena, ", ", names) }) };
        return error.InvalidArguments;
    }

    /// Says what is wrong with an argument by the name the client gave it.
    fn renameProblem(c: *const Changed, ctx: *Context) Allocator.Error!void {
        const problem = ctx.call.trouble.invalid orelse return;
        if (problem.path.len == 0) return;
        const end = std.mem.indexOfScalarPos(u8, problem.path, 1, '/') orelse problem.path.len;
        for (c.visible) |a| if (eql(u8, problem.path[1..end], try escape(ctx.arena, a.old))) {
            const path = try std.mem.concat(ctx.arena, u8, &.{ "/", try escape(ctx.arena, a.new), problem.path[end..] });
            return ctx.invalidArguments(.{ .tool = problem.tool, .path = path, .message = problem.message });
        };
    }

    /// `name` as a JSON pointer writes it.
    fn escape(arena: Allocator, name: []const u8) Allocator.Error![]const u8 {
        if (std.mem.indexOfAny(u8, name, "~/") == null) return name;
        return std.mem.replaceOwned(u8, arena, try std.mem.replaceOwned(u8, arena, name, "~", "~0"), "/", "~1");
    }
};

fn apply(change: *const ToolChange, arena: Allocator, tool: *const components.Tool, problem: *[]const u8) error{ OutOfMemory, DoesNotFit }!components.Tool {
    var out = tool.*;
    const changed = try arena.create(Changed);
    changed.* = .{ .change = change, .inner = tool.handler, .name = tool.info.name, .visible = &.{}, .all = &.{}, .input = .null };
    changed.input = .{ .object = try inputSchema(change, arena, tool, changed, problem) };
    out.info.inputSchema = .{ .value = changed.input };
    out.handler = .of(changed);
    if (change.name) |name| out.info.name = name;
    if (change.version) |version| out.version = version;
    if (change.title) |title| out.info.title = title;
    if (change.description) |text| out.info.description = if (text.len > 0) text else null;
    if (change.tags) |tags| out.tags = tags;
    if (change.annotations) |annotations| out.info.annotations = annotations;
    if (change.enabled) |enabled| out.enabled = enabled;
    switch (change.output_schema) {
        .same => {},
        .none => out.info.outputSchema = null,
        .set => |given| out.info.outputSchema = given,
    }
    if (change.meta) |given| {
        var meta = try objectOf(arena, given);
        const before = try tool.metaObject(arena);
        for ([_][]const u8{ "fastmcp", "ui" }) |key| {
            const own = before.get(key) orelse continue;
            if (own != .object or own.object.count() == 0) continue;
            var merged = try own.object.clone(arena);
            if (meta.get(key)) |new| if (new == .object) {
                for (new.object.keys(), new.object.values()) |k, v| try merged.put(arena, k, v);
            };
            try meta.put(arena, key, .{ .object = merged });
        }
        out.info._meta = .{ .value = .{ .object = meta } };
    }
    return out;
}

/// The tool's input schema with the changes, and the arguments it has in
/// `changed`.
fn inputSchema(change: *const ToolChange, arena: Allocator, tool: *const components.Tool, changed: *Changed, problem: *[]const u8) error{ OutOfMemory, DoesNotFit }!json.ObjectMap {
    const own = try objectOf(arena, tool.info.inputSchema);
    const properties = member(own, "properties");
    var defs = try member(own, "$defs").clone(arena);
    for (change.arguments, 0..) |a, i| {
        if (!properties.contains(a.argument)) return misfit(arena, problem, "it has no argument {s}", .{a.argument});
        for (change.arguments[0..i]) |b| if (eql(u8, a.argument, b.argument)) return misfit(arena, problem, "argument {s} is changed twice", .{a.argument});
        if (a.required and (a.default != null or a.hide)) return misfit(arena, problem, "argument {s} cannot be required and also hidden or have a default", .{a.argument});
        if (a.make != null and (!a.hide or a.default != null)) return misfit(arena, problem, "argument {s} has .make, which is for a hidden argument without .default", .{a.argument});
    }

    var visible: std.ArrayList(Argument) = .empty;
    var all: std.ArrayList(Argument) = .empty;
    var kept: json.ObjectMap = .empty;
    var replaced_properties: json.ObjectMap = .empty;
    if (change.extra_arguments) |extra| {
        const given = try objectOf(arena, extra);
        if (change.call == null) return misfit(arena, problem, "there are extra arguments but no .call to take them", .{});
        const more = member(given, "properties");
        for (more.keys(), more.values()) |name, value| {
            try kept.put(arena, name, value);
            try all.append(arena, .{ .old = name, .new = name, .required = isRequired(given, name), .default = defaultOf(value) });
        }
        try hoist(arena, &defs, member(given, "$defs"), problem);
    }
    for (properties.keys(), properties.values()) |name, value| {
        const a: ArgumentChange = for (change.arguments) |a| {
            if (eql(u8, a.argument, name)) break a;
        } else .{ .argument = name };
        var required = isRequired(own, name);
        if (a.hide) {
            if (required and a.default == null and a.make == null) return misfit(arena, problem, "argument {s} is required, so hiding it takes a .default or .make", .{name});
            continue;
        }
        var property = if (value == .object) try value.object.clone(arena) else json.ObjectMap.empty;
        if (a.description) |text| {
            if (text.len > 0) try property.put(arena, "description", .{ .string = text }) else _ = property.orderedRemove("description");
        }
        if (a.required) {
            required = true;
            _ = property.orderedRemove("default");
        }
        if (a.default) |default| {
            required = false;
            try property.put(arena, "default", default);
        }
        if (a.schema) |given| {
            var replaced = try objectOf(arena, given);
            if (replaced.get("$defs")) |introduced| {
                if (introduced == .object) try hoist(arena, &defs, introduced.object, problem);
                _ = replaced.orderedRemove("$defs");
            }
            for (property.keys(), property.values()) |key, v| if (isNote(key)) try replaced.put(arena, key, v);
            property = replaced;
        }
        if (a.examples) |examples| {
            var list: json.Array = try .initCapacity(arena, examples.len);
            list.appendSliceAssumeCapacity(examples);
            try property.put(arena, "examples", .{ .array = list });
        }
        const new = a.name orelse name;
        for (visible.items) |other| if (eql(u8, other.new, new)) return misfit(arena, problem, "two arguments would be called {s}", .{new});
        const argument: Argument = .{ .old = name, .new = new, .required = required, .default = a.default };
        try visible.append(arena, argument);
        for (all.items) |*other| {
            if (!eql(u8, other.new, new)) continue;
            other.* = argument;
            break;
        } else try all.append(arena, argument);
        try kept.put(arena, new, .{ .object = property });
        if (a.schema != null) try replaced_properties.put(arena, new, .{ .object = property });
    }
    changed.visible = visible.items;
    changed.all = all.items;

    var required: json.Array = .init(arena);
    for (all.items) |a| if (a.required) try required.append(.{ .string = a.new });
    var out: json.ObjectMap = .empty;
    try out.put(arena, "type", .{ .string = "object" });
    try out.put(arena, "properties", .{ .object = kept });
    try out.put(arena, "required", .{ .array = required });
    try out.put(arena, "additionalProperties", .{ .bool = false });
    var used: Reached = .{ .properties = try kept.clone(arena) };
    try used.follow(arena, defs, kept, .{ .object = kept });
    if (used.defs.count() > 0) try out.put(arena, "$defs", .{ .object = used.defs });
    if (replaced_properties.count() > 0) {
        var needed: Reached = .{ .properties = try replaced_properties.clone(arena) };
        try needed.follow(arena, defs, kept, .{ .object = replaced_properties });
        var replaced: json.ObjectMap = .empty;
        try replaced.put(arena, "type", .{ .string = "object" });
        try replaced.put(arena, "properties", .{ .object = needed.properties });
        try replaced.put(arena, "$defs", .{ .object = needed.defs });
        changed.replaced = .{ .object = replaced };
    }
    return out;
}

fn misfit(arena: Allocator, problem: *[]const u8, comptime format: []const u8, args: anytype) error{ OutOfMemory, DoesNotFit } {
    problem.* = try std.fmt.allocPrint(arena, format, args);
    return error.DoesNotFit;
}

/// Adds `new` to the definitions every `$ref` points into.
fn hoist(arena: Allocator, defs: *json.ObjectMap, new: json.ObjectMap, problem: *[]const u8) error{ OutOfMemory, DoesNotFit }!void {
    for (new.keys(), new.values()) |name, value| {
        if (defs.get(name)) |old| if (!try same(arena, old, value)) return misfit(arena, problem, "there are two different $defs called {s}", .{name});
        try defs.put(arena, name, value);
    }
}

fn same(arena: Allocator, a: json.Value, b: json.Value) Allocator.Error!bool {
    return eql(u8, try mcp.json_text.valueAlloc(arena, a, .{}), try mcp.json_text.valueAlloc(arena, b, .{}));
}

/// The definitions and properties that schemas refer to, and those they do.
const Reached = struct {
    defs: json.ObjectMap = .empty,
    properties: json.ObjectMap,

    fn follow(r: *Reached, arena: Allocator, defs: json.ObjectMap, properties: json.ObjectMap, value: json.Value) Allocator.Error!void {
        switch (value) {
            .array => |array| for (array.items) |item| try r.follow(arena, defs, properties, item),
            .object => |object| for (object.keys(), object.values()) |key, v| {
                if (v != .string or !eql(u8, key, "$ref")) {
                    try r.follow(arena, defs, properties, v);
                } else if (std.mem.cutPrefix(u8, v.string, "#/$defs/")) |rest| {
                    const name = try firstName(arena, rest);
                    const def = defs.get(name) orelse continue;
                    if (r.defs.contains(name)) continue;
                    try r.defs.put(arena, name, def);
                    try r.follow(arena, defs, properties, def);
                } else if (std.mem.cutPrefix(u8, v.string, "#/properties/")) |rest| {
                    const name = try firstName(arena, rest);
                    const property = properties.get(name) orelse continue;
                    if (r.properties.contains(name)) continue;
                    try r.properties.put(arena, name, property);
                    try r.follow(arena, defs, properties, property);
                }
            },
            else => {},
        }
    }

    /// The first name in the rest of a `$ref`, which is a JSON pointer in a URI.
    fn firstName(arena: Allocator, rest: []const u8) Allocator.Error![]const u8 {
        const end = std.mem.indexOfScalar(u8, rest, '/') orelse rest.len;
        const name = std.Uri.percentDecodeInPlace(try arena.dupe(u8, rest[0..end]));
        return std.mem.replaceOwned(u8, arena, try std.mem.replaceOwned(u8, arena, name, "~1", "/"), "~0", "~");
    }
};

/// Whether `key` tells about a property rather than constraining it.
fn isNote(key: []const u8) bool {
    for ([_][]const u8{ "title", "description", "deprecated", "readOnly", "writeOnly", "default", "examples", "example" }) |note| if (eql(u8, key, note)) return true;
    return std.mem.startsWith(u8, key, "x-");
}

fn isRequired(object: json.ObjectMap, name: []const u8) bool {
    const list = object.get("required") orelse return false;
    if (list != .array) return false;
    for (list.array.items) |item| if (item == .string and eql(u8, item.string, name)) return true;
    return false;
}

fn defaultOf(property: json.Value) ?json.Value {
    return if (property == .object) property.object.get("default") else null;
}

fn member(object: json.ObjectMap, name: []const u8) json.ObjectMap {
    const value = object.get(name) orelse return .empty;
    return if (value == .object) value.object else .empty;
}

/// `given` as an object of its own; anything else is an empty one.
fn objectOf(arena: Allocator, given: schema.Json) Allocator.Error!json.ObjectMap {
    const value = switch (given) {
        .value => |v| v,
        .raw => |text| json.parseFromSliceLeaky(json.Value, arena, text, .{}) catch |err| switch (err) {
            error.OutOfMemory => |e| return e,
            else => return .empty,
        },
    };
    return if (value == .object) value.object.clone(arena) else .empty;
}

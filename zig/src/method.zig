//! What the app's methods take and return.

const std = @import("std");
const Context = @import("Context.zig");
const HttpRequest = @import("routes.zig").HttpRequest;
const HttpResponse = @import("routes.zig").HttpResponse;
const CompletionRequest = @import("options.zig").CompletionRequest;
const Catalog = @import("catalog.zig").Catalog;

/// What a method of `App` takes and returns.
pub fn Signature(comptime App: type, comptime method: []const u8) type {
    if (!@hasDecl(App, method)) @compileError(@typeName(App) ++ " has no pub method " ++ method);
    const F = @TypeOf(@field(App, method));
    if (@typeInfo(F) != .@"fn") @compileError(@typeName(App) ++ "." ++ method ++ " is not a method");
    const info = @typeInfo(F).@"fn";
    var args_type: type = struct {};
    var seen_args = false;
    for (info.param_types) |P| {
        const T = P orelse @compileError(method ++ ": generic parameters are not supported");
        if (role(App, T) == .args) {
            if (seen_args) @compileError(method ++ ": only one argument struct is allowed");
            seen_args = true;
            args_type = T;
        }
    }
    const Ret = info.return_type orelse @compileError(method ++ ": generic return types are not supported");
    const Res = switch (@typeInfo(Ret)) {
        .error_union => |eu| eu.payload,
        else => Ret,
    };
    const FinalArgs = args_type;
    return struct {
        pub const Args = FinalArgs;
        pub const Return = Ret;
        pub const Result = Res;
    };
}

const Role = enum { app, context, args };

pub fn role(comptime App: type, comptime P: type) Role {
    if (P == *App or P == *const App) return .app;
    if (P == *Context) return .context;
    // By value they would be read as the argument struct, and be the caller's to fill in.
    if (P == App) @compileError(@typeName(App) ++ " is taken by value: take *const " ++ @typeName(App) ++ ", or a caller of the method would supply it");
    if (P == Context) @compileError("the context is taken by value: take *fastmcp.Context");
    if (@typeInfo(P) == .@"struct") return .args;
    @compileError("unsupported parameter type " ++ @typeName(P) ++ ": expected *App, *fastmcp.Context or an argument struct");
}

/// The subscription arguments of payload `T`: the second parameter of its
/// `forSubscription`, or `void` when it has none.
pub fn EventArgs(comptime T: type) type {
    if (!@hasDecl(T, "forSubscription")) return void;
    const info = @typeInfo(@TypeOf(T.forSubscription)).@"fn";
    if (info.param_types.len != 2 or info.param_types[0] != T or info.return_type != ?T or @typeInfo(info.param_types[1].?) != .@"struct")
        @compileError(@typeName(T) ++ ".forSubscription must be fn (" ++ @typeName(T) ++ ", args: struct {...}) ?" ++ @typeName(T));
    return info.param_types[1].?;
}

pub fn checkLoader(comptime App: type, comptime name: []const u8) void {
    if (!@hasDecl(App, name)) @compileError(@typeName(App) ++ " has no pub method " ++ name ++ " for .load_skills");
    const info = @typeInfo(@TypeOf(@field(App, name))).@"fn";
    const want = [_]type{ *App, *Context, *Catalog };
    const ok = info.param_types.len == 3 and for (info.param_types, want) |P, W| {
        if (P != W) break false;
    } else true;
    if (!ok) @compileError(".load_skills " ++ name ++ " must be fn (*App, *fastmcp.Context, *fastmcp.skills.Catalog) !void");
}

/// Refuses a `.routes` method that could not be called.
pub fn checkRoute(comptime App: type, comptime name: []const u8) void {
    if (!@hasDecl(App, name)) @compileError(@typeName(App) ++ " has no pub method " ++ name ++ " for .routes");
    const F = @TypeOf(@field(App, name));
    if (@typeInfo(F) != .@"fn") @compileError(@typeName(App) ++ "." ++ name ++ " is not a method");
    for (@typeInfo(F).@"fn".param_types) |P| {
        const T = P orelse @compileError("route " ++ name ++ ": generic parameters are not supported");
        if (T != *App and T != *const App and T != *HttpRequest)
            @compileError("route " ++ name ++ " takes the app and a *fastmcp.HttpRequest, not " ++ @typeName(T));
    }
    const Ret = @typeInfo(F).@"fn".return_type orelse @compileError("route " ++ name ++ ": generic return types are not supported");
    const Response = if (@typeInfo(Ret) == .error_union) @typeInfo(Ret).error_union.payload else Ret;
    if (Response != HttpResponse) @compileError("route " ++ name ++ " must return a fastmcp.HttpResponse");
}

/// Refuses a `.completion` method that is not asked for one.
pub fn checkCompletion(comptime App: type, comptime name: []const u8) void {
    if (Signature(App, name).Args != CompletionRequest) @compileError(".completion " ++ name ++ " must take a fastmcp.CompletionRequest");
}

/// Refuses a resource that could never be read: one whose URI has no
/// scheme or cannot be told apart into its variables, or does not fit the
/// method's arguments. Each variable is a field, and each field without a
/// default is a variable.
pub fn checkUri(comptime App: type, comptime method: []const u8, comptime uri: []const u8) void {
    const info = @typeInfo(Signature(App, method).Args).@"struct";
    const refused = "resource " ++ method ++ ": ";
    if ((std.mem.indexOfScalar(u8, uri, ':') orelse 0) == 0) @compileError(refused ++ uri ++ " is not a URI: it has no scheme");
    var variables: []const []const u8 = &.{};
    var greedy = 0;
    var rest = uri;
    while (std.mem.indexOfScalar(u8, rest, '{')) |open| {
        const close = std.mem.indexOfScalarPos(u8, rest, open, '}') orelse @compileError(refused ++ uri ++ " has a { without a }");
        const inside = rest[open + 1 .. close];
        if (std.mem.startsWith(u8, inside, "+") or std.mem.startsWith(u8, inside, "#")) greedy += 1;
        if (greedy > 1) @compileError(refused ++ uri ++ " has more than one {+variable}, so where one ends is not known");
        if (open == 0 and variables.len > 0 and std.mem.indexOfAny(u8, inside, "#./;?&") != 0)
            @compileError(refused ++ "nothing in " ++ uri ++ " separates {" ++ variables[variables.len - 1] ++ "} from {" ++ inside ++ "}");
        var names = std.mem.splitScalar(u8, std.mem.trimStart(u8, inside, "+#./;?&"), ',');
        while (names.next()) |name| {
            if (std.mem.indexOfAny(u8, name, "*:") != null)
                @compileError(refused ++ "{" ++ name ++ "} has a modifier, which a URI cannot be matched against");
            for (variables) |other| if (std.mem.eql(u8, other, name)) @compileError(refused ++ uri ++ " has {" ++ name ++ "} twice");
            variables = variables ++ &[_][]const u8{name};
        }
        rest = rest[close + 1 ..];
    }
    for (variables) |variable| {
        for (info.field_names) |field| {
            if (std.mem.eql(u8, field, variable)) break;
        } else @compileError(refused ++ "{" ++ variable ++ "} in " ++ uri ++ " is not a field of its arguments");
    }
    for (info.field_names, info.field_types, info.field_attrs) |field, F, attrs| {
        if (attrs.default_value_ptr != null or @typeInfo(F) == .optional) continue;
        for (variables) |variable| {
            if (std.mem.eql(u8, field, variable)) break;
        } else @compileError(refused ++ "nothing in " ++ uri ++ " gives its argument " ++ field);
    }
}

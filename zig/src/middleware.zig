//! Middleware: code that runs around every message, as python FastMCP's
//! `Middleware` does. A middleware is a struct with any of these `pub`
//! hooks:
//!
//! | hook                      | runs around                                |
//! |---------------------------|--------------------------------------------|
//! | `onMessage`               | every request and notification             |
//! | `onRequest`               | every request                              |
//! | `onNotification`          | every notification                         |
//! | `onDiscover`              | `server/discover`                          |
//! | `onListTools`             | `tools/list`                               |
//! | `onCallTool`              | `tools/call`                               |
//! | `onListResources`         | `resources/list`                           |
//! | `onListResourceTemplates` | `resources/templates/list`                 |
//! | `onReadResource`          | `resources/read`                           |
//! | `onListPrompts`           | `prompts/list`                             |
//! | `onGetPrompt`             | `prompts/get`                              |
//!
//! ```zig
//! const Timing = struct {
//!     pub fn onCallTool(_: *Timing, ctx: *fastmcp.Context, call: fastmcp.middleware.Params(.call_tool), next: fastmcp.middleware.Next(.call_tool)) !fastmcp.middleware.Reply(.call_tool) {
//!         const start = std.Io.Clock.awake.now(ctx.io);
//!         defer std.log.info("{s} took {f}", .{ call.name, start.untilNow(ctx.io, .awake) });
//!         return next.run(ctx, call);
//!     }
//! };
//! ```
//!
//! The first middleware listed in `.middleware` is the outermost. Within one,
//! `onMessage` wraps `onRequest` (or `onNotification`), which wraps the hook
//! of the method. A hook may change the params it passes on or the reply it
//! returns, answer without calling `next`, call it again (to retry), or fail.
//!
//! What goes wrong further in arrives as an error from `next.run`: a tool's
//! own error, `error.ToolFailed` after `ctx.fail` (the message is in
//! `ctx.failure`), `error.InvalidArguments`, or `error.Rejected` after
//! `ctx.reject`. It becomes the client's answer only once every middleware
//! has seen it, so a hook may also replace it.
//!
//! The ones python FastMCP ships are here too: `Timing`, `DetailedTiming`,
//! `Logging`, `ErrorHandling`, `Retry`, `RateLimit`, `SlidingWindow`,
//! `ResponseLimit`, `ResponseCache` and `Authorize`. Each is a field of the app like your own:
//!
//! ```zig
//! const App = struct {
//!     limits: fastmcp.middleware.RateLimit,
//!     timing: fastmcp.middleware.Timing = .{},
//! };
//! // ... .middleware = .{ "timing", "limits" }
//! ```
//!
//! A request that fails before it reaches the app (its params do not parse)
//! is seen by `onMessage` and `onRequest` alone, as an `error.Rejected` whose
//! answer has already been sent.

const std = @import("std");
const json = std.json;

const log = @import("middleware/log.zig");
const errors = @import("middleware/errors.zig");
const limits = @import("middleware/limits.zig");
const cache = @import("middleware/cache.zig");
const authorize = @import("middleware/authorize.zig");

pub const Sink = log.Sink;
pub const Timing = log.Timing;
pub const DetailedTiming = log.DetailedTiming;
pub const Logging = log.Logging;
pub const ErrorHandling = errors.ErrorHandling;
pub const Retry = errors.Retry;
pub const RateLimit = limits.RateLimit;
pub const SlidingWindow = limits.SlidingWindow;
pub const ResponseLimit = limits.ResponseLimit;
pub const ResponseCache = cache.ResponseCache;
pub const Authorize = authorize.Authorize;

const mcp = @import("mcp");
const schema = mcp.schema;
const components = @import("components.zig");
const Context = @import("root.zig").Context;

/// What a message asks for.
pub const Op = enum {
    discover,
    list_tools,
    call_tool,
    list_resources,
    list_resource_templates,
    read_resource,
    list_prompts,
    get_prompt,
    /// A request with no hook of its own: an extension's method, or
    /// `subscriptions/listen`.
    other,
    notification,

    const methods = [_]struct { []const u8, Op }{
        .{ "server/discover", .discover },
        .{ "tools/list", .list_tools },
        .{ "tools/call", .call_tool },
        .{ "resources/list", .list_resources },
        .{ "resources/templates/list", .list_resource_templates },
        .{ "resources/read", .read_resource },
        .{ "prompts/list", .list_prompts },
        .{ "prompts/get", .get_prompt },
    };

    pub fn of(name: []const u8) Op {
        for (methods) |entry| if (std.mem.eql(u8, name, entry[0])) return entry[1];
        return .other;
    }

    /// The method of an operation that has one of its own.
    pub fn method(comptime op: Op) []const u8 {
        for (methods) |entry| if (entry[1] == op) return entry[0];
        @compileError("no one method is " ++ @tagName(op));
    }

    fn hook(comptime op: Op) ?[]const u8 {
        return switch (op) {
            .discover => "onDiscover",
            .list_tools => "onListTools",
            .call_tool => "onCallTool",
            .list_resources => "onListResources",
            .list_resource_templates => "onListResourceTemplates",
            .read_resource => "onReadResource",
            .list_prompts => "onListPrompts",
            .get_prompt => "onGetPrompt",
            .other, .notification => null,
        };
    }
};

/// What the hook of `op` receives. Lists have no params: a hook sees the
/// whole list, whatever page was asked for.
pub fn Params(comptime op: Op) type {
    return switch (op) {
        .list_tools, .list_resources, .list_resource_templates, .list_prompts => void,
        .call_tool => schema.CallToolParams,
        .read_resource => schema.ReadResourceParams,
        .get_prompt => schema.GetPromptParams,
        .discover, .other, .notification => ?json.ObjectMap,
    };
}

/// What the hook of `op` returns.
pub fn Reply(comptime op: Op) type {
    return switch (op) {
        // Every version of everything; clients see the highest of each.
        .list_tools => []const components.Tool,
        .list_resources => []const components.Resource,
        .list_resource_templates => []const components.Template,
        .list_prompts => []const components.Prompt,
        .call_tool => mcp.ToolOutcome,
        .read_resource => schema.ReadResourceResult,
        .get_prompt => schema.GetPromptResult,
        .discover => json.ObjectMap,
        // Null when there is no result object to see: the message was a
        // subscription, which stays open, or was cancelled.
        .other => ?json.ObjectMap,
        .notification => void,
    };
}

fn PayloadUnion(comptime Payload: fn (comptime Op) type) type {
    const ops = std.enums.values(Op);
    var names: [ops.len][]const u8 = undefined;
    var types: [ops.len]type = undefined;
    for (ops, &names, &types) |op, *name, *T| {
        name.* = @tagName(op);
        T.* = Payload(op);
    }
    return @Union(.auto, Op, &names, &types, &@splat(.{}));
}

/// The params of any message, by what it asks for.
pub const AnyParams = PayloadUnion(Params);
/// The reply to any message. A hook returns the kind it was given.
pub const AnyReply = PayloadUnion(Reply);

/// What `onMessage`, `onRequest` and `onNotification` receive. Borrowed for
/// the message.
pub const Message = struct {
    method: []const u8,
    params: AnyParams,

    pub fn isNotification(message: Message) bool {
        return message.params == .notification;
    }
};

/// The rest of the chain, as `onMessage`, `onRequest` and `onNotification`
/// receive it.
pub const NextMessage = struct {
    ptr: *anyopaque,
    runFn: *const fn (ptr: *anyopaque, ctx: *Context, message: Message) anyerror!AnyReply,

    pub fn run(next: NextMessage, ctx: *Context, message: Message) anyerror!AnyReply {
        return next.runFn(next.ptr, ctx, message);
    }
};

/// The rest of the chain, as the hook of `op` receives it.
pub fn Next(comptime op: Op) type {
    return struct {
        inner: NextMessage,
        method: []const u8,

        pub fn run(next: @This(), ctx: *Context, params: Params(op)) anyerror!Reply(op) {
            const reply = try next.inner.run(ctx, .{
                .method = next.method,
                .params = @unionInit(AnyParams, @tagName(op), params),
            });
            return unwrap(op, reply);
        }
    };
}

fn unwrap(comptime op: Op, reply: AnyReply) error{MiddlewareReplyMismatch}!Reply(op) {
    if (reply != op) return error.MiddlewareReplyMismatch;
    return @field(reply, @tagName(op));
}

/// Runs messages through `middleware`, a tuple of pointers to middleware
/// values.
pub fn Chain(comptime Pointers: type) type {
    const fields = @typeInfo(Pointers).@"struct".field_types;
    @setEvalBranchQuota(2000 * (fields.len + 1));
    inline for (fields) |P| checkHooks(@typeInfo(P).pointer.child);

    return struct {
        pub const len = fields.len;

        const Layer = enum { message, kind, typed };
        const Frame = struct { pointers: Pointers, terminal: NextMessage };

        /// Runs `message` through every hook, then `terminal`.
        pub fn run(pointers: Pointers, ctx: *Context, message: Message, terminal: NextMessage) anyerror!AnyReply {
            var frame: Frame = .{ .pointers = pointers, .terminal = terminal };
            return Step(0, .message, true).run(&frame, ctx, message);
        }

        /// Only `onMessage` and `onRequest` or `onNotification`, for what
        /// never reached the hook of its method.
        pub fn runOuter(pointers: Pointers, ctx: *Context, message: Message, terminal: NextMessage) anyerror!AnyReply {
            var frame: Frame = .{ .pointers = pointers, .terminal = terminal };
            return Step(0, .message, false).run(&frame, ctx, message);
        }

        fn Step(comptime index: usize, comptime layer: Layer, comptime typed: bool) type {
            return struct {
                fn run(ptr: *anyopaque, ctx: *Context, message: Message) anyerror!AnyReply {
                    const frame: *Frame = @ptrCast(@alignCast(ptr));
                    if (index == len) {
                        // A retry starts with nothing gone wrong yet.
                        ctx.failure = null;
                        ctx.pending = null;
                        ctx.blame = null;
                        return frame.terminal.run(ctx, message);
                    }
                    const M = @typeInfo(fields[index]).pointer.child;
                    const self = frame.pointers[index];
                    const After = switch (layer) {
                        .message => Step(index, .kind, typed),
                        .kind => if (typed) Step(index, .typed, typed) else Step(index + 1, .message, typed),
                        .typed => Step(index + 1, .message, typed),
                    };
                    const next: NextMessage = .{ .ptr = ptr, .runFn = After.run };
                    switch (layer) {
                        .message => if (@hasDecl(M, "onMessage")) return same(message, try M.onMessage(self, ctx, message, next)),
                        .kind => if (message.isNotification()) {
                            if (@hasDecl(M, "onNotification")) return same(message, try M.onNotification(self, ctx, message, next));
                        } else {
                            if (@hasDecl(M, "onRequest")) return same(message, try M.onRequest(self, ctx, message, next));
                        },
                        .typed => switch (message.params) {
                            inline else => |params, op| if (comptime op.hook()) |hook| if (comptime @hasDecl(M, hook)) {
                                const reply: Reply(op) = try @field(M, hook)(self, ctx, params, Next(op){ .inner = next, .method = message.method });
                                return @unionInit(AnyReply, @tagName(op), reply);
                            },
                        },
                    }
                    return next.run(ctx, message);
                }
            };
        }
    };
}

fn same(message: Message, reply: AnyReply) error{MiddlewareReplyMismatch}!AnyReply {
    if (std.meta.activeTag(message.params) != std.meta.activeTag(reply)) return error.MiddlewareReplyMismatch;
    return reply;
}

/// A misspelled or private hook would never run, so it is refused: any
/// `on...` function that is not a hook.
fn checkHooks(comptime M: type) void {
    const known = [_][]const u8{
        "onMessage",      "onRequest",     "onNotification",  "onDiscover",
        "onListTools",    "onCallTool",    "onListResources", "onListResourceTemplates",
        "onReadResource", "onListPrompts", "onGetPrompt",
    };
    if (@typeInfo(M) != .@"struct") @compileError(".middleware takes structs, not " ++ @typeName(M));
    var hooks: usize = 0;
    for (@typeInfo(M).@"struct".decl_names) |name| {
        if (!std.mem.startsWith(u8, name, "on") or name.len < 3 or !std.ascii.isUpper(name[2])) continue;
        for (known) |k| {
            if (std.mem.eql(u8, name, k)) break;
        } else @compileError("middleware " ++ @typeName(M) ++ ": no hook is named " ++ name);
        hooks += 1;
    }
    if (hooks == 0) @compileError("middleware " ++ @typeName(M) ++ " has no pub hook (see fastmcp.middleware)");
}

test {
    _ = log;
    _ = errors;
    _ = limits;
    _ = cache;
    _ = authorize;
}

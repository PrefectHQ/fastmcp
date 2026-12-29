//! What clients are told of an error.

const std = @import("std");
const Allocator = std.mem.Allocator;
const mcp = @import("mcp");
const Context = @import("Context.zig");
const schema = mcp.schema;
const log = std.log.scoped(.fastmcp);

/// A failed tool's `isError` result: `ctx.fail`'s message, or the error's
/// name. Out of memory, rejections and cancellation stay errors.
pub fn tool(arena: Allocator, ctx: *Context, err: anyerror) error{ OutOfMemory, Rejected, Canceled }!schema.CallToolResult {
    if (err == error.OutOfMemory) return error.OutOfMemory;
    if (err == error.Rejected) return error.Rejected;
    if (err == error.Canceled) return error.Canceled;
    return .{
        .content = try arena.dupe(schema.Content, &.{.fromText(try message(arena, ctx, err))}),
        .isError = true,
    };
}

/// A request other than a tool call that failed: a JSON-RPC error, since
/// there is no `isError` for it. `doing` is for an error from outside any
/// component, such as middleware.
pub fn protocol(req: *mcp.Request, ctx: *Context, doing: ?[]const u8, err: anyerror) error{ Rejected, OutOfMemory } {
    if (err == error.OutOfMemory) return error.OutOfMemory;
    if (err == error.Rejected) return error.Rejected;
    if (err == error.InputRequired) {
        log.warn("{s}: ctx.elicit is for tools", .{req.method});
        return req.reject(.internal_error, "elicitation is only supported in tools");
    }
    if (ctx.call.trouble.blame == null) ctx.call.trouble.blame = .{ .text = doing orelse "failed", .masked = false };
    return req.reject(.internal_error, try message(req.arena, ctx, err));
}

/// What the client is told of `err`, with `ctx.call.trouble.blame` set.
fn message(arena: Allocator, ctx: *const Context, err: anyerror) Allocator.Error![]const u8 {
    if (err == error.ToolFailed or err == error.InvalidArguments) if (ctx.call.trouble.failure) |text| return text;
    const b = ctx.call.trouble.blame.?;
    const why = if (err == error.Timeout) ctx.call.trouble.overdue orelse @errorName(err) else @errorName(err);
    return if (b.masked) b.text else std.fmt.allocPrint(arena, "{s}: {s}", .{ b.text, why });
}

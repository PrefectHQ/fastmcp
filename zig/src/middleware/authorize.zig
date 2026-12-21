//! The same checks for everything a server has.

const std = @import("std");
const json = std.json;
const eql = std.mem.eql;
const Context = @import("../root.zig").Context;
const access = @import("../access.zig");
const components = @import("../components.zig");
const middleware = @import("../middleware.zig");
const versions = @import("../versions.zig");
const Component = components.Component;
const Kind = components.Kind;

/// Lets through only who passes `checks`: what a caller may not use is left
/// out of lists, and refused when asked for. Beside a component's own
/// `.auth`, which hides it, this one says why: which scopes are missing,
/// when that is all.
///
/// ```zig
/// const App = struct {
///     guard: fastmcp.middleware.Authorize = .{ .checks = &.{
///         .{ .tagged = .{ .tag = "admin", .scopes = &.{"admin"} } },
///     } },
/// };
/// // ... .middleware = .{"guard"}
/// ```
///
/// A request that names no version gets the highest one the caller may use,
/// as listed. With several of these the scopes named are those all of them
/// want, up to the first that also looks at something else.
pub const Authorize = struct {
    checks: []const access.Check,

    pub fn onListTools(a: *const Authorize, ctx: *Context, _: void, next: middleware.Next(.list_tools)) ![]const components.Tool {
        return a.filter(.tool, ctx, try next.run(ctx, {}));
    }

    pub fn onListResources(a: *const Authorize, ctx: *Context, _: void, next: middleware.Next(.list_resources)) ![]const components.Resource {
        return a.filter(.resource, ctx, try next.run(ctx, {}));
    }

    pub fn onListResourceTemplates(a: *const Authorize, ctx: *Context, _: void, next: middleware.Next(.list_resource_templates)) ![]const components.Template {
        return a.filter(.template, ctx, try next.run(ctx, {}));
    }

    pub fn onListPrompts(a: *const Authorize, ctx: *Context, _: void, next: middleware.Next(.list_prompts)) ![]const components.Prompt {
        return a.filter(.prompt, ctx, try next.run(ctx, {}));
    }

    pub fn onCallTool(a: *const Authorize, ctx: *Context, params: middleware.Params(.call_tool), next: middleware.Next(.call_tool)) !middleware.Reply(.call_tool) {
        var chosen = ctx.*;
        try a.admit(&chosen, "tool", params.name, &.{.tool});
        return next.run(&chosen, params);
    }

    pub fn onReadResource(a: *const Authorize, ctx: *Context, params: middleware.Params(.read_resource), next: middleware.Next(.read_resource)) !middleware.Reply(.read_resource) {
        var chosen = ctx.*;
        try a.admit(&chosen, "resource", params.uri, &.{ .resource, .template });
        return next.run(&chosen, params);
    }

    pub fn onGetPrompt(a: *const Authorize, ctx: *Context, params: middleware.Params(.get_prompt), next: middleware.Next(.get_prompt)) !middleware.Reply(.get_prompt) {
        var chosen = ctx.*;
        try a.admit(&chosen, "prompt", params.name, &.{.prompt});
        return next.run(&chosen, params);
    }

    /// Completions for what the caller may not use are those for something
    /// that does not exist: none.
    pub fn onRequest(a: *const Authorize, ctx: *Context, message: middleware.Message, next: middleware.NextMessage) !middleware.AnyReply {
        const reply = try next.run(ctx, message);
        if (message.params != .other or !eql(u8, message.method, "completion/complete")) return reply;
        if (access.exempt(ctx) or try a.mayComplete(ctx, message.params.other)) return reply;
        var result = try (reply.other orelse return reply).clone(ctx.arena);
        var none: json.ObjectMap = .empty;
        try none.put(ctx.arena, "values", .{ .array = .init(ctx.arena) });
        try result.put(ctx.arena, "completion", .{ .object = none });
        return .{ .other = result };
    }

    fn mayComplete(a: *const Authorize, ctx: *Context, params: ?json.ObjectMap) !bool {
        const ref = (params orelse return false).get("ref") orelse return false;
        if (ref != .object) return false;
        const of = ref.object.get("type") orelse return false;
        if (of != .string) return false;
        const here = ctx.at.here;
        if (eql(u8, of.string, "ref/prompt")) {
            const name = ref.object.get("name") orelse return false;
            if (name != .string) return false;
            const prompt = try here.shown.find(.prompt, ctx, name.string, null) orelse return true;
            return access.allows(a.checks, ctx, .of(&prompt));
        }
        const uri = ref.object.get("uri") orelse return false;
        if (uri != .string) return false;
        for (try here.shown.listComponents(.template, ctx, null)) |*template| if (eql(u8, template.id(), uri.string)) return access.allows(a.checks, ctx, .of(template));
        const template = try here.shown.find(.template, ctx, uri.string, null) orelse return true;
        return access.allows(a.checks, ctx, .of(&template));
    }

    fn filter(a: *const Authorize, comptime kind: Kind, ctx: *Context, items: []const Component(kind)) ![]const Component(kind) {
        if (access.exempt(ctx)) return items;
        var out: std.ArrayList(Component(kind)) = try .initCapacity(ctx.arena, items.len);
        for (items) |*item| if (try access.allows(a.checks, ctx, .of(item))) out.appendAssumeCapacity(item.*);
        return out.items;
    }

    /// Fails unless the caller may use what answers to `id`, which is the
    /// first of `kinds` that does, and settles on a version of it.
    fn admit(a: *const Authorize, ctx: *Context, comptime what: []const u8, id: []const u8, comptime kinds: []const Kind) !void {
        if (access.exempt(ctx)) return;
        const here = ctx.at.here;
        inline for (kinds) |kind| {
            try a.pin(kind, ctx, id);
            if (try here.shown.find(kind, ctx, id, wanted(ctx))) |found| {
                const verdict = access.decide(a.checks, ctx, .of(&found)) catch |err| return switch (err) {
                    error.Refused => if (ctx.call.trouble.failure != null) error.ToolFailed else error.Rejected,
                    else => |e| e,
                };
                switch (verdict) {
                    .allowed => return,
                    .refused => return ctx.fail("Authorization failed for " ++ what ++ " '{s}': insufficient permissions", .{id}),
                    .lacks => |missing| return ctx.fail("Authorization failed for " ++ what ++ " '{s}': insufficient scope (required: {s})", .{
                        id, try std.mem.join(ctx.arena, ", ", try a.withThoseAfter(ctx, .of(&found), missing)),
                    }),
                }
            }
        }
        // Whether there is such a thing is not said.
        return ctx.fail("Authorization failed for " ++ what ++ " '{s}': not found or not authorized", .{id});
    }

    /// `missing` and the scopes that the next ones will want, so that the
    /// caller need not come back for each. Stops at one that looks at
    /// something else: what is behind it, the caller may never reach.
    fn withThoseAfter(a: *const Authorize, ctx: *Context, subject: access.Subject, missing: []const []const u8) ![]const []const u8 {
        const all = ctx.at.here.authorizers;
        const index = std.mem.indexOfScalar(*const Authorize, all, a) orelse return missing;
        var named: access.Scopes = .empty;
        for (missing) |scope| try named.put(ctx.arena, scope, {});
        for (all[index + 1 ..]) |other| {
            for (try access.lacking(other.checks, ctx, subject) orelse break) |scope| try named.put(ctx.arena, scope, {});
        }
        return access.sorted(&named);
    }

    /// Asks for the version the caller is shown, when they named none. Only
    /// this one and those before it have a say: a later one may count on
    /// something that middleware in between sets up, and chooses again.
    fn pin(a: *const Authorize, comptime kind: Kind, ctx: *Context, id: []const u8) !void {
        if (ctx.version != null and !ctx.at.pinned) return;
        for (try ctx.at.here.shown.listComponents(kind, ctx, id), 0..) |*item, i| {
            if (item.version == null and i == 0) return;
            if (!try a.lists(ctx, .of(item))) continue;
            if (i == 0) return;
            ctx.version = item.version orelse return;
            ctx.at.pinned = true;
            return;
        }
    }

    fn lists(a: *const Authorize, ctx: *Context, subject: access.Subject) !bool {
        for (ctx.at.here.authorizers) |each| {
            if (!try access.allows(each.checks, ctx, subject)) return false;
            if (each == a) return true;
        }
        return true;
    }

    fn wanted(ctx: *const Context) ?versions.Spec {
        return if (ctx.version) |v| .{ .eq = v } else null;
    }
};

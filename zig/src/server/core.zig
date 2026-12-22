//! A server's answers: to clients through `mcp`, and to the server it is
//! mounted on.

const std = @import("std");
const mcp = @import("mcp");
const zschema = @import("zschema");
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const log = std.log.scoped(.fastmcp);
const schema = mcp.schema;
const Context = @import("../Context.zig");
const Version = @import("../Version.zig");
const access = @import("../access.zig");
const arguments_mod = @import("../arguments.zig");
const components = @import("../components.zig");
const decode = @import("../decode.zig");
const events = @import("../events.zig");
const failure = @import("../failure.zig");
const method_mod = @import("../method.zig");
const middleware = @import("../middleware.zig");
const options_mod = @import("../options.zig");
const providers = @import("../provider.zig");
const result = @import("../result.zig");
const routes = @import("../routes.zig");
const skills = @import("../catalog.zig");
const transforms = @import("../transforms.zig");
const Declared = @import("declared.zig").Declared;
const Component = components.Component;
const Kind = components.Kind;
const Provider = providers.Provider;
const Transform = providers.Transform;
const coerce = options_mod.coerce;
const ToolOptions = options_mod.ToolOptions;
const TaskMode = options_mod.TaskMode;
const ResourceOptions = options_mod.ResourceOptions;
const PromptOptions = options_mod.PromptOptions;
const Completion = options_mod.Completion;
const MountOptions = options_mod.MountOptions;
const EventOptions = options_mod.EventOptions;
const EventPoll = options_mod.EventPoll;
const EventBatch = options_mod.EventBatch;
const RouteOptions = routes.RouteOptions;
const HttpRequest = routes.HttpRequest;
const HttpResponse = routes.HttpResponse;

/// The app's tools, resources and prompts, its skills beside its
/// resources, and its extensions' methods.
pub fn Core(comptime App: type, comptime spec: anytype) type {
    const declared = Declared(App, spec);
    const settings = declared.settings;
    const tools = declared.tools;
    const resources = declared.resources;
    const prompts = declared.prompts;
    const tool_names = declared.tool_names;
    const resource_names = declared.resource_names;
    const prompt_names = declared.prompt_names;
    const tool_modes = declared.tool_modes;
    const mount_spec = declared.mount_spec;
    const mount_names = declared.mount_names;
    const Children = declared.Children;
    const has_tasks = declared.has_tasks;
    const middleware_fields = declared.middleware_fields;
    const MiddlewarePointers = declared.MiddlewarePointers;
    const Chain = declared.Chain;
    const authorizer_names = declared.authorizer_names;
    const route_spec = declared.route_spec;
    const route_names = declared.route_names;
    const tool_list = declared.tool_list;
    const skill_list = declared.skill_list;
    const has_skills = declared.has_skills;
    const custom_extensions = declared.custom_extensions;
    const ResourceKind = declared.ResourceKind;
    const resource_kinds = declared.resource_kinds;
    const prompt_list = declared.prompt_list;

    return struct {
        const Self = @This();

        const Op = middleware.Op;

        /// For `.mount` of another server.
        pub const AppType = App;
        pub const uses_tasks = has_tasks;
        pub const masks_errors = settings.mask_error_details;

        app: *App,
        /// Held while a method of a `.serial` server runs.
        turn: if (settings.serial) Io.Mutex else void = if (settings.serial) .init else {},
        skills: if (has_skills) skills.Catalog else void,
        /// Set on the server the client talks to, not on a mounted one.
        tasks: ?*mcp.tasks.Manager = null,
        /// Holds what is below.
        arena: std.heap.ArenaAllocator,
        io: Io,
        news: providers.News,
        here: providers.Here,
        shown: Shown,
        authorizers: [authorizer_names.len]*const middleware.Authorize,
        children: Children,
        mounted: Mounted,
        visibility: transforms.Visibility,
        /// What is served beside the app's own.
        sources: std.ArrayList(Provider) = .empty,
        /// `Server.addTransform`, in order; `visibility` comes after them.
        changes: std.ArrayList(Transform) = .empty,

        pub const InitError = skills.Catalog.AddDirError || error{MountCycle};

        /// Initializes in place: `h` must not move afterwards.
        pub fn init(h: *Self, io: Io, gpa: Allocator, app: *App) Self.InitError!void {
            h.* = .{
                .app = app,
                .skills = if (has_skills) .init(gpa, .{
                    .ttl_ms = settings.cache_ttl_ms,
                    .cache_scope = settings.cache_scope,
                    .directory_read = settings.skill_options.directory_read,
                }) else {},
                .arena = .init(gpa),
                .io = io,
                .news = .{ .gpa = gpa },
                .here = .{ .news = &h.news, .shown = .of(&h.shown), .authorizers = &h.authorizers },
                .shown = .{ .core = h },
                .authorizers = undefined,
                .children = undefined,
                .mounted = .{ .core = h },
                .visibility = .init(gpa),
            };
            inline for (authorizer_names, &h.authorizers) |name, *guard| guard.* = &@field(app, name);
            errdefer h.deinitSelf();
            if (has_skills) {
                for (skill_list) |skill| try h.skills.add(skill.source());
                for (settings.skill_dirs) |dir| _ = try h.skills.addRoot(io, Io.Dir.cwd(), dir);
            }
            try h.visibility.add(io, settings.visibility);
            h.news.generationFn = generationOf;

            var started: usize = 0;
            errdefer inline for (@typeInfo(Children).@"struct".field_types, 0..) |Child, i| {
                if (Child != void and i < started) h.children[i].deinit();
            };
            errdefer h.unfollow();
            inline for (mount_names, @typeInfo(Children).@"struct".field_types, 0..) |name, Child, i| {
                const given = @field(mount_spec, name);
                const field = if (@typeInfo(@FieldType(App, name)) == .pointer) @field(app, name) else &@field(app, name);
                const options = comptime options_mod.mountOf(given);
                if (Child == void) {
                    started = i + 1;
                    try h.attach(.of(field), options);
                } else {
                    if (settings.mask_error_details and !Child.masks_errors)
                        log.warn("{s} masks error details but the server mounted as {s} does not, so its errors reach clients in full", .{ settings.name, name });
                    try h.children[i].init(io, gpa, field);
                    started = i + 1;
                    try h.attach(.of(&h.children[i].mounted), options);
                }
            }
        }

        pub fn deinit(h: *Self) void {
            h.unfollow();
            inline for (@typeInfo(Children).@"struct".field_types, 0..) |Child, i| {
                if (Child != void) h.children[i].deinit();
            }
            h.deinitSelf();
        }

        fn unfollow(h: *Self) void {
            for (h.sources.items) |source| if (source.news()) |news| news.unfollow(h.io, &h.news);
        }

        fn deinitSelf(h: *Self) void {
            h.visibility.deinit();
            h.news.deinit();
            h.arena.deinit();
            if (has_skills) h.skills.deinit();
        }

        pub fn attach(h: *Self, source: Provider, options: MountOptions) (Allocator.Error || error{MountCycle})!void {
            const inner = source.news();
            if (inner) |news| if (h.news.within(h.io, news)) return error.MountCycle;
            const a = h.arena.allocator();
            var layers: std.ArrayList(Transform) = .empty;
            try layers.appendSlice(a, options.transforms);
            if (options.tool_names.len > 0) {
                const names = try a.alloc(transforms.Rename.Pair, options.tool_names.len);
                for (options.tool_names, names) |given, *own| own.* = .{ .from = try a.dupe(u8, given.from), .to = try a.dupe(u8, given.to) };
                const rename = try a.create(transforms.Rename);
                rename.* = .{ .names = names };
                try layers.append(a, .of(rename));
            }
            if (options.namespace) |prefix| if (prefix.len > 0) {
                const namespace = try a.create(transforms.Namespace);
                namespace.* = .{ .prefix = try a.dupe(u8, prefix) };
                try layers.append(a, .of(namespace));
            };
            const layered = try a.create(providers.Layered);
            layered.* = .{ .inner = source, .transforms = layers.items };
            try h.sources.ensureUnusedCapacity(a, 1);
            if (inner) |news| try news.follow(h.io, &h.news);
            h.sources.appendAssumeCapacity(if (layers.items.len == 0) source else .of(layered));
            _ = h.news.changes.fetchAdd(1, .release);
        }

        fn generationOf(news: *providers.News) u64 {
            const h: *Self = @alignCast(@fieldParentPtr("news", news));
            var sum = h.news.changes.load(.acquire) +% h.visibility.generation();
            for (h.sources.items) |source| sum +%= source.generation();
            for (h.changes.items) |change| sum +%= change.generation();
            return sum;
        }

        /// Adds rules while serving, and announces every list they may change.
        pub fn show(h: *Self, io: Io, rules: []const transforms.Visibility.Rule) Allocator.Error!void {
            try h.visibility.add(io, rules);
            for ([_]Kind{ .tool, .resource, .prompt }) |kind| {
                for (rules) |rule| {
                    if (rule.of.mayPick(kind) or kind == .resource and rule.of.mayPick(.template)) break;
                } else continue;
                h.news.announce(io, kind);
            }
        }

        pub fn addTransform(h: *Self, transform: Transform) Allocator.Error!void {
            try h.changes.append(h.arena.allocator(), transform);
            _ = h.news.changes.fetchAdd(1, .release);
        }

        pub fn context(h: *Self, req: *mcp.Request) Allocator.Error!*Context {
            return h.begin(.{ .request = req });
        }

        /// The context of whatever the server is asked to do; there is
        /// no other way to one.
        fn begin(h: *Self, what: union(enum) {
            request: *mcp.Request,
            notification: mcp.Notification,
            task: struct { *mcp.tasks.Context, TaskJob },
        }) Allocator.Error!*Context {
            const arena, const io = switch (what) {
                .task => |t| .{ t[0].arena, t[0].io },
                inline else => |message| .{ message.arena, message.io },
            };
            const both = try arena.create(struct { ctx: Context, call: Context.Call });
            both.call = .{
                .hub = switch (what) {
                    .request => |req| req.hub,
                    .notification => h.news.hub,
                    .task => |t| t[1].hub,
                },
                .tasks = if (what == .request) h.tasks else null,
            };
            both.ctx = .{
                .request = if (what == .request) what.request else null,
                .task = if (what == .task) what.task[0] else null,
                .arena = arena,
                .io = io,
                .version = if (what == .request) requestedVersion(what.request) else null,
                .at = .{ .here = &h.here },
                .call = &both.call,
            };
            return &both.ctx;
        }

        fn requestedVersion(req: *const mcp.Request) ?Version {
            const meta = req.meta orelse return null;
            const fastmcp = meta.get("fastmcp") orelse return null;
            if (fastmcp != .object) return null;
            const version = fastmcp.object.get("version") orelse return null;
            return if (version == .string) .parse(version.string) else null;
        }

        /// The app's methods and skills.
        fn ofApp(h: *Self, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
            const table = methodComponents(kind);
            var out: std.ArrayList(Component(kind)) = .empty;
            if (only == null) try out.ensureTotalCapacityPrecise(ctx.arena, table.len);
            for (table) |*item| {
                if (only) |id| if (!try item.answers(ctx.arena, id)) continue;
                const bound = try out.addOne(ctx.arena);
                bound.* = item.*;
                bound.handler.ptr = h;
            }
            if (kind != .resource or !has_skills) return out.items;
            const files = try h.catalog(ctx);
            const SkillFile = struct {
                files: *const skills.Catalog,

                pub fn run(file: *const @This(), c: *Context, params: schema.ReadResourceParams) anyerror!schema.ReadResourceResult {
                    return (try file.files.readResource(c.arena, params.uri)).?;
                }
            };
            const reader = try ctx.arena.create(SkillFile);
            reader.* = .{ .files = files };
            if (only) |uri| {
                if (try files.file(ctx.arena, uri)) |known| try out.append(ctx.arena, .{ .info = known.info, .skill = known.skill, .handler = .of(reader) });
            } else for (try files.resources(ctx.arena)) |resource| {
                const known = (try files.file(ctx.arena, resource.uri)).?;
                try out.append(ctx.arena, .{ .info = resource, .skill = known.skill, .handler = .of(reader) });
            }
            return out.items;
        }

        /// The app's own components and then those of what is mounted,
        /// before this server's transforms. An error of the app's own is
        /// the request's; any other source that fails is left out.
        pub fn gathered(h: *Self, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
            const first = try h.ofApp(kind, ctx, only);
            if (h.sources.items.len == 0) return first;
            var all: std.ArrayList(Component(kind)) = .empty;
            try all.appendSlice(ctx.arena, first);
            for (h.sources.items, 1..) |source, i| {
                try all.appendSlice(ctx.arena, source.listComponents(kind, ctx, only) catch |err| {
                    switch (err) {
                        error.OutOfMemory, error.Canceled => return err,
                        else => {},
                    }
                    log.warn("the " ++ @tagName(kind) ++ "s of provider {d} failed, so they are left out: {s}", .{ i, ctx.errorMessage(err) });
                    ctx.call.trouble = .{};
                    if (ctx.request) |req| req.rejection = null;
                    continue;
                });
            }
            return all.items;
        }

        /// `gathered`, with what the caller does not pass the checks of
        /// marked, as `transformed` takes it. `shows` asks again after
        /// the transforms, which may change what the checks look at.
        const Guarded = struct {
            core: *Self,

            pub fn listComponents(g: Guarded, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
                const found = try ctx.arena.dupe(Component(kind), try g.core.gathered(kind, ctx, only));
                if (!ctx.at.census) for (found) |*item| {
                    if (!try access.allows(item.auth, ctx, .of(item))) item.refused = true;
                };
                return found;
            }
        };

        /// Every component as this server's transforms leave it, whether
        /// the caller is shown it or not. The only way to one, for lists
        /// and requests alike.
        fn everything(h: *Self, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
            const found = try ctx.arena.dupe(Component(kind), try providers.transformed(kind, Guarded{ .core = h }, h.changes.items, ctx, only));
            h.visibility.apply(kind, ctx.io, found);
            return found;
        }

        /// What the app's methods serve, with `handler.ptr` still to be set
        /// to the core.
        pub fn methodComponents(comptime kind: Kind) []const Component(kind) {
            return comptime blk: {
                @setEvalBranchQuota(100_000);
                var table: []const Component(kind) = &.{};
                switch (kind) {
                    .tool => for (tool_names, tool_list, tool_modes) |method, tool, mode| {
                        const options = coerce(ToolOptions, @field(tools, method));
                        table = table ++ &[_]Component(kind){.{ .info = tool, .version = if (options.version) |v| .parse(v) else null, .tags = options.tags, .auth = options.auth, .handler = .{ .ptr = undefined, .runFn = ToolMethod(method, tool.name, mode).run } }};
                    },
                    .resource, .template => for (resource_names, resource_kinds) |method, of| {
                        if ((of == .template) != (kind == .template)) continue;
                        const options = coerce(ResourceOptions, @field(resources, method));
                        const name = options.name orelse method;
                        var told: kind.Info() = if (kind == .resource) .{ .uri = options.uri, .name = name } else .{ .uriTemplate = options.uri, .name = name };
                        told.title = options.title;
                        told.description = options.description;
                        told.mimeType = options.mime_type orelse result.defaultMime(method_mod.Signature(App, method).Result);
                        told.annotations = options.annotations;
                        told.icons = options.icons;
                        told._meta = options.meta;
                        table = table ++ &[_]Component(kind){.{ .info = told, .version = if (options.version) |v| .parse(v) else null, .tags = options.tags, .auth = options.auth, .handler = .{ .ptr = undefined, .runFn = ResourceMethod(method, of).run } }};
                    },
                    .prompt => for (prompt_names, prompt_list) |method, prompt| {
                        const options = coerce(PromptOptions, @field(prompts, method));
                        table = table ++ &[_]Component(kind){.{ .info = prompt, .version = if (options.version) |v| .parse(v) else null, .tags = options.tags, .auth = options.auth, .handler = .{ .ptr = undefined, .runFn = PromptMethod(method, prompt.description).run } }};
                    },
                }
                components.checkKeys(kind, table);
                if (settings.cache_scope == .public) for (table) |item| if (item.auth.len > 0)
                    @compileError(".cache_scope = .public lets one caller's lists be shown to another, which .auth on " ++ item.id() ++ " must not allow");
                break :blk table;
            };
        }

        /// This server as a provider of another: what it lists and runs
        /// goes through its own middleware.
        const Mounted = struct {
            core: *Self,

            pub fn listComponents(m: *const Mounted, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
                var inner = ctx.enter(&m.core.here, ctx.version);
                inner.at.pinned = ctx.at.pinned;
                const found = if (only) |id|
                    (try m.core.answering(kind, &inner, id, null)).shown
                else if (ctx.at.census)
                    try ServeList(kind).serve(m.core, &inner, {})
                else
                    try m.core.through(listOp(kind), ServeList(kind).serve, &inner, {});
                const out = try ctx.arena.dupe(Component(kind), found);
                for (out) |*item| {
                    if (kind == .resource and only != null and item.skill != null and !try m.core.mayRead(&inner, item)) item.skill = null;
                    try m.wrap(kind, ctx.arena, item);
                }
                return out;
            }

            pub fn servesSkills(m: *const Mounted) bool {
                if (has_skills) return true;
                for (m.core.sources.items) |source| if (source.servesSkills()) return true;
                return false;
            }

            pub fn news(m: *const Mounted) ?*providers.News {
                return &m.core.news;
            }

            pub fn generation(m: *const Mounted) u64 {
                return m.core.news.generation();
            }

            pub fn addRoutes(m: *const Mounted, arena: Allocator, out: *std.ArrayList(routes.Route)) Allocator.Error!void {
                inline for (route_names) |method| {
                    const options = comptime coerce(RouteOptions, @field(route_spec, method));
                    try out.append(arena, .{ .options = options, .ptr = m.core, .runFn = RouteMethod(method).run });
                }
                for (m.core.sources.items) |source| try source.addRoutes(arena, out);
            }

            /// Runs `item` by asking the mounted server for it: by the name
            /// it has there, and exactly that version.
            fn wrap(m: *const Mounted, comptime kind: Kind, arena: Allocator, item: *Component(kind)) Allocator.Error!void {
                const Call = struct {
                    core: *Self,
                    id: []const u8,
                    version: ?Version,

                    pub fn run(call: *const @This(), ctx: *Context, given: kind.Params()) anyerror!kind.Reply() {
                        var params = given;
                        switch (kind) {
                            .tool, .prompt => params.name = call.id,
                            .resource => params.uri = call.id,
                            .template => {},
                        }
                        var inner = ctx.enter(&call.core.here, call.version);
                        return switch (kind) {
                            .tool => call.core.through(.call_tool, serveTool, &inner, params),
                            .resource, .template => call.core.through(.read_resource, serveResource, &inner, params),
                            .prompt => call.core.through(.get_prompt, servePrompt, &inner, params),
                        };
                    }
                };
                const call = try arena.create(Call);
                call.* = .{ .core = m.core, .id = item.id(), .version = item.version };
                item.handler = .of(call);
                // The mounted server sees to it.
                item.auth = &.{};
            }
        };

        /// What clients are shown, for `Here`.
        const Shown = struct {
            core: *Self,

            pub fn listComponents(s: *const Shown, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
                const id = only orelse return ServeList(kind).serve(s.core, ctx, {});
                return (try s.core.answering(kind, ctx, id, null)).shown;
            }
        };

        fn shows(ctx: *Context, item: anytype) !bool {
            return ctx.at.census or item.enabled and !item.refused and try access.allows(item.auth, ctx, .of(item));
        }

        fn Found(comptime kind: Kind) type {
            return union(enum) { found: Component(kind), hidden, none };
        }

        /// What a request for `id` finds: the highest version that is shown.
        pub fn find(h: *Self, comptime kind: Kind, ctx: *Context, id: []const u8, spec_: ?Version.Range) anyerror!Found(kind) {
            const answers = try h.answering(kind, ctx, id, spec_);
            if (answers.shown.len > 0) return .{ .found = answers.shown[0] };
            return if (answers.any) .hidden else .none;
        }

        /// Every version of `id` that the caller is shown, the highest
        /// first, each once; with `spec_` only the highest that fits. And
        /// whether there is `any`, shown or not.
        fn answering(h: *Self, comptime kind: Kind, ctx: *Context, id: []const u8, spec_: ?Version.Range) anyerror!struct { any: bool, shown: []const Component(kind) } {
            // Pointers, for `std.mem.sort` keeps 512 items on its stack.
            var fitting: std.ArrayList(*const Component(kind)) = .empty;
            for (try h.everything(kind, ctx, id)) |*item| {
                if (spec_) |s| if (!s.matches(item.version, true)) continue;
                if (try item.answers(ctx.arena, id)) try fitting.append(ctx.arena, item);
            }
            std.mem.sort(*const Component(kind), fitting.items, {}, struct {
                fn higher(_: void, a: *const Component(kind), b: *const Component(kind)) bool {
                    return Version.orderStable(a.version, b.version) == .gt;
                }
            }.higher);

            var shown: std.ArrayList(Component(kind)) = .empty;
            var i: usize = 0;
            while (i < fitting.items.len) {
                const version = fitting.items[i].version;
                var settled = false;
                while (i < fitting.items.len and Version.orderStable(fitting.items[i].version, version) == .eq) : (i += 1) {
                    if (settled) continue;
                    // Of one that is turned off, another source may have
                    // its own. One that is kept from the caller is not
                    // made up for: they must not take another for it.
                    const item = fitting.items[i];
                    if (try shows(ctx, item)) try shown.append(ctx.arena, item.*) else if (!item.refused) continue;
                    settled = true;
                }
                if (spec_ != null) break;
            }
            return .{ .any = fitting.items.len > 0, .shown = shown.items };
        }

        fn listOp(comptime kind: Kind) Op {
            return switch (kind) {
                .tool => .list_tools,
                .resource => .list_resources,
                .template => .list_resource_templates,
                .prompt => .list_prompts,
            };
        }

        fn ServeList(comptime kind: Kind) type {
            return struct {
                fn serve(h: *Self, ctx: *Context, _: void) anyerror![]const Component(kind) {
                    const all = try h.everything(kind, ctx, null);
                    var shown: std.ArrayList(Component(kind)) = try .initCapacity(ctx.arena, all.len);
                    for (all) |*item| if (try shows(ctx, item)) shown.appendAssumeCapacity(item.*);
                    return shown.items;
                }
            };
        }

        /// One page of a list, as clients are told it.
        fn list(h: *Self, comptime kind: Kind, req: *mcp.Request, params: schema.ListParams) !struct { []const kind.Info(), ?[]const u8 } {
            const ctx = try h.context(req);
            const found = h.through(listOp(kind), ServeList(kind).serve, ctx, {}) catch |err| return failure.protocol(req, ctx, "Error listing " ++ @tagName(kind) ++ "s", err);
            return pageOf(kind.Info(), req, try components.listed(kind, req.arena, found), params);
        }

        pub fn pageOf(comptime T: type, req: *mcp.Request, all: []const T, params: schema.ListParams) !struct { []const T, ?[]const u8 } {
            const size = settings.list_page_size orelse return .{ all, null };
            const start = if (params.cursor) |cursor| try components.offsetOf(req.arena, cursor) orelse
                return req.reject(.invalid_params, try std.fmt.allocPrint(req.arena, "Invalid cursor: {s}", .{cursor})) else 0;
            const from = @min(start, all.len);
            const to = @min(from +| size, all.len);
            return .{ all[from..to], if (to < all.len) try components.cursorAt(req.arena, to) else null };
        }

        /// Remembers what was running, for the client's error message.
        /// Of nested servers, the innermost.
        fn blame(ctx: *Context, comptime doing: []const u8, id: []const u8) Allocator.Error!void {
            if (ctx.call.trouble.blame != null) return;
            ctx.call.trouble.blame = .{ .text = try ctx.print("Error " ++ doing ++ " '{s}'", .{id}), .masked = settings.mask_error_details };
        }

        fn noResource(_: *Self, ctx: *Context, uri: []const u8) error{ Rejected, OutOfMemory } {
            const req = ctx.request orelse return error.Rejected;
            const data = try mcp.json_text.valueAlloc(ctx.arena, .{ .uri = uri }, .{});
            return req.rejectWithData(.invalid_params, try ctx.print("Resource not found: '{s}'", .{uri}), .{ .raw = data });
        }

        fn middlewares(h: *Self) MiddlewarePointers {
            var pointers: MiddlewarePointers = undefined;
            inline for (middleware_fields, 0..) |name, i| pointers[i] = &@field(h.app, name);
            return pointers;
        }

        /// Runs `serve` (this server's own answer to `op`) inside the
        /// middleware. What went wrong comes back as it was raised, for
        /// the caller to turn into the client's answer.
        fn through(
            h: *Self,
            comptime op: Op,
            comptime serve: fn (*Self, *Context, middleware.Params(op)) anyerror!middleware.Reply(op),
            ctx: *Context,
            params: middleware.Params(op),
        ) anyerror!middleware.Reply(op) {
            if (Chain.len == 0) return serve(h, ctx, params);
            const Terminal = struct {
                fn run(ptr: *anyopaque, c: *Context, message: middleware.Message) anyerror!middleware.AnyReply {
                    const core: *Self = @ptrCast(@alignCast(ptr));
                    if (message.params != op) return error.MiddlewareParamsMismatch;
                    return @unionInit(middleware.AnyReply, @tagName(op), try serve(core, c, @field(message.params, @tagName(op))));
                }
            };
            const reply = try Chain.run(h.middlewares(), ctx, .{
                .method = comptime op.method(),
                .params = @unionInit(middleware.AnyParams, @tagName(op), params),
            }, .{ .ptr = h, .runFn = Terminal.run });
            return @field(reply, @tagName(op));
        }

        /// Middleware around the requests the methods below do not
        /// answer, and around those that failed before reaching them.
        pub fn intercept(h: *Self, req: *mcp.Request, next: *mcp.Next) !void {
            if (Chain.len == 0) return next.run();
            switch (Op.of(req.method)) {
                .discover => return h.interceptObject(.discover, req, next),
                .other => return h.interceptObject(.other, req, next),
                else => {},
            }
            try next.run();
            // A request the app saw was rejected by it, with a
            // `rejection`; one refused before that has none.
            if (req.rejection != null) return;
            switch (req.answer) {
                .failed => |code| if (code != .invalid_params and code != .header_mismatch) return,
                else => return,
            }
            const Refused = struct {
                fn run(_: *anyopaque, _: *Context, _: middleware.Message) anyerror!middleware.AnyReply {
                    return error.Rejected;
                }
            };
            const ctx = try h.context(req);
            // The answer has been sent, so this only lets them see it.
            _ = Chain.runOuter(h.middlewares(), ctx, .{
                .method = req.method,
                .params = .{ .other = req.params },
            }, .{ .ptr = h, .runFn = Refused.run }) catch {};
        }

        fn interceptObject(h: *Self, comptime op: Op, req: *mcp.Request, next: *mcp.Next) !void {
            const Terminal = struct {
                fn run(ptr: *anyopaque, ctx: *Context, message: middleware.Message) anyerror!middleware.AnyReply {
                    const n: *mcp.Next = @ptrCast(@alignCast(ptr));
                    if (message.params != op) return error.MiddlewareParamsMismatch;
                    const r = ctx.request.?;
                    r.params = @field(message.params, @tagName(op));
                    if (try n.result()) |object| return @unionInit(middleware.AnyReply, @tagName(op), object);
                    switch (r.answer) {
                        .failed => return error.Rejected,
                        .withheld => return error.Canceled,
                        else => return if (op == .other) .{ .other = null } else error.Canceled,
                    }
                }
            };
            const ctx = try h.context(req);
            const reply = Chain.run(h.middlewares(), ctx, .{
                .method = req.method,
                .params = @unionInit(middleware.AnyParams, @tagName(op), req.params),
            }, .{ .ptr = next, .runFn = Terminal.run }) catch |err| {
                if (req.answer != .pending) return;
                return failure.protocol(req, ctx, null, err);
            };
            if (@as(?json.ObjectMap, @field(reply, @tagName(op)))) |object| return next.send(object);
            if (req.answer == .pending) return next.run();
        }

        pub fn onNotification(h: *Self, notification: mcp.Notification) !void {
            if (Chain.len == 0) return;
            const Terminal = struct {
                fn run(_: *anyopaque, _: *Context, _: middleware.Message) anyerror!middleware.AnyReply {
                    return .notification;
                }
            };
            const ctx = try h.begin(.{ .notification = notification });
            _ = try Chain.run(h.middlewares(), ctx, .{
                .method = notification.method,
                .params = .{ .notification = notification.params },
            }, .{ .ptr = h, .runFn = Terminal.run });
        }

        /// The skills this request sees: the fixed ones, plus what
        /// `.load_skills` adds for it.
        pub fn catalog(h: *Self, ctx: *Context) !*const skills.Catalog {
            const name = settings.load_skills orelse return &h.skills;
            for (ctx.call.loaded.items) |loaded| if (loaded.core == @as(*const anyopaque, h)) return loaded.catalog;
            const per_request = try ctx.arena.create(skills.Catalog);
            per_request.* = try h.skills.copy(ctx.arena);
            {
                if (settings.serial) try h.turn.lock(ctx.io);
                defer if (settings.serial) h.turn.unlock(ctx.io);
                try @field(App, name)(h.app, ctx, per_request);
            }
            try ctx.call.loaded.append(ctx.arena, .{ .core = h, .catalog = per_request });
            return per_request;
        }

        /// Whether the caller gets past this server's `middleware.Authorize`.
        pub fn mayRead(h: *Self, ctx: *Context, resource: *const components.Resource) !bool {
            for (h.authorizers) |guard| if (!try access.allows(guard.checks, ctx, .of(resource))) return false;
            return true;
        }

        const published = @import("skills.zig").Skills(Self, declared);
        // The Skills extension's methods (`mcp.skills.extension`).
        pub const listSkills = published.listSkills;
        pub const getSkill = published.getSkill;
        pub const readDirectory = published.readDirectory;

        pub fn ExtensionServe(comptime index: usize) type {
            const ext = custom_extensions[index];
            return struct {
                pub fn serve(h: *Self, req: *mcp.Request) !schema.Json {
                    inline for (ext.methods, ext.app_methods) |wire, method| {
                        if (eql(u8, req.method, wire.name)) return h.inTurn(schema.Json, req, runMethod, .{ h, method, req });
                    }
                    return req.reject(.method_not_found, "Method not found");
                }
            };
        }

        /// The check function of event type `name`: decodes the
        /// subscription's arguments, runs the reader, and lets the
        /// payload's `forSubscription` decide what this subscriber gets.
        pub fn EventCheck(comptime name: []const u8, comptime o: EventOptions) type {
            const T = o.payload;
            const Args = method_mod.EventArgs(T);
            return struct {
                pub fn check(ectx: *events.Context, arguments: ?json.ObjectMap, cursor: ?[]const u8) anyerror!events.Batch {
                    const h: *Self = @ptrCast(@alignCast(ectx.event.state.?));
                    return h.inTurn(events.Batch, ectx.req, read, .{ h, ectx, arguments, cursor });
                }

                fn read(h: *Self, ectx: *events.Context, arguments: ?json.ObjectMap, cursor: ?[]const u8) anyerror!events.Batch {
                    const req = ectx.req;
                    const given: json.Value = .{ .object = arguments orelse .empty };
                    const args = if (Args == void) {
                        if (given.object.count() > 0) return req.reject(.invalid_params, try std.fmt.allocPrint(req.arena, "{s} takes no arguments", .{name}));
                    } else try decode.arguments(Args, req, given, "Invalid arguments for event " ++ name);
                    const Poll = EventPoll(T);
                    if (comptime method_mod.Signature(App, o.read).Args != Poll) @compileError("event reader " ++ o.read ++ " must take a fastmcp.EventPoll(" ++ @typeName(T) ++ ")");
                    const ctx = try h.context(req);
                    const poll: Poll = .{
                        .arguments = args,
                        .cursor = cursor,
                        .max_age_ms = ectx.max_age_ms,
                        .max_events = ectx.max_events,
                    };
                    const batch: EventBatch(T) = h.invoke(o.read, ctx, poll) catch |err| return failure.protocol(req, ctx, null, err);
                    var occurrences: std.ArrayList(events.Occurrence) = .empty;
                    for (batch.events) |event| {
                        const data: T = if (comptime Args != void) T.forSubscription(event.data, args) orelse continue else event.data;
                        if (try result.nonFinite(req.arena, data)) |found| return req.reject(.internal_error, try found.message(req.arena, "Event"));
                        try occurrences.append(req.arena, .{
                            .event_id = event.event_id,
                            .timestamp = event.timestamp,
                            .data = .{ .raw = try mcp.json_text.valueAlloc(req.arena, data, .{}) },
                            .meta = event.meta,
                        });
                    }
                    return .{
                        .events = occurrences.items,
                        .cursor = batch.cursor,
                        .truncated = batch.truncated,
                        .has_more = batch.has_more,
                        .next_poll_ms = batch.next_poll_ms,
                    };
                }
            };
        }

        fn runMethod(h: *Self, comptime method: []const u8, req: *mcp.Request) !schema.Json {
            const sig = method_mod.Signature(App, method);
            const ctx = try h.context(req);
            const params: json.Value = .{ .object = req.params orelse .empty };
            const args = try decode.arguments(sig.Args, req, params, "Invalid params");
            const value = h.invoke(method, ctx, args) catch |err| return failure.protocol(req, ctx, null, err);
            const R = sig.Result;
            if (R == schema.Json) return value;
            if (R == void) return .{ .raw = "{}" };
            if (comptime !zschema.isObject(R)) @compileError("extension method " ++ method ++ " must return a struct, schema.Json or void");
            if (try result.nonFinite(req.arena, value)) |found| return req.reject(.internal_error, try found.message(req.arena, "Result"));
            return .{ .raw = try mcp.json_text.valueAlloc(req.arena, value, .{}) };
        }

        pub fn listTools(h: *Self, req: *mcp.Request, params: schema.ListParams) !schema.ListToolsResult {
            const page, const next = try h.list(.tool, req, params);
            return .{ .tools = page, .nextCursor = next, .ttlMs = settings.cache_ttl_ms, .cacheScope = settings.cache_scope };
        }

        /// The tool itself, whatever middleware hides from the list.
        pub fn getTool(h: *Self, req: *mcp.Request, name: []const u8) !?schema.Tool {
            const ctx = try h.context(req);
            return switch (h.find(.tool, ctx, name, .exactly(ctx.version)) catch |err| return failure.protocol(req, ctx, null, err)) {
                .found => |tool| tool.info,
                .hidden, .none => null,
            };
        }

        pub fn callTool(h: *Self, req: *mcp.Request, params: schema.CallToolParams) !mcp.ToolOutcome {
            const ctx = try h.context(req);
            return h.through(.call_tool, serveTool, ctx, params) catch |err| {
                if (err == error.InputRequired) if (try ctx.inputRequired()) |asked| return .{ .input_required = asked };
                try blame(ctx, "calling tool", params.name);
                return .{ .complete = try failure.tool(req.arena, ctx, err) };
            };
        }

        fn serveTool(h: *Self, ctx: *Context, params: schema.CallToolParams) anyerror!mcp.ToolOutcome {
            return switch (try h.find(.tool, ctx, params.name, .exactly(ctx.version))) {
                .found => |tool| tool.handler.run(ctx, params) catch |err| {
                    try blame(ctx, "calling tool", params.name);
                    return err;
                },
                .hidden, .none => ctx.reject(.invalid_params, try ctx.print("Unknown tool: '{s}'", .{params.name})),
            };
        }

        fn ToolMethod(comptime method: []const u8, comptime name: []const u8, comptime mode: TaskMode) type {
            return struct {
                fn run(ptr: *anyopaque, ctx: *Context, params: schema.CallToolParams) anyerror!mcp.ToolOutcome {
                    const core: *Self = @ptrCast(@alignCast(ptr));
                    return core.inTurn(mcp.ToolOutcome, ctx.request.?, runTool, .{ core, method, name, mode, ctx, params });
                }
            };
        }

        /// A tool call: run here, or (`ToolOptions.task`, for a client
        /// that declared the tasks extension) started as a background
        /// task once its arguments check out.
        fn runTool(
            h: *Self,
            comptime method: []const u8,
            comptime name: []const u8,
            comptime mode: TaskMode,
            ctx: *Context,
            params: schema.CallToolParams,
        ) anyerror!mcp.ToolOutcome {
            const sig = method_mod.Signature(App, method);
            const req = ctx.request.?;
            var arguments = params.arguments orelse json.Value{ .object = .empty };
            if (!settings.strict_input_validation) arguments = try arguments_mod.forType(sig.Args, req.arena, arguments);
            if (try decode.problem(sig.Args, req, arguments)) |problem| {
                try ctx.invalidArguments(.{ .tool = name, .path = problem.path, .message = problem.message });
                return error.InvalidArguments;
            }
            // Arguments the schema check let through but that do not
            // decode are a tool execution error, as the spec has it for
            // invalid arguments: the model can read and retry.
            const args = decode.arguments(sig.Args, req, arguments, "") catch |err| switch (err) {
                error.OutOfMemory => |e| return e,
                error.Rejected => {
                    req.rejection = null;
                    ctx.call.trouble.failure = "Invalid arguments for tool " ++ name ++ ": arguments do not match the tool's input schema";
                    return error.InvalidArguments;
                },
            };
            if (mode != .forbidden) {
                if (ctx.call.tasks) |manager| if (mcp.tasks.declared(req.client_capabilities)) {
                    const job: TaskJob = .{ .core = h, .hub = req.hub };
                    return manager.start(req, params, .required, TaskRun(method, name).run, job);
                };
                if (mode == .required) return req.rejectWithData(.missing_required_client_capability, "Missing required client capability", .{ .raw = mcp.tasks.required_capability_data });
            }
            const limit = comptime coerce(ToolOptions, @field(tools, method)).timeout_ms;
            const value = (if (limit) |ms| h.invokeWithin(method, name, ms, ctx, args) else h.invoke(method, ctx, args)) catch |err| {
                // An answer like any other to the middleware, not a failure.
                if (err == error.InputRequired) if (try ctx.inputRequired()) |asked| return .{ .input_required = asked };
                return err;
            };
            return switch (try result.tool(sig.Result, req.arena, value)) {
                inline else => |r, tag| @unionInit(mcp.ToolOutcome, @tagName(tag), r),
            };
        }

        /// What a background task needs of the server: copied into the
        /// task, so it must outlive it (the server does, until `deinit`
        /// waits for every task).
        const TaskJob = struct {
            core: *Self,
            hub: ?*mcp.hub.Hub,
        };

        /// Tool `method` as a background task: the arguments were
        /// checked when the call came in; its errors end the task as
        /// they would end a call (an `isError` result), except
        /// `ctx.reject`, which fails it.
        fn TaskRun(comptime method: []const u8, comptime name: []const u8) type {
            return struct {
                fn run(job: TaskJob, task: *mcp.tasks.Context) !schema.CallToolResult {
                    const sig = method_mod.Signature(App, method);
                    const ctx = try job.core.begin(.{ .task = .{ task, job } });
                    var arguments = task.params.arguments orelse json.Value{ .object = .empty };
                    if (!settings.strict_input_validation) arguments = try arguments_mod.forType(sig.Args, task.arena, arguments);
                    const args: sig.Args = if (@typeInfo(sig.Args).@"struct".field_names.len == 0) .{} else mcp.json_decode.fromValue(
                        sig.Args,
                        task.arena,
                        try decode.withNulls(sig.Args, task.arena, arguments),
                        .{ .ignore_unknown_fields = true },
                    ) catch |err| switch (err) {
                        error.OutOfMemory => |e| return e,
                        else => return task.reject(.invalid_params, "Invalid arguments for tool " ++ name),
                    };
                    const value = job.core.invoke(method, ctx, args) catch |err| {
                        const e: anyerror = err;
                        if (e == error.InputRequired) return task.reject(.internal_error, "a background task asks with ctx.elicit, which waits; it cannot stop for input");
                        try blame(ctx, "calling tool", name);
                        return failure.tool(task.arena, ctx, e);
                    };
                    return switch (try result.tool(sig.Result, task.arena, value)) {
                        .complete => |c| c,
                        .input_required => task.reject(.internal_error, "a background task cannot answer input_required"),
                    };
                }
            };
        }

        /// `invoke` for a tool with `ToolOptions.timeout_ms`.
        fn invokeWithin(h: *Self, comptime method: []const u8, comptime name: []const u8, comptime limit_ms: u64, ctx: *Context, args: method_mod.Signature(App, method).Args) anyerror!method_mod.Signature(App, method).Result {
            const Race = union(enum) { done: anyerror!method_mod.Signature(App, method).Result, late: Io.Cancelable!void };
            const Call = struct {
                fn run(core: *Self, c: *Context, a: method_mod.Signature(App, method).Args) anyerror!method_mod.Signature(App, method).Result {
                    return core.invoke(method, c, a);
                }
            };
            // A retry starts afresh.
            ctx.call.late.store(false, .release);
            ctx.call.trouble = .{};
            const limit: Io.Duration = .fromMilliseconds(limit_ms);
            var buffer: [2]Race = undefined;
            var race: Io.Select(Race) = .init(ctx.io, &buffer);
            defer race.cancelDiscard();
            try race.concurrent(.late, Io.sleep, .{ ctx.io, limit, .awake });
            try race.concurrent(.done, Call.run, .{ h, ctx, args });
            switch (try race.await()) {
                .done => |value| return value,
                .late => |slept| try slept,
            }
            ctx.call.late.store(true, .release);
            race.cancelDiscard();
            log.warn("tool {s} timed out after {d} ms", .{ name, limit_ms });
            ctx.call.trouble = .{ .overdue = comptime std.fmt.comptimePrint("Tool '{s}' execution timed out after {d}s", .{ name, @as(f64, @floatFromInt(limit_ms)) / 1000 }) };
            return error.Timeout;
        }

        fn RouteMethod(comptime method: []const u8) type {
            return struct {
                fn run(ptr: *anyopaque, request: *HttpRequest) anyerror!HttpResponse {
                    const core: *Self = @ptrCast(@alignCast(ptr));
                    return core.inTurn(HttpResponse, request, respond, .{ core, request });
                }

                fn respond(core: *Self, request: *HttpRequest) anyerror!HttpResponse {
                    const f = @field(App, method);
                    var call: std.meta.ArgsTuple(@TypeOf(f)) = undefined;
                    inline for (@typeInfo(@TypeOf(f)).@"fn".param_types, 0..) |P, i| {
                        call[i] = switch (P.?) {
                            *App, *const App => core.app,
                            *HttpRequest => request,
                            else => comptime unreachable,
                        };
                    }
                    return @call(.auto, f, call);
                }
            };
        }

        pub fn complete(h: *Self, req: *mcp.Request, params: schema.CompleteParams) !schema.CompleteResult {
            const method = settings.completion orelse return req.reject(.method_not_found, "Method not found");
            const invalid = "Invalid params";
            if (params.ref != .object) return req.reject(.invalid_params, invalid);
            const of = params.ref.object.get("type") orelse .null;
            if (of != .string) return req.reject(.invalid_params, invalid);
            const prompt = eql(u8, of.string, "ref/prompt");
            if (!prompt and !eql(u8, of.string, "ref/resource")) return req.reject(.invalid_params, invalid);
            const id = params.ref.object.get(if (prompt) "name" else "uri") orelse .null;
            if (id != .string) return req.reject(.invalid_params, invalid);

            const ctx = try h.context(req);
            const none: schema.CompleteResult = .{ .completion = .{ .values = &.{} } };
            const seen = if (prompt) try h.find(.prompt, ctx, id.string, null) == .found else try h.seesTemplate(ctx, id.string);
            if (!seen) return none;

            return h.inTurn(schema.CompleteResult, req, suggest, .{ h, method, ctx, prompt, id.string, params });
        }

        fn suggest(h: *Self, comptime method: []const u8, ctx: *Context, prompt: bool, id: []const u8, params: schema.CompleteParams) anyerror!schema.CompleteResult {
            const req = ctx.request.?;
            const none: schema.CompleteResult = .{ .completion = .{ .values = &.{} } };
            const chosen = if (params.context) |c| c.arguments else null;
            const answer = h.invoke(method, ctx, .{
                .of = if (prompt) .{ .prompt = id } else .{ .resource = id },
                .argument = params.argument.name,
                .value = params.argument.value,
                .chosen = if (chosen) |c| if (c == .object) c.object else null else null,
            }) catch |err| switch (@as(anyerror, err)) {
                error.OutOfMemory, error.Rejected => |e| return e,
                else => |e| {
                    log.warn("completing {s} failed: {s}", .{ params.argument.name, ctx.errorMessage(e) });
                    return req.reject(.internal_error, "Internal server error");
                },
            };
            const given: Completion = completionOf(answer) orelse return none;
            const cut = given.values.len > Completion.max_values;
            return .{ .completion = .{
                .values = given.values[0..@min(given.values.len, Completion.max_values)],
                .total = given.total orelse if (cut) given.values.len else null,
                .hasMore = if (cut) true else given.has_more,
            } };
        }

        fn completionOf(answer: anytype) ?Completion {
            return switch (@TypeOf(answer)) {
                Completion => answer,
                []const []const u8, [][]const u8 => .{ .values = answer },
                ?Completion, ?[]const []const u8, ?[][]const u8 => completionOf(answer orelse return null),
                else => |T| @compileError(".completion must return []const []const u8 or a fastmcp.Completion, not " ++ @typeName(T)),
            };
        }

        /// Whether clients are shown template `id`, or one that `id` fits.
        fn seesTemplate(h: *Self, ctx: *Context, id: []const u8) anyerror!bool {
            for (try ServeList(.template).serve(h, ctx, {})) |t| if (eql(u8, t.id(), id)) return true;
            return try h.find(.template, ctx, id, null) == .found;
        }

        pub fn listResources(h: *Self, req: *mcp.Request, params: schema.ListParams) !schema.ListResourcesResult {
            const page, const next = try h.list(.resource, req, params);
            return .{ .resources = page, .nextCursor = next, .ttlMs = settings.cache_ttl_ms, .cacheScope = settings.cache_scope };
        }

        pub fn listResourceTemplates(h: *Self, req: *mcp.Request, params: schema.ListParams) !schema.ListResourceTemplatesResult {
            const page, const next = try h.list(.template, req, params);
            return .{ .resourceTemplates = page, .nextCursor = next, .ttlMs = settings.cache_ttl_ms, .cacheScope = settings.cache_scope };
        }

        pub fn readResource(h: *Self, req: *mcp.Request, params: schema.ReadResourceParams) !schema.ReadResourceResult {
            const ctx = try h.context(req);
            return h.through(.read_resource, serveResource, ctx, params) catch |err| return failure.protocol(req, ctx, "Error reading resource", err);
        }

        fn serveResource(h: *Self, ctx: *Context, params: schema.ReadResourceParams) anyerror!schema.ReadResourceResult {
            const handler = switch (try h.find(.resource, ctx, params.uri, .exactly(ctx.version))) {
                .found => |resource| resource.handler,
                // A template that fits must not answer for what is hidden.
                .hidden => return h.noResource(ctx, params.uri),
                .none => switch (try h.find(.template, ctx, params.uri, .exactly(ctx.version))) {
                    .found => |template| components.Handler(.resource){ .ptr = template.handler.ptr, .runFn = template.handler.runFn },
                    .hidden, .none => return h.noResource(ctx, params.uri),
                },
            };
            return handler.run(ctx, params) catch |err| {
                try blame(ctx, "reading resource", params.uri);
                return err;
            };
        }

        fn ResourceMethod(comptime method: []const u8, comptime of: ResourceKind) type {
            return struct {
                fn run(ptr: *anyopaque, ctx: *Context, params: schema.ReadResourceParams) anyerror!schema.ReadResourceResult {
                    const core: *Self = @ptrCast(@alignCast(ptr));
                    if (of == .fixed) return core.inTurn(schema.ReadResourceResult, ctx.request.?, runResource, .{ core, method, ctx, params.uri, .{} });
                    const template = coerce(ResourceOptions, @field(resources, method)).uri;
                    const matched = try components.matchTemplate(ctx.arena, template, params.uri) orelse return core.noResource(ctx, params.uri);
                    return core.inTurn(schema.ReadResourceResult, ctx.request.?, runResource, .{ core, method, ctx, params.uri, matched });
                }
            };
        }

        fn runResource(h: *Self, comptime method: []const u8, ctx: *Context, uri: []const u8, matched: anytype) anyerror!schema.ReadResourceResult {
            const sig = method_mod.Signature(App, method);
            const options = coerce(ResourceOptions, @field(resources, method));
            const req = ctx.request.?;
            var args: sig.Args = undefined;
            if (@TypeOf(matched) == mcp.uri_template.Match) {
                var object: json.ObjectMap = .empty;
                for (matched.bindings) |b| switch (b.value) {
                    .string => |s| try object.put(req.arena, b.name, .{ .string = s }),
                    else => {},
                };
                args = try decode.arguments(sig.Args, req, .{ .object = object }, "the URI does not fit the resource's arguments");
            } else args = .{};
            const value = try h.invoke(method, ctx, args);
            const R = sig.Result;
            if (R == schema.ReadResourceResult) return value;
            const mime = options.mime_type orelse result.defaultMime(R);
            if (comptime !result.isString(R)) if (try result.nonFinite(req.arena, value)) |found|
                return req.reject(.internal_error, try found.message(req.arena, "Resource"));
            const text = if (comptime result.isString(R)) value else try mcp.json_text.valueAlloc(req.arena, value, .{});
            return .{ .contents = try req.arena.dupe(schema.ResourceContents, &.{.{ .text = .{
                .uri = uri,
                .mimeType = mime,
                .text = text,
            } }}) };
        }

        pub fn listPrompts(h: *Self, req: *mcp.Request, params: schema.ListParams) !schema.ListPromptsResult {
            const page, const next = try h.list(.prompt, req, params);
            return .{ .prompts = page, .nextCursor = next, .ttlMs = settings.cache_ttl_ms, .cacheScope = settings.cache_scope };
        }

        pub fn getPrompt(h: *Self, req: *mcp.Request, params: schema.GetPromptParams) !schema.GetPromptResult {
            const ctx = try h.context(req);
            return h.through(.get_prompt, servePrompt, ctx, params) catch |err| return failure.protocol(req, ctx, "Error rendering prompt", err);
        }

        fn servePrompt(h: *Self, ctx: *Context, params: schema.GetPromptParams) anyerror!schema.GetPromptResult {
            return switch (try h.find(.prompt, ctx, params.name, .exactly(ctx.version))) {
                .found => |prompt| prompt.handler.run(ctx, params) catch |err| {
                    try blame(ctx, "rendering prompt", params.name);
                    return err;
                },
                .hidden, .none => ctx.reject(.invalid_params, try ctx.print("Unknown prompt: '{s}'", .{params.name})),
            };
        }

        fn PromptMethod(comptime method: []const u8, comptime description: ?[]const u8) type {
            return struct {
                fn run(ptr: *anyopaque, ctx: *Context, params: schema.GetPromptParams) anyerror!schema.GetPromptResult {
                    const core: *Self = @ptrCast(@alignCast(ptr));
                    return core.inTurn(schema.GetPromptResult, ctx.request.?, render, .{ core, ctx, params });
                }

                fn render(core: *Self, ctx: *Context, params: schema.GetPromptParams) anyerror!schema.GetPromptResult {
                    const sig = method_mod.Signature(App, method);
                    const req = ctx.request.?;
                    if (try decode.missingArguments(sig.Args, ctx.arena, params.arguments)) |names|
                        return req.reject(.invalid_params, try ctx.print("Missing required arguments: {s}", .{names}));
                    const args = try decode.arguments(sig.Args, req, params.arguments, "arguments do not match the prompt");
                    const value = try core.invoke(method, ctx, args);
                    const R = sig.Result;
                    if (R == schema.GetPromptResult) return value;
                    if (R == []const schema.PromptMessage) return .{ .description = description, .messages = value };
                    if (comptime !result.isString(R)) @compileError("prompt " ++ method ++ " must return a string, []const schema.PromptMessage or schema.GetPromptResult");
                    return .{
                        .description = description,
                        .messages = try ctx.arena.dupe(schema.PromptMessage, &.{.{ .role = .user, .content = .fromText(value) }}),
                    };
                }
            };
        }

        /// `f(args...)`, which runs one of the app's methods to answer `req`
        /// (a `*mcp.Request` or a `*HttpRequest`). On a `.serial` server it
        /// waits until no other does, and what it gives is copied to the
        /// request's arena, since it may point at what the next one changes.
        fn inTurn(h: *Self, comptime Reply: type, req: anytype, comptime f: anytype, args: anytype) anyerror!Reply {
            if (!settings.serial) return @call(.auto, f, args);
            try h.turn.lock(req.io);
            defer h.turn.unlock(req.io);
            // The client may have given up in the meantime.
            if (@TypeOf(req) == *mcp.Request and req.cancelled()) return error.Canceled;
            return components.copy(Reply, req.arena, try @call(.auto, f, args));
        }

        /// Calls method `method` of the app with whichever of the app,
        /// the context and the arguments it takes.
        fn invoke(h: *Self, comptime method: []const u8, ctx: *Context, args: method_mod.Signature(App, method).Args) anyerror!method_mod.Signature(App, method).Result {
            const f = @field(App, method);
            const F = @TypeOf(f);
            var call: std.meta.ArgsTuple(F) = undefined;
            inline for (@typeInfo(F).@"fn".param_types, 0..) |P, i| {
                switch (comptime method_mod.role(App, P.?)) {
                    .app => call[i] = h.app,
                    .context => call[i] = ctx,
                    .args => call[i] = args,
                }
            }
            return @call(.auto, f, call);
        }
    };
}

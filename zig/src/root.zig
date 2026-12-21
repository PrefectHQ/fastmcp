//! fastmcp: the ergonomic layer over `mcp`, in the spirit of python's
//! FastMCP. Tools, resources and prompts are plain methods on your own
//! struct; their schemas come from the parameter and return types.
//!
//! ```zig
//! const Notes = struct {
//!     pub fn add(_: *Notes, args: struct { a: i64, b: i64 }) i64 {
//!         return args.a + args.b;
//!     }
//! };
//!
//! const Server = fastmcp.Server(Notes, .{
//!     .name = "notes",
//!     .version = "0.1.0",
//!     .tools = .{ .add = .{ .description = "Add two integers." } },
//! });
//!
//! pub fn main(init: std.process.Init) !void {
//!     var notes: Notes = .{};
//!     try Server.run(&notes, init, .{});
//! }
//! ```
//!
//! Each entry of `.tools`, `.resources` and `.prompts` names a `pub` method
//! of the app. A method takes, in any order and each optional, the app
//! (`*App`), the request context (`*fastmcp.Context`) and one argument
//! struct, whose fields are the tool's (or template's, or prompt's)
//! arguments. See `Server` for what each may return.

const std = @import("std");
/// The slim layer underneath, for anything fastmcp does not wrap.
pub const mcp = @import("mcp");
const zschema = @import("zschema");
/// Event payloads are what the server sends, every field every time, so all
/// are required, as pydantic has a model without defaults. They describe
/// output, so neither closing the object nor an integer's type bounds tell a
/// subscriber anything.
const payload_options: zschema.Options = .{ .required = .all, .closed = false, .int_bounds = .none, .property_annotations = true };
/// An Agent Skill as a value (see `skill.zig`).
pub const Skill = @import("skill.zig").Skill;
/// The skill catalog behind `.skills`, `.skill_dirs` and `.load_skills`.
pub const skills = @import("catalog.zig");
/// The events extension behind `.events`, for servers and clients.
pub const events = @import("events.zig");

/// Code that runs around every message (`.middleware`).
pub const middleware = @import("middleware.zig");
/// Tools, resources, resource templates and prompts as values, as lists in
/// middleware, providers and transforms have them.
pub const components = @import("components.zig");
pub const Tool = components.Tool;
pub const Resource = components.Resource;
pub const Template = components.Template;
pub const Prompt = components.Prompt;
const providers = @import("provider.zig");
/// A source of components beside the app's own methods (`.mount`).
pub const Provider = providers.Provider;
/// Changes what a provider or a server shows.
pub const Transform = providers.Transform;
/// The transforms fastmcp ships.
pub const transforms = @import("transforms.zig");
const routes = @import("routes.zig");
/// Plain HTTP endpoints beside the MCP one (`.routes`).
pub const RouteOptions = routes.RouteOptions;
pub const HttpRequest = routes.HttpRequest;
pub const HttpResponse = routes.HttpResponse;
/// Where what outlives a request is kept, such as cached responses.
pub const Store = @import("store.zig").Store;
pub const MemoryStore = @import("store.zig").Memory;
/// Checks of bearer tokens, for `RunOptions.auth`.
pub const auth = @import("auth.zig");
/// A condition on who may use a component (`.auth`, `middleware.Authorize`).
pub const Check = access.Check;
pub const Subject = access.Subject;
/// Components added and removed while the server runs.
pub const Registry = @import("registry.zig").Registry;
/// The options of `Server` that do not name the app's methods or fields.
pub const Settings = options_mod.Settings;
pub const SkillOptions = options_mod.SkillOptions;
/// Component versions: their order, and ranges of them.
pub const Version = @import("Version.zig");
const arguments_mod = @import("arguments.zig");
const options_mod = @import("options.zig");
const coerce = options_mod.coerce;
const access = @import("access.zig");
/// What a component is, for providers and transforms of every kind.
pub const Kind = components.Kind;
/// What tells one component from another.
pub const Key = components.Key;
const Component = components.Component;

pub const Context = @import("Context.zig");
const decode = @import("decode.zig");
const failure = @import("failure.zig");
const method_mod = @import("method.zig");
const result = @import("result.zig");
pub const ToolOptions = options_mod.ToolOptions;
pub const TaskMode = options_mod.TaskMode;
pub const ResourceOptions = options_mod.ResourceOptions;
pub const PromptOptions = options_mod.PromptOptions;
pub const CompletionRequest = options_mod.CompletionRequest;
pub const Completion = options_mod.Completion;
pub const MountOptions = options_mod.MountOptions;
pub const EventOptions = options_mod.EventOptions;
pub const EventPoll = options_mod.EventPoll;
pub const EventBatch = options_mod.EventBatch;
pub const Event = options_mod.Event;
pub const ExtensionMethod = options_mod.ExtensionMethod;
pub const RunOptions = options_mod.RunOptions;
const schema = mcp.schema;
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const log = std.log.scoped(.fastmcp);

pub const ToolAnnotations = schema.ToolAnnotations;

/// An MCP server for `App`, described by `spec`:
///
/// - the fields of `Settings`; `.name` and `.version` are required
/// - `.tools`: method name → `ToolOptions`. A tool may return `void`,
///   `[]const schema.Content`, `schema.CallToolResult`
///   or `schema.Outcome(schema.CallToolResult)` as they are, or any other
///   serializable value, which becomes `structuredContent` with a derived
///   `outputSchema` (non-objects are wrapped as `{"result": ...}`). Errors
///   become `isError` results: `ctx.fail`'s message, or the error's name.
///   Out of memory and `ctx.reject` stay protocol errors.
/// - `.resources`: method name → `ResourceOptions`. Returns a string, a
///   serializable value (as JSON) or `schema.ReadResourceResult`.
/// - `.prompts`: method name → `PromptOptions`. Its argument struct's
///   fields must be strings (optional ones are optional arguments). Returns
///   a string (one user message), `[]const schema.PromptMessage` or
///   `schema.GetPromptResult`.
/// - `.skills`: `Skill` values (`&.{ Skill.fromFiles(...), Skill.define(...) }`),
///   served through the Skills extension (SEP-2640) as `skill://` resources
///   beside the app's. `init` refuses a skill whose frontmatter breaks the
///   rules or whose `name` is not the last segment of its path.
/// - `.extensions`: extension id → `.{ .settings = <comptime value>,
///   .methods = .{ .@"vendor/method" = ExtensionMethod or "appMethod" } }`.
///   Each is advertised in `server/discover`; each method is served by an
///   app method taking (like a tool) the app, the context and an argument
///   struct decoded from the params, and returning a struct (the result
///   object), `schema.Json` or `void`. Bad params are `-32602`; `ctx.fail`
///   and other errors are JSON-RPC errors, as for resources. `.{}` only
///   advertises.
/// - `.routes`: method name → `RouteOptions`: plain HTTP endpoints beside
///   `/mcp`, as python FastMCP's `custom_route`, for `run` and `router`. The
///   method takes the app and a `*HttpRequest` and returns an
///   `HttpResponse`. A mounted server's routes are served too, after the
///   app's own.
/// - `.events`: event name → `EventOptions`, served through the events
///   extension (SEP-3415) with poll delivery, from readers: the server
///   keeps no state, every `events/poll` runs the reader with the client's
///   cursor (python FastMCP's `@events.reader`). A reader's errors are
///   JSON-RPC errors (`ctx.reject(fastmcp.events.codes.forbidden, ...)` for a
///   revoked caller).
/// - `.middleware`: the names of the app's fields that are middleware
///   (`fastmcp.middleware`), outermost first: `.{ "timing", "limits" }`.
///   Results are then no longer checked against their output schema, since
///   middleware may change either.
/// - `.mount`: what else this server serves, as python FastMCP's `mount`
///   and `add_provider`: field of the app → `.{ .server = fastmcp.Server(...),
///   .namespace = "...", .tool_names = .{ .old = "new" } }`. With `.server`
///   the field is that server's app (or a pointer to it), and every list and
///   call goes through the mounted server's own middleware. Without, the
///   field is a `fastmcp.Provider` or has the methods of one. The app's own
///   components come first, then these in order; of one name, the highest
///   version answers. A mounted server's tools may run as background tasks,
///   but its events and extension methods stay its own.
pub fn Server(comptime App: type, comptime spec: anytype) type {
    const settings = Settings.of(spec);
    const tools = options_mod.keyed(spec, .tools);
    const resources = options_mod.keyed(spec, .resources);
    const prompts = options_mod.keyed(spec, .prompts);
    const tool_names = @typeInfo(@TypeOf(tools)).@"struct".field_names;
    const resource_names = @typeInfo(@TypeOf(resources)).@"struct".field_names;
    const prompt_names = @typeInfo(@TypeOf(prompts)).@"struct".field_names;

    const tool_modes = comptime blk: {
        var modes: [tool_names.len]TaskMode = undefined;
        for (tool_names, &modes) |method, *mode| mode.* = coerce(ToolOptions, @field(tools, method)).task;
        const final = modes;
        break :blk final;
    };
    const mount_spec = options_mod.keyed(spec, .mount);
    const mount_names = @typeInfo(@TypeOf(mount_spec)).@"struct".field_names;
    const Children = ChildrenOf(App, mount_spec);

    const has_tasks = for (tool_modes) |mode| {
        if (mode != .forbidden) break true;
    } else for (@typeInfo(Children).@"struct".field_types) |Child| {
        if (Child != void and Child.uses_tasks) break true;
    } else false;
    if (settings.list_page_size == 0) @compileError(".list_page_size must be at least 1");

    const middleware_fields = options_mod.keyed(spec, .middleware);
    const MiddlewarePointers = MiddlewareOf(App, middleware_fields);
    const Chain = middleware.Chain(MiddlewarePointers);
    const authorizer_names: []const []const u8 = comptime blk: {
        var names: []const []const u8 = &.{};
        for (middleware_fields) |name| if (@FieldType(App, name) == middleware.Authorize) {
            names = names ++ &[_][]const u8{name};
        };
        break :blk names;
    };
    if (settings.cache_scope == .public and authorizer_names.len > 0)
        @compileError(".cache_scope = .public lets one caller's lists be shown to another, which middleware.Authorize must not allow");

    const event_spec = options_mod.keyed(spec, .events);
    const event_names = @typeInfo(@TypeOf(event_spec)).@"struct".field_names;
    const has_events = event_names.len > 0;
    const event_options = comptime blk: {
        var list: [event_names.len]EventOptions = undefined;
        for (event_names, &list) |name, *o| {
            o.* = coerce(EventOptions, @field(event_spec, name));
            if (@typeInfo(o.payload) != .@"struct") @compileError("event " ++ name ++ ": payload must be a struct");
            _ = method_mod.Signature(App, o.read);
        }
        const final = list;
        break :blk final;
    };

    const route_spec = options_mod.keyed(spec, .routes);
    const route_names = @typeInfo(@TypeOf(route_spec)).@"struct".field_names;

    const tool_list = comptime blk: {
        var list: [tool_names.len]schema.Tool = undefined;
        for (tool_names, &list) |method, *tool| {
            const options = coerce(ToolOptions, @field(tools, method));
            const sig = method_mod.Signature(App, method);
            const R = sig.Result;
            tool.* = .{
                .name = options.name orelse method,
                .title = options.title,
                .description = options.description,
                .inputSchema = .{ .raw = zschema.schemaOf(sig.Args, decode.input_options) },
                .outputSchema = if (result.structured(R)) .{ .raw = result.outputSchema(R) } else null,
                .annotations = options.annotations,
                .icons = options.icons,
                ._meta = options.meta,
            };
        }
        const final = list;
        break :blk final;
    };

    const skill_list: []const Skill = options_mod.skillsOf(options_mod.keyed(spec, .skills));
    if (settings.load_skills) |name| comptime method_mod.checkLoader(App, name);
    const has_skills = skill_list.len > 0 or settings.skill_dirs.len > 0 or settings.load_skills != null;

    const extension_spec = options_mod.keyed(spec, .extensions);
    const extension_ids = @typeInfo(@TypeOf(extension_spec)).@"struct".field_names;
    const CustomExtension = struct { id: []const u8, settings: []const u8, methods: []const mcp.Extension.Method, app_methods: []const []const u8 };
    const custom_extensions = comptime blk: {
        var list: [extension_ids.len]CustomExtension = undefined;
        for (extension_ids, &list) |id, *ext| {
            if (!schema.validExtensionIdentifier(id)) @compileError("extension id \"" ++ id ++ "\" is not a vendor-prefix/name identifier");
            if (has_skills and std.mem.eql(u8, id, mcp.skills.extension_id)) @compileError(id ++ " is served from .skills; leave it out of .extensions");
            const entry = @field(extension_spec, id);
            const E = @TypeOf(entry);
            for (@typeInfo(E).@"struct".field_names) |f| if (!std.mem.eql(u8, f, "settings") and !std.mem.eql(u8, f, "methods"))
                @compileError("extension " ++ id ++ ": unknown field " ++ f);
            const methods = if (@hasField(E, "methods")) entry.methods else .{};
            const wire_names = @typeInfo(@TypeOf(methods)).@"struct".field_names;
            var wire: [wire_names.len]mcp.Extension.Method = undefined;
            var app_methods: [wire_names.len][]const u8 = undefined;
            for (wire_names, &wire, &app_methods) |name, *w, *a| {
                const m = @field(methods, name);
                const binding: ExtensionMethod = if (@TypeOf(m) == ExtensionMethod) m else if (@typeInfo(@TypeOf(m)) == .pointer) .{ .method = m } else coerce(ExtensionMethod, m);
                w.* = .{ .name = name, .name_param = binding.name_param };
                a.* = binding.method;
                _ = method_mod.Signature(App, binding.method);
            }
            const final_wire = wire;
            const final_app = app_methods;
            ext.* = .{
                .id = id,
                .settings = zschema.jsonOf(if (@hasField(E, "settings")) entry.settings else .{}),
                .methods = &final_wire,
                .app_methods = &final_app,
            };
        }
        const final = list;
        break :blk final;
    };
    const skills_slot = !@hasField(@TypeOf(extension_spec), mcp.skills.extension_id);
    const extension_count = custom_extensions.len + @intFromBool(has_tasks) + @intFromBool(has_events) + @intFromBool(skills_slot);

    const ResourceKind = enum { fixed, template };
    const resource_kinds = comptime blk: {
        var kinds: [resource_names.len]ResourceKind = undefined;
        for (resource_names, &kinds) |method, *kind| {
            const options = coerce(ResourceOptions, @field(resources, method));
            kind.* = if (mcp.uri_template.isTemplate(options.uri)) .template else .fixed;
        }
        const final = kinds;
        break :blk final;
    };
    const prompt_list = comptime blk: {
        var list: [prompt_names.len]schema.Prompt = undefined;
        for (prompt_names, &list) |method, *prompt| {
            const options = coerce(PromptOptions, @field(prompts, method));
            const Args = method_mod.Signature(App, method).Args;
            const s = @typeInfo(Args).@"struct";
            var arguments: [s.field_names.len]schema.PromptArgument = undefined;
            for (s.field_names, s.field_types, s.field_attrs, &arguments) |name, F, attrs, *arg| {
                if (F != []const u8 and F != ?[]const u8)
                    @compileError("prompt " ++ method ++ ": argument " ++ name ++ " must be []const u8 or ?[]const u8");
                arg.* = .{
                    .name = name,
                    .description = if (@hasDecl(Args, "json_schema") and @hasField(@TypeOf(Args.json_schema), "fields") and @hasField(@TypeOf(Args.json_schema.fields), name) and @hasField(@TypeOf(@field(Args.json_schema.fields, name)), "description")) @field(Args.json_schema.fields, name).description else null,
                    .required = F == []const u8 and attrs.default_value_ptr == null,
                };
            }
            const final_args = arguments;
            prompt.* = .{
                .name = options.name orelse method,
                .title = options.title,
                .description = options.description,
                .arguments = &final_args,
                .icons = options.icons,
                ._meta = options.meta,
            };
        }
        const final = list;
        break :blk final;
    };

    return struct {
        const Self = @This();

        pub const Mcp = mcp.Server(Handler);

        handler: Handler,
        /// `.extensions`, then the tasks extension (when a tool has
        /// `.task`), the events extension and the Skills extension, which
        /// is last so that it can be left out: until a server with skills is
        /// mounted, there may be none.
        extensions: [extension_count]mcp.Extension,
        event_types: [event_names.len]events.EventType,
        event_registry: events.Registry,
        task_store: if (has_tasks) mcp.tasks.MemoryStore else void,
        task_manager: if (has_tasks) mcp.tasks.Manager else void,
        mcp: Mcp,

        pub const info: schema.Implementation = .{
            .name = settings.name,
            .version = settings.version,
            .title = settings.title,
            .description = settings.description,
            .websiteUrl = settings.website_url,
            .icons = settings.icons,
        };

        /// The `mcp.Options` this server is built with, without the
        /// extensions (`init` points those at `self.extensions`).
        pub fn mcpOptions() mcp.Options {
            return .{
                .info = info,
                .instructions = settings.instructions,
                .discover_ttl_ms = settings.cache_ttl_ms,
                .discover_cache_scope = settings.cache_scope,
                .list_changed = settings.subscriptions,
                // Lax arguments are coerced, then checked, in `runTool`.
                .validate_tool_input = settings.strict_input_validation,
                // Middleware may change a result, and the schema it is listed
                // with, after the tool has answered.
                .validate_tool_output = Chain.len == 0,
                .resource_subscriptions = settings.subscriptions,
            };
        }

        /// `Context.notifyResourceUpdated` from outside a request, such as a
        /// background task.
        pub fn notifyResourceUpdated(self: *Self, io: Io, uri: []const u8) Allocator.Error!void {
            self.handler.news.update(io);
            return self.mcp.publish(io, .{ .resource_updated = uri });
        }

        /// `Context.notifyResourcesChanged` from outside a request.
        pub fn notifyResourcesChanged(self: *Self, io: Io) Allocator.Error!void {
            return self.handler.news.publish(io, .resources_list_changed);
        }

        /// `Context.notifyToolsChanged` from outside a request.
        pub fn notifyToolsChanged(self: *Self, io: Io) Allocator.Error!void {
            return self.handler.news.publish(io, .tools_list_changed);
        }

        /// `Context.notifyPromptsChanged` from outside a request.
        pub fn notifyPromptsChanged(self: *Self, io: Io) Allocator.Error!void {
            return self.handler.news.publish(io, .prompts_list_changed);
        }

        pub const InitError = Mcp.InitError || Handler.InitError;

        /// Initializes in place: the server points at `self.handler` and
        /// `self.extensions`, so `self` must not move afterwards. `app` is
        /// borrowed. Reads `.skill_dirs`.
        pub fn init(self: *Self, io: Io, gpa: Allocator, app: *App) InitError!void {
            if (has_tasks) {
                self.task_store = .init(gpa);
                self.task_manager = .init(gpa, io, self.task_store.store(), settings.task_options);
            }
            errdefer if (has_tasks) {
                self.task_manager.deinit();
                self.task_store.deinit();
            };
            try self.handler.init(io, gpa, app);
            errdefer self.handler.deinit();
            if (has_tasks) self.handler.tasks = &self.task_manager;
            inline for (custom_extensions, 0..) |ext, i| {
                self.extensions[i] = .bind(ext.id, .{ .raw = ext.settings }, ext.methods, &self.handler, Handler.ExtensionServe(i).serve);
            }
            if (has_tasks) self.extensions[custom_extensions.len] = self.task_manager.extension();
            if (has_events) {
                inline for (event_names, event_options, &self.event_types) |name, o, *t| t.* = .{
                    .name = name,
                    .description = o.description,
                    .inputSchema = if (comptime method_mod.EventArgs(o.payload) != void) .{ .raw = comptime zschema.schemaOf(method_mod.EventArgs(o.payload), decode.input_options) } else null,
                    .payloadSchema = .{ .raw = comptime zschema.schemaOf(o.payload, payload_options) },
                    .check = Handler.EventCheck(name, o).check,
                    .state = &self.handler,
                    .next_poll_ms = settings.event_poll_ms,
                };
                self.event_registry = .{ .types = &self.event_types };
                self.extensions[custom_extensions.len + @intFromBool(has_tasks)] = self.event_registry.extension();
            }
            var options = mcpOptions();
            if (skills_slot) self.extensions[extension_count - 1] = mcp.skills.extension(&self.handler, .{ .directory_read = settings.skill_options.directory_read });
            options.extensions = self.offered();
            self.mcp = try .init(io, gpa, &self.handler, options);
            if (settings.completion == null) self.mcp.capabilities.completions = null;
            if (settings.subscriptions) self.handler.news.hub = &self.mcp.hub;
        }

        /// Frees what `init` took for skills, and cancels the background
        /// tasks still running and waits for them.
        pub fn deinit(self: *Self) void {
            if (has_tasks) {
                self.task_manager.deinit();
                self.task_store.deinit();
            }
            self.handler.deinit();
        }

        fn offered(self: *const Self) []const mcp.Extension {
            const without = skills_slot and !self.handler.mounted.servesSkills();
            return self.extensions[0 .. extension_count - @intFromBool(without)];
        }

        /// This server's components, to mount on another.
        pub fn provider(self: *Self) Provider {
            return .of(&self.handler.mounted);
        }

        /// What the app's method `method` serves, to add to a `Registry` that
        /// another server mounts. This server must outlive its use there.
        pub fn component(self: *Self, comptime kind: Kind, comptime method: []const u8) Component(kind) {
            const index = comptime blk: {
                const names = switch (kind) {
                    .tool => tool_names,
                    .resource, .template => resource_names,
                    .prompt => prompt_names,
                };
                var n: usize = 0;
                for (names, 0..) |name, i| {
                    if ((kind == .resource or kind == .template) and (resource_kinds[i] == .template) != (kind == .template)) continue;
                    if (eql(u8, name, method)) break :blk n;
                    n += 1;
                }
                @compileError("the server has no " ++ @tagName(kind) ++ " method " ++ method);
            };
            var found = Handler.methodComponents(kind)[index];
            found.handler.ptr = &self.handler;
            return found;
        }

        /// Serves everything `child` (a pointer to another `fastmcp.Server`)
        /// has, as `.mount` does, for servers only known at run time. `child`
        /// is borrowed: it must not move, and `deinit` this server first. Call
        /// this before serving, and after mounting what `child` is to have.
        pub fn mount(self: *Self, child: anytype, options: MountOptions) (Allocator.Error || error{MountCycle})!void {
            const Child = @typeInfo(@TypeOf(child)).pointer.child;
            if (Child.Handler.uses_tasks and !has_tasks)
                @compileError("the mounted server has background tools, so this one needs the tasks extension: give a tool .task, or name the server in .mount");
            return self.addProvider(child.provider(), options);
        }

        /// Serves what `source` has beside the app's own components. Call
        /// this before serving.
        pub fn addProvider(self: *Self, source: Provider, options: MountOptions) (Allocator.Error || error{MountCycle})!void {
            try self.handler.attach(source, options);
            const extensions = self.offered();
            self.mcp.options.extensions = extensions;
            self.mcp.capabilities.extensions = if (extensions.len > 0) .{ .items = extensions } else null;
        }

        /// Changes everything this server shows. It runs after those added
        /// before, and before `.visibility`. Call this before serving.
        pub fn addTransform(self: *Self, transform: Transform) Allocator.Error!void {
            return self.handler.addTransform(transform);
        }

        /// Shows the components `of` picks, whatever was said of them before.
        /// Safe while serving; clients that listen learn of it from
        /// `notifyToolsChanged` and its like.
        pub fn enable(self: *Self, io: Io, of: transforms.Selector) Allocator.Error!void {
            return self.handler.visibility.add(io, &.{.{ .enabled = true, .of = of }});
        }

        /// Shows the components `of` picks and no others.
        pub fn enableOnly(self: *Self, io: Io, of: transforms.Selector) Allocator.Error!void {
            return self.handler.visibility.add(io, &.{ .{ .enabled = false, .of = .{ .all = true } }, .{ .enabled = true, .of = of } });
        }

        /// Hides the components `of` picks: not listed, and answered as if
        /// they did not exist.
        pub fn disable(self: *Self, io: Io, of: transforms.Selector) Allocator.Error!void {
            return self.handler.visibility.add(io, &.{.{ .enabled = false, .of = of }});
        }

        /// The HTTP routes of this server and of those mounted on it, for
        /// `mcp.http.Options.fallback`, beside an MCP endpoint at
        /// `endpoint`. `run` does this itself. `arena` holds the list.
        pub fn router(self: *Self, arena: Allocator, endpoint: []const u8, fallback: ?mcp.http.Route) Allocator.Error!routes.Router {
            var all: std.ArrayList(routes.Route) = .empty;
            try self.handler.mounted.addRoutes(arena, &all);
            return .{ .routes = all.items, .endpoint = endpoint, .io = self.handler.io, .fallback = fallback };
        }

        /// Serves `app` until the process is stopped, on stdio or HTTP as
        /// argv and the environment say (see `RunOptions`).
        pub fn run(app: *App, init_: std.process.Init, run_options: RunOptions) !void {
            const io = init_.io;
            const gpa = init_.gpa;
            const env = init_.environ_map;
            var self: Self = undefined;
            try self.init(io, gpa, app);
            defer self.deinit();

            var stdio = false;
            var port: ?[]const u8 = null;
            var host: ?[]const u8 = null;
            var args = try init_.minimal.args.iterateAllocator(init_.arena.allocator());
            _ = args.skip();
            while (args.next()) |arg| {
                if (eql(u8, arg, "--stdio")) {
                    stdio = true;
                } else if (eql(u8, arg, "--port")) {
                    port = args.next() orelse return error.MissingPort;
                } else if (eql(u8, arg, "--host")) {
                    host = args.next() orelse return error.MissingHost;
                } else {
                    log.err("unknown argument {s} (expected --stdio, --port N, --host H)", .{arg});
                    return error.InvalidArgument;
                }
            }

            if (stdio) {
                var in_buf: [64 * 1024]u8 = undefined;
                var out_buf: [64 * 1024]u8 = undefined;
                var stdin = Io.File.stdin().readerStreaming(io, &in_buf);
                var stdout = Io.File.stdout().writerStreaming(io, &out_buf);
                return mcp.stdio.serve(&self.mcp, io, gpa, &stdin.interface, &stdout.interface, .{});
            }

            const platform_port = env.get("PORT");
            const port_text = port orelse platform_port orelse "8000";
            const port_number = std.fmt.parseInt(u16, port_text, 10) catch return error.InvalidPort;
            const address = host orelse env.get("HOST") orelse if (platform_port != null) "0.0.0.0" else "127.0.0.1";

            var hosts: std.ArrayList([]const u8) = .empty;
            defer hosts.deinit(gpa);
            var names = std.mem.tokenizeScalar(u8, env.get("ALLOWED_HOSTS") orelse "", ',');
            while (names.next()) |name| {
                const trimmed = std.mem.trim(u8, name, " ");
                if (trimmed.len > 0) try hosts.append(gpa, trimmed);
            }

            const defaults: mcp.http.Options = .{};
            var beside = try self.router(init_.arena.allocator(), defaults.path, run_options.fallback);
            try mcp.http.serve(&self.mcp, io, gpa, .{
                .address = address,
                .port = port_number,
                .allowed_hosts = hosts.items,
                .fallback = beside.route(),
                .auth = run_options.auth,
                .response_mode = run_options.response_mode,
            });
        }

        pub const Handler = Core;

        /// The app's tools, resources and prompts, its skills beside its
        /// resources, and its extensions' methods.
        pub const Core = struct {
            const Op = middleware.Op;

            /// For `.mount` of another server.
            pub const AppType = App;
            pub const uses_tasks = has_tasks;
            pub const masks_errors = settings.mask_error_details;

            app: *App,
            skills: if (has_skills) skills.Catalog else void,
            /// Set on the server the client talks to, not on a mounted one.
            tasks: ?*mcp.tasks.Manager = null,
            /// Holds what is below.
            arena: std.heap.ArenaAllocator,
            io: Io,
            news: providers.News = .{},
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
            pub fn init(h: *Core, io: Io, gpa: Allocator, app: *App) Core.InitError!void {
                h.* = .{
                    .app = app,
                    .skills = if (has_skills) .init(gpa, .{
                        .ttl_ms = settings.cache_ttl_ms,
                        .cache_scope = settings.cache_scope,
                        .directory_read = settings.skill_options.directory_read,
                    }) else {},
                    .arena = .init(gpa),
                    .io = io,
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

            pub fn deinit(h: *Core) void {
                for (h.sources.items) |source| if (source.news()) |news| news.unfollow(h.io, &h.news);
                inline for (@typeInfo(Children).@"struct".field_types, 0..) |Child, i| {
                    if (Child != void) h.children[i].deinit();
                }
                h.deinitSelf();
            }

            fn deinitSelf(h: *Core) void {
                h.visibility.deinit();
                h.news.above.deinit(h.arena.child_allocator);
                h.arena.deinit();
                if (has_skills) h.skills.deinit();
            }

            fn attach(h: *Core, source: Provider, options: MountOptions) (Allocator.Error || error{MountCycle})!void {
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
                if (inner) |news| try news.follow(h.io, h.arena.child_allocator, &h.news);
                h.sources.appendAssumeCapacity(if (layers.items.len == 0) source else .of(layered));
                _ = h.news.changes.fetchAdd(1, .release);
            }

            fn generationOf(news: *providers.News) u64 {
                const h: *Core = @alignCast(@fieldParentPtr("news", news));
                var sum = h.news.changes.load(.acquire) +% h.visibility.generation();
                for (h.sources.items) |source| sum +%= source.generation();
                for (h.changes.items) |change| sum +%= change.generation();
                return sum;
            }

            fn addTransform(h: *Core, transform: Transform) Allocator.Error!void {
                try h.changes.append(h.arena.allocator(), transform);
                _ = h.news.changes.fetchAdd(1, .release);
            }

            fn context(h: *Core, req: *mcp.Request) Allocator.Error!*Context {
                return h.begin(.{ .request = req });
            }

            /// The context of whatever the server is asked to do; there is
            /// no other way to one.
            fn begin(h: *Core, what: union(enum) {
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
            fn ofApp(h: *Core, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
                const table = methodComponents(kind);
                var out: std.ArrayList(Component(kind)) = try .initCapacity(ctx.arena, table.len);
                for (table) |item| {
                    if (only) |id| if (!try item.answers(ctx.arena, id)) continue;
                    var bound = item;
                    bound.handler.ptr = h;
                    out.appendAssumeCapacity(bound);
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
            fn gathered(h: *Core, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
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
                core: *Core,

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
            fn everything(h: *Core, comptime kind: Kind, ctx: *Context, only: ?[]const u8) anyerror![]const Component(kind) {
                const found = try ctx.arena.dupe(Component(kind), try providers.transformed(kind, Guarded{ .core = h }, h.changes.items, ctx, only));
                h.visibility.apply(kind, ctx.io, found);
                return found;
            }

            /// What the app's methods serve, with `handler.ptr` still to be set
            /// to the core.
            fn methodComponents(comptime kind: Kind) []const Component(kind) {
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
                core: *Core,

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
                        comptime routes.checkPath(options.path);
                        try out.append(arena, .{ .options = options, .ptr = m.core, .runFn = RouteMethod(method).run });
                    }
                    for (m.core.sources.items) |source| try source.addRoutes(arena, out);
                }

                /// Runs `item` by asking the mounted server for it: by the name
                /// it has there, and exactly that version.
                fn wrap(m: *const Mounted, comptime kind: Kind, arena: Allocator, item: *Component(kind)) Allocator.Error!void {
                    const Call = struct {
                        core: *Core,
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
                core: *Core,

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
            fn find(h: *Core, comptime kind: Kind, ctx: *Context, id: []const u8, spec_: ?Version.Range) anyerror!Found(kind) {
                const answers = try h.answering(kind, ctx, id, spec_);
                if (answers.shown.len > 0) return .{ .found = answers.shown[0] };
                return if (answers.any) .hidden else .none;
            }

            /// Every version of `id` that the caller is shown, the highest
            /// first, each once; with `spec_` only the highest that fits. And
            /// whether there is `any`, shown or not.
            fn answering(h: *Core, comptime kind: Kind, ctx: *Context, id: []const u8, spec_: ?Version.Range) anyerror!struct { any: bool, shown: []const Component(kind) } {
                var fitting: std.ArrayList(Component(kind)) = .empty;
                for (try h.everything(kind, ctx, id)) |item| {
                    if (spec_) |s| if (!s.matches(item.version, true)) continue;
                    if (try item.answers(ctx.arena, id)) try fitting.append(ctx.arena, item);
                }
                std.mem.sort(Component(kind), fitting.items, {}, struct {
                    fn higher(_: void, a: Component(kind), b: Component(kind)) bool {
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
                        const item = &fitting.items[i];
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
                    fn serve(h: *Core, ctx: *Context, _: void) anyerror![]const Component(kind) {
                        const all = try h.everything(kind, ctx, null);
                        var shown: std.ArrayList(Component(kind)) = try .initCapacity(ctx.arena, all.len);
                        for (all) |*item| if (try shows(ctx, item)) shown.appendAssumeCapacity(item.*);
                        return shown.items;
                    }
                };
            }

            /// One page of a list, as clients are told it.
            fn list(h: *Core, comptime kind: Kind, req: *mcp.Request, params: schema.ListParams) !struct { []const kind.Info(), ?[]const u8 } {
                const ctx = try h.context(req);
                const found = h.through(listOp(kind), ServeList(kind).serve, ctx, {}) catch |err| return failure.protocol(req, ctx, "Error listing " ++ @tagName(kind) ++ "s", err);
                return pageOf(kind.Info(), req, try components.listed(kind, req.arena, found), params);
            }

            fn pageOf(comptime T: type, req: *mcp.Request, all: []const T, params: schema.ListParams) !struct { []const T, ?[]const u8 } {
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

            fn noResource(_: *Core, ctx: *Context, uri: []const u8) error{ Rejected, OutOfMemory } {
                const req = ctx.request orelse return error.Rejected;
                const data = try mcp.json_text.valueAlloc(ctx.arena, .{ .uri = uri }, .{});
                return req.rejectWithData(.invalid_params, try ctx.print("Resource not found: '{s}'", .{uri}), .{ .raw = data });
            }

            fn middlewares(h: *Core) MiddlewarePointers {
                var pointers: MiddlewarePointers = undefined;
                inline for (middleware_fields, 0..) |name, i| pointers[i] = &@field(h.app, name);
                return pointers;
            }

            /// Runs `serve` (this server's own answer to `op`) inside the
            /// middleware. What went wrong comes back as it was raised, for
            /// the caller to turn into the client's answer.
            fn through(
                h: *Core,
                comptime op: Op,
                comptime serve: fn (*Core, *Context, middleware.Params(op)) anyerror!middleware.Reply(op),
                ctx: *Context,
                params: middleware.Params(op),
            ) anyerror!middleware.Reply(op) {
                if (Chain.len == 0) return serve(h, ctx, params);
                const Terminal = struct {
                    fn run(ptr: *anyopaque, c: *Context, message: middleware.Message) anyerror!middleware.AnyReply {
                        const core: *Core = @ptrCast(@alignCast(ptr));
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
            pub fn intercept(h: *Core, req: *mcp.Request, next: *mcp.Next) !void {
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

            fn interceptObject(h: *Core, comptime op: Op, req: *mcp.Request, next: *mcp.Next) !void {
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

            pub fn onNotification(h: *Core, notification: mcp.Notification) !void {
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
            fn catalog(h: *Core, ctx: *Context) !*const skills.Catalog {
                const name = settings.load_skills orelse return &h.skills;
                for (ctx.call.loaded.items) |loaded| if (loaded.core == @as(*const anyopaque, h)) return loaded.catalog;
                const per_request = try ctx.arena.create(skills.Catalog);
                per_request.* = try h.skills.copy(ctx.arena);
                try @field(App, name)(h.app, ctx, per_request);
                try ctx.call.loaded.append(ctx.arena, .{ .core = h, .catalog = per_request });
                return per_request;
            }

            /// Whether the caller gets past this server's `middleware.Authorize`.
            fn mayRead(h: *Core, ctx: *Context, resource: *const components.Resource) !bool {
                for (h.authorizers) |guard| if (!try access.allows(guard.checks, ctx, .of(resource))) return false;
                return true;
            }

            /// A skill the caller may use: all of its files are read, at the
            /// URIs here, as its `SKILL.md` says.
            const Published = struct {
                entry: mcp.skills.Entry,
                files: []const schema.Resource,
            };

            /// What this server says of the skill at `found`, a `SKILL.md`,
            /// or null when the caller would not read all of it: a file is
            /// kept from them, or another resource answers in its place.
            fn publish(h: *Core, ctx: *Context, found: *const components.Resource) !?Published {
                const manifest = (found.skill orelse return null).skill orelse return null;
                const uri = found.info.uri;
                if (!std.mem.endsWith(u8, uri, "/" ++ mcp.skills.skill_file)) return null;
                const root = uri[0 .. uri.len - mcp.skills.skill_file.len];
                const told = try ctx.arena.alloc(mcp.skills.FileDigest, manifest.files.len);
                const files = try ctx.arena.alloc(schema.Resource, manifest.files.len);
                for (manifest.files, told, files) |part, *t, *f| {
                    const at = try std.mem.concat(ctx.arena, u8, &.{ root, part.path });
                    const served = switch (try h.find(.resource, ctx, at, null)) {
                        .found => |s| s,
                        .hidden, .none => return null,
                    };
                    const skill = served.skill orelse return null;
                    if (!eql(u8, skill.digest, part.digest) or !try h.mayRead(ctx, &served)) return null;
                    t.* = .{ .uri = at, .digest = part.digest, .size = part.size };
                    f.* = served.info;
                }
                return .{ .entry = .{ .uri = uri, .frontmatter = .{ .raw = manifest.frontmatter }, .resources = .{ .files = told } }, .files = files };
            }

            /// Every `SKILL.md` that is listed here or on a mounted server,
            /// whoever asks, before this server's own transforms: a skill
            /// these move away is not offered. One that two servers have at
            /// one URI is left out, for either could answer.
            fn skillFiles(h: *Core, ctx: *Context) ![]const components.Resource {
                var all = ctx.takingStock();
                var count: std.array_hash_map.String(struct { usize, components.Resource }) = .empty;
                for (try h.gathered(.resource, &all, null)) |resource| {
                    if ((resource.skill orelse continue).skill == null) continue;
                    const entry = try count.getOrPut(ctx.arena, resource.info.uri);
                    entry.value_ptr.* = .{ if (entry.found_existing) entry.value_ptr[0] + 1 else 1, resource };
                }
                var out: std.ArrayList(components.Resource) = .empty;
                for (count.values()) |one| {
                    if (one[0] == 1)
                        try out.append(ctx.arena, one[1])
                    else
                        log.warn("{s} is on {d} servers, so it is not offered as a skill", .{ one[1].info.uri, one[0] });
                }
                std.mem.sort(components.Resource, out.items, {}, struct {
                    fn less(_: void, a: components.Resource, b: components.Resource) bool {
                        return std.mem.lessThan(u8, a.info.uri, b.info.uri);
                    }
                }.less);
                return out.items;
            }

            /// The skill whose `SKILL.md` is `uri`, listed or not.
            fn skillAt(h: *Core, ctx: *Context, uri: []const u8) !?Published {
                var times: usize = 0;
                const found = found: {
                    var all = ctx.takingStock();
                    const one = try components.highest(.resource, ctx.arena, try h.gathered(.resource, &all, uri), uri, null) orelse return null;
                    if ((one.skill orelse return null).skill == null) return null;
                    for (try h.gathered(.resource, &all, null)) |resource| {
                        if (eql(u8, resource.info.uri, uri) and resource.skill != null) times += 1;
                    }
                    break :found one;
                };
                return if (times > 1) null else h.publish(ctx, &found);
            }

            // The Skills extension's methods (`mcp.skills.extension`).
            pub fn listSkills(h: *Core, req: *mcp.Request, params: schema.ListParams) !mcp.skills.ListSkillsResult {
                const ctx = try h.context(req);
                const all = h.allSkills(ctx) catch |err| return failure.protocol(req, ctx, null, err);
                const some, const next = try pageOf(mcp.skills.Entry, req, all, params);
                return .{ .skills = some, .nextCursor = next, .ttlMs = settings.cache_ttl_ms, .cacheScope = settings.cache_scope };
            }

            fn allSkills(h: *Core, ctx: *Context) ![]const mcp.skills.Entry {
                var out: std.ArrayList(mcp.skills.Entry) = .empty;
                for (try h.skillFiles(ctx)) |*file| {
                    if (try h.publish(ctx, file)) |skill| try out.append(ctx.arena, skill.entry);
                }
                return out.items;
            }

            pub fn getSkill(h: *Core, req: *mcp.Request, params: mcp.skills.GetSkillParams) !mcp.skills.GetSkillResult {
                const ctx = try h.context(req);
                const skill = h.skillAt(ctx, params.uri) catch |err| return failure.protocol(req, ctx, null, err);
                return .{
                    .skill = (skill orelse return req.reject(.invalid_params, try ctx.print("Unknown skill URI: {s}", .{params.uri}))).entry,
                    .ttlMs = settings.cache_ttl_ms,
                    .cacheScope = settings.cache_scope,
                };
            }

            pub fn readDirectory(h: *Core, req: *mcp.Request, params: mcp.skills.ReadDirectoryParams) !mcp.skills.ReadDirectoryResult {
                const ctx = try h.context(req);
                const files = h.filesNear(ctx, params.uri) catch |err| return failure.protocol(req, ctx, null, err);
                var children: std.ArrayList(schema.Resource) = .empty;
                var dirs: std.array_hash_map.String(void) = .empty;
                for (files) |file| {
                    if (eql(u8, file.uri, params.uri)) return noDirectory(req, "Not a directory", params.uri);
                    if (!mcp.skills.under(file.uri, params.uri)) continue;
                    const rest = file.uri[params.uri.len + 1 ..];
                    const slash = std.mem.indexOfScalar(u8, rest, '/') orelse {
                        try children.append(req.arena, file);
                        continue;
                    };
                    try dirs.put(req.arena, file.uri[0 .. params.uri.len + 1 + slash], {});
                }
                if (children.items.len + dirs.count() == 0) return noDirectory(req, "Resource not found", params.uri);
                if (params.cursor != null) return req.reject(.invalid_params, "Invalid cursor");
                for (dirs.keys()) |dir| try children.append(req.arena, .{
                    .uri = dir,
                    .name = try skills.percentDecode(req.arena, dir[params.uri.len + 1 ..]),
                    .mimeType = mcp.skills.directory_mime_type,
                });
                return .{ .resources = children.items };
            }

            fn noDirectory(req: *mcp.Request, message: []const u8, uri: []const u8) error{ Rejected, OutOfMemory } {
                return req.rejectWithData(.invalid_params, message, .{ .raw = try mcp.json_text.valueAlloc(req.arena, .{ .uri = uri }, .{}) });
            }

            /// The files of every skill the caller may use that is in `uri`,
            /// or that `uri` is in.
            fn filesNear(h: *Core, ctx: *Context, uri: []const u8) ![]const schema.Resource {
                var files: std.array_hash_map.String(schema.Resource) = .empty;
                const add = struct {
                    fn add(arena: Allocator, to: *@TypeOf(files), skill: ?Published) !void {
                        for ((skill orelse return).files) |file| try to.put(arena, file.uri, file);
                    }
                }.add;
                for (try h.skillFiles(ctx)) |*file| {
                    if (mcp.skills.under(file.info.uri, uri)) try add(ctx.arena, &files, try h.publish(ctx, file));
                }
                // Those that are not listed: the app's own, and any around `uri`.
                if (has_skills) for ((try h.catalog(ctx)).skills.items) |*skill| {
                    if (!skill.listed and mcp.skills.under(skill.uri, uri)) try add(ctx.arena, &files, try h.skillAt(ctx, skill.uri));
                };
                var above: ?[]const u8 = uri;
                while (above) |dir| : (above = mcp.skills.parentOf(dir)) {
                    const at = try std.mem.concat(ctx.arena, u8, &.{ dir, "/" ++ mcp.skills.skill_file });
                    if (!files.contains(at)) try add(ctx.arena, &files, try h.skillAt(ctx, at));
                }
                return files.values();
            }

            fn ExtensionServe(comptime index: usize) type {
                const ext = custom_extensions[index];
                return struct {
                    fn serve(h: *Core, req: *mcp.Request) !schema.Json {
                        inline for (ext.methods, ext.app_methods) |wire, method| {
                            if (eql(u8, req.method, wire.name)) return h.runMethod(method, req);
                        }
                        return req.reject(.method_not_found, "Method not found");
                    }
                };
            }

            /// The check function of event type `name`: decodes the
            /// subscription's arguments, runs the reader, and lets the
            /// payload's `forSubscription` decide what this subscriber gets.
            fn EventCheck(comptime name: []const u8, comptime o: EventOptions) type {
                const T = o.payload;
                const Args = method_mod.EventArgs(T);
                return struct {
                    fn check(ectx: *events.Context, arguments: ?json.ObjectMap, cursor: ?[]const u8) anyerror!events.Batch {
                        const h: *Core = @ptrCast(@alignCast(ectx.event.state.?));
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

            fn runMethod(h: *Core, comptime method: []const u8, req: *mcp.Request) !schema.Json {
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

            pub fn listTools(h: *Core, req: *mcp.Request, params: schema.ListParams) !schema.ListToolsResult {
                const page, const next = try h.list(.tool, req, params);
                return .{ .tools = page, .nextCursor = next, .ttlMs = settings.cache_ttl_ms, .cacheScope = settings.cache_scope };
            }

            /// The tool itself, whatever middleware hides from the list.
            pub fn getTool(h: *Core, req: *mcp.Request, name: []const u8) !?schema.Tool {
                const ctx = try h.context(req);
                return switch (h.find(.tool, ctx, name, .exactly(ctx.version)) catch |err| return failure.protocol(req, ctx, null, err)) {
                    .found => |tool| tool.info,
                    .hidden, .none => null,
                };
            }

            pub fn callTool(h: *Core, req: *mcp.Request, params: schema.CallToolParams) !mcp.ToolOutcome {
                const ctx = try h.context(req);
                return h.through(.call_tool, serveTool, ctx, params) catch |err| {
                    if (err == error.InputRequired) if (try ctx.inputRequired()) |asked| return .{ .input_required = asked };
                    try blame(ctx, "calling tool", params.name);
                    return .{ .complete = try failure.tool(req.arena, ctx, err) };
                };
            }

            fn serveTool(h: *Core, ctx: *Context, params: schema.CallToolParams) anyerror!mcp.ToolOutcome {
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
                        const core: *Core = @ptrCast(@alignCast(ptr));
                        return core.runTool(method, name, mode, ctx, params);
                    }
                };
            }

            /// A tool call: run here, or (`ToolOptions.task`, for a client
            /// that declared the tasks extension) started as a background
            /// task once its arguments check out.
            fn runTool(
                h: *Core,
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
                core: *Core,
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
            fn invokeWithin(h: *Core, comptime method: []const u8, comptime name: []const u8, comptime limit_ms: u64, ctx: *Context, args: method_mod.Signature(App, method).Args) anyerror!method_mod.Signature(App, method).Result {
                const Race = union(enum) { done: anyerror!method_mod.Signature(App, method).Result, late: Io.Cancelable!void };
                const Call = struct {
                    fn run(core: *Core, c: *Context, a: method_mod.Signature(App, method).Args) anyerror!method_mod.Signature(App, method).Result {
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
                        const core: *Core = @ptrCast(@alignCast(ptr));
                        if (!@hasDecl(App, method)) @compileError(@typeName(App) ++ " has no pub method " ++ method ++ " for .routes");
                        const f = @field(App, method);
                        var call: std.meta.ArgsTuple(@TypeOf(f)) = undefined;
                        inline for (@typeInfo(@TypeOf(f)).@"fn".param_types, 0..) |P, i| {
                            call[i] = switch (P.?) {
                                *App, *const App => core.app,
                                *HttpRequest => request,
                                else => @compileError("route " ++ method ++ " takes the app and a *fastmcp.HttpRequest, not " ++ @typeName(P.?)),
                            };
                        }
                        return @call(.auto, f, call);
                    }
                };
            }

            pub fn complete(h: *Core, req: *mcp.Request, params: schema.CompleteParams) !schema.CompleteResult {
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

                const chosen = if (params.context) |c| c.arguments else null;
                const answer = h.invoke(method, ctx, .{
                    .of = if (prompt) .{ .prompt = id.string } else .{ .resource = id.string },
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
            fn seesTemplate(h: *Core, ctx: *Context, id: []const u8) anyerror!bool {
                for (try ServeList(.template).serve(h, ctx, {})) |t| if (eql(u8, t.id(), id)) return true;
                return try h.find(.template, ctx, id, null) == .found;
            }

            pub fn listResources(h: *Core, req: *mcp.Request, params: schema.ListParams) !schema.ListResourcesResult {
                const page, const next = try h.list(.resource, req, params);
                return .{ .resources = page, .nextCursor = next, .ttlMs = settings.cache_ttl_ms, .cacheScope = settings.cache_scope };
            }

            pub fn listResourceTemplates(h: *Core, req: *mcp.Request, params: schema.ListParams) !schema.ListResourceTemplatesResult {
                const page, const next = try h.list(.template, req, params);
                return .{ .resourceTemplates = page, .nextCursor = next, .ttlMs = settings.cache_ttl_ms, .cacheScope = settings.cache_scope };
            }

            pub fn readResource(h: *Core, req: *mcp.Request, params: schema.ReadResourceParams) !schema.ReadResourceResult {
                const ctx = try h.context(req);
                return h.through(.read_resource, serveResource, ctx, params) catch |err| return failure.protocol(req, ctx, "Error reading resource", err);
            }

            fn serveResource(h: *Core, ctx: *Context, params: schema.ReadResourceParams) anyerror!schema.ReadResourceResult {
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
                        const core: *Core = @ptrCast(@alignCast(ptr));
                        if (of == .fixed) return core.runResource(method, ctx, params.uri, .{});
                        const template = coerce(ResourceOptions, @field(resources, method)).uri;
                        const matched = try components.matchTemplate(ctx.arena, template, params.uri) orelse return core.noResource(ctx, params.uri);
                        return core.runResource(method, ctx, params.uri, matched);
                    }
                };
            }

            fn runResource(h: *Core, comptime method: []const u8, ctx: *Context, uri: []const u8, matched: anytype) anyerror!schema.ReadResourceResult {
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

            pub fn listPrompts(h: *Core, req: *mcp.Request, params: schema.ListParams) !schema.ListPromptsResult {
                const page, const next = try h.list(.prompt, req, params);
                return .{ .prompts = page, .nextCursor = next, .ttlMs = settings.cache_ttl_ms, .cacheScope = settings.cache_scope };
            }

            pub fn getPrompt(h: *Core, req: *mcp.Request, params: schema.GetPromptParams) !schema.GetPromptResult {
                const ctx = try h.context(req);
                return h.through(.get_prompt, servePrompt, ctx, params) catch |err| return failure.protocol(req, ctx, "Error rendering prompt", err);
            }

            fn servePrompt(h: *Core, ctx: *Context, params: schema.GetPromptParams) anyerror!schema.GetPromptResult {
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
                        const core: *Core = @ptrCast(@alignCast(ptr));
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

            /// Calls method `method` of the app with whichever of the app,
            /// the context and the arguments it takes.
            fn invoke(h: *Core, comptime method: []const u8, ctx: *Context, args: method_mod.Signature(App, method).Args) anyerror!method_mod.Signature(App, method).Result {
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
    };
}

/// A tuple of pointers to the fields `names` of the app.
fn MiddlewareOf(comptime App: type, comptime names: anytype) type {
    var types: [names.len]type = undefined;
    for (names, &types) |name, *P| {
        if (!@hasField(App, name)) @compileError(@typeName(App) ++ " has no field " ++ name ++ " for .middleware");
        P.* = *@FieldType(App, name);
    }
    return @Tuple(&types);
}

/// The servers `.mount` names, or `void` for what is already a provider.
fn ChildrenOf(comptime App: type, comptime given: anytype) type {
    const names = @typeInfo(@TypeOf(given)).@"struct".field_names;
    var types: [names.len]type = undefined;
    for (names, &types) |name, *T| {
        if (!@hasField(App, name)) @compileError(@typeName(App) ++ " has no field " ++ name ++ " for .mount");
        const entry = @field(given, name);
        if (!@hasField(@TypeOf(entry), "server")) {
            T.* = void;
            continue;
        }
        T.* = entry.server.Handler;
        const F = @FieldType(App, name);
        const Field = if (@typeInfo(F) == .pointer) @typeInfo(F).pointer.child else F;
        if (Field != T.*.AppType) @compileError(@typeName(App) ++ "." ++ name ++ " must be the " ++ @typeName(T.*.AppType) ++ " that the server mounted there serves");
    }
    return @Tuple(&types);
}

pub const testing = @import("testing.zig");

test {
    _ = zschema;
    _ = @import("skill.zig");
    _ = @import("access_tests.zig");
    _ = @import("skills_tests.zig");
    _ = @import("tests.zig");
    _ = @import("catalog_tests.zig");
    _ = events;
    _ = middleware;
    _ = components;
    _ = Version;
    _ = arguments_mod;
    _ = Registry;
    _ = routes;
    _ = @import("serving_tests.zig");
    _ = @import("store.zig");
    _ = @import("jose.zig");
    _ = @import("fetch.zig");
    _ = @import("auth.zig");
    _ = @import("wire.zig");
    _ = @import("cache_tests.zig");
    _ = transforms;
    _ = @import("events_client.zig");
    _ = @import("middleware_tests.zig");
    _ = @import("events_tests.zig");
    _ = @import("mount_tests.zig");
}

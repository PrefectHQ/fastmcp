//! `Server`: an app and its options as an MCP server.

const std = @import("std");
const mcp = @import("mcp");
const zschema = @import("zschema");
const Io = std.Io;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const log = std.log.scoped(.fastmcp);
const schema = mcp.schema;
const components = @import("components.zig");
const decode = @import("decode.zig");
const events = @import("events.zig");
const method_mod = @import("method.zig");
const options_mod = @import("options.zig");
const providers = @import("provider.zig");
const routes = @import("routes.zig");
const transforms = @import("transforms.zig");
const Declared = @import("server/declared.zig").Declared;
const Core = @import("server/core.zig").Core;
const Component = components.Component;
const Kind = components.Kind;
const Provider = providers.Provider;
const Transform = providers.Transform;
const MountOptions = options_mod.MountOptions;
const RunOptions = options_mod.RunOptions;

/// Event payloads are what the server sends, every field every time, so all
/// are required, as pydantic has a model without defaults. They describe
/// output, so neither closing the object nor an integer's type bounds tell a
/// subscriber anything.
const payload_options: zschema.Options = .{ .required = .all, .closed = false, .int_bounds = .none, .property_annotations = true };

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
///
/// Requests are answered at the same time: the app's methods may run
/// alongside each other and themselves, unless `.serial = true`.
pub fn Server(comptime App: type, comptime spec: anytype) type {
    const declared = Declared(App, spec);
    const settings = declared.settings;
    const tool_names = declared.tool_names;
    const resource_names = declared.resource_names;
    const prompt_names = declared.prompt_names;
    const has_tasks = declared.has_tasks;
    const Chain = declared.Chain;
    const event_names = declared.event_names;
    const has_events = declared.has_events;
    const event_options = declared.event_options;
    const custom_extensions = declared.custom_extensions;
    const skills_slot = declared.skills_slot;
    const extension_count = declared.extension_count;
    const resource_kinds = declared.resource_kinds;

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

        /// Serves what `source` has beside the app's own components. What it
        /// points at is borrowed: `deinit` this server first. Call this
        /// before serving.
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
        /// Safe while serving: clients that listen to a list it may change are
        /// told, here and on every server this one is mounted on.
        pub fn enable(self: *Self, io: Io, of: transforms.Selector) Allocator.Error!void {
            return self.handler.show(io, &.{.{ .enabled = true, .of = of }});
        }

        /// Shows the components `of` picks and no others.
        pub fn enableOnly(self: *Self, io: Io, of: transforms.Selector) Allocator.Error!void {
            return self.handler.show(io, &.{ .{ .enabled = false, .of = .{ .all = true } }, .{ .enabled = true, .of = of } });
        }

        /// Hides the components `of` picks: not listed, and answered as if
        /// they did not exist.
        pub fn disable(self: *Self, io: Io, of: transforms.Selector) Allocator.Error!void {
            return self.handler.show(io, &.{.{ .enabled = false, .of = of }});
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
            const port_number = std.fmt.parseInt(u16, port_text, 10) catch {
                log.err("{s} is not a port", .{port_text});
                return error.InvalidPort;
            };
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
                .auth = if (run_options.auth) |auth| auth.config(init_.arena.allocator(), address, port_number) catch |err| switch (err) {
                    error.PublicUrlNeeded => {
                        log.err("listening on {s}, so set RunOptions.auth.resource to the URL clients reach /mcp at", .{address});
                        return err;
                    },
                    else => |e| return e,
                } else null,
                .response_mode = run_options.response_mode,
            });
        }

        pub const Handler = Core(App, spec);
    };
}

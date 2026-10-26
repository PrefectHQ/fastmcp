//! fastmzp: the ergonomic layer over `mcp`, in the spirit of python's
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
//! const Server = fastmzp.Server(Notes, .{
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
//! (`*App`), the request context (`*fastmzp.Context`) and one argument
//! struct, whose fields are the tool's (or template's, or prompt's)
//! arguments. See `Server` for what each may return.

const std = @import("std");
/// The slim layer underneath, for anything fastmzp does not wrap.
pub const mcp = @import("mcp");
pub const schema_gen = @import("schema_gen.zig");

const schema = mcp.schema;
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const log = std.log.scoped(.fastmzp);

pub const ToolAnnotations = schema.ToolAnnotations;

/// Per request: the arena results are allocated from, the HTTP headers, the
/// caller's identity, and ways to fail.
pub const Context = struct {
    request: *mcp.Request,
    /// Everything allocated here lives until the response is written.
    arena: Allocator,
    io: Io,
    /// Set by `fail`; the message the client sees.
    failure: ?[]const u8 = null,

    /// The value of HTTP request header `name` (case-insensitive), or null
    /// on stdio and when absent. Borrowed for the request.
    pub fn header(ctx: *const Context, name: []const u8) ?[]const u8 {
        const h = ctx.request.exchange.headers orelse return null;
        return h.get(name);
    }

    /// The verified OAuth token, when the HTTP endpoint checks them.
    pub fn auth(ctx: *const Context) ?*const mcp.TokenInfo {
        return ctx.request.authInfo();
    }

    /// Fails the tool with a message the model sees (`isError`). In a
    /// resource or prompt it is a JSON-RPC error carrying the message.
    /// `return ctx.fail("no space for {s}", .{project});`
    pub fn fail(ctx: *Context, comptime fmt: []const u8, args: anytype) error{ ToolFailed, OutOfMemory } {
        ctx.failure = try std.fmt.allocPrint(ctx.arena, fmt, args);
        return error.ToolFailed;
    }

    /// A protocol error for the client rather than the model: bad input the
    /// schema could not catch. `message` must outlive the request.
    pub fn reject(ctx: *Context, code: mcp.jsonrpc.ErrorCode, message: []const u8) error{Rejected} {
        return ctx.request.reject(code, message);
    }

    /// Formats into the request arena.
    pub fn print(ctx: *const Context, comptime fmt: []const u8, args: anytype) Allocator.Error![]u8 {
        return std.fmt.allocPrint(ctx.arena, fmt, args);
    }

    /// Reports progress, when the client asked for it.
    pub fn progress(ctx: *Context, value: f64, total: ?f64, message: ?[]const u8) !void {
        return ctx.request.progress(value, total, message);
    }

    /// Whether the client cancelled this request.
    pub fn cancelled(ctx: *const Context) bool {
        return ctx.request.cancelled();
    }
};

pub const ToolOptions = struct {
    /// Defaults to the method name.
    name: ?[]const u8 = null,
    title: ?[]const u8 = null,
    description: ?[]const u8 = null,
    annotations: ?schema.ToolAnnotations = null,
};

pub const ResourceOptions = struct {
    /// A URI, or an RFC 6570 template whose variables are the fields of the
    /// method's argument struct.
    uri: []const u8,
    /// Defaults to the method name.
    name: ?[]const u8 = null,
    title: ?[]const u8 = null,
    description: ?[]const u8 = null,
    /// Defaults to `text/plain` for strings and `application/json` for
    /// anything serialized.
    mime_type: ?[]const u8 = null,
};

pub const PromptOptions = struct {
    /// Defaults to the method name.
    name: ?[]const u8 = null,
    title: ?[]const u8 = null,
    description: ?[]const u8 = null,
};

/// Transport settings for `Server.run`. Everything else comes from argv and
/// the environment:
///
/// - `--stdio` serves one client on stdin/stdout.
/// - otherwise streamable HTTP at `/mcp`, on `--port`, else `$PORT`, else
///   8000. The interface is `--host`, else `$HOST`, else `0.0.0.0` when
///   `$PORT` is set (a platform runs us) and `127.0.0.1` when it is not.
/// - `$ALLOWED_HOSTS` (comma separated) adds public host names to the DNS
///   rebinding allowlist.
pub const RunOptions = struct {
    /// Your own routes beside `/mcp`. Borrowed.
    fallback: ?mcp.http.Route = null,
    /// OAuth bearer verification at the endpoint. Borrowed.
    auth: ?mcp.resource_server.Config = null,
    response_mode: mcp.http.ResponseMode = .auto,
};

/// An MCP server for `App`, described by `spec`:
///
/// - `.name`, `.version` (required), `.title`, `.instructions`
/// - `.tools`: method name → `ToolOptions`. A tool may return `void`, a
///   string (text content), `[]const schema.Content`, `schema.CallToolResult`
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
/// - `.skills`: skill path → (file path → bytes), served through the Skills
///   extension (SEP-2640) as `skill://` resources, typically
///   `.{ .lore = .{ .@"SKILL.md" = @embedFile("skills/lore/SKILL.md") } }`.
///   Each skill needs a `SKILL.md` whose frontmatter `name` is the last
///   segment of its path; `init` refuses one that breaks the rules.
/// - `.cache_ttl_ms`, `.cache_scope`: caching hints on the lists, which
///   never change at run time (default: `0`, `.public`).
pub fn Server(comptime App: type, comptime spec: anytype) type {
    const Spec = @TypeOf(spec);
    const tools = if (@hasField(Spec, "tools")) spec.tools else .{};
    const resources = if (@hasField(Spec, "resources")) spec.resources else .{};
    const prompts = if (@hasField(Spec, "prompts")) spec.prompts else .{};
    const skills = if (@hasField(Spec, "skills")) spec.skills else .{};
    const tool_names = @typeInfo(@TypeOf(tools)).@"struct".field_names;
    const resource_names = @typeInfo(@TypeOf(resources)).@"struct".field_names;
    const prompt_names = @typeInfo(@TypeOf(prompts)).@"struct".field_names;
    const cache_ttl_ms: u64 = if (@hasField(Spec, "cache_ttl_ms")) spec.cache_ttl_ms else 0;
    const cache_scope: schema.CacheScope = if (@hasField(Spec, "cache_scope")) spec.cache_scope else .public;

    const tool_list = comptime blk: {
        var list: [tool_names.len]schema.Tool = undefined;
        for (tool_names, &list) |method, *tool| {
            const options = coerce(ToolOptions, @field(tools, method));
            const sig = Signature(App, method);
            const R = sig.Result;
            tool.* = .{
                .name = options.name orelse method,
                .title = options.title,
                .description = options.description,
                .inputSchema = .{ .raw = schema_gen.of(sig.Args) },
                .outputSchema = if (structured(R)) .{ .raw = outputSchema(R) } else null,
                .annotations = options.annotations,
            };
        }
        const final = list;
        break :blk final;
    };

    const skill_sources = comptime blk: {
        const paths = @typeInfo(@TypeOf(skills)).@"struct".field_names;
        var list: [paths.len]mcp.skills.Source = undefined;
        for (paths, &list) |path, *source| {
            const files = @field(skills, path);
            const file_paths = @typeInfo(@TypeOf(files)).@"struct".field_names;
            var file_list: [file_paths.len]mcp.skills.File = undefined;
            for (file_paths, &file_list) |file_path, *file| file.* = .{ .path = file_path, .content = @field(files, file_path) };
            const final_files = file_list;
            source.* = .{ .path = path, .files = &final_files };
        }
        const final = list;
        break :blk final;
    };
    const has_skills = skill_sources.len > 0;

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
    const resource_lists = comptime blk: {
        var fixed: []const schema.Resource = &.{};
        var templates: []const schema.ResourceTemplate = &.{};
        for (resource_names, resource_kinds) |method, kind| {
            const options = coerce(ResourceOptions, @field(resources, method));
            const sig = Signature(App, method);
            const mime = options.mime_type orelse defaultMime(sig.Result);
            switch (kind) {
                .fixed => fixed = fixed ++ &[_]schema.Resource{.{
                    .uri = options.uri,
                    .name = options.name orelse method,
                    .title = options.title,
                    .description = options.description,
                    .mimeType = mime,
                }},
                .template => templates = templates ++ &[_]schema.ResourceTemplate{.{
                    .uriTemplate = options.uri,
                    .name = options.name orelse method,
                    .title = options.title,
                    .description = options.description,
                    .mimeType = mime,
                }},
            }
        }
        break :blk .{ .fixed = fixed, .templates = templates };
    };

    const prompt_list = comptime blk: {
        var list: [prompt_names.len]schema.Prompt = undefined;
        for (prompt_names, &list) |method, *prompt| {
            const options = coerce(PromptOptions, @field(prompts, method));
            const Args = Signature(App, method).Args;
            const s = @typeInfo(Args).@"struct";
            var arguments: [s.field_names.len]schema.PromptArgument = undefined;
            for (s.field_names, s.field_types, s.field_attrs, &arguments) |name, F, attrs, *arg| {
                if (F != []const u8 and F != ?[]const u8)
                    @compileError("prompt " ++ method ++ ": argument " ++ name ++ " must be []const u8 or ?[]const u8");
                arg.* = .{
                    .name = name,
                    .description = if (@hasDecl(Args, "docs") and @hasField(@TypeOf(Args.docs), name)) @field(Args.docs, name) else null,
                    .required = F == []const u8 and attrs.default_value_ptr == null,
                };
            }
            const final_args = arguments;
            prompt.* = .{
                .name = options.name orelse method,
                .title = options.title,
                .description = options.description,
                .arguments = &final_args,
            };
        }
        const final = list;
        break :blk final;
    };

    return struct {
        const Self = @This();

        pub const Mcp = mcp.Server(Handler);

        handler: Handler,
        mcp: Mcp,

        pub const info: schema.Implementation = .{
            .name = spec.name,
            .version = spec.version,
            .title = if (@hasField(Spec, "title")) spec.title else null,
        };

        pub fn mcpOptions() mcp.Options {
            return .{
                .info = info,
                .instructions = if (@hasField(Spec, "instructions")) spec.instructions else null,
                // The registry answers directory reads too (its default).
                .extensions = if (has_skills) &.{mcp.skills.extension_with_directory_read} else &.{},
            };
        }

        pub const InitError = Mcp.InitError || mcp.skills.AddError;

        /// Initializes in place: the server points at `self.handler`, so
        /// `self` must not move afterwards. `app` is borrowed.
        pub fn init(self: *Self, io: Io, gpa: Allocator, app: *App) InitError!void {
            if (has_skills) {
                self.handler = .{ .core = .{ .app = app }, .skills = .init(gpa, .{ .ttl_ms = cache_ttl_ms, .cache_scope = cache_scope }) };
                errdefer self.handler.skills.deinit();
                for (skill_sources) |source| try self.handler.skills.add(source);
            } else self.handler = .{ .app = app };
            errdefer self.deinit();
            self.mcp = try .init(io, gpa, &self.handler, mcpOptions());
        }

        /// Frees what `init` took for skills; nothing otherwise.
        pub fn deinit(self: *Self) void {
            if (has_skills) self.handler.skills.deinit();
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

            try mcp.http.serve(&self.mcp, io, gpa, .{
                .address = address,
                .port = port_number,
                .allowed_hosts = hosts.items,
                .fallback = run_options.fallback,
                .auth = run_options.auth,
                .response_mode = run_options.response_mode,
            });
        }

        pub const Handler = if (has_skills) SkillsHandler else Core;

        /// `Core` plus the skills registry: its resources are listed beside
        /// the app's, read first, and the extension's methods go to it.
        pub const SkillsHandler = struct {
            core: Core,
            skills: mcp.skills.Registry,

            pub fn listTools(h: *SkillsHandler, req: *mcp.Request, p: schema.ListParams) !schema.ListToolsResult {
                return h.core.listTools(req, p);
            }
            pub fn callTool(h: *SkillsHandler, req: *mcp.Request, p: schema.CallToolParams) !schema.Outcome(schema.CallToolResult) {
                return h.core.callTool(req, p);
            }
            pub fn listResources(h: *SkillsHandler, req: *mcp.Request, p: schema.ListParams) !schema.ListResourcesResult {
                var result = try h.core.listResources(req, p);
                result.resources = try std.mem.concat(req.arena, schema.Resource, &.{ result.resources, try h.skills.resources(req.arena) });
                return result;
            }
            pub fn listResourceTemplates(h: *SkillsHandler, req: *mcp.Request, p: schema.ListParams) !schema.ListResourceTemplatesResult {
                return h.core.listResourceTemplates(req, p);
            }
            pub fn readResource(h: *SkillsHandler, req: *mcp.Request, p: schema.ReadResourceParams) !schema.ReadResourceResult {
                return (try h.skills.readResource(req, p.uri)) orelse h.core.readResource(req, p);
            }
            pub fn listPrompts(h: *SkillsHandler, req: *mcp.Request, p: schema.ListParams) !schema.ListPromptsResult {
                return h.core.listPrompts(req, p);
            }
            pub fn getPrompt(h: *SkillsHandler, req: *mcp.Request, p: schema.GetPromptParams) !schema.GetPromptResult {
                return h.core.getPrompt(req, p);
            }
            /// `skills/list`, `skills/get`, `resources/directory/read`.
            pub fn customRequest(h: *SkillsHandler, req: *mcp.Request) !?schema.Json {
                return h.skills.customRequest(req);
            }
        };

        /// The app's tools, resources and prompts.
        pub const Core = struct {
            app: *App,

            pub fn listTools(_: *Core, _: *mcp.Request, _: schema.ListParams) !schema.ListToolsResult {
                return .{ .tools = &tool_list, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            pub fn callTool(h: *Core, req: *mcp.Request, params: schema.CallToolParams) !schema.Outcome(schema.CallToolResult) {
                inline for (tool_names, tool_list) |method, tool| {
                    if (eql(u8, params.name, tool.name)) return h.runTool(method, tool.name, req, params);
                }
                return req.reject(.invalid_params, "Unknown tool");
            }

            fn runTool(
                h: *Core,
                comptime method: []const u8,
                comptime name: []const u8,
                req: *mcp.Request,
                params: schema.CallToolParams,
            ) !schema.Outcome(schema.CallToolResult) {
                const sig = Signature(App, method);
                var ctx: Context = .{ .request = req, .arena = req.arena, .io = req.io };
                const args = try decodeArgs(sig.Args, req, params.arguments, "arguments do not match the tool's input schema");
                const value = h.invoke(method, &ctx, args) catch |err| {
                    const e: anyerror = err;
                    if (e == error.OutOfMemory) return error.OutOfMemory;
                    if (e == error.Rejected) return error.Rejected;
                    const message = if (e == error.ToolFailed)
                        ctx.failure orelse "tool failed"
                    else
                        try std.fmt.allocPrint(req.arena, "{s} failed: {s}", .{ name, @errorName(e) });
                    return .{ .complete = .{
                        .content = try req.arena.dupe(schema.Content, &.{.fromText(message)}),
                        .isError = true,
                    } };
                };
                return toolResult(sig.Result, req.arena, value);
            }

            pub fn listResources(_: *Core, _: *mcp.Request, _: schema.ListParams) !schema.ListResourcesResult {
                return .{ .resources = resource_lists.fixed, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            pub fn listResourceTemplates(_: *Core, _: *mcp.Request, _: schema.ListParams) !schema.ListResourceTemplatesResult {
                return .{ .resourceTemplates = resource_lists.templates, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            pub fn readResource(h: *Core, req: *mcp.Request, params: schema.ReadResourceParams) !schema.ReadResourceResult {
                // Fixed URIs first, so a template never shadows one.
                inline for (resource_names, resource_kinds) |method, kind| {
                    if (kind == .fixed and eql(u8, params.uri, coerce(ResourceOptions, @field(resources, method)).uri))
                        return h.runResource(method, req, params.uri, .{});
                }
                inline for (resource_names, resource_kinds) |method, kind| {
                    if (kind == .template) {
                        const options = coerce(ResourceOptions, @field(resources, method));
                        const template = mcp.uri_template.Template.parse(req.arena, options.uri) catch |err| switch (err) {
                            error.OutOfMemory => |e| return e,
                            error.InvalidTemplate => unreachable, // checked by isTemplate's caller at comptime
                        };
                        const matched = template.match(req.arena, params.uri, .{}) catch |err| switch (err) {
                            error.OutOfMemory => |e| return e,
                            else => null,
                        };
                        if (matched) |m| return h.runResource(method, req, params.uri, m);
                    }
                }
                return req.resourceNotFound(params.uri);
            }

            fn runResource(h: *Core, comptime method: []const u8, req: *mcp.Request, uri: []const u8, matched: anytype) !schema.ReadResourceResult {
                const sig = Signature(App, method);
                const options = coerce(ResourceOptions, @field(resources, method));
                var ctx: Context = .{ .request = req, .arena = req.arena, .io = req.io };
                var args: sig.Args = undefined;
                if (@TypeOf(matched) == mcp.uri_template.Match) {
                    var object: json.ObjectMap = .empty;
                    for (matched.bindings) |b| switch (b.value) {
                        .string => |s| try object.put(req.arena, b.name, .{ .string = s }),
                        else => {},
                    };
                    args = try decodeArgs(sig.Args, req, .{ .object = object }, "the URI does not fit the resource's arguments");
                } else args = .{};
                const value = h.invoke(method, &ctx, args) catch |err| return protocolFailure(req, &ctx, err);
                const R = sig.Result;
                if (R == schema.ReadResourceResult) return value;
                const mime = options.mime_type orelse defaultMime(R);
                const text = if (comptime isString(R)) value else try json.Stringify.valueAlloc(req.arena, value, .{});
                return .{ .contents = try req.arena.dupe(schema.ResourceContents, &.{.{ .text = .{
                    .uri = uri,
                    .mimeType = mime,
                    .text = text,
                } }}) };
            }

            pub fn listPrompts(_: *Core, _: *mcp.Request, _: schema.ListParams) !schema.ListPromptsResult {
                return .{ .prompts = &prompt_list, .ttlMs = cache_ttl_ms, .cacheScope = cache_scope };
            }

            pub fn getPrompt(h: *Core, req: *mcp.Request, params: schema.GetPromptParams) !schema.GetPromptResult {
                inline for (prompt_names, prompt_list) |method, prompt| {
                    if (eql(u8, params.name, prompt.name)) {
                        const sig = Signature(App, method);
                        var ctx: Context = .{ .request = req, .arena = req.arena, .io = req.io };
                        const args = try decodeArgs(sig.Args, req, params.arguments, "arguments do not match the prompt");
                        const value = h.invoke(method, &ctx, args) catch |err| return protocolFailure(req, &ctx, err);
                        const R = sig.Result;
                        if (R == schema.GetPromptResult) return value;
                        if (R == []const schema.PromptMessage) return .{ .description = prompt.description, .messages = value };
                        if (comptime !isString(R)) @compileError("prompt " ++ method ++ " must return a string, []const schema.PromptMessage or schema.GetPromptResult");
                        return .{
                            .description = prompt.description,
                            .messages = try req.arena.dupe(schema.PromptMessage, &.{.{ .role = .user, .content = .fromText(value) }}),
                        };
                    }
                }
                return req.reject(.invalid_params, "Unknown prompt");
            }

            /// Calls method `method` of the app with whichever of the app,
            /// the context and the arguments it takes.
            fn invoke(h: *Core, comptime method: []const u8, ctx: *Context, args: Signature(App, method).Args) anyerror!Signature(App, method).Result {
                const f = @field(App, method);
                const F = @TypeOf(f);
                var call: std.meta.ArgsTuple(F) = undefined;
                inline for (@typeInfo(F).@"fn".param_types, 0..) |P, i| {
                    switch (comptime paramRole(App, P.?)) {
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

/// A resource or prompt that failed: a JSON-RPC error, since there is no
/// `isError` for them.
fn protocolFailure(req: *mcp.Request, ctx: *Context, err: anyerror) error{ Rejected, OutOfMemory } {
    if (err == error.OutOfMemory) return error.OutOfMemory;
    if (err == error.Rejected) return error.Rejected;
    const message = if (err == error.ToolFailed)
        ctx.failure orelse "failed"
    else
        try std.fmt.allocPrint(req.arena, "failed: {s}", .{@errorName(err)});
    return req.reject(.internal_error, message);
}

/// Decodes `value` (a JSON object, or absent) into `Args`, already checked
/// against the schema by the server for tools.
fn decodeArgs(comptime Args: type, req: *mcp.Request, value: ?json.Value, comptime mismatch: []const u8) !Args {
    if (@typeInfo(Args).@"struct".field_names.len == 0) return .{};
    const v = try withNulls(Args, req.arena, value orelse json.Value{ .object = .empty });
    return json.parseFromValueLeaky(Args, req.arena, v, .{ .ignore_unknown_fields = true }) catch |err| switch (err) {
        error.OutOfMemory => |e| return e,
        else => return req.reject(.invalid_params, mismatch),
    };
}

/// `value` with an explicit `null` for every `?T` field without a default
/// that it leaves out, at any depth. The schema does not require those
/// fields, but `std.json` only fills in absent fields that have a default.
/// Objects and arrays on the way to such a field are copied into `arena`;
/// `value` itself is not changed.
fn withNulls(comptime T: type, arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    if (comptime !hasBareOptional(T)) return value;
    switch (@typeInfo(T)) {
        .optional => |o| return if (value == .null) value else withNulls(o.child, arena, value),
        .pointer => |p| return items(p.child, arena, value),
        .array => |a| return items(a.child, arena, value),
        .@"struct" => |s| {
            if (value != .object) return value;
            var object = try value.object.clone(arena);
            inline for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| {
                if (object.getPtr(name)) |member| {
                    member.* = try withNulls(F, arena, member.*);
                } else if (@typeInfo(F) == .optional and attrs.default_value_ptr == null) {
                    try object.put(arena, name, .null);
                }
            }
            return .{ .object = object };
        },
        else => comptime unreachable,
    }
}

fn items(comptime T: type, arena: Allocator, value: json.Value) Allocator.Error!json.Value {
    if (value != .array) return value;
    var array: json.Array = try .initCapacity(arena, value.array.items.len);
    for (value.array.items) |item| array.appendAssumeCapacity(try withNulls(T, arena, item));
    return .{ .array = array };
}

/// Whether `T` has, at any depth, a `?T` struct field with no default.
fn hasBareOptional(comptime T: type) bool {
    if (T == json.Value or isString(T)) return false;
    return switch (@typeInfo(T)) {
        .optional => |o| hasBareOptional(o.child),
        .pointer => |p| p.size == .slice and hasBareOptional(p.child),
        .array => |a| hasBareOptional(a.child),
        .@"struct" => |s| for (s.field_types, s.field_attrs) |F, attrs| {
            if (@typeInfo(F) == .optional and attrs.default_value_ptr == null) break true;
            if (hasBareOptional(F)) break true;
        } else false,
        else => false,
    };
}

const ParamRole = enum { app, context, args };

fn paramRole(comptime App: type, comptime P: type) ParamRole {
    if (P == *App or P == *const App) return .app;
    if (P == *Context) return .context;
    if (@typeInfo(P) == .@"struct") return .args;
    @compileError("unsupported parameter type " ++ @typeName(P) ++ ": expected *App, *fastmzp.Context or an argument struct");
}

/// What a method of `App` takes and returns.
fn Signature(comptime App: type, comptime method: []const u8) type {
    if (!@hasDecl(App, method)) @compileError(@typeName(App) ++ " has no pub method " ++ method);
    const F = @TypeOf(@field(App, method));
    const info = @typeInfo(F).@"fn";
    var args_type: type = struct {};
    var seen_args = false;
    for (info.param_types) |P| {
        const T = P orelse @compileError(method ++ ": generic parameters are not supported");
        if (paramRole(App, T) == .args) {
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

/// `value` (typically an anonymous struct literal from a spec) as a `T`,
/// field by field, so nested literals coerce too.
fn coerce(comptime T: type, comptime value: anytype) T {
    const V = @TypeOf(value);
    if (V == T) return value;
    switch (@typeInfo(T)) {
        .optional => |o| return coerce(o.child, value),
        .@"struct" => |s| if (@typeInfo(V) == .@"struct") {
            var out: T = undefined;
            inline for (s.field_names, s.field_types, s.field_attrs) |name, F, attrs| {
                @field(out, name) = if (@hasField(V, name))
                    coerce(F, @field(value, name))
                else
                    attrs.defaultValue(F) orelse @compileError("missing field " ++ name ++ " of " ++ @typeName(T));
            }
            inline for (@typeInfo(V).@"struct".field_names) |name| {
                if (!@hasField(T, name)) @compileError(@typeName(T) ++ " has no field " ++ name);
            }
            return out;
        },
        else => {},
    }
    return value;
}

fn isString(comptime T: type) bool {
    return T == []const u8 or T == []u8 or T == [:0]const u8 or T == [:0]u8;
}

/// Whether a tool returning `R` reports `structuredContent`.
fn structured(comptime R: type) bool {
    return !(R == void or isString(R) or R == []const schema.Content or
        R == schema.CallToolResult or R == schema.Outcome(schema.CallToolResult));
}

fn outputSchema(comptime R: type) []const u8 {
    if (schema_gen.isObject(R)) return schema_gen.of(R);
    return "{\"type\":\"object\",\"properties\":{\"result\":" ++ schema_gen.of(R) ++
        "},\"required\":[\"result\"],\"x-fastmcp-wrap-result\":true}";
}

fn defaultMime(comptime R: type) []const u8 {
    return if (isString(R)) "text/plain" else "application/json";
}

fn toolResult(comptime R: type, arena: Allocator, value: R) !schema.Outcome(schema.CallToolResult) {
    if (R == schema.Outcome(schema.CallToolResult)) return value;
    if (R == schema.CallToolResult) return .{ .complete = value };
    if (R == void) return .{ .complete = .{ .content = &.{} } };
    if (R == []const schema.Content) return .{ .complete = .{ .content = value } };
    if (comptime isString(R)) return .{ .complete = .{ .content = try arena.dupe(schema.Content, &.{.fromText(value)}) } };
    const text = if (comptime schema_gen.isObject(R))
        try json.Stringify.valueAlloc(arena, value, .{})
    else
        try json.Stringify.valueAlloc(arena, .{ .result = value }, .{});
    return .{ .complete = .{
        .content = try arena.dupe(schema.Content, &.{.fromText(text)}),
        .structuredContent = .{ .raw = text },
    } };
}

pub const testing = @import("testing.zig");

test {
    _ = schema_gen;
    _ = @import("tests.zig");
}

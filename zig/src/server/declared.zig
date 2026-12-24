//! What a server declares, worked out from its options and the signatures of
//! the app's methods at compile time.

const std = @import("std");
const mcp = @import("mcp");
const zschema = @import("zschema");
const schema = mcp.schema;
const decode = @import("../decode.zig");
const method_mod = @import("../method.zig");
const middleware = @import("../middleware.zig");
const options_mod = @import("../options.zig");
const result = @import("../result.zig");
const routes = @import("../routes.zig");
const Skill = @import("../skill.zig").Skill;
const coerce = options_mod.coerce;
const Settings = options_mod.Settings;
const ToolOptions = options_mod.ToolOptions;
const TaskMode = options_mod.TaskMode;
const ResourceOptions = options_mod.ResourceOptions;
const PromptOptions = options_mod.PromptOptions;
const EventOptions = options_mod.EventOptions;
const ExtensionMethod = options_mod.ExtensionMethod;

pub fn Declared(comptime App: type, comptime spec: anytype) type {
    return struct {
        pub const settings = Settings.of(spec);
        pub const tools = options_mod.keyed(spec, .tools);
        pub const resources = options_mod.keyed(spec, .resources);
        pub const prompts = options_mod.keyed(spec, .prompts);
        pub const tool_names = @typeInfo(@TypeOf(tools)).@"struct".field_names;
        pub const resource_names = @typeInfo(@TypeOf(resources)).@"struct".field_names;
        pub const prompt_names = @typeInfo(@TypeOf(prompts)).@"struct".field_names;

        pub const tool_modes = blk: {
            @setEvalBranchQuota(100_000);
            var modes: [tool_names.len]TaskMode = undefined;
            for (tool_names, &modes) |method, *mode| {
                mode.* = coerce(ToolOptions, @field(tools, method)).task;
                if (settings.serial and mode.* != .forbidden)
                    @compileError("." ++ method ++ " has .task, and in the background it would hold up every other call of a .serial server");
            }
            const final = modes;
            break :blk final;
        };
        pub const mount_spec = options_mod.keyed(spec, .mount);
        pub const mount_names = @typeInfo(@TypeOf(mount_spec)).@"struct".field_names;
        pub const Children = ChildrenOf(App, mount_spec);

        pub const has_tasks = for (tool_modes) |mode| {
            if (mode != .forbidden) break true;
        } else for (@typeInfo(Children).@"struct".field_types) |Child| {
            if (Child != void and Child.uses_tasks) break true;
        } else false;

        pub const middleware_fields = options_mod.keyed(spec, .middleware);
        pub const MiddlewarePointers = MiddlewareOf(App, middleware_fields);
        pub const Chain = middleware.Chain(MiddlewarePointers);
        pub const authorizer_names: []const []const u8 = blk: {
            var names: []const []const u8 = &.{};
            for (middleware_fields) |name| if (@FieldType(App, name) == middleware.Authorize) {
                names = names ++ &[_][]const u8{name};
            };
            break :blk names;
        };

        pub const event_spec = options_mod.keyed(spec, .events);
        pub const event_names = @typeInfo(@TypeOf(event_spec)).@"struct".field_names;
        pub const has_events = event_names.len > 0;
        pub const event_options = blk: {
            var list: [event_names.len]EventOptions = undefined;
            for (event_names, &list) |name, *o| {
                o.* = coerce(EventOptions, @field(event_spec, name));
                if (@typeInfo(o.payload) != .@"struct") @compileError("event " ++ name ++ ": payload must be a struct");
                _ = method_mod.Signature(App, o.read);
            }
            const final = list;
            break :blk final;
        };

        pub const route_spec = options_mod.keyed(spec, .routes);
        pub const route_names = @typeInfo(@TypeOf(route_spec)).@"struct".field_names;

        pub const tool_list = blk: {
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

        pub const skill_list: []const Skill = options_mod.skillsOf(options_mod.keyed(spec, .skills));
        pub const has_skills = skill_list.len > 0 or settings.skill_dirs.len > 0 or settings.load_skills != null;

        pub const extension_spec = options_mod.keyed(spec, .extensions);
        pub const extension_ids = @typeInfo(@TypeOf(extension_spec)).@"struct".field_names;
        pub const CustomExtension = struct { id: []const u8, settings: []const u8, methods: []const mcp.Extension.Method, app_methods: []const []const u8 };
        pub const custom_extensions = blk: {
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
        pub const skills_slot = !@hasField(@TypeOf(extension_spec), mcp.skills.extension_id);
        pub const extension_count = custom_extensions.len + @intFromBool(has_tasks) + @intFromBool(has_events) + @intFromBool(skills_slot);

        pub const ResourceKind = enum { fixed, template };
        pub const resource_kinds = blk: {
            var kinds: [resource_names.len]ResourceKind = undefined;
            for (resource_names, &kinds) |method, *kind| {
                const options = coerce(ResourceOptions, @field(resources, method));
                kind.* = if (mcp.uri_template.isTemplate(options.uri)) .template else .fixed;
            }
            const final = kinds;
            break :blk final;
        };
        pub const prompt_list = blk: {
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

        comptime {
            @setEvalBranchQuota(100_000);
            if (settings.list_page_size == 0) @compileError(".list_page_size must be at least 1");
            if (settings.cache_scope == .public and authorizer_names.len > 0)
                @compileError(".cache_scope = .public lets one caller's lists be shown to another, which middleware.Authorize must not allow");
            for (tool_names) |name| {
                _ = method_mod.Signature(App, name);
                if (coerce(ToolOptions, @field(tools, name)).timeout_ms == 0) @compileError("tool " ++ name ++ ": .timeout_ms must be at least 1");
            }
            for (prompt_names) |name| _ = method_mod.Signature(App, name);
            if (settings.completion) |name| method_mod.checkCompletion(App, name);
            for (settings.visibility) |rule| if (rule.of.picksNothing()) @compileError("a .visibility rule picks nothing; .all = true picks every component");
            for (route_names) |name| {
                method_mod.checkRoute(App, name);
                routes.checkPath(coerce(routes.RouteOptions, @field(route_spec, name)).path);
            }
            for (resource_names) |name| method_mod.checkUri(App, name, coerce(ResourceOptions, @field(resources, name)).uri);
            if (settings.load_skills) |name| method_mod.checkLoader(App, name);
        }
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

//! fastmcp: the ergonomic layer over `mcp`, in the spirit of python's
//! FastMCP. Tools, resources and prompts are plain methods on your own
//! struct; their schemas come from the parameter and return types.
//!
//! ```zig
//! const Calculator = struct {
//!     const Pair = struct { a: i64, b: i64 };
//!
//!     pub fn add(args: Pair) i64 {
//!         return args.a +| args.b;
//!     }
//! };
//!
//! const Server = fastmcp.Server(Calculator, .{
//!     .name = "calculator",
//!     .version = "0.1.0",
//!     .tools = .{ .add = .{ .description = "Add two integers." } },
//! });
//!
//! pub fn main(init: std.process.Init) !void {
//!     var calculator: Calculator = .{};
//!     try Server.run(&calculator, init, .{});
//! }
//! ```
//!
//! Each entry of `.tools`, `.resources` and `.prompts` names a `pub` method
//! of the app. A method takes, in any order and each optional, the app
//! (`*App`), the request context (`*fastmcp.Context`) and one argument
//! struct, whose fields are the tool's (or template's, or prompt's)
//! arguments: all that a client is shown or can set. See `Server` for what
//! each may return.
//!
//! Requests are answered at the same time, so methods that share state which
//! changes take a lock around it.

/// The slim layer underneath, for anything fastmcp does not wrap.
pub const mcp = @import("mcp");

/// An app and its options as an MCP server.
pub const Server = @import("server.zig").Server;
/// What a method of the app is given about the request it answers.
pub const Context = @import("Context.zig");

const options = @import("options.zig");
/// The options of `Server` that do not name the app's methods or fields.
pub const Settings = options.Settings;
pub const SkillOptions = options.SkillOptions;
pub const ToolOptions = options.ToolOptions;
pub const ToolAnnotations = mcp.schema.ToolAnnotations;
pub const TaskMode = options.TaskMode;
pub const ResourceOptions = options.ResourceOptions;
pub const PromptOptions = options.PromptOptions;
pub const CompletionRequest = options.CompletionRequest;
pub const Completion = options.Completion;
pub const MountOptions = options.MountOptions;
pub const EventOptions = options.EventOptions;
pub const EventPoll = options.EventPoll;
pub const EventBatch = options.EventBatch;
pub const Event = options.Event;
pub const ExtensionMethod = options.ExtensionMethod;
pub const RunOptions = options.RunOptions;

/// Tools, resources, resource templates and prompts as values, as lists in
/// middleware, providers and transforms have them.
pub const components = @import("components.zig");
pub const Tool = components.Tool;
pub const Resource = components.Resource;
pub const Template = components.Template;
pub const Prompt = components.Prompt;
/// What a component is, for providers and transforms of every kind.
pub const Kind = components.Kind;
/// What tells one component from another.
pub const Key = components.Key;
/// Component versions: their order, and ranges of them.
pub const Version = @import("Version.zig");

const providers = @import("provider.zig");
/// A source of components beside the app's own methods (`.mount`).
pub const Provider = providers.Provider;
/// Components added and removed while the server runs.
pub const Registry = @import("registry.zig").Registry;
/// Changes what a provider or a server shows.
pub const Transform = providers.Transform;
/// The transforms fastmcp ships.
pub const transforms = @import("transforms.zig");
/// Code that runs around every message (`.middleware`).
pub const middleware = @import("middleware.zig");

/// An Agent Skill as a value (see `skill.zig`).
pub const Skill = @import("skill.zig").Skill;
/// The skill catalog behind `.skills`, `.skill_dirs` and `.load_skills`.
pub const skills = @import("catalog.zig");
/// The events extension behind `.events`, for servers and clients.
pub const events = @import("events.zig");

const routes = @import("routes.zig");
/// Plain HTTP endpoints beside the MCP one (`.routes`).
pub const RouteOptions = routes.RouteOptions;
pub const HttpRequest = routes.HttpRequest;
pub const HttpResponse = routes.HttpResponse;

/// Checks of bearer tokens, for `RunOptions.auth`.
pub const auth = @import("auth.zig");
const access = @import("access.zig");
/// A condition on who may use a component (`.auth`, `middleware.Authorize`).
pub const Check = access.Check;
pub const Subject = access.Subject;

/// Where what outlives a request is kept, such as cached responses.
pub const Store = @import("store.zig").Store;
pub const MemoryStore = @import("store.zig").Memory;

pub const testing = @import("testing.zig");

test {
    _ = @import("access_tests.zig");
    _ = @import("arguments.zig");
    _ = @import("auth.zig");
    _ = @import("auth_tests.zig");
    _ = @import("cache_tests.zig");
    _ = @import("catalog_tests.zig");
    _ = @import("components.zig");
    _ = @import("events.zig");
    _ = @import("options.zig");
    _ = @import("events_client.zig");
    _ = @import("events_tests.zig");
    _ = @import("fetch.zig");
    _ = @import("jose.zig");
    _ = @import("jose/curves.zig");
    _ = @import("jose_tests.zig");
    _ = @import("middleware.zig");
    _ = @import("middleware/authorize.zig");
    _ = @import("middleware/cache.zig");
    _ = @import("middleware/errors.zig");
    _ = @import("middleware/limits.zig");
    _ = @import("middleware/log.zig");
    _ = @import("middleware_tests.zig");
    _ = @import("mount_tests.zig");
    _ = @import("registry.zig");
    _ = @import("routes.zig");
    _ = @import("serving_tests.zig");
    _ = @import("skill.zig");
    _ = @import("skills_tests.zig");
    _ = @import("store.zig");
    _ = @import("tests.zig");
    _ = @import("transforms.zig");
    _ = @import("Version.zig");
    _ = @import("wire.zig");
}

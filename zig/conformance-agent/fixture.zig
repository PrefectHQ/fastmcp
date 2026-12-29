//! The server that every language's agent serves.

const std = @import("std");
const fastmcp = @import("fastmcp");
const mcp = @import("mcp");

const schema = mcp.schema;
const Context = fastmcp.Context;

const pixel_base64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8BQDwAEgAF/pooBPQAAAABJRU5ErkJggg==";
const languages = [_][]const u8{ "python", "pytorch", "typescript" };

const Typed = struct {
    count: i64,
    flag: bool,
    tags: []const []const u8,
    ratio: f64 = 0.5,
    note: ?[]const u8 = null,
};

const Search = struct {
    query: []const u8,
    state: enum { open, closed, all } = .open,
    labels: []const []const u8 = &.{},
    filters: []const struct { field: []const u8, value: []const u8 } = &.{},
    limit: i64 = 20,

    pub const json_schema = .{ .fields = .{
        .query = .{ .description = "Text to look for." },
        .limit = .{ .minimum = 1, .maximum = 100 },
    } };
};

const Report = struct { city: []const u8, celsius: f64, conditions: []const []const u8 };

const AlertFired = struct { project: []const u8 };

const history = [_]fastmcp.Event(AlertFired){
    .{ .event_id = "alert-1", .timestamp = "2026-01-01T00:00:00Z", .data = .{ .project = "api" } },
    .{ .event_id = "alert-2", .timestamp = "2026-01-02T00:00:00Z", .data = .{ .project = "web" } },
    .{ .event_id = "alert-3", .timestamp = "2026-01-03T00:00:00Z", .data = .{ .project = "api" } },
};

const Kit = struct {
    pub fn ping() []const u8 {
        return "pong";
    }

    pub fn hello() []const u8 {
        return "Hello from the kit.";
    }

    const Server = fastmcp.Server(Kit, .{
        .name = "kit",
        .version = "0.0.0",
        .tools = .{ .ping = .{ .description = "Answer from the mounted server." } },
        .prompts = .{ .hello = .{ .description = "Prompt from the mounted server." } },
    });
};

pub const Fixture = struct {
    kit: Kit = .{},

    pub fn echo(args: struct { text: []const u8 }) []const u8 {
        return args.text;
    }

    pub fn add(args: struct { a: f64, b: f64 }) f64 {
        return args.a + args.b;
    }

    pub fn fail(ctx: *Context) ![]const u8 {
        return ctx.fail("boom", .{});
    }

    pub fn crash() ![]const u8 {
        return error.kaboom;
    }

    pub fn typed(args: Typed) Typed {
        return args;
    }

    pub fn search(args: Search) Search {
        return args;
    }

    pub fn links() []const schema.Content {
        return &.{
            .{ .text = .{ .text = "two files" } },
            .{ .resource_link = .{ .uri = "fixture://greeting", .name = "greeting" } },
            .{ .resource = .{ .resource = .{ .text = .{ .uri = "fixture://files/a.txt", .mimeType = "text/plain", .text = "a.txt" } } } },
        };
    }

    pub fn chart() []const u8 {
        return "chart";
    }

    pub fn build(ctx: *Context, args: struct { target: []const u8 }) ![]const u8 {
        return ctx.print("built {s}", .{args.target});
    }

    pub fn report(args: struct { city: []const u8 }) Report {
        return .{ .city = args.city, .celsius = 21.5, .conditions = &.{ "clear", "dry" } };
    }

    pub fn numbers() []const i64 {
        return &.{ 1, 2, 3 };
    }

    pub fn nothing() void {}

    pub fn picture() []const schema.Content {
        return &.{.{ .image = .{ .data = pixel_base64, .mimeType = "image/png" } }};
    }

    pub fn progress(ctx: *Context, args: struct { steps: u32 }) ![]const u8 {
        for (1..args.steps + 1) |step| {
            try ctx.progress(@floatFromInt(step), @floatFromInt(args.steps), try ctx.print("step {d}", .{step}));
        }
        return "done";
    }

    /// Sends no messages: the protocol deprecates them, and the library has none.
    pub fn logs() []const u8 {
        return "logged";
    }

    pub fn ask(ctx: *Context) ![]const u8 {
        return switch (try ctx.elicit("name", struct { name: []const u8 }, "What is your name?")) {
            .accept => |person| ctx.print("Hello, {s}!", .{person.name}),
            .decline, .cancel => "No name given.",
        };
    }

    pub fn slow(ctx: *Context) ![]const u8 {
        try ctx.io.sleep(.fromSeconds(2), .awake);
        return "too late";
    }

    pub fn hidden() []const u8 {
        return "you should not see this";
    }

    pub fn chartPage() []const u8 {
        return "<h1>chart</h1>";
    }

    pub fn greeting() []const u8 {
        return "hello";
    }

    pub fn pixel() schema.ReadResourceResult {
        return .{ .contents = &.{.{ .blob = .{ .uri = "fixture://pixel", .mimeType = "image/png", .blob = pixel_base64 } }} };
    }

    pub fn profile(ctx: *Context, args: struct { user_id: []const u8 }) !struct { id: []const u8, name: []const u8 } {
        return .{ .id = args.user_id, .name = try ctx.print("user-{s}", .{args.user_id}) };
    }

    pub fn files(args: struct { path: []const u8 }) []const u8 {
        return args.path;
    }

    pub fn greet(ctx: *Context, args: struct { name: []const u8 }) ![]const u8 {
        return ctx.print("Say hello to {s}.", .{args.name});
    }

    pub fn review(ctx: *Context, args: struct { code: []const u8, language: []const u8 = "python" }) ![]const schema.PromptMessage {
        const request = try ctx.print("Review this {s}: {s}", .{ args.language, args.code });
        return ctx.arena.dupe(schema.PromptMessage, &.{
            .{ .role = .user, .content = .fromText(request) },
            .{ .role = .assistant, .content = .fromText("On it.") },
        });
    }

    pub fn complete(ctx: *Context, request: fastmcp.CompletionRequest) ![]const []const u8 {
        if (request.of != .prompt or !std.mem.eql(u8, request.of.prompt, "review") or !std.mem.eql(u8, request.argument, "language")) return &.{};
        var matching: std.ArrayList([]const u8) = .empty;
        for (languages) |name| if (std.mem.startsWith(u8, name, request.value)) try matching.append(ctx.arena, name);
        return matching.items;
    }

    /// Serves a fixed history, where the cursor is a position in it.
    pub fn readAlerts(ctx: *Context, poll: fastmcp.EventPoll(AlertFired)) !fastmcp.EventBatch(AlertFired) {
        const start = if (poll.cursor) |cursor| std.fmt.parseInt(usize, cursor, 10) catch history.len + 1 else history.len;
        if (start > history.len) return ctx.reject(.invalid_params, "bad cursor");
        const end = @min(history.len, start + (poll.max_events orelse history.len));
        return .{ .events = history[start..end], .cursor = try ctx.print("{d}", .{end}), .has_more = end < history.len };
    }
};

pub const Server = fastmcp.Server(Fixture, .{
    .name = "conformance-fixture",
    .version = "0.0.0",
    .instructions = "Call echo first.",
    .list_page_size = 50,
    .tools = .{
        .echo = .{ .description = "Return the text unchanged." },
        .add = .{ .description = "Add two numbers." },
        .fail = .{ .description = "Fail with a message meant for the caller." },
        .crash = .{ .description = "Fail with an error nobody planned for." },
        .typed = .{ .description = "Return the arguments as the tool received them." },
        .search = .{ .description = "Take the kinds of arguments that published servers take." },
        .links = .{ .description = "Return text, a link to a resource, and a resource." },
        .chart = .{
            .description = "Show a chart to a host that renders apps.",
            .meta = schema.Json{ .raw = "{\"ui\":{\"resourceUri\":\"ui://fixture/chart.html\"}}" },
        },
        .build = .{ .description = "Run as a background task for a client that supports them.", .task = .optional },
        .report = .{
            .title = "City report",
            .description = "Return an object with a declared output schema.",
            .annotations = .{ .readOnlyHint = true },
        },
        .numbers = .{ .description = "Return a list." },
        .nothing = .{ .description = "Return nothing." },
        .picture = .{ .description = "Return an image." },
        .progress = .{ .description = "Report progress once per step." },
        .logs = .{ .description = "Send one info and one warning message." },
        .ask = .{ .description = "Ask the client for a name, then greet it." },
        .slow = .{ .description = "Run past its own timeout.", .timeout_ms = 50 },
        .hidden = .{ .description = "Never listed, because it is disabled." },
    },
    .visibility = &.{.{ .enabled = false, .of = .{ .names = &.{"hidden"}, .kinds = &.{.tool} } }},
    .resources = .{
        .chartPage = .{ .uri = "ui://fixture/chart.html", .mime_type = "text/html;profile=mcp-app" },
        .greeting = .{ .uri = "fixture://greeting", .mime_type = "text/plain" },
        .pixel = .{ .uri = "fixture://pixel", .mime_type = "image/png" },
        .profile = .{ .uri = "fixture://users/{user_id}/profile", .mime_type = "application/json" },
        // Reserved expansion is how a variable spans slashes here: `{path*}` does not compile.
        .files = .{ .uri = "fixture://files/{+path}", .mime_type = "text/plain" },
    },
    .prompts = .{
        .greet = .{ .description = "Greet someone." },
        .review = .{ .description = "Ask for a code review." },
    },
    .completion = "complete",
    .skills = &.{fastmcp.Skill.define(.{
        .name = "release-notes",
        .description = "Write release notes.",
        .instructions = "List what changed.",
        .files = .{ .@"template.md" = "# Release" },
    })},
    .events = .{ .@"alert.fired" = .{ .payload = AlertFired, .read = "readAlerts", .description = "An alert fired." } },
    .event_poll_ms = 1000,
    .mount = .{ .kit = .{ .server = Kit.Server, .namespace = "kit" } },
});

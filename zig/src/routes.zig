//! Plain HTTP endpoints beside the MCP one (`.routes`): health checks,
//! webhooks, small APIs. Paths, methods and refusals behave as python
//! FastMCP's `custom_route`.

const std = @import("std");
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;
const mcp = @import("mcp");
const Method = std.http.Method;
const log = std.log.scoped(.fastmcp);

pub const RouteOptions = struct {
    /// `{name}` stands for one segment: `/items/{id}`.
    path: []const u8,
    /// `GET` also answers `HEAD`.
    methods: []const Method = &.{.GET},
};

/// What a route's method is given. Borrowed until it returns.
///
/// A route is not behind the MCP endpoint's authorization, nor behind its
/// `Host` and `Origin` checks.
pub const HttpRequest = struct {
    http: *std.http.Server.Request,
    arena: Allocator,
    io: Io,
    method: Method,
    headers: mcp.Headers,
    /// Without the query, percent-decoded.
    path: []const u8,
    /// What follows the `?`, as it was sent.
    query: []const u8,
    params: []const Pair = &.{},
    read: bool = false,

    pub const Pair = struct { name: []const u8, value: []const u8 };

    /// What stands in the path for `{name}`.
    pub fn param(r: *const HttpRequest, name: []const u8) ?[]const u8 {
        for (r.params) |p| if (eql(u8, p.name, name)) return p.value;
        return null;
    }

    /// The first value of `name` in the query, decoded.
    pub fn queryParam(r: *const HttpRequest, name: []const u8) Allocator.Error!?[]const u8 {
        var pairs = std.mem.tokenizeScalar(u8, r.query, '&');
        while (pairs.next()) |pair| {
            const end = std.mem.indexOfScalar(u8, pair, '=') orelse pair.len;
            if (!eql(u8, try formDecode(r.arena, pair[0..end]), name)) continue;
            return try formDecode(r.arena, if (end < pair.len) pair[end + 1 ..] else "");
        }
        return null;
    }

    /// Header `name` (case-insensitive).
    pub fn header(r: *const HttpRequest, name: []const u8) ?[]const u8 {
        return r.headers.get(name);
    }

    /// The body, once. `error.StreamTooLong` when it has more than `limit`
    /// bytes.
    pub fn body(r: *HttpRequest, limit: usize) ![]const u8 {
        std.debug.assert(!r.read);
        r.read = true;
        const buffer = try r.arena.alloc(u8, 4096);
        const reader = try r.http.readerExpectContinue(buffer);
        return reader.allocRemaining(r.arena, .limited(limit));
    }
};

pub const HttpResponse = struct {
    status: std.http.Status = .ok,
    content_type: ?[]const u8 = "text/plain; charset=utf-8",
    headers: []const std.http.Header = &.{},
    body: []const u8 = "",

    /// `value` as JSON.
    pub fn fromJson(arena: Allocator, value: anytype) Allocator.Error!HttpResponse {
        return .{ .content_type = "application/json", .body = try mcp.json_text.valueAlloc(arena, value, .{}) };
    }
};

/// One route, with what answers it.
pub const Route = struct {
    options: RouteOptions,
    ptr: *anyopaque,
    runFn: *const fn (ptr: *anyopaque, request: *HttpRequest) anyerror!HttpResponse,
};

/// Answers every request outside the MCP endpoint.
pub const Router = struct {
    /// Of two that fit, the first answers.
    routes: []const Route,
    /// The MCP endpoint's path.
    endpoint: []const u8,
    io: Io,
    /// For paths no route has.
    fallback: ?mcp.http.Route = null,

    pub fn route(r: *Router) mcp.http.Route {
        return .{ .ptr = r, .handleFn = handle };
    }

    fn handle(ptr: *anyopaque, http: *std.http.Server.Request, arena: Allocator) mcp.http.HandleError!bool {
        const r: *Router = @ptrCast(@alignCast(ptr));
        const head = try arena.dupe(u8, http.head_buffer);
        const target = try arena.dupe(u8, http.head.target);
        const end = std.mem.indexOfScalar(u8, target, '?') orelse target.len;
        const path = try percentDecode(arena, target[0..end]);

        var request: HttpRequest = .{
            .http = http,
            .arena = arena,
            .io = r.io,
            .method = http.head.method,
            .headers = .{ .raw = head },
            .path = path,
            .query = if (end < target.len) target[end + 1 ..] else "",
        };
        var other: ?*const Route = null;
        for (r.routes) |*candidate| {
            const params = try match(arena, candidate.options.path, path) orelse continue;
            if (!allows(candidate.options, request.method)) {
                if (other == null) other = candidate;
                continue;
            }
            request.params = params;
            const response = candidate.runFn(candidate.ptr, &request) catch |err| switch (err) {
                error.Canceled => return error.Canceled,
                error.WriteFailed => return error.WriteFailed,
                else => failed: {
                    log.warn("{s} {s} failed: {s}", .{ @tagName(request.method), candidate.options.path, @errorName(err) });
                    break :failed HttpResponse{ .status = .internal_server_error, .body = "Internal Server Error" };
                },
            };
            return respond(&request, response);
        }
        if (other) |candidate| {
            const allow = [_]std.http.Header{.{ .name = "allow", .value = try allowed(arena, candidate.options) }};
            return respond(&request, .{ .status = .method_not_allowed, .headers = &allow, .body = "Method Not Allowed" });
        }
        if (r.fallback) |next| return next.handleFn(next.ptr, http, arena);
        if (try r.turned(arena, target[0..end], path)) |there| {
            const location = [_]std.http.Header{.{ .name = "location", .value = if (end < target.len) try std.mem.concat(arena, u8, &.{ there, target[end..] }) else there }};
            return respond(&request, .{ .status = .temporary_redirect, .content_type = null, .headers = &location });
        }
        return respond(&request, .{ .status = .not_found, .body = "Not Found" });
    }

    /// `raw` with its last slash taken away or added, when that leads
    /// somewhere.
    fn turned(r: *const Router, arena: Allocator, raw: []const u8, path: []const u8) Allocator.Error!?[]const u8 {
        if (path.len < 2 or raw[raw.len - 1] == '/' and path[path.len - 1] != '/') return null;
        const cut = path[path.len - 1] == '/';
        if (cut and raw[raw.len - 1] != '/') return null;
        const there = if (cut) path[0 .. path.len - 1] else try std.mem.concat(arena, u8, &.{ path, "/" });
        const leads = eql(u8, there, r.endpoint) or for (r.routes) |candidate| {
            if (try match(arena, candidate.options.path, there) != null) break true;
        } else false;
        if (!leads) return null;
        return if (cut) raw[0 .. raw.len - 1] else try std.mem.concat(arena, u8, &.{ raw, "/" });
    }
};

fn respond(request: *const HttpRequest, response: HttpResponse) mcp.http.HandleError!bool {
    var headers: std.ArrayList(std.http.Header) = .empty;
    if (response.content_type) |value| try headers.append(request.arena, .{ .name = "content-type", .value = value });
    try headers.appendSlice(request.arena, response.headers);
    for (headers.items) |h| if (std.mem.indexOfAny(u8, h.name, "\r\n:") != null or std.mem.indexOfAny(u8, h.value, "\r\n") != null) {
        log.warn("a route's response header {s} would break the response, so it is not sent", .{h.name});
        request.http.respond("Internal Server Error", .{ .status = .internal_server_error, .keep_alive = false }) catch return error.WriteFailed;
        return false;
    };
    // A body left half read would be taken for the next request.
    const keep = !request.read or request.http.server.reader.state == .ready;
    try request.http.respond(response.body, .{ .status = response.status, .extra_headers = headers.items, .keep_alive = keep });
    return keep;
}

fn allows(options: RouteOptions, method: Method) bool {
    for (options.methods) |m| if (m == method or (m == .GET and method == .HEAD)) return true;
    return false;
}

fn allowed(arena: Allocator, options: RouteOptions) Allocator.Error![]const u8 {
    var names: std.ArrayList([]const u8) = .empty;
    for (options.methods) |m| try names.append(arena, @tagName(m));
    if (allows(options, .HEAD) and std.mem.indexOfScalar(Method, options.methods, .HEAD) == null) try names.append(arena, "HEAD");
    return std.mem.join(arena, ", ", names.items);
}

/// What `path` has for the names in `pattern`, or null when it does not fit.
fn match(arena: Allocator, pattern: []const u8, path: []const u8) Allocator.Error!?[]const HttpRequest.Pair {
    var params: std.ArrayList(HttpRequest.Pair) = .empty;
    var want = std.mem.splitScalar(u8, pattern, '/');
    var have = std.mem.splitScalar(u8, path, '/');
    while (want.next()) |segment| {
        const given = have.next() orelse return null;
        if (segment.len > 2 and segment[0] == '{' and segment[segment.len - 1] == '}') {
            if (given.len == 0) return null;
            try params.append(arena, .{ .name = segment[1 .. segment.len - 1], .value = given });
        } else if (!eql(u8, segment, given)) return null;
    }
    return if (have.next() == null) params.items else null;
}

/// Refuses, at compile time, a path no request could have.
pub fn checkPath(comptime path: []const u8) void {
    if (path.len == 0 or path[0] != '/') @compileError("a route's path starts with /, unlike \"" ++ path ++ "\"");
    var segments = std.mem.splitScalar(u8, path, '/');
    while (segments.next()) |segment| {
        const whole = segment.len > 2 and segment[0] == '{' and segment[segment.len - 1] == '}';
        const name = if (whole) segment[1 .. segment.len - 1] else segment;
        if (std.mem.indexOfAny(u8, name, "{}") != null) @compileError("in a route's path, {name} is a whole segment: " ++ path);
    }
}

fn percentDecode(arena: Allocator, text: []const u8) Allocator.Error![]const u8 {
    return std.Uri.percentDecodeInPlace(try arena.dupe(u8, text));
}

fn formDecode(arena: Allocator, text: []const u8) Allocator.Error![]const u8 {
    const copy = try arena.dupe(u8, text);
    std.mem.replaceScalar(u8, copy, '+', ' ');
    return std.Uri.percentDecodeInPlace(copy);
}

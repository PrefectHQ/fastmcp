//! One HTTP request with a limit on its time and its answer's size, for
//! what servers ask of others: keys, token introspection.

const std = @import("std");
const Io = std.Io;
const http = std.http;
const Allocator = std.mem.Allocator;

pub const Request = struct {
    url: []const u8,
    method: http.Method = .GET,
    headers: []const http.Header = &.{},
    body: ?[]const u8 = null,
    timeout: Io.Duration = .fromSeconds(10),
    /// A longer answer is an error.
    max_bytes: usize = 1024 * 1024,
};

pub const Response = struct {
    status: http.Status,
    body: []const u8,
};

/// Sends requests. Type-erased, so that a test or a program with its own
/// HTTP client can stand in for `Client`.
pub const Fetcher = struct {
    ptr: *anyopaque,
    /// Answers with a response in `arena`. `request.timeout` is kept for it.
    /// It may be used from several threads.
    fetchFn: *const fn (ptr: *anyopaque, io: Io, arena: Allocator, request: Request) anyerror!Response,

    pub fn fetch(f: Fetcher, io: Io, arena: Allocator, request: Request) anyerror!Response {
        const Race = union(enum) { done: anyerror!Response, late: Io.Cancelable!void };
        var buffer: [2]Race = undefined;
        var race: Io.Select(Race) = .init(io, &buffer);
        defer race.cancelDiscard();
        try race.concurrent(.late, Io.sleep, .{ io, request.timeout, .awake });
        try race.concurrent(.done, call, .{ f, io, arena, request });
        switch (try race.await()) {
            .done => |response| return response,
            .late => |slept| try slept,
        }
        return error.Timeout;
    }

    fn call(f: Fetcher, io: Io, arena: Allocator, request: Request) anyerror!Response {
        return f.fetchFn(f.ptr, io, arena, request);
    }
};

/// Sends requests with std's HTTP client. It does not follow redirects: an
/// address comes from the server's configuration, and one that has moved is
/// to be changed there.
pub const Client = struct {
    inner: http.Client,

    pub fn init(gpa: Allocator, io: Io) Client {
        return .{ .inner = .{ .allocator = gpa, .io = io } };
    }

    pub fn deinit(c: *Client) void {
        c.inner.deinit();
    }

    pub fn fetcher(c: *Client) Fetcher {
        return .{ .ptr = c, .fetchFn = send };
    }

    fn send(ptr: *anyopaque, _: Io, arena: Allocator, request: Request) anyerror!Response {
        const c: *Client = @ptrCast(@alignCast(ptr));
        var req = try c.inner.request(request.method, try .parse(request.url), .{
            .extra_headers = request.headers,
            .headers = .{ .accept_encoding = .{ .override = "identity" } },
            .redirect_behavior = .unhandled,
            .keep_alive = false,
        });
        defer req.deinit();
        if (request.body) |body| {
            try req.sendBodyComplete(try arena.dupe(u8, body));
        } else try req.sendBodiless();
        var response = try req.receiveHead(&.{});
        const status = response.head.status;
        if (response.head.content_encoding != .identity) return error.HttpContentEncodingUnsupported;
        var transfer: [4096]u8 = undefined;
        const body = try response.reader(&transfer).allocRemaining(arena, .limited(request.max_bytes));
        return .{ .status = status, .body = body };
    }
};

/// `application/x-www-form-urlencoded`, as python's `urlencode` writes it.
pub fn form(arena: Allocator, fields: []const [2][]const u8) Allocator.Error![]const u8 {
    var out: std.ArrayList(u8) = .empty;
    for (fields, 0..) |field, i| {
        if (i > 0) try out.append(arena, '&');
        for (field, 0..) |text, side| {
            if (side > 0) try out.append(arena, '=');
            for (text) |c| switch (c) {
                'a'...'z', 'A'...'Z', '0'...'9', '-', '_', '.', '~' => try out.append(arena, c),
                ' ' => try out.append(arena, '+'),
                else => try out.print(arena, "%{X:0>2}", .{c}),
            };
        }
    }
    return out.items;
}

//! One HTTP request with a limit on its time and its answer's size, for
//! what servers ask of others: keys, token introspection.

const std = @import("std");
const Io = std.Io;
const http = std.http;
const Allocator = std.mem.Allocator;
const log = std.log.scoped(.fastmcp);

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
    fetchFn: *const fn (ptr: *anyopaque, arena: Allocator, io: Io, request: Request) Error!Response,

    pub const Error = Allocator.Error || Io.Cancelable || error{
        InvalidUrl,
        /// No connection, or it was lost before the whole request was sent.
        Unreachable,
        /// The answer is not HTTP, is cut short, or is encoded in a way that
        /// was not asked for.
        InvalidResponse,
        /// It is longer than `Request.max_bytes`.
        ResponseTooLong,
        Timeout,
        /// The `Io` cannot keep the time limit.
        ConcurrencyUnavailable,
    };

    pub fn fetch(f: Fetcher, arena: Allocator, io: Io, request: Request) Error!Response {
        const Race = union(enum) { done: Error!Response, late: Io.Cancelable!void };
        var buffer: [2]Race = undefined;
        var race: Io.Select(Race) = .init(io, &buffer);
        defer race.cancelDiscard();
        try race.concurrent(.late, Io.sleep, .{ io, request.timeout, .awake });
        try race.concurrent(.done, call, .{ f, arena, io, request });
        switch (try race.await()) {
            .done => |response| return response,
            .late => |slept| try slept,
        }
        return error.Timeout;
    }

    fn call(f: Fetcher, arena: Allocator, io: Io, request: Request) Error!Response {
        return f.fetchFn(f.ptr, arena, io, request);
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

    fn send(ptr: *anyopaque, arena: Allocator, _: Io, request: Request) Fetcher.Error!Response {
        const c: *Client = @ptrCast(@alignCast(ptr));
        const uri = std.Uri.parse(request.url) catch return error.InvalidUrl;
        var req = c.inner.request(request.method, uri, .{
            .extra_headers = request.headers,
            .headers = .{ .accept_encoding = .{ .override = "identity" } },
            .redirect_behavior = .unhandled,
            .keep_alive = false,
        }) catch |err| return failure(request, err, error.Unreachable);
        defer req.deinit();
        if (request.body) |body| {
            req.sendBodyComplete(try arena.dupe(u8, body)) catch |err| return failure(request, err, error.Unreachable);
        } else req.sendBodiless() catch |err| return failure(request, err, error.Unreachable);
        var response = req.receiveHead(&.{}) catch |err| return failure(request, err, error.InvalidResponse);
        const status = response.head.status;
        const promised = response.head.content_length;
        if (response.head.content_encoding != .identity) return error.InvalidResponse;
        var transfer: [4096]u8 = undefined;
        const body = response.reader(&transfer).allocRemaining(arena, .limited(request.max_bytes)) catch |err| switch (err) {
            error.StreamTooLong => return error.ResponseTooLong,
            else => return failure(request, err, error.InvalidResponse),
        };
        // The reader ends where the connection does, short or not.
        if (promised) |length| if (body.len != length) return error.InvalidResponse;
        return .{ .status = status, .body = body };
    }

    /// `kind`, unless `err` is about this process and not the request. What
    /// exactly went wrong is logged.
    fn failure(request: Request, err: anyerror, kind: Fetcher.Error) Fetcher.Error {
        switch (err) {
            error.OutOfMemory => return error.OutOfMemory,
            error.Canceled => return error.Canceled,
            else => {},
        }
        log.debug("{t} {s}: {t}", .{ request.method, request.url, err });
        return kind;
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

const testing = std.testing;

test "an answer cut short is no answer" {
    const io = testing.io;
    const address = try Io.net.IpAddress.parse("127.0.0.1", 0);
    var listener = try address.listen(io, .{ .reuse_address = true });
    defer listener.deinit(io);
    const Serve = struct {
        fn run(l: *Io.net.Server, answer: []const u8) !void {
            const stream = try l.accept(io);
            defer stream.close(io);
            var in: [1024]u8 = undefined;
            var reader = stream.reader(io, &in);
            while (true) {
                const line = try reader.interface.takeDelimiterInclusive('\n');
                if (std.mem.eql(u8, line, "\r\n")) break;
            }
            var out: [256]u8 = undefined;
            var writer = stream.writer(io, &out);
            try writer.interface.writeAll(answer);
            try writer.interface.flush();
        }
    };
    var client: Client = .init(testing.allocator, io);
    defer client.deinit();
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const url = try std.fmt.allocPrint(arena.allocator(), "http://127.0.0.1:{d}/", .{listener.socket.address.getPort()});
    const cases = [_]struct { []const u8, Fetcher.Error![]const u8 }{
        .{ "HTTP/1.1 200 OK\r\ncontent-length: 5\r\n\r\nhello", "hello" },
        .{ "HTTP/1.1 200 OK\r\ncontent-length: 50\r\n\r\nhello", error.InvalidResponse },
        .{ "HTTP/1.1 200 OK\r\ntransfer-encoding: chunked\r\n\r\n5\r\nhello\r\n0\r\n\r\n", "hello" },
        .{ "HTTP/1.1 200 OK\r\ntransfer-encoding: chunked\r\n\r\n5\r\nhello\r\n", error.InvalidResponse },
        .{ "HTTP/1.1 200 OK\r\ncontent-length: 9\r\n\r\ntoo long.", error.ResponseTooLong },
        .{ "nonsense\r\n\r\n", error.InvalidResponse },
    };
    for (cases) |case| {
        var serving = try io.concurrent(Serve.run, .{ &listener, case[0] });
        const got = client.fetcher().fetch(arena.allocator(), io, .{ .url = url, .max_bytes = 8 });
        try serving.await(io);
        if (case[1]) |body| try testing.expectEqualStrings(body, (try got).body) else |err| try testing.expectError(err, got);
    }
    try testing.expectError(error.InvalidUrl, client.fetcher().fetch(arena.allocator(), io, .{ .url = "no url" }));
}

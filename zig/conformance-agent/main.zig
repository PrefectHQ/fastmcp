//! The Zig side of the cross-language conformance suite: `serve` runs the
//! fixture server, and `drive` runs the client. The contract both follow is
//! in `conformance/docs/agent.md` at the repository root.

const std = @import("std");
const fastmcp = @import("fastmcp");
const mcp = @import("mcp");
const drive = @import("drive.zig");
const fixture = @import("fixture.zig");

const eql = std.mem.eql;

pub fn main(init: std.process.Init) !void {
    var args = try init.minimal.args.iterateAllocator(init.arena.allocator());
    _ = args.skip();
    const command = args.next() orelse return error.MissingCommand;
    if (eql(u8, command, "drive")) return drive.run(init.io, init.gpa);
    if (!eql(u8, command, "serve")) return error.UnknownCommand;

    var port: ?u16 = null;
    var auth = false;
    while (args.next()) |arg| {
        if (eql(u8, arg, "--port")) {
            port = try std.fmt.parseInt(u16, args.next() orelse return error.MissingPort, 10);
        } else if (eql(u8, arg, "--auth")) {
            auth = true;
        } else return error.UnknownOption;
    }
    return serve(init, port, auth);
}

/// Serves HTTP on `port`, or stdio without one.
fn serve(init: std.process.Init, port: ?u16, auth: bool) !void {
    var app: fixture.Fixture = .{};
    var server: fixture.Server = undefined;
    try server.init(init.io, init.gpa, &app);
    defer server.deinit();

    if (port) |number| {
        const address = "127.0.0.1";
        const tokens: fastmcp.auth.StaticTokens = .{ .tokens = &.{.{ .token = "good", .client_id = "conformance" }} };
        const checked: fastmcp.RunOptions.Auth = .{ .verifier = tokens.verifier() };
        return mcp.http.serve(&server.mcp, init.io, init.gpa, .{
            .address = address,
            .port = number,
            .auth = if (auth) try checked.config(init.arena.allocator(), address, number) else null,
        });
    }
    var in_buffer: [64 * 1024]u8 = undefined;
    var out_buffer: [64 * 1024]u8 = undefined;
    var stdin = std.Io.File.stdin().readerStreaming(init.io, &in_buffer);
    var stdout = std.Io.File.stdout().writerStreaming(init.io, &out_buffer);
    return mcp.stdio.serve(&server.mcp, init.io, init.gpa, &stdin.interface, &stdout.interface, .{});
}

const fastmcp = @import("fastmcp");
const App = struct {
    pub fn whoami(ctx: fastmcp.Context) []const u8 {
        return ctx.header("user-agent") orelse "nobody";
    }
};
const Server = fastmcp.Server(App, .{
    .name = "x",
    .version = "1",
    .tools = .{ .whoami = .{ .description = "Who is calling." } },
});

test {
    _ = Server;
}

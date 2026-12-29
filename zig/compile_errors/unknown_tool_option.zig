const fastmcp = @import("fastmcp");
const App = struct {
    pub fn add(_: *App, _: *fastmcp.Context, args: struct { a: i64 }) i64 {
        return args.a;
    }
};
const Server = fastmcp.Server(App, .{
    .name = "x",
    .version = "1",
    .tools = .{ .add = .{ .descripton = "Adds." } },
});

test {
    _ = Server;
}

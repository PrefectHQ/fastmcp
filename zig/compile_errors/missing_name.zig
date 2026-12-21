const fastmcp = @import("fastmcp");
const App = struct {};
const Server = fastmcp.Server(App, .{ .version = "1" });

test {
    _ = Server;
}

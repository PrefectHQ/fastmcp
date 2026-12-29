const fastmcp = @import("fastmcp");
const App = struct {};
const Server = fastmcp.Server(App, .{ .name = "x", .version = "1", .mask_error_detail = true });

test {
    _ = Server;
}

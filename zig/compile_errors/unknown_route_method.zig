const fastmcp = @import("fastmcp");
const App = struct {
    pub fn health(_: *fastmcp.HttpRequest) fastmcp.HttpResponse {
        return .{};
    }
};
const Server = fastmcp.Server(App, .{
    .name = "x",
    .version = "1",
    .routes = .{ .helth = .{ .path = "/health" } },
});

test {
    _ = Server;
}

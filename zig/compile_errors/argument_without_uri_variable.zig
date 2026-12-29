const fastmcp = @import("fastmcp");
const App = struct {
    pub fn book(args: struct { title: []const u8 }) []const u8 {
        return args.title;
    }
};
const Server = fastmcp.Server(App, .{
    .name = "x",
    .version = "1",
    .resources = .{ .book = .{ .uri = "library://book" } },
});

test {
    _ = Server;
}

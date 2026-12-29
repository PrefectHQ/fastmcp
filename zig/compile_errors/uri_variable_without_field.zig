const fastmcp = @import("fastmcp");
const App = struct {
    pub fn book(args: struct { titel: []const u8 }) []const u8 {
        return args.titel;
    }
};
const Server = fastmcp.Server(App, .{
    .name = "x",
    .version = "1",
    .resources = .{ .book = .{ .uri = "library://book/{title}" } },
});

test {
    _ = Server;
}

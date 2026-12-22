const fastmcp = @import("fastmcp");
const App = struct {
    pub fn page(args: struct { book: []const u8, page: []const u8 }) []const u8 {
        return args.page;
    }
};
const Server = fastmcp.Server(App, .{
    .name = "x",
    .version = "1",
    .resources = .{ .page = .{ .uri = "library://{book}{page}" } },
});

test {
    _ = Server;
}

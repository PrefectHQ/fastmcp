const fastmcp = @import("fastmcp");
const App = struct {
    pub fn build() u8 {
        return 1;
    }
};
const Server = fastmcp.Server(App, .{
    .name = "x",
    .version = "1",
    .serial = true,
    .tools = .{ .build = .{ .task = .optional } },
});

test {
    _ = Server;
}

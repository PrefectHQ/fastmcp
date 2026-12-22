const fastmcp = @import("fastmcp");
const App = struct {
    pub fn add() u8 {
        return 1;
    }
};
const Server = fastmcp.Server(App, .{
    .name = "x",
    .version = "1",
    .tools = .{"add"},
});

test {
    _ = Server;
}

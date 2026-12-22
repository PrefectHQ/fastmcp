const fastmcp = @import("fastmcp");
const App = struct {
    pub fn suggest(args: struct { typed: []const u8 }) []const []const u8 {
        return &.{args.typed};
    }
};
const Server = fastmcp.Server(App, .{
    .name = "x",
    .version = "1",
    .completion = "suggest",
});

test {
    _ = Server;
}

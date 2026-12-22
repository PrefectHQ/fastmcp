const fastmcp = @import("fastmcp");
const Notebook = struct {
    kept: u32 = 0,

    pub fn count(self: Notebook) u32 {
        return self.kept;
    }
};
const Server = fastmcp.Server(Notebook, .{
    .name = "x",
    .version = "1",
    .tools = .{ .count = .{ .description = "How many notes there are." } },
});

test {
    _ = Server;
}

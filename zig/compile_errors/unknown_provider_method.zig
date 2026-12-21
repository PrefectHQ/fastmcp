const fastmcp = @import("fastmcp");
const Source = struct {
    pub fn listTools(_: *Source, _: *fastmcp.Context, _: ?[]const u8) ![]const fastmcp.Tool {
        return &.{};
    }

    pub fn listPrompt(_: *Source, _: *fastmcp.Context, _: ?[]const u8) ![]const fastmcp.Prompt {
        return &.{};
    }
};

test {
    var source: Source = .{};
    _ = fastmcp.Provider.of(&source);
}

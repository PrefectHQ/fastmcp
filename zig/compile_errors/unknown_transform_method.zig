const fastmcp = @import("fastmcp");
const Hide = struct {
    pub fn changeTool(_: *const Hide, _: *fastmcp.Context, _: fastmcp.Tool) !?fastmcp.Tool {
        return null;
    }

    pub fn changeResources(_: *const Hide, _: *fastmcp.Context, _: fastmcp.Resource) !?fastmcp.Resource {
        return null;
    }
};

test {
    _ = fastmcp.Transform.of(&Hide{});
}

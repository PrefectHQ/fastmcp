# fastmcp-sdk-tasks

Run FastMCP tools in the background with the MCP tasks extension and
[docket-rs](https://github.com/chrisguidry/docket-rs). Register
`fastmcp_tasks::TasksExtension` on the server and mark each tool that can
run in the background with `#[tool(task)]`.

The [background tasks guide](../../docs/tasks.md) covers task modes,
polling, cancellation, input requests, and Redis configuration.

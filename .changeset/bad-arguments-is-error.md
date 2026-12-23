---
"@prefecthq/fastmcp-ts": patch
---

Tool arguments that fail the `input` schema now return an `isError` result that names each bad field, so the model can see what to fix and retry. Before, the call failed with a JSON-RPC `-32602` error that didn't say which field was wrong. Code that catches that `ProtocolError` from `client.callTool()` now gets a `ToolCallError`, the same as for any other failed tool call.

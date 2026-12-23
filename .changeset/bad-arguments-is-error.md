---
"@prefecthq/fastmcp-ts": minor
---

Tool arguments that fail the `input` schema now return an `isError` result that names each bad field, so the model can see what to fix and retry. Before, the call failed with a JSON-RPC `-32602` error that didn't say which field was wrong. Code that catches that `ProtocolError` from `client.callTool()` now gets a `ToolCallError`, the same as for any other failed tool call.

Three more places see the change:

- `client.callToolRaw()` returns a result with `isError: true` instead of throwing, so check `isError`.
- Server middleware that catches the error in `onCallTool` gets a plain `Error` without a `code`. For a mounted server's tool, the parent's `next()` returns the `isError` result.
- OpenTelemetry marks the span as an error with `error.type` set to `tool_error` and records the validation message, which can quote the argument's value with some schema libraries, such as Valibot.

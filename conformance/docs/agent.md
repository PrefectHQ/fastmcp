# Adding a language

A language joins the suite with one small program, its agent. Give the driver the command that starts it, mark the language as available, and list the features it doesn't have yet with the reason. Every case then runs against it. A language that speaks only the 2026-07-28 revision says so with `modern_only`, and the checks on older clients don't run.

The agent has two commands. The driver runs them from the repository root.

## `serve [--port PORT] [--auth]`

Runs the fixture server, over Streamable HTTP at `http://127.0.0.1:PORT/mcp`, or over stdio without a port. With `--auth`, the server accepts only the bearer token `good`. Logs go to standard error.

Write the fixture the way a user of the language would write it, with no workarounds. If something can only be done with a workaround, that is a finding. Its components have to match the other languages, and the Python agent is the one to copy. A server with a feature missing should still list the same tools: `build` is an ordinary tool where background tasks don't exist.

`echo`, `add` and `numbers` declare what they return, however the language does that, and the server paginates with 50 items to a page.

## `drive`

Runs FastMCP's client. It reads one JSON command per line and prints one JSON answer per line.

| Command | What to do |
| --- | --- |
| `{"do": "connect", "url": ...}` | Close any open client and connect a new one with default options, and an elicitation handler that accepts with `{"name": "Ada"}`. The result is `{"era": "modern"}` when they agreed on the 2026-07-28 revision, and `{"era": "legacy"}` otherwise. |
| `{"do": "connect", "servers": {NAME: URL, ...}, "hold": [NAME, ...]}` | The same for a client group, with one client for each server. Each client also has a response cache and the Skills extension. Connect the clients in `hold` directly first, and then the group. The result's `era` has one entry for each name. |
| `{"do": "send", "method": ..., "params": ...}` | Make the client call a user would write for that MCP method. A group gets `tools/list`, `tools/call` and `skills/list`, whose result is `{"skills": {NAME: [...]}}`. |
| `{"do": "close"}` | Close what the last `connect` opened. For a group, that's the group and not the clients in `hold`. The result is `{}`. The next `send` still goes to the closed client or group. |

| Answer | When |
| --- | --- |
| `{"result": ...}` | The call worked. Give what the client returned, in the protocol's own field names. For a tool call that reported progress, add the updates as `progress`. |
| `{"error": {"code": ..., "message": ...}}` | The client raised a JSON-RPC error. |
| `{"raised": "..."}` | Anything else went wrong. |

Commands are MCP methods, so this program doesn't grow when cases are added. That matters more than any other rule here: the cost of a language is one fixture and one short adapter, once.

---
"@prefecthq/fastmcp-ts": patch
---

`GenerativeUI` now evaluates `generate_ui` expressions in QuickJS compiled to WebAssembly instead of a `node:vm` context, so the code shares no objects with the server process. Expressions must be synchronous: one that returns a promise now fails with an error.

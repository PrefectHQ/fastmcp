---
"@prefecthq/fastmcp-ts": patch
---

A tool's generated `inputSchema` now describes what the client sends. Zod fields with a `.default()` are no longer listed as required, and a `.transform()` no longer makes the whole schema fall back to `{ type: 'object' }`.

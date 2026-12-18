---
"@prefecthq/fastmcp-ts": patch
---

Resource templates with a `{&...}` query continuation, such as `data://{id}{?x}{&y}`, now match. The `{&...}` block was read as a path parameter, so reads failed with "Unknown resource" and its value never reached the handler.

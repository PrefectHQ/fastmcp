---
"@prefecthq/fastmcp-ts": minor
---

Add `ClientGroup`, which combines `Client`s you configured yourself. Each client keeps its own handlers and protocol era, tools are listed as `{server}_{tool}`, and each call goes to the client that listed the tool. Two tools with the same final name are an error. `resolveTool()` returns the client that owns a tool, and `listSkills()`, `getSkill()`, and `readSkill()` work across servers.

Add `cacheMode` to `Client`'s `listTools()`, `listResources()`, `listResourceTemplates()`, `listPrompts()`, and `readResource()`. `'refresh'` asks the server even when a cached result is still fresh.

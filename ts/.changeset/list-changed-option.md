---
"@prefecthq/fastmcp-ts": minor
---

Add `FastMCPOptions.listChanged`. Set it to `false` for a server whose tools, resources, and prompts are fixed at startup, such as one served from a serverless function through `fetch()`. The server then advertises `listChanged: false`, so a modern client's `subscriptions/listen` request is acknowledged and closed at once instead of holding the function open until its platform timeout.

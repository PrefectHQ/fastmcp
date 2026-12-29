---
"@prefecthq/fastmcp-ts": minor
---

`fastmcp install <client> server.ts` now works with just a server file, including one whose path has spaces. The CLI stores the command that starts it and uses the server's own name unless you pass `--name`. Installing a name and a command works as before, but the name must come first: `--name` used to be undocumented and could stand in for it, and now applies only to a server file.

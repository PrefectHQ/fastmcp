---
"@prefecthq/fastmcp-ts": patch
---

Fix `fastmcp install goose` and `fastmcp discover` on Windows to use the config file Goose reads, `%APPDATA%\Block\goose\config\config.yaml`.

---
"@prefecthq/fastmcp-ts": patch

---

OpenAPI tools that declare only a `text/plain` string response now preserve values like `1.10` before and after `listTools()`. These tools no longer advertise a generated `outputSchema`. Read plain text from the text block in `content`. JSON objects and arrays still appear in `structuredContent.result`, including with `validateOutput: false`.

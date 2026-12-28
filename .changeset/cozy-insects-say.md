---
"@prefecthq/fastmcp-ts": patch

---

When an OpenAPI operation declares only a `text/plain` string response, FastMCP now omits the generated `outputSchema`. The tool returns plain text like `1.10` unchanged in `content`, even after `listTools()`. JSON objects and arrays still appear in `structuredContent.result`, including with `validateOutput: false`.

---
"@prefecthq/fastmcp-ts": minor
---

OpenAPI resources that return YAML, XML types such as Atom (`+xml`), JavaScript or NDJSON now arrive as text, matching the Python library. **This changes where clients find the body:** code that base64-decodes `.blob` for these types must read `.text` instead.

The body is decoded with its declared charset, UTF-8 by default. SVG and anything that doesn't decode still arrive in `.blob`.

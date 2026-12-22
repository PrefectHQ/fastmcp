---
"@prefecthq/fastmcp-ts": patch
---

`AnthropicSamplingAdapter` now keeps the tools and sends `tool_choice: { type: "none" }` when a sampling request asks for `toolChoice: { mode: "none" }`. It used to drop `tools`, so a follow-up after a tool loop, with tool_use and tool_result blocks in its messages, was rejected by Anthropic with a 400.

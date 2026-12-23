---
"@prefecthq/fastmcp-ts": patch
---

Type checking no longer needs `@anthropic-ai/sdk`, `openai` and `@google/genai` installed. The client types imported all three, so `tsc` failed without them unless `skipLibCheck` was on.

Passing an `openai` 4 client to `OpenAISamplingAdapter` is now a type error. It never worked: the adapter calls `chat.completions.stream()`, which `openai` added in version 5.

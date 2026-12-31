---
"@prefecthq/fastmcp-ts": patch
---

`OpenAISamplingAdapter` and `AnthropicSamplingAdapter` now default to `gpt-5.5` and `claude-opus-5-6`, because `gpt-4o` shuts down on January 14, 2027 and `claude-opus-4-5` on January 22, 2027. With the new defaults, the Anthropic adapter ignores the server's `temperature` and the OpenAI adapter ignores its stop sequences, since the models reject them. Set `defaultModel` to choose another model; a model you choose gets the request unchanged.

import type { GoogleGenAI, GenerateContentConfig } from '@google/genai'
import type { CreateMessageRequestParams, SamplingMessage, TextContent, Tool, ToolChoice, ToolUseContent } from "@modelcontextprotocol/server";
import type { AnySamplingResult } from '../results.js'
import type { SamplingHandler } from '../handlers.js'
import type { SamplingAdapter, SamplingAdapterOptions } from './types.js'
import { resolveModel } from './types.js'

// ---------------------------------------------------------------------------
// Title pruning
// ---------------------------------------------------------------------------

/**
 * Removes 'title' from all property definitions in a JSON Schema object.
 * Gemini emits MALFORMED_FUNCTION_CALL when property titles are present.
 */
function pruneTitle(schema: Record<string, unknown>): Record<string, unknown> {
  const { title: _dropped, ...rest } = schema
  if (rest.properties && typeof rest.properties === 'object') {
    rest.properties = Object.fromEntries(
      Object.entries(rest.properties as Record<string, unknown>).map(([k, v]) => [
        k,
        pruneTitle(v as Record<string, unknown>),
      ]),
    )
  }
  return rest
}

// ---------------------------------------------------------------------------
// Message translation
// ---------------------------------------------------------------------------

// Gemini 3 models reject a replayed functionCall part that has no thought
// signature. MCP tool_use blocks don't carry one, so send the documented
// placeholder that skips validation (base64, as `thoughtSignature` is bytes).
// https://ai.google.dev/gemini-api/docs/thought-signatures
const SKIP_THOUGHT_SIGNATURE = btoa('skip_thought_signature_validator')

function toGeminiRole(role: 'user' | 'assistant'): 'user' | 'model' {
  return role === 'assistant' ? 'model' : 'user'
}

/** Build an id→name map from prior tool_use blocks so tool_result can reference by name. */
function buildToolNameMap(messages: SamplingMessage[]): Map<string, string> {
  const map = new Map<string, string>()
  for (const m of messages) {
    const items = Array.isArray(m.content) ? m.content : [m.content]
    for (const b of items) {
      if (b.type === 'tool_use') map.set(b.id, b.name)
    }
  }
  return map
}

function toGeminiContents(
  messages: SamplingMessage[],
  toolNameById: Map<string, string>,
): object[] {
  return messages.map((m) => {
    const items = Array.isArray(m.content) ? m.content : [m.content]
    const parts = items.flatMap((block): object[] => {
      if (block.type === 'text') {
        return [{ text: block.text }]
      } else if (block.type === 'image') {
        return [{ inlineData: { data: block.data, mimeType: block.mimeType } }]
      } else if (block.type === 'tool_use') {
        return [{
          functionCall: { name: block.name, args: block.input },
          thoughtSignature: SKIP_THOUGHT_SIGNATURE,
        }]
      } else if (block.type === 'tool_result') {
        const name = toolNameById.get(block.toolUseId) ?? block.toolUseId
        const text = block.content
          .filter((c) => c.type === 'text')
          .map((c) => (c.type === 'text' ? c.text : ''))
          .join('\n')
        return [{ functionResponse: { name, response: { content: text } } }]
      }
      return []
    })
    return { role: toGeminiRole(m.role as 'user' | 'assistant'), parts }
  })
}

function toGeminiFunctionDeclarations(tools: Tool[]): object[] {
  return tools.map((t) => ({
    name: t.name,
    ...(t.description ? { description: t.description } : {}),
    parameters: pruneTitle(t.inputSchema as Record<string, unknown>),
  }))
}

function toGeminiToolConfig(choice: ToolChoice | undefined): object | undefined {
  if (!choice) return undefined
  const mode =
    choice.mode === 'required' ? 'ANY' :
    choice.mode === 'none' ? 'NONE' :
    'AUTO'
  return { functionCallingConfig: { mode } }
}

// ---------------------------------------------------------------------------
// Response mapping
// ---------------------------------------------------------------------------

function buildResult(
  blocks: (TextContent | ToolUseContent)[],
  finishReason: string | undefined,
  model: string,
): AnySamplingResult {
  if (blocks.some((block) => block.type === 'tool_use')) {
    return { role: 'assistant', model, stopReason: 'toolUse', content: blocks }
  }

  const stopReason =
    finishReason === 'MAX_TOKENS' ? 'maxTokens' :
    'endTurn'

  // Adjacent text is merged as it streams, so without a tool call there is at most one block.
  const [first] = blocks
  return { role: 'assistant', model, stopReason, content: first?.type === 'text' ? first : { type: 'text', text: '' } }
}

// ---------------------------------------------------------------------------
// Adapter
// ---------------------------------------------------------------------------

/**
 * The part of a `@google/genai` client this adapter uses. Naming the SDK's own type here
 * would put its import in the published types, and type checking would then
 * fail for everyone who doesn't have that optional package installed.
 */
interface GoogleClient {
  models: { generateContentStream(params: never): unknown }
}

export class GoogleSamplingAdapter implements SamplingAdapter {
  private readonly _client: GoogleGenAI
  private readonly _options: SamplingAdapterOptions & { defaultModel?: string }

  constructor(
    client: GoogleClient,
    options?: SamplingAdapterOptions & { defaultModel?: string },
  ) {
    this._client = client as GoogleGenAI
    this._options = options ?? {}
  }

  asHandler(): SamplingHandler {
    return async (params: CreateMessageRequestParams): Promise<AnySamplingResult> => {
      const model = resolveModel(
        params.modelPreferences,
        this._options.modelSelector,
        this._options.defaultModel ?? 'gemini-3.8-flash',
      )

      const toolNameById = buildToolNameMap(params.messages)
      const contents = toGeminiContents(params.messages, toolNameById)
      const onToken = this._options.onToken

      const omitTools = params.toolChoice?.mode === 'none'
      const functionDeclarations = !omitTools && params.tools?.length
        ? toGeminiFunctionDeclarations(params.tools)
        : undefined
      const toolConfig = !omitTools ? toGeminiToolConfig(params.toolChoice) : undefined

      const config: GenerateContentConfig = {
        maxOutputTokens: params.maxTokens ?? 1024,
        ...(params.temperature !== undefined ? { temperature: params.temperature } : {}),
        ...(params.stopSequences?.length ? { stopSequences: params.stopSequences } : {}),
        ...(params.systemPrompt
          ? { systemInstruction: { parts: [{ text: params.systemPrompt }] } }
          : {}),
        ...(functionDeclarations ? { tools: [{ functionDeclarations }] } : {}),
        ...(toolConfig ? { toolConfig } : {}),
      }

      const stream = await this._client.models.generateContentStream({
        model,
        contents: contents as Parameters<typeof this._client.models.generateContentStream>[0]['contents'],
        config,
      })

      const blocks: (TextContent | ToolUseContent)[] = []
      let sawChunk = false
      let toolIndex = 0
      let finishReason: string | undefined

      for await (const chunk of stream) {
        sawChunk = true
        const candidate = chunk.candidates?.[0]
        finishReason = candidate?.finishReason ?? finishReason

        // Read the parts rather than `chunk.text`, which logs a warning on every chunk
        // that holds a function call.
        for (const { text, thought, functionCall } of candidate?.content?.parts ?? []) {
          if (functionCall) {
            blocks.push({
              type: 'tool_use',
              id: functionCall.id ?? `tool-${toolIndex}`,
              name: functionCall.name ?? '',
              input: functionCall.args ?? {},
            })
            toolIndex += 1
          } else if (text && !thought) {
            onToken?.(text)
            const last = blocks.at(-1)
            if (last?.type === 'text') last.text += text
            else blocks.push({ type: 'text', text })
          }
        }
      }

      if (!sawChunk) {
        throw new TypeError('generateContentStream yielded no response chunks')
      }

      return buildResult(blocks, finishReason, model)
    }
  }
}

import type Anthropic from '@anthropic-ai/sdk'
import type {
  ContentBlockParam,
  ToolResultBlockParam,
} from '@anthropic-ai/sdk/resources/messages'
import type { CreateMessageRequestParams, SamplingMessage, TextContent, Tool, ToolChoice, ToolUseContent } from "@modelcontextprotocol/server";
import type { AnySamplingResult } from '../results.js'
import type { SamplingHandler } from '../handlers.js'
import type { SamplingAdapter, SamplingAdapterOptions } from './types.js'
import { resolveModel } from './types.js'

// ---------------------------------------------------------------------------
// Message translation
// ---------------------------------------------------------------------------

function toBlocks(content: SamplingMessage['content']): ContentBlockParam[] {
  const items = Array.isArray(content) ? content : [content]
  const out: ContentBlockParam[] = []

  for (const block of items) {
    if (block.type === 'text') {
      out.push({ type: 'text', text: block.text })
    } else if (block.type === 'image') {
      out.push({
        type: 'image',
        source: {
          type: 'base64',
          media_type: block.mimeType as Anthropic.Base64ImageSource['media_type'],
          data: block.data,
        },
      })
    } else if (block.type === 'tool_use') {
      out.push({
        type: 'tool_use',
        id: block.id,
        name: block.name,
        input: block.input as Record<string, unknown>,
      })
    } else if (block.type === 'tool_result') {
      const resultContent: ToolResultBlockParam['content'] = block.content.flatMap((c) =>
        c.type === 'text' ? [{ type: 'text' as const, text: c.text }] : [],
      )
      out.push({
        type: 'tool_result',
        tool_use_id: block.toolUseId,
        content: resultContent,
        is_error: block.isError,
      })
    }
    // audio: not supported by Anthropic messages API — skip
  }
  return out
}

function toAnthropicMessages(messages: SamplingMessage[]): Anthropic.MessageParam[] {
  return messages.map((m) => ({
    role: m.role as 'user' | 'assistant',
    content: toBlocks(m.content),
  }))
}

function toAnthropicTools(tools: Tool[]): Anthropic.Tool[] {
  return tools.map((t) => ({
    name: t.name,
    description: t.description ?? '',
    input_schema: t.inputSchema as Anthropic.Tool['input_schema'],
  }))
}

function toAnthropicToolChoice(
  choice: ToolChoice | undefined,
): Anthropic.MessageCreateParams['tool_choice'] {
  if (!choice) return undefined
  if (choice.mode === 'required') return { type: 'any' }
  // Keep the tools and send `none`: Anthropic rejects a request whose
  // messages hold tool_use/tool_result blocks when `tools` is missing.
  if (choice.mode === 'none') return { type: 'none' }
  return { type: 'auto' }
}

// ---------------------------------------------------------------------------
// Response mapping
// ---------------------------------------------------------------------------

function mapStopReason(reason: string | null | undefined): string {
  if (reason === 'end_turn') return 'endTurn'
  if (reason === 'stop_sequence') return 'stopSequence'
  if (reason === 'max_tokens') return 'maxTokens'
  if (reason === 'tool_use') return 'toolUse'
  return reason ?? 'endTurn'
}

function buildResult(message: Anthropic.Message): AnySamplingResult {
  const stopReason = mapStopReason(message.stop_reason)

  if (stopReason === 'toolUse') {
    const content = message.content.flatMap((block): (TextContent | ToolUseContent)[] => {
      if (block.type === 'text') {
        return [{ type: 'text', text: block.text }]
      }
      if (block.type === 'tool_use') {
        return [{
          type: 'tool_use',
          id: block.id,
          name: block.name,
          input: block.input as Record<string, unknown>,
        }]
      }
      return []
    })
    return { role: 'assistant', model: message.model, stopReason, content }
  }

  const text = message.content
    .flatMap((b) => (b.type === 'text' ? [b.text] : []))
    .join('')
  return { role: 'assistant', model: message.model, stopReason, content: { type: 'text', text } }
}

// ---------------------------------------------------------------------------
// Adapter
// ---------------------------------------------------------------------------

/** Used when neither the client nor the server picks a model. */
const DEFAULT_MODEL = 'claude-opus-5-6'

/**
 * The part of an `@anthropic-ai/sdk` client this adapter uses. Naming the SDK's own type here
 * would put its import in the published types, and type checking would then
 * fail for everyone who doesn't have that optional package installed.
 */
interface AnthropicClient {
  messages: { stream(body: never): unknown }
}

export class AnthropicSamplingAdapter implements SamplingAdapter {
  private readonly _client: Anthropic
  private readonly _options: SamplingAdapterOptions & { defaultModel?: string }

  constructor(
    client: AnthropicClient,
    options?: SamplingAdapterOptions & { defaultModel?: string },
  ) {
    this._client = client as Anthropic
    this._options = options ?? {}
  }

  asHandler(): SamplingHandler {
    return async (params: CreateMessageRequestParams): Promise<AnySamplingResult> => {
      const chosenModel = resolveModel(
        params.modelPreferences,
        this._options.modelSelector,
        this._options.defaultModel,
      )
      const usesDefaultModel = chosenModel === undefined

      const tools = params.tools?.length
        ? toAnthropicTools(params.tools)
        : undefined
      let toolChoice = tools ? toAnthropicToolChoice(params.toolChoice) : undefined
      let system = params.systemPrompt
      // The default model rejects a forced tool call, so ask for one instead.
      if (usesDefaultModel && toolChoice?.type === 'any') {
        toolChoice = { type: 'auto' }
        system = [system, 'You must call at least one of the provided tools.']
          .filter(Boolean)
          .join('\n\n')
      }
      const onToken = this._options.onToken

      const stream = this._client.messages.stream({
        model: chosenModel ?? DEFAULT_MODEL,
        messages: toAnthropicMessages(params.messages),
        max_tokens: params.maxTokens ?? 1024,
        ...(system !== undefined ? { system } : {}),
        // The default model always thinks, which counts toward `max_tokens`, and
        // rejects `temperature`.
        ...(usesDefaultModel ? { output_config: { effort: 'low' as const } } : {}),
        ...(!usesDefaultModel && params.temperature !== undefined
          ? { temperature: params.temperature }
          : {}),
        ...(params.stopSequences?.length ? { stop_sequences: params.stopSequences } : {}),
        ...(tools ? { tools } : {}),
        ...(toolChoice ? { tool_choice: toolChoice } : {}),
      })

      if (onToken) {
        stream.on('text', (text) => { onToken(text) })
      }

      const message = await stream.finalMessage()
      return buildResult(message)
    }
  }
}

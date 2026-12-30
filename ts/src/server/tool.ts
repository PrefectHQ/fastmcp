import type { CallToolResult } from "@modelcontextprotocol/server";
import type { StandardSchemaV1 } from '@standard-schema/spec'
import { isInputRequiredResult, assertInputRequestsAllowedStateless } from './mrtr'
import type { InputRequiredResult } from './mrtr'
import type { ResolvedLogger } from './logger'

export class Image {
  constructor(
    readonly buffer: Buffer | Uint8Array,
    readonly mimeType: string,
  ) {}
}

export class File {
  constructor(
    readonly buffer: Buffer | Uint8Array,
    readonly name: string,
    readonly mimeType: string,
  ) {}
}

export class ToolResult {
  constructor(readonly result: CallToolResult) {}
}

// Mounted tools also return ToolResult, so the wrapper alone cannot
// distinguish an automatic object from an explicitly authored result.
export const AUTO_STRUCTURED_OUTPUT = Symbol('autoStructuredOutput')

export function convertResult(
  value: unknown,
  stateless?: boolean,
  logger?: ResolvedLogger,
  hasOutputSchema = false,
): CallToolResult | InputRequiredResult {
  // Multi-round-trip escape hatch (protocol revision 2026-07-28): a handler that
  // needs more input from the client returns inputRequired({ ... }) — passed through
  // untouched, exactly like the ToolResult escape hatch below. See inputRequired /
  // acceptedContent / inputResponse (re-exported from fastmcp-ts/server).
  //
  // `stateless` is undefined for FastMCP.ts's `_dispatchTool` helper (mounted-server
  // dispatch): that call site has no per-server `opts` in scope, and its result flows
  // back up through the mounting parent's own top-level `convertResult` call, which
  // does have `opts.stateless` and applies the guard there — see mrtr.ts's
  // assertInputRequestsAllowedStateless doc for why the check must key off that
  // per-server flag rather than an instance-wide one.
  if (isInputRequiredResult(value)) {
    assertInputRequestsAllowedStateless(value, stateless)
    return value
  }
  if (value instanceof ToolResult) {
    return value.result
  }
  if (value instanceof Image) {
    return {
      content: [
        {
          type: 'image',
          data: Buffer.from(value.buffer).toString('base64'),
          mimeType: value.mimeType,
        },
      ],
    }
  }
  if (value instanceof File) {
    return {
      content: [
        {
          type: 'resource',
          resource: {
            uri: `file://${value.name}`,
            mimeType: value.mimeType,
            blob: Buffer.from(value.buffer).toString('base64'),
          },
        },
      ],
    }
  }
  if (value === undefined || (value === null && !hasOutputSchema)) {
    return { content: [] }
  }
  if (Array.isArray(value) && !hasOutputSchema) {
    if (logger) {
      logger.warn(
        'Tool returned an array; structuredContent will not be set (MCP spec requires a plain object). Wrap in an object or use ToolResult to suppress this warning.',
        { component: 'tool' },
      )
    } else {
      console.warn(
        '[fastmcp] Tool returned an array — structuredContent will not be set (MCP spec requires a plain object). Wrap in an object or use ToolResult to suppress this warning.',
      )
    }
  }
  const text = typeof value === 'object' ? JSON.stringify(value) : String(value)
  const content = [{ type: 'text' as const, text }]
  if (value !== null && typeof value === 'object' && !Array.isArray(value)) {
    const result = {
      content,
      structuredContent: value,
      ...(hasOutputSchema ? { [AUTO_STRUCTURED_OUTPUT]: true } : {}),
    }
    return result
  }
  const isJsonValue =
    value === null || Array.isArray(value) || typeof value === 'string' ||
    typeof value === 'boolean' || Number.isFinite(value)
  if (hasOutputSchema && isJsonValue) {
    return { content, structuredContent: value }
  }
  return { content }
}

export async function toJsonSchema(
  schema: StandardSchemaV1,
  context?: string,
  logger?: ResolvedLogger,
  // Which side of the schema to describe. A tool's `input` is what the client
  // sends, so fields with a `.default()` are optional and a `.transform()` is
  // described by its input type; `output` describes the parsed value.
  io: 'input' | 'output' = 'output',
): Promise<Record<string, unknown>> {
  // Strategy 1: schema-native .toJsonSchema() method (ArkType and any library following this convention)
  const maybeNative = schema as { toJsonSchema?: () => unknown }
  if (typeof maybeNative.toJsonSchema === 'function') {
    try {
      const result = maybeNative.toJsonSchema()
      if (result !== null && typeof result === 'object') {
        return result as Record<string, unknown>
      }
    } catch (err) {
      logger?.debug('toJsonSchema strategy failed', { component: 'tool', strategy: 'native', error: err })
      // fall through
    }
  }

  // Strategy 2: Zod v4 z.toJSONSchema()
  try {
    const { z } = await import('zod')
    const zodToJsonSchema = (z as unknown as {
      toJSONSchema: (s: unknown, o: { io: 'input' | 'output' }) => Record<string, unknown>
    }).toJSONSchema
    const result = zodToJsonSchema(schema, { io })
    // A tool's inputSchema must have an object root, or clients reject the whole
    // tools/list page. The input side of a schema such as `z.unknown().pipe(z.object(...))`
    // has none, so describe the output side there. When that has none either, or cannot
    // be converted, the `{ type: 'object' }` fallback below applies.
    if (io === 'input' && result.type !== 'object') {
      const output = zodToJsonSchema(schema, { io: 'output' })
      if (output.type !== 'object') throw new Error('Tool input schema has no object root')
      return output
    }
    return result
  } catch (err) {
    logger?.debug('toJsonSchema strategy failed', { component: 'tool', strategy: 'zod-v4', error: err })
    // fall through
  }

  const where = context ? ` for ${context}` : ''
  const message = `Could not auto-generate JSON schema${where}. Sending { type: 'object' } to clients. Provide an explicit 'inputSchema' in ToolConfig to suppress this warning.`
  if (logger) logger.warn(message, { component: 'tool' })
  else console.warn(`[fastmcp] ${message}`)
  return { type: 'object' }
}

/** Says which field an issue is about, e.g. `filters[0].value: Invalid input`. */
function describeIssue(issue: StandardSchemaV1.Issue): string {
  let path = ''
  for (const segment of issue.path ?? []) {
    const key = typeof segment === 'object' ? segment.key : segment
    if (typeof key === 'number') path += `[${key}]`
    else path += path ? `.${String(key)}` : String(key)
  }
  return path ? `${path}: ${issue.message}` : issue.message
}

/** Validates a tool's arguments or return value. Throws an `Error` listing every issue. */
export async function validateValue<S extends StandardSchemaV1>(
  schema: S,
  input: unknown,
): Promise<StandardSchemaV1.InferOutput<S>> {
  const result = await schema['~standard'].validate(input)
  if (result.issues) {
    throw new Error(`Validation failed: ${result.issues.map(describeIssue).join('; ')}`)
  }
  return result.value as StandardSchemaV1.InferOutput<S>
}

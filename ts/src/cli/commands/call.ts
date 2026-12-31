import { defineCommand } from 'citty'
import { connectClient } from '../utils/connect.js'
import { resolveAuth } from '../utils/auth.js'
import { parseFileSpec } from '../utils/file-spec.js'
import { withSpinner } from '../ui/spinner.js'
import { output, setJsonMode } from '../ui/format.js'
import { log } from '../ui/output.js'
import { theme } from '../ui/theme.js'
import { cliError, formatError, EXIT } from '../utils/error.js'
import { closestMatch } from '../utils/fuzzy.js'
import { matchTemplate } from '../../server/resource.js'

export interface CallTargetCatalog<
  TTool extends { name: string } = { name: string },
  TResource extends { uri: string } = { uri: string },
  TTemplate extends { uriTemplate: string } = { uriTemplate: string },
  TPrompt extends { name: string } = { name: string },
> {
  tools: TTool[]
  resources: TResource[]
  resourceTemplates: TTemplate[]
  prompts: TPrompt[]
}

export type ResolvedCallTarget<
  TTool extends { name: string } = { name: string },
  TResource extends { uri: string } = { uri: string },
  TTemplate extends { uriTemplate: string } = { uriTemplate: string },
  TPrompt extends { name: string } = { name: string },
> =
  | { kind: 'tool'; tool: TTool }
  | { kind: 'resource'; resource: TResource }
  | { kind: 'resourceTemplate'; template: TTemplate }
  | { kind: 'prompt'; prompt: TPrompt }
  | null

/**
 * Resolves a CLI `call` target against advertised tools, static resources,
 * RFC 6570 resource templates, and prompts.
 */
export function resolveCallTarget<
  TTool extends { name: string },
  TResource extends { uri: string },
  TTemplate extends { uriTemplate: string },
  TPrompt extends { name: string },
>(
  target: string,
  catalog: CallTargetCatalog<TTool, TResource, TTemplate, TPrompt>,
): ResolvedCallTarget<TTool, TResource, TTemplate, TPrompt> {
  const matchedTool = catalog.tools.find((t) => t.name === target)
  if (matchedTool) return { kind: 'tool', tool: matchedTool }

  const matchedResource = catalog.resources.find((r) => r.uri === target)
  if (matchedResource) return { kind: 'resource', resource: matchedResource }

  const matchedTemplate = catalog.resourceTemplates.find(
    (rt) => matchTemplate(rt.uriTemplate, target) !== null,
  )
  if (matchedTemplate) return { kind: 'resourceTemplate', template: matchedTemplate }

  const matchedPrompt = catalog.prompts.find((p) => p.name === target)
  if (matchedPrompt) return { kind: 'prompt', prompt: matchedPrompt }

  return null
}

function parseKvArgs(rawArgs: string[], forPrompt: boolean): Record<string, unknown> {
  const result: Record<string, unknown> = {}
  for (const arg of rawArgs) {
    const idx = arg.indexOf('=')
    if (idx === -1) {
      result[arg] = true
      continue
    }
    const key = arg.slice(0, idx)
    const raw = arg.slice(idx + 1)
    try {
      const parsed: unknown = JSON.parse(raw)
      result[key] = forPrompt && typeof parsed !== 'string' ? raw : parsed
    } catch {
      result[key] = raw
    }
  }
  return result
}

type JsonSchema = { properties?: Record<string, { type?: string | string[] }>; [k: string]: unknown }

// Coerce parsed arguments to match the declared schema types.
function coerceToSchema(
  input: Record<string, unknown>,
  schema: JsonSchema,
  fromJson: boolean,
): Record<string, unknown> {
  const props = schema.properties
  if (!props) return input
  const out: Record<string, unknown> = { ...input }
  for (const [key, value] of Object.entries(out)) {
    const prop = props[key]
    if (!prop) continue
    const types = ([] as string[]).concat(prop.type ?? [])
    // With --input-json the caller can explicitly choose between e.g. 42 and "42".
    if (fromJson && types.length > 1 && types.includes('string')) {
      const kind = value === null ? 'null' : Array.isArray(value) ? 'array' : typeof value
      if (types.includes(kind) || (kind === 'number' && Number.isInteger(value) && types.includes('integer'))) {
        continue
      }
    }
    if (types.includes('string') && typeof value !== 'string') {
      out[key] = String(value)
    } else if (types.includes('number') && typeof value === 'string' && value !== '' && !isNaN(Number(value))) {
      out[key] = Number(value)
    } else if (types.includes('integer') && typeof value === 'string' && value !== '' && Number.isInteger(Number(value))) {
      out[key] = Number(value)
    }
  }
  return out
}

export default defineCommand({
  meta: { name: 'call', description: 'Call a tool, resource, or prompt on an MCP server' },
  args: {
    target: { type: 'positional', description: 'Tool name, resource URI, or prompt name', required: true },
    url: { type: 'string', description: 'Server URL' },
    command: { type: 'string', description: 'stdio server command' },
    file: { type: 'string', description: 'Server file (e.g. server.ts)' },
    export: { type: 'string', description: 'Named export to resolve (e.g. server); overrides file:export syntax' },
    auth: { type: 'string', description: 'Bearer token' },
    'input-json': { type: 'string', description: 'Raw JSON input instead of key=value args' },
    json: { type: 'boolean', description: 'Output JSON', default: false },
    modern: { type: 'boolean', description: 'Deprecated no-op: auto-negotiation is the default on every transport', default: false },
    legacy: { type: 'boolean', description: 'Force the legacy 2025 protocol era; skips the server/discover probe', default: false },
    pin: { type: 'string', description: 'Pin the protocol era to this revision (e.g. 2026-07-28)' },
  },
  async run({ args, rawArgs }) {
    if (args.json) setJsonMode(true)
    if (!args.url && !args.command && !args.file) {
      cliError('Provide --url <url>, --command <cmd>, or --file <file>')
    }

    const authObj = resolveAuth(args.auth)

    let fileSpec
    if (args.file) {
      try {
        fileSpec = parseFileSpec(args.file, args.export)
      } catch (err) {
        cliError(formatError(err))
      }
    }

    const mode = args.file
      ? { kind: 'inprocess' as const, spec: fileSpec! }
      : args.command
        ? { kind: 'stdio' as const, command: args.command }
        : { kind: 'url' as const, url: args.url! }

    const era = { modern: args.modern, legacy: args.legacy, pin: args.pin }

    let client
    try {
      client = await withSpinner('Connecting to server…', () =>
        connectClient(mode, authObj, era),
      )
    } catch (err) {
      cliError(formatError(err), { code: EXIT.CONNECTION })
    }

    const [tools, resources, resourceTemplates, prompts] = await Promise.all([
      client.listTools().catch(() => [] as Awaited<ReturnType<typeof client.listTools>>),
      client.listResources().catch(() => [] as Awaited<ReturnType<typeof client.listResources>>),
      client.listResourceTemplates().catch(() => [] as Awaited<ReturnType<typeof client.listResourceTemplates>>),
      client.listPrompts().catch(() => [] as Awaited<ReturnType<typeof client.listPrompts>>),
    ])

    const target = args.target

    const resolved = resolveCallTarget(target, {
      tools,
      resources,
      resourceTemplates,
      prompts,
    })

    if (!resolved) {
      const allNames = [
        ...tools.map((t) => t.name),
        ...resources.map((r) => r.uri),
        ...resourceTemplates.map((rt) => rt.uriTemplate),
        ...prompts.map((p) => p.name),
      ]
      const suggestion = closestMatch(target, allNames)
      cliError(
        `No tool, resource, or prompt named "${target}".`,
        { hint: suggestion ? `Did you mean "${suggestion}"?` : undefined },
      )
    }

    // String-valued flags only: boolean flags (--modern, --legacy, --json)
    // carry no separate value token, so they never appear in rawArgs as a
    // bare word to exclude from key=value parsing.
    const flagValues = new Set([target, args.url, args.command, args.file, args.export, args.auth, args['input-json'], args.pin].filter(Boolean) as string[])
    const kvRaw = (rawArgs as string[]).filter((a) => !a.startsWith('-') && !flagValues.has(a))
    const forPrompt = resolved.kind === 'prompt'
    let input: Record<string, unknown> = args['input-json']
      ? (JSON.parse(args['input-json']) as Record<string, unknown>)
      : parseKvArgs(kvRaw, forPrompt)
    if (resolved.kind === 'tool' && resolved.tool.inputSchema) {
      input = coerceToSchema(input, resolved.tool.inputSchema as JsonSchema, Boolean(args['input-json']))
    }

    try {
      if (resolved.kind === 'tool') {
        const result = await withSpinner(`Calling ${target}…`, () =>
          client.callTool(target, input),
        )

        output(result, (r) => {
          for (const block of r.content) {
            if (block.type === 'text') {
              log.raw(block.text)
            } else {
              log.raw(JSON.stringify(block, null, 2))
            }
          }
        })
      } else if (resolved.kind === 'resource' || resolved.kind === 'resourceTemplate') {
        const result = await withSpinner(`Reading resource ${target}…`, () =>
          client.readResource(target),
        )

        output(result, (r) => {
          for (const content of r) {
            if ('text' in content) {
              log.raw(content.text as string)
            } else {
              process.stderr.write(theme.muted(`[binary resource, ${content.mimeType ?? 'unknown mime'}]\n`))
            }
          }
        })
      } else if (resolved.kind === 'prompt') {
        const result = await withSpinner(`Getting prompt ${target}…`, () =>
          client.getPrompt(target, input as Record<string, string>),
        )

        output(result, (r) => {
          for (const msg of r.messages) {
            const role = theme.label(msg.role + ':')
            const content = typeof msg.content === 'string'
              ? msg.content
              : JSON.stringify(msg.content, null, 2)
            log.raw(`${role} ${content}`)
          }
        })
      }
    } catch (err) {
      cliError(formatError(err), { code: EXIT.SERVER })
    } finally {
      await client.close().catch(() => {})
    }
  },
})

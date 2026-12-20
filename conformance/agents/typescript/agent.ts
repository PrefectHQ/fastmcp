/**
 * TypeScript FastMCP conformance agent.
 *
 * `serve --port P` runs the fixture server described in conformance/README.md.
 * `observe --url U` connects to any fixture server, runs every scenario in
 * conformance/scenarios.toml, and prints one JSON object of observations.
 *
 * Run from the repository root with `npx tsx conformance/agents/typescript/agent.ts`.
 */
import { z } from 'zod'
import { FastMCP } from '../../../ts/src/server/index.js'
import { Client } from '../../../ts/src/client/index.js'

function buildServer(): FastMCP {
  const server = new FastMCP({ name: 'conformance-fixture', version: '1.0.0' })

  server.tool(
    { name: 'echo', description: 'Return the text unchanged.', input: z.object({ text: z.string() }) },
    async ({ text }) => text,
  )
  server.tool(
    { name: 'add', description: 'Add two numbers.', input: z.object({ a: z.number(), b: z.number() }) },
    async ({ a, b }) => a + b,
  )
  server.tool({ name: 'fail', description: 'Always fail.' }, async () => {
    throw new Error('boom')
  })

  server.resource(
    { uri: 'fixture://greeting', name: 'greeting', mimeType: 'text/plain' },
    () => 'hello',
  )
  server.resource(
    { uri: 'fixture://users/{user_id}/profile', name: 'profile', mimeType: 'application/json' },
    (params) => ({ id: params?.user_id, name: `user-${params?.user_id}` }),
  )

  server.prompt(
    {
      name: 'greet',
      description: 'Greet someone.',
      arguments: [{ name: 'name', required: true }],
    },
    (args) => `Say hello to ${args?.name}.`,
  )
  return server
}

type Block = { type: string; text?: string }

function texts(content: Block[] | undefined): string[] {
  return (content ?? []).filter((b) => b.type === 'text').map((b) => b.text ?? '')
}

function numberFrom(result: { content?: Block[]; structuredContent?: unknown }): number | null {
  const structured = result.structuredContent as Record<string, unknown> | undefined
  if (structured && typeof structured.result === 'number') return structured.result
  for (const text of texts(result.content)) {
    const value = Number(text)
    if (text.trim() !== '' && !Number.isNaN(value)) return value
  }
  return null
}

/** The JSON-RPC error code the server sent; anything without one is a client bug and should crash. */
function errorCode(error: unknown): number {
  const code = (error as { code?: unknown }).code
  if (typeof code !== 'number') throw error
  return code
}

async function call(client: Client, name: string, args: Record<string, unknown>) {
  try {
    const result = (await client.callToolRaw(name, args)) as unknown as {
      content?: Block[]
      structuredContent?: unknown
      isError?: boolean
    }
    return {
      outcome: result.isError ? 'tool_error' : 'ok',
      text: texts(result.content),
      value: numberFrom(result),
      structured: result.structuredContent ?? null,
    }
  } catch (error) {
    return { outcome: 'protocol_error', code: errorCode(error) }
  }
}

async function observe(url: string): Promise<Record<string, unknown>> {
  const out: Record<string, unknown> = {}
  const client = new Client(url)
  await client.connect()
  try {
    const era = client.getProtocolEra()
    out['handshake'] = { era: era ?? null }
    const tools = await client.listTools()
    out['tools-list'] = { names: tools.map((t) => t.name).sort() }
    out['tool-schemas'] = Object.fromEntries(tools.map((t) => [t.name, schemaShape(t.inputSchema)]))
    const resources = await client.listResources()
    out['resources-list'] = { uris: resources.map((r) => r.uri).sort() }
    const templates = await client.listResourceTemplates()
    out['templates-list'] = { uri_templates: templates.map((t) => t.uriTemplate).sort() }
    const prompts = await client.listPrompts()
    out['prompts-list'] = {
      names: prompts.map((p) => p.name).sort(),
      arguments: Object.fromEntries(
        prompts.map((p) => [p.name, (p.arguments ?? []).map((a) => ({ name: a.name, required: Boolean(a.required) }))]),
      ),
    }
    out['tool-echo'] = await call(client, 'echo', { text: 'hi' })
    out['tool-add-integers'] = await call(client, 'add', { a: 2, b: 3 })
    out['tool-add-floats'] = await call(client, 'add', { a: 0.1, b: 0.2 })
    out['tool-error'] = await call(client, 'fail', {})
    out['tool-unknown'] = await call(client, 'no_such_tool', {})
    out['tool-bad-arguments'] = await call(client, 'add', { a: 'two' })

    let contents = (await client.readResource('fixture://greeting')) as Array<{ mimeType?: string; text?: string }>
    out['resource-read'] = { mime_type: contents[0]?.mimeType ?? null, text: contents[0]?.text ?? null }
    contents = (await client.readResource('fixture://users/42/profile')) as Array<{ mimeType?: string; text?: string }>
    out['resource-template'] = {
      mime_type: contents[0]?.mimeType ?? null,
      json: JSON.parse(contents[0]?.text ?? 'null'),
    }
    try {
      await client.readResource('fixture://missing')
      out['resource-missing'] = { outcome: 'ok' }
    } catch (error) {
      out['resource-missing'] = { outcome: 'protocol_error', code: errorCode(error) }
    }

    const prompt = await client.getPrompt('greet', { name: 'Ada' })
    out['prompt-get'] = {
      messages: prompt.messages.map((m) => ({
        role: m.role,
        text: (m.content as Block).text ?? null,
      })),
    }
    out['prompt-unknown'] = await getPromptOutcome(client, 'no_such_prompt', {})
    out['prompt-missing-argument'] = await getPromptOutcome(client, 'greet', {})
  } finally {
    await client.close()
  }
  return out
}

async function getPromptOutcome(client: Client, name: string, args: Record<string, string>) {
  try {
    await client.getPrompt(name, args)
    return { outcome: 'ok' }
  } catch (error) {
    return { outcome: 'protocol_error', code: errorCode(error) }
  }
}

/** The parts of an input schema every SDK should agree on. */
function schemaShape(schema: unknown) {
  const s = (schema ?? {}) as { type?: string; properties?: Record<string, { type?: string }>; required?: string[] }
  return {
    type: s.type ?? null,
    properties: Object.fromEntries(Object.entries(s.properties ?? {}).map(([k, v]) => [k, v.type ?? null])),
    required: [...(s.required ?? [])].sort(),
  }
}

function arg(name: string): string {
  const index = process.argv.indexOf(`--${name}`)
  if (index === -1 || index + 1 >= process.argv.length) {
    throw new Error(`missing --${name}`)
  }
  return process.argv[index + 1]
}

const command = process.argv[2]
if (command === 'serve') {
  await buildServer().run({ transport: 'http', host: '127.0.0.1', port: Number(arg('port')), path: '/mcp' })
} else if (command === 'observe') {
  process.stdout.write(JSON.stringify(await observe(arg('url'))) + '\n')
  process.exit(0)
} else {
  process.stderr.write('usage: agent.ts serve --port P | observe --url U\n')
  process.exit(2)
}

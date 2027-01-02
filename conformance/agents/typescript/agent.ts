/**
 * The TypeScript side of the cross-language conformance suite.
 *
 * `serve` runs the fixture server and `drive` runs FastMCP's client. The
 * contract both follow is in conformance/docs/agent.md.
 */
import { createInterface } from 'node:readline'
import { z } from 'zod'
import {
  EventsExtension,
  FastMCP,
  Image,
  PromptResult,
  Skill,
  ToolResult,
  inputRequired,
  staticTokenVerifier,
} from '../../../ts/src/server/index.js'
import { Client, ClientGroup, SKILLS_EXTENSION_ID, TASKS_EXTENSION_ID } from '../../../ts/src/client/index.js'

const PIXEL = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8BQDwAEgAF/pooBPQAAAABJRU5ErkJggg==',
  'base64',
)
const ALERTS = ['api', 'web', 'api'].map((project, index) => ({
  eventId: `alert-${index + 1}`,
  timestamp: `2026-01-0${index + 1}T00:00:00Z`,
  data: { project },
}))
const LANGUAGES = ['python', 'pytorch', 'typescript']

async function buildServer(auth = false): Promise<FastMCP> {
  const server = new FastMCP({
    name: 'conformance-fixture',
    version: '1.0.0',
    instructions: 'Call echo first.',
    logLevel: 'error',
    ...(auth ? { auth: staticTokenVerifier({ good: { clientId: 'conformance', scopes: [] } }) } : {}),
  })

  server.tool(
    {
      name: 'echo',
      description: 'Return the text unchanged.',
      input: z.object({ text: z.string() }),
      output: z.string(),
    },
    ({ text }) => text,
  )
  server.tool(
    {
      name: 'add',
      description: 'Add two numbers.',
      input: z.object({ a: z.number(), b: z.number() }),
      output: z.number(),
    },
    ({ a, b }) => a + b,
  )
  server.tool({ name: 'fail', description: 'Fail with a message meant for the caller.' }, () => {
    throw new Error('boom')
  })
  server.tool({ name: 'crash', description: 'Fail with an exception nobody planned for.' }, () => {
    throw new TypeError('kaboom')
  })
  server.tool(
    {
      name: 'typed',
      description: 'Return the arguments as the tool received them.',
      input: z.object({
        count: z.int(),
        flag: z.boolean(),
        tags: z.array(z.string()),
        ratio: z.number().default(0.5),
        note: z.string().nullable().default(null),
      }),
    },
    (args) => args,
  )
  server.tool(
    {
      name: 'search',
      description: 'Take the kinds of arguments that published servers take.',
      input: z.object({
        query: z.string().describe('Text to look for.'),
        state: z.enum(['open', 'closed', 'all']).default('open'),
        labels: z.array(z.string()).default([]),
        filters: z.array(z.object({ field: z.string(), value: z.string() })).default([]),
        limit: z.int().min(1).max(100).default(20),
      }),
    },
    (args) => args,
  )
  server.tool(
    { name: 'links', description: 'Return text, a link to a resource, and a resource.' },
    () =>
      new ToolResult({
        content: [
          { type: 'text', text: 'two files' },
          { type: 'resource_link', uri: 'fixture://greeting', name: 'greeting' },
          { type: 'resource', resource: { uri: 'fixture://files/a.txt', mimeType: 'text/plain', text: 'a.txt' } },
        ],
      }),
  )
  server.tool(
    {
      name: 'chart',
      description: 'Show a chart to a host that renders apps.',
      ui: { resourceUri: 'ui://fixture/chart.html' },
    },
    () => 'chart',
  )
  server.resource(
    { uri: 'ui://fixture/chart.html', name: 'chart_page', mimeType: 'text/html;profile=mcp-app' },
    () => '<h1>chart</h1>',
  )
  server.tool(
    {
      name: 'build',
      description: 'Run as a background task for a client that supports them.',
      input: z.object({ target: z.string() }),
      task: { pollIntervalMs: 20 },
    },
    ({ target }) => `built ${target}`,
  )
  server.skills([
    await Skill.create({
      name: 'release-notes',
      description: 'Write release notes.',
      instructions: 'List what changed.',
      files: { 'template.md': '# Release' },
    }),
  ])
  server.tool(
    {
      name: 'report',
      title: 'City report',
      description: 'Return an object with a declared output schema.',
      annotations: { readOnlyHint: true },
      input: z.object({ city: z.string() }),
      output: z.object({ city: z.string(), celsius: z.number(), conditions: z.array(z.string()) }),
    },
    ({ city }) => ({ city, celsius: 21.5, conditions: ['clear', 'dry'] }),
  )
  server.tool({ name: 'numbers', description: 'Return a list.', output: z.array(z.int()) }, () => [1, 2, 3])
  server.tool({ name: 'nothing', description: 'Return nothing.' }, () => undefined)
  server.tool({ name: 'picture', description: 'Return an image.' }, () => new Image(PIXEL, 'image/png'))
  server.tool(
    { name: 'progress', description: 'Report progress once per step.', input: z.object({ steps: z.int() }) },
    async ({ steps }) => {
      const ctx = server.getContext()
      for (let step = 1; step <= steps; step++) await ctx.reportProgress(step, steps, `step ${step}`)
      return 'done'
    },
  )
  server.tool({ name: 'logs', description: 'Send one info and one warning message.' }, async () => {
    const ctx = server.getContext()
    await ctx.info('one')
    await ctx.warning('two')
    return 'logged'
  })
  server.tool({ name: 'ask', description: 'Ask the client for a name, then greet it.' }, () => {
    const answer = server.getContext().inputResponses?.name as
      | { action?: string; content?: { name?: string } }
      | undefined
    if (!answer) {
      return inputRequired({
        inputRequests: {
          name: inputRequired.elicit({
            message: 'What is your name?',
            requestedSchema: { type: 'object', properties: { name: { type: 'string' } }, required: ['name'] },
          }),
        },
      })
    }
    return answer.action === 'accept' ? `Hello, ${answer.content?.name}!` : 'No name given.'
  })
  server.tool({ name: 'slow', description: 'Run past its own timeout.', timeout: 50 }, async () => {
    await new Promise((resolve) => setTimeout(resolve, 2000))
    return 'too late'
  })
  server.tool(
    { name: 'hidden', description: 'Never listed, because it is disabled.', disabled: true },
    () => 'you should not see this',
  )

  server.resource({ uri: 'fixture://greeting', name: 'greeting', mimeType: 'text/plain' }, () => 'hello')
  server.resource({ uri: 'fixture://pixel', name: 'pixel', mimeType: 'image/png' }, () => PIXEL)
  server.resource(
    { uri: 'fixture://users/{user_id}/profile', name: 'profile', mimeType: 'application/json' },
    (params) => ({ id: params?.user_id, name: `user-${params?.user_id}` }),
  )
  server.resource(
    { uri: 'fixture://files/{path*}', name: 'files', mimeType: 'text/plain' },
    (params) => params?.path ?? '',
  )

  server.prompt(
    { name: 'greet', description: 'Greet someone.', arguments: [{ name: 'name', required: true }] },
    (args) => `Say hello to ${args?.name}.`,
  )
  server.prompt(
    {
      name: 'review',
      description: 'Ask for a code review.',
      arguments: [
        { name: 'code', required: true },
        {
          name: 'language',
          required: false,
          complete: (value) => LANGUAGES.filter((name) => name.startsWith(value)),
        },
      ],
    },
    (args) =>
      new PromptResult([
        { role: 'user', content: { type: 'text', text: `Review this ${args?.language ?? 'python'}: ${args?.code}` } },
        { role: 'assistant', content: { type: 'text', text: 'On it.' } },
      ]),
  )

  const kit = new FastMCP({ name: 'kit' })
  kit.tool({ name: 'ping', description: 'Answer from the mounted server.' }, () => 'pong')
  kit.prompt({ name: 'hello', description: 'Prompt from the mounted server.' }, () => 'Hello from the kit.')
  server.mount(kit, 'kit')

  const events = new EventsExtension()
  events.registerEvent('alert.fired', {
    description: 'An alert fired.',
    payloadSchema: z.object({ project: z.string() }),
    check: (ctx, _args, cursor) => {
      const start = cursor === null ? ALERTS.length : Number(cursor)
      const end = Math.min(ALERTS.length, start + (ctx.maxEvents ?? ALERTS.length))
      return { events: ALERTS.slice(start, end), cursor: String(end), hasMore: end < ALERTS.length }
    },
  })
  server.addExtension(events)
  return server
}

type Params = {
  name: string
  uri: string
  arguments?: Record<string, never>
  ref: { type: 'ref/prompt'; name: string }
  argument: { name: string; value: string }
}

/** Make the client call that a user would write for this MCP method. */
async function send(client: Client | ClientGroup, method: string, params: Params): Promise<unknown> {
  switch (method) {
    case 'tools/list':
      return { tools: await client.listTools() }
    case 'tools/call': {
      const updates: unknown[] = []
      const result = await client.callToolRaw(params.name, params.arguments, {
        onProgress: (progress, total, message) => {
          updates.push({ progress, total, message })
        },
      })
      return { ...result, ...(updates.length ? { progress: updates } : {}) }
    }
    case 'skills/list':
      return { skills: await client.listSkills() }
  }
  if (client instanceof ClientGroup) throw new Error(`no client group call for ${method}`)
  switch (method) {
    case 'resources/list':
      return { resources: await client.listResources() }
    case 'resources/templates/list':
      return { resourceTemplates: await client.listResourceTemplates() }
    case 'resources/read':
      return client.readResourceRaw(params.uri)
    case 'prompts/list':
      return { prompts: await client.listPrompts() }
    case 'prompts/get':
      return client.getPrompt(params.name, params.arguments)
    case 'completion/complete':
      return { completion: await client.complete(params.ref, params.argument) }
  }
  throw new Error(`no client call for ${method}`)
}

async function drive(): Promise<void> {
  const handlers = { log: () => {}, elicitation: () => ({ action: 'accept' as const, content: { name: 'Ada' } }) }
  const capabilities = { extensions: { [SKILLS_EXTENSION_ID]: {}, [TASKS_EXTENSION_ID]: {} } }
  let client: Client | ClientGroup | undefined
  const opened: (Client | ClientGroup)[] = []
  for await (const line of createInterface({ input: process.stdin })) {
    const command = JSON.parse(line)
    let reply: unknown
    try {
      if (command.do === 'connect') {
        client = undefined
        while (opened.length) await opened.pop()!.close()
        let era: unknown
        if (command.servers) {
          const members = Object.fromEntries(
            Object.entries<string>(command.servers).map(([name, url]) => [
              name,
              new Client(url, { handlers, capabilities }),
            ]),
          )
          for (const name of command.hold) {
            await members[name].connect()
            opened.push(members[name])
          }
          client = await ClientGroup.connect(members)
          era = Object.fromEntries([...client.clients].map(([name, member]) => [name, member.getProtocolEra()]))
        } else {
          client = await Client.connect(command.url, { handlers, capabilities })
          era = client.getProtocolEra()
        }
        opened.push(client)
        reply = { result: { era } }
      } else if (command.do === 'close') {
        await opened.pop()?.close()
        reply = { result: {} }
      } else {
        if (!client) throw new Error('connect first')
        reply = { result: await send(client, command.method, command.params) }
      }
    } catch (error) {
      const { code, message } = error as { code?: unknown; message?: string }
      reply = typeof code === 'number' ? { error: { code, message } } : { raised: String(error) }
    }
    process.stdout.write(JSON.stringify(reply) + '\n')
  }
  process.exit(0)
}

const [command, ...rest] = process.argv.slice(2)
if (command === 'drive') {
  await drive()
} else if (command === 'serve') {
  const port = rest.indexOf('--port')
  if (port === -1) await (await buildServer()).run({ transport: 'stdio' })
  else await (await buildServer(rest.includes('--auth'))).run({ transport: 'http', port: Number(rest[port + 1]) })
} else {
  process.stderr.write('usage: agent.ts serve [--port P] [--auth] | drive\n')
  process.exit(2)
}

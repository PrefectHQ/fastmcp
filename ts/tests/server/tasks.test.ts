import { afterEach, describe, expect, it, vi } from 'vitest'
import { z } from 'zod'
import { TasksClientExtension, TASKS_EXTENSION_ID } from '@modelcontextprotocol/client/ext/tasks'
import type { ClientCapabilities } from '@modelcontextprotocol/client'
import {
  AuthorizationError,
  CachingMiddleware,
  SizeLimitingMiddleware,
  FastMCP,
  acceptedContent,
  inputRequired,
  staticTokenVerifier,
} from 'fastmcp-ts/server'
import type { FastMCPOptions, McpContext } from 'fastmcp-ts/server'
import { ERA_COMBOS, connectEra } from '../helpers/eras'

const cleanups: Array<() => Promise<void>> = []
afterEach(async () => {
  for (const cleanup of cleanups.splice(0).reverse()) await cleanup()
})

const MODERN = ['http-modern', 'stdio-modern']
const LEGACY = ['http-legacy-sessionful', 'stdio-legacy']
const FAST = { pollIntervalMs: 5 }

async function connect(
  mcp: FastMCP,
  name = 'http-modern',
  options: { tasks?: boolean; capabilities?: ClientCapabilities; token?: string } = {},
) {
  const tasks = new TasksClientExtension()
  const connection = await connectEra(mcp, ERA_COMBOS.find((combo) => combo.name === name)!, {
    ...(options.capabilities ? { capabilities: options.capabilities } : {}),
    ...(options.tasks === false ? {} : { extensions: [tasks] }),
    ...(options.token ? { httpHeaders: { Authorization: `Bearer ${options.token}` } } : {}),
  })
  cleanups.push(connection.close)
  return { client: connection.client, tasks }
}

async function start(tasks: TasksClientExtension, name: string, args: Record<string, unknown> = {}) {
  const outcome = await tasks.callTool({ name, arguments: args })
  if (outcome.kind !== 'task') throw new Error('expected a task')
  return outcome.task
}

async function run(tasks: TasksClientExtension, name: string, args: Record<string, unknown> = {}) {
  return tasks.waitFor((await start(tasks, name, args)).taskId)
}

const server = (options: Partial<FastMCPOptions> = {}) => new FastMCP({ name: 'tasks', ...options })

describe('a tool with task: true', () => {
  it.each(MODERN)('answers with a task before the tool finishes on %s', async (name) => {
    const mcp = server()
    let finish!: () => void
    const finished = new Promise<void>((resolve) => { finish = resolve })
    mcp.tool({ name: 'build', input: z.object({ target: z.string() }), task: FAST }, async ({ target }) => {
      await finished
      return `built ${target}`
    })
    const { client, tasks } = await connect(mcp, name)

    expect(client.getServerCapabilities()?.extensions).toEqual({ [TASKS_EXTENSION_ID]: {} })
    const task = await start(tasks, 'build', { target: 'docs' })
    expect(task).toMatchObject({ status: 'working', pollIntervalMs: 5, ttlMs: 3_600_000 })
    finish()
    expect(await tasks.waitFor(task.taskId)).toMatchObject({
      status: 'completed',
      result: { content: [{ type: 'text', text: 'built docs' }] },
    })
  })

  it.each([...MODERN, ...LEGACY])('runs inline for a client that does not support tasks on %s', async (name) => {
    const mcp = server()
    mcp.tool({ name: 'build', task: true }, () => 'built')
    const { client } = await connect(mcp, name, { tasks: false })
    expect(await client.callTool({ name: 'build' })).toMatchObject({ content: [{ type: 'text', text: 'built' }] })
  })

  it('runs inline on a legacy connection even if the client declares tasks', async () => {
    const mcp = server()
    mcp.tool({ name: 'build', task: true }, () => 'built')
    const { client } = await connect(mcp, 'stdio-legacy', {
      tasks: false,
      capabilities: { extensions: { [TASKS_EXTENSION_ID]: {} } },
    })
    expect(await client.callTool({ name: 'build' })).toMatchObject({ content: [{ text: 'built' }] })
  })

  it('leaves other tools alone', async () => {
    const mcp = server()
    mcp.tool({ name: 'build', task: true }, () => 'built')
    mcp.tool({ name: 'ping' }, () => 'pong')
    const { tasks } = await connect(mcp)
    expect(await tasks.callTool({ name: 'ping', arguments: {} })).toMatchObject({ kind: 'result' })
  })

  it('is not advertised without a task tool', async () => {
    const { client } = await connect(server())
    expect(client.getServerCapabilities()?.extensions).toBeUndefined()
  })

  it('keeps the default ttlMs when the option is undefined', async () => {
    const mcp = server()
    mcp.tool({ name: 'build', task: { ttlMs: undefined } }, () => 'built')
    const { tasks } = await connect(mcp)
    expect(await start(tasks, 'build')).toMatchObject({ ttlMs: 3_600_000 })
  })

  it('stops a task that outlives its ttlMs', async () => {
    const mcp = server()
    let signal: AbortSignal | undefined
    mcp.tool({ name: 'build', task: { ttlMs: 50 } }, () => {
      signal = mcp.getContext().signal
      return new Promise(() => {})
    })
    const { tasks } = await connect(mcp)
    const { taskId } = await start(tasks, 'build')
    await expect.poll(() => signal?.aborted).toBe(true)
    await expect(tasks.get(taskId)).rejects.toThrow('Task not found')
  })

  it('reports a thrown error and bad arguments as a tool error', async () => {
    const mcp = server()
    mcp.tool({ name: 'build', input: z.object({ target: z.string() }), task: FAST }, () => { throw new Error('disk full') })
    const { tasks } = await connect(mcp)
    expect(await run(tasks, 'build', { target: 'docs' })).toMatchObject({
      status: 'completed',
      result: { isError: true, content: [{ text: 'disk full' }] },
    })
    expect(await run(tasks, 'build', { target: 3 })).toMatchObject({ status: 'completed', result: { isError: true } })
  })

  it('returns structured output that is not an object', async () => {
    const mcp = server()
    mcp.tool({ name: 'sizes', output: z.array(z.number()), task: FAST }, () => [1, 2])
    const { tasks } = await connect(mcp)
    expect(await run(tasks, 'sizes')).toMatchObject({ status: 'completed', result: { structuredContent: [1, 2] } })
  })

  it('works on a mounted server and under a transformed name', async () => {
    const child = new FastMCP({ name: 'child' })
    child.tool({ name: 'build', task: FAST }, () => 'built')
    const mcp = server({ transforms: [{ transformTool: (tool) => ({ ...tool, name: `x_${tool.name}` }) }] })
    mcp.mount(child, 'kit')
    const { tasks } = await connect(mcp)
    expect(await run(tasks, 'x_kit_build')).toMatchObject({ status: 'completed', result: { content: [{ text: 'built' }] } })
  })
})

describe('the context inside a task', () => {
  it('shows progress as the status and drops log messages', async () => {
    const mcp = server()
    let release!: () => void
    const released = new Promise<void>((resolve) => { release = resolve })
    mcp.tool({ name: 'build', task: FAST }, async () => {
      const ctx = mcp.getContext()
      await ctx.info('starting')
      await ctx.reportProgress(1, 2, 'compiling')
      await released
      return 'built'
    })
    const { tasks } = await connect(mcp)
    const { taskId } = await start(tasks, 'build')
    await expect.poll(async () => (await tasks.get(taskId)).statusMessage).toBe('compiling')
    release()
    expect(await tasks.waitFor(taskId)).toMatchObject({ status: 'completed', result: { content: [{ text: 'built' }] } })
  })

  it('aborts ctx.signal when the client cancels', async () => {
    const mcp = server()
    let signal: AbortSignal | undefined
    mcp.tool({ name: 'build', task: FAST }, () => {
      signal = mcp.getContext().signal
      return new Promise((_, reject) => signal!.addEventListener('abort', () => reject(signal!.reason)))
    })
    const { tasks } = await connect(mcp)
    const { taskId } = await start(tasks, 'build')
    await expect.poll(() => signal?.aborted).toBe(false)
    await tasks.cancel(taskId)
    expect(signal!.aborted).toBe(true)
    expect(await tasks.get(taskId)).toMatchObject({ status: 'cancelled' })
  })

  it('keeps a running task reachable after its tool is replaced by one without tasks', async () => {
    const mcp = server()
    let aborted = false
    mcp.tool({ name: 'build', task: FAST }, async () => {
      await new Promise((resolve) => mcp.getContext().signal.addEventListener('abort', resolve))
      aborted = true
      return 'stopped'
    })
    const { client, tasks } = await connect(mcp)
    const { taskId } = await start(tasks, 'build')
    mcp.tool({ name: 'build' }, () => 'built')
    expect(await tasks.get(taskId)).toMatchObject({ status: 'working' })
    await tasks.cancel(taskId)
    await vi.waitFor(() => expect(aborted).toBe(true))
    expect(await client.callTool({ name: 'build' })).toMatchObject({ content: [{ text: 'built' }] })
  })

  it('aborts ctx.signal when the server closes, and can start tasks again after', async () => {
    const mcp = server()
    let context: McpContext | undefined
    mcp.tool({ name: 'build', task: FAST }, () => {
      context = mcp.getContext()
      return new Promise(() => {})
    })
    const { tasks } = await connect(mcp)
    await start(tasks, 'build')
    await expect.poll(() => context?.signal.aborted).toBe(false)
    await cleanups.pop()!()
    expect(context!.signal.aborted).toBe(true)

    mcp.tool({ name: 'ping', task: FAST }, () => 'pong')
    const reopened = await connect(mcp)
    expect(await run(reopened.tasks, 'ping')).toMatchObject({ status: 'completed' })
  })
})

describe('input inside a task', () => {
  const question = () => inputRequired.elicit({
    message: 'Which target?',
    requestedSchema: { type: 'object', properties: { target: { type: 'string' } }, required: ['target'] },
  })

  it('waits for tasks/update and calls the tool again with the answer', async () => {
    const mcp = server({ requestState: { key: 'a'.repeat(32) } })
    mcp.tool({ name: 'build', task: FAST }, async () => {
      const ctx = mcp.getContext()
      const answer = acceptedContent<{ target: string }>(ctx.inputResponses, 'target')
      const targets = ctx.requestState<string[]>() ?? []
      if (answer) targets.push(answer.target)
      if (targets.length === 2) return `built ${targets.join(' and ')}`
      // The same key on both rounds, which one task may not use twice on the wire.
      return inputRequired({ inputRequests: { target: question() }, requestState: await ctx.mintRequestState(targets) })
    })
    const { tasks } = await connect(mcp, 'http-modern', { capabilities: { elicitation: { form: {} } } })
    const { taskId } = await start(tasks, 'build')
    const answers = ['docs', 'site']
    const keys: string[] = []
    const done = await tasks.waitFor(taskId, {
      onUpdate: async (task) => {
        if (task.status !== 'input_required') return
        const [key] = Object.keys(task.inputRequests)
        keys.push(key!)
        await tasks.update(taskId, { [key!]: { action: 'accept', content: { target: answers.shift()! } } })
      },
    })
    expect(done).toMatchObject({ status: 'completed', result: { content: [{ text: 'built docs and site' }] } })
    expect(keys).toEqual(['target', 'target-2'])
  })

  it('calls the tool again when it returned only requestState', async () => {
    const mcp = server()
    mcp.tool({ name: 'build', task: FAST }, () =>
      mcp.getContext().requestState() === 'later' ? 'built' : inputRequired({ requestState: 'later' }))
    const { tasks } = await connect(mcp)
    expect(await run(tasks, 'build')).toMatchObject({ status: 'completed', result: { content: [{ text: 'built' }] } })
  })

  it('fails the task when the client cannot answer', async () => {
    const mcp = server()
    mcp.tool({ name: 'build', task: FAST }, () => inputRequired({ inputRequests: { target: question() } }))
    const { tasks } = await connect(mcp)
    expect(await run(tasks, 'build')).toMatchObject({ status: 'failed', error: { code: -32021 } })
  })
})

describe('access to a task', () => {
  it('does not start a task when the client gave up during the auth check', async () => {
    const mcp = server({ auth: staticTokenVerifier({ good: { clientId: 'ada', scopes: [] } }) })
    let checked = false
    let ran = false
    const slowCheck = async () => {
      await new Promise((resolve) => setTimeout(resolve, 150))
      checked = true
    }
    mcp.tool({ name: 'build', task: true, auth: slowCheck }, () => { ran = true })
    const { tasks } = await connect(mcp, 'http-modern', { token: 'good' })
    await expect(tasks.callTool({ name: 'build', arguments: {} }, { timeout: 50 })).rejects.toThrow()
    await expect.poll(() => checked).toBe(true)
    // The call itself would run the check once more before the handler.
    await new Promise((resolve) => setTimeout(resolve, 250))
    expect(ran).toBe(false)
  })

  it('refuses a caller who may not use the tool without starting a task', async () => {
    const mcp = server({ auth: staticTokenVerifier({ good: { clientId: 'ada', scopes: [] } }) })
    mcp.tool({ name: 'build', task: true, auth: () => { throw new AuthorizationError('not you') } }, () => 'built')
    const { tasks } = await connect(mcp, 'http-modern', { token: 'good' })
    await expect(tasks.callTool({ name: 'build', arguments: {} })).rejects.toThrow('not you')
  })

  it.each([
    ['another client', { clientId: 'ada', scopes: [] }, { clientId: 'bob', scopes: [] }],
    ['another token without an identity', { scopes: [] }, { scopes: [] }],
    ['another token of the same application', { clientId: 'app', scopes: [] }, { clientId: 'app', scopes: [] }],
    [
      'another user of the same application',
      { clientId: 'app', scopes: [], claims: { sub: 'ada' } },
      { clientId: 'app', scopes: [], claims: { sub: 'bob' } },
    ],
  ])('hides a task from %s', async (_name, a, b) => {
    const mcp = server({ auth: staticTokenVerifier({ a, b }) })
    mcp.tool({ name: 'build', task: FAST }, () => 'built')
    const { tasks } = await connect(mcp, 'http-modern', { token: 'a' })
    const { taskId } = await start(tasks, 'build')

    const meta = {
      'io.modelcontextprotocol/protocolVersion': '2026-07-28',
      'io.modelcontextprotocol/clientInfo': { name: 'test', version: '0' },
      'io.modelcontextprotocol/clientCapabilities': { extensions: { [TASKS_EXTENSION_ID]: {} } },
    }
    const get = async (token: string) => {
      const response = await fetch(`http://127.0.0.1:${mcp.address!.port}/mcp`, {
        method: 'POST',
        headers: {
          Authorization: `Bearer ${token}`,
          'Content-Type': 'application/json',
          Accept: 'application/json, text/event-stream',
          'MCP-Protocol-Version': '2026-07-28',
          'Mcp-Method': 'tasks/get',
          'Mcp-Name': taskId,
        },
        body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tasks/get', params: { taskId, _meta: meta } }),
      })
      return response.text()
    }
    expect(await get('b')).toContain('Task not found')
    expect(await get('a')).toContain(taskId)
  })
})

it('gives each call its own task when CachingMiddleware is on', async () => {
  const mcp = server({ middleware: [new CachingMiddleware()] })
  let calls = 0
  mcp.tool({ name: 'build', task: FAST }, () => `built ${++calls}`)
  const { tasks } = await connect(mcp)
  const first = await start(tasks, 'build')
  await tasks.waitFor(first.taskId)
  const second = await start(tasks, 'build')
  expect(second.taskId).not.toBe(first.taskId)
  // The second task reads the cached result, as an ordinary second call would.
  expect(await tasks.waitFor(second.taskId)).toMatchObject({ result: { content: [{ text: 'built 1' }] } })
})

it('measures the tool result, not the task around it, with SizeLimitingMiddleware', async () => {
  const mcp = server({ middleware: [new SizeLimitingMiddleware(400)] })
  mcp.tool({ name: 'fits', task: FAST }, () => 'x'.repeat(300))
  mcp.tool({ name: 'too_big', task: FAST }, () => 'x'.repeat(500))
  const { tasks } = await connect(mcp)
  expect(await run(tasks, 'fits')).toMatchObject({ status: 'completed' })
  expect(await run(tasks, 'too_big')).toMatchObject({ status: 'failed' })
})

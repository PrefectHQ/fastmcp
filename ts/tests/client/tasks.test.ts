import { UnauthorizedError } from '@modelcontextprotocol/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { z } from 'zod'
import { Client, MultiServerClient, TASKS_EXTENSION_ID } from 'fastmcp-ts/client'
import type { ClientOptions } from 'fastmcp-ts/client'
import { FastMCP, acceptedContent, inputRequired } from 'fastmcp-ts/server'

const TASKS_OPT_IN = { extensions: { [TASKS_EXTENSION_ID]: {} } }
const task = { pollIntervalMs: 5 }

const cleanups: Array<() => Promise<void>> = []
afterEach(async () => {
  for (const cleanup of cleanups.splice(0).reverse()) await cleanup()
})

async function serve(mcp: FastMCP): Promise<string> {
  await mcp.run({ transport: 'http', port: 0 })
  cleanups.push(() => mcp.close())
  return `http://127.0.0.1:${mcp.address!.port}/mcp`
}

async function connect(mcp: FastMCP, options: ClientOptions = {}): Promise<Client> {
  const client = await Client.connect(await serve(mcp), { capabilities: TASKS_OPT_IN, ...options })
  cleanups.push(() => client.close())
  return client
}

/** A server whose `build` tool keeps asking for a target, up to `rounds` times. */
function curious(rounds = Infinity): FastMCP {
  const mcp = new FastMCP({ name: 'tasks' })
  let asked = 0
  mcp.tool({ name: 'build', task }, () => {
    if (asked === rounds) return 'built'
    asked++
    return inputRequired({
      inputRequests: {
        target: inputRequired.elicit({ message: 'Which?', requestedSchema: { type: 'object', properties: {} } }),
      },
    })
  })
  return mcp
}

/**
 * Break the first `failures` polls on their way to the server, and record every method sent.
 * The network is the only thing replaced: requests that get through reach a real server.
 */
function breakPolls(failures: number, breakOne: () => Response | Promise<never>): string[] {
  const realFetch = globalThis.fetch
  const methods: string[] = []
  let left = failures
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (url, init) => {
    const method = typeof init?.body === 'string' ? (JSON.parse(init.body) as { method: string }).method : ''
    methods.push(method)
    if (method === 'tasks/get' && left > 0) {
      left--
      return breakOne()
    }
    return realFetch(url, init)
  })
  cleanups.push(async () => { vi.restoreAllMocks() })
  return methods
}

/** A server whose `build` tool runs until it is cancelled. */
function endless() {
  const mcp = new FastMCP({ name: 'tasks' })
  const signals: AbortSignal[] = []
  mcp.tool({ name: 'build', task }, () => {
    signals.push(mcp.getContext().signal)
    return new Promise(() => {})
  })
  return { mcp, signals }
}

describe('callTool with tasks', () => {
  it("returns the background tool's result, structured output included", async () => {
    const mcp = new FastMCP({ name: 'tasks' })
    mcp.tool({ name: 'build', output: z.object({ pages: z.number() }), task }, async () => {
      await new Promise((resolve) => setTimeout(resolve, 30))
      return { pages: 3 }
    })
    mcp.tool({ name: 'ping' }, () => 'pong')
    const client = await connect(mcp)
    const result = await client.callTool('build')
    expect(result.structuredContent).toEqual({ pages: 3 })
    expect(result).not.toHaveProperty('resultType')
    expect((await client.callTool('ping')).content).toMatchObject([{ text: 'pong' }])
  })

  it('does not advertise tasks without the opt-in', async () => {
    const mcp = new FastMCP({ name: 'tasks' })
    let capabilities: unknown
    mcp.tool({ name: 'build', task }, () => {
      capabilities = mcp.getContext().clientCapabilities
      return 'built'
    })
    const client = await connect(mcp, { capabilities: {} })
    expect((await client.callTool('build')).content).toMatchObject([{ text: 'built' }])
    expect(capabilities).not.toHaveProperty('extensions')
  })

  it('works on a legacy connection', async () => {
    const mcp = new FastMCP({ name: 'tasks' })
    mcp.tool({ name: 'build', task }, () => 'built')
    const client = await connect(mcp, { versionNegotiation: { mode: 'legacy' } })
    expect((await client.callTool('build')).content).toMatchObject([{ text: 'built' }])
  })

  it('throws a tool error as ToolCallError', async () => {
    const mcp = new FastMCP({ name: 'tasks' })
    mcp.tool({ name: 'build', task }, () => { throw new Error('disk full') })
    const client = await connect(mcp)
    await expect(client.callTool('build')).rejects.toMatchObject({ name: 'ToolCallError', message: 'disk full' })
  })

  it('answers a question once, even when the next poll still lists it', async () => {
    const mcp = new FastMCP({ name: 'tasks' })
    mcp.tool({ name: 'build', task }, () => {
      const answer = acceptedContent<{ target: string }>(mcp.getContext().inputResponses, 'target')
      if (answer) return `built ${answer.target}`
      return inputRequired({
        inputRequests: {
          target: inputRequired.elicit({
            message: 'Which target?',
            requestedSchema: { type: 'object', properties: { target: { type: 'string' } } },
          }),
        },
      })
    })
    const elicitation = vi.fn(() => ({ action: 'accept' as const, content: { target: 'docs' } }))
    const client = await connect(mcp, { handlers: { elicitation } })
    expect((await client.callTool('build')).content).toMatchObject([{ text: 'built docs' }])
    expect(elicitation).toHaveBeenCalledTimes(1)
  })

  it("throws a failed task's protocol error", async () => {
    const client = await connect(curious())
    await expect(client.callTool('build')).rejects.toMatchObject({ code: -32021 })
  })

  it("does not wait a full poll interval for a quick tool", async () => {
    const mcp = new FastMCP({ name: 'tasks' })
    mcp.tool({ name: 'build', task: { pollIntervalMs: 60_000 } }, async () => {
      await new Promise((resolve) => setTimeout(resolve, 50))
      return 'built'
    })
    const client = await connect(mcp)
    expect((await client.callTool('build', {}, { timeout: 2 })).content).toMatchObject([{ text: 'built' }])
  })

  it('leaves questions alone when autoFulfill is off', async () => {
    const elicitation = vi.fn(() => ({ action: 'accept' as const, content: {} }))
    const client = await connect(curious(), { handlers: { elicitation }, inputRequired: { autoFulfill: false } })
    await expect(client.callTool('build')).rejects.toMatchObject({ code: 'UNSUPPORTED_RESULT_TYPE' })
    expect(elicitation).not.toHaveBeenCalled()
  })

  it('stops after maxRounds rounds of questions', async () => {
    const elicitation = vi.fn(() => ({ action: 'accept' as const, content: {} }))
    const options = { handlers: { elicitation }, inputRequired: { maxRounds: 2 } }
    const client = await connect(curious(), options)
    await expect(client.callTool('build')).rejects.toMatchObject({ code: 'INPUT_REQUIRED_ROUNDS_EXCEEDED' })
    expect(elicitation).toHaveBeenCalledTimes(2)
    const patient = await connect(curious(2), options)
    expect((await patient.callTool('build')).content).toMatchObject([{ text: 'built' }])
  })
})

describe('polls that fail', () => {
  function quick(): FastMCP {
    const mcp = new FastMCP({ name: 'tasks' })
    mcp.tool({ name: 'build', task }, () => 'built')
    return mcp
  }

  it.each([
    ['the connection breaks', () => Promise.reject(new TypeError('fetch failed'))],
    ['the server is briefly unavailable', () => new Response('busy', { status: 503 })],
  ])('asks again when %s', async (_name, breakOne) => {
    const client = await connect(quick())
    const methods = breakPolls(2, breakOne)
    expect((await client.callTool('build')).content).toMatchObject([{ text: 'built' }])
    expect(methods).not.toContain('tasks/cancel')
  })

  it('gives up at once when the server refuses the poll', async () => {
    const client = await connect(quick())
    const methods = breakPolls(1, () => new Response('no', { status: 403 }))
    await expect(client.callTool('build')).rejects.toMatchObject({ name: 'SdkHttpError' })
    expect(methods.filter((method) => method === 'tasks/get')).toHaveLength(1)
  })

  it('does not send a cancel after a refused sign-in', async () => {
    const client = await connect(quick())
    const methods = breakPolls(1, () => Promise.reject(new UnauthorizedError()))
    await expect(client.callTool('build')).rejects.toBeInstanceOf(UnauthorizedError)
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(methods).not.toContain('tasks/cancel')
  })
})

describe('giving up on a task', () => {
  it('cancels it when the timeout passes', async () => {
    const { mcp, signals } = endless()
    const client = await connect(mcp)
    await expect(client.callTool('build', {}, { timeout: 0.1 })).rejects.toMatchObject({ code: 'REQUEST_TIMEOUT' })
    await expect.poll(() => signals[0]?.aborted).toBe(true)
  })

  it('cancels it when the caller aborts', async () => {
    const { mcp, signals } = endless()
    const client = await connect(mcp)
    const controller = new AbortController()
    const call = client.callTool('build', {}, { signal: controller.signal })
    const rejected = expect(call).rejects.toThrow('changed my mind')
    await expect.poll(() => signals.length).toBe(1)
    controller.abort('changed my mind')
    await rejected
    await expect.poll(() => signals[0]!.aborted).toBe(true)
  })

  it('does not wait for an input handler that is still running', async () => {
    const client = await connect(curious(), { handlers: { elicitation: () => new Promise(() => {}) } })
    await expect(client.callTool('build', {}, { timeout: 0.2 })).rejects.toMatchObject({ code: 'REQUEST_TIMEOUT' })
  })
})

describe('closing during a task', () => {
  it.each(['Client', 'MultiServerClient'])('ends the call and cancels the task with %s', async (kind) => {
    const { mcp, signals } = endless()
    const url = await serve(mcp)
    const client = kind === 'Client'
      ? await Client.connect(url, { capabilities: TASKS_OPT_IN })
      : await MultiServerClient.connect({ mcpServers: { a: { url } } }, { capabilities: TASKS_OPT_IN })
    const tools = await client.listTools()
    const rejected = expect(client.callTool(tools[0]!.name)).rejects.toMatchObject({ code: 'CONNECTION_CLOSED' })
    await expect.poll(() => signals.length).toBe(1)
    await client.close()
    await rejected
    await expect.poll(() => signals[0]!.aborted).toBe(true)
  })
})

it('waits for tasks on each server of a MultiServerClient', async () => {
  const mcp = new FastMCP({ name: 'tasks' })
  let tasked = false
  mcp.tool({ name: 'build', task }, async () => {
    tasked = mcp.getContext().clientCapabilities?.extensions?.[TASKS_EXTENSION_ID] !== undefined
    return 'built'
  })
  const client = await MultiServerClient.connect(
    { mcpServers: { a: { url: await serve(mcp) }, b: { url: await serve(new FastMCP({ name: 'b' })) } } },
    { capabilities: TASKS_OPT_IN },
  )
  cleanups.push(() => client.close())
  expect((await client.callTool('a_build')).content).toMatchObject([{ text: 'built' }])
  expect(tasked).toBe(true)
})

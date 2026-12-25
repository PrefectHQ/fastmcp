import { afterEach, describe, expect, it } from 'vitest'
import { z } from 'zod'
import { Client as FastMCPClient } from 'fastmcp-ts/client'
import {
  AuthorizationError,
  CachingMiddleware,
  ErrorNormalizationMiddleware,
  EventsExtension,
  EVENTS_EXTENSION_ID,
  FastMCP,
} from 'fastmcp-ts/server'
import type { Middleware, ServerExtension } from 'fastmcp-ts/server'
import { ERA_COMBOS, connectEra } from '../helpers/eras'

const cleanups: Array<() => Promise<void>> = []
afterEach(async () => {
  for (const cleanup of cleanups.splice(0).reverse()) await cleanup()
})

const combo = (name: string) => ERA_COMBOS.find((candidate) => candidate.name === name)!
const params = z.looseObject({})
const anyResult = z.looseObject({})

async function connect(mcp: FastMCP, name = 'http-modern') {
  const connection = await connectEra(mcp, combo(name))
  cleanups.push(connection.close)
  return connection.client
}

/** An events extension with a history the test can append to. */
function alerts(mcp?: FastMCP, seen: string[] = []) {
  const log = [{ eventId: 'alert-1', data: { project: 'api' } }]
  const events = new EventsExtension()
  events.registerEvent('alert.fired', {
    description: 'An alert fired.',
    payloadSchema: z.object({ project: z.string() }),
    check: (_ctx, _args, cursor) => {
      if (mcp) seen.push(mcp.getContext().requestId ?? 'none')
      return { events: log.slice(cursor === null ? log.length : Number(cursor)), cursor: String(log.length) }
    },
  })
  return { events, log }
}

function custom(id: string, setup: ServerExtension['setup']): ServerExtension {
  return { id, setup }
}

describe('addExtension with events', () => {
  it.each(['http-modern', 'stdio-modern'])('advertises and serves events on %s', async (name) => {
    const client = await connect(new FastMCP({ name: 'events' }).addExtension(alerts().events), name)

    expect(client.getServerCapabilities()?.extensions).toEqual({ [EVENTS_EXTENSION_ID]: {} })
    const result = await client.request({ method: 'events/poll', params: { name: 'alert.fired', cursor: '0' } }, anyResult)
    expect(result).toMatchObject({ cursor: '1', events: [{ eventId: 'alert-1', data: { project: 'api' } }] })
  })

  it.each(['http-legacy-sessionful', 'stdio-legacy'])('neither advertises nor serves events on %s', async (name) => {
    const client = await connect(new FastMCP({ name: 'events' }).addExtension(alerts().events), name)

    expect(client.getServerCapabilities()?.extensions).toBeUndefined()
    await expect(client.request({ method: 'events/list', params: {} }, anyResult)).rejects.toMatchObject({ code: -32601 })
  })

  it('pushes an emitted event to a subscribed FastMCP client', async () => {
    const events = new EventsExtension()
    const deployed = events.registerEvent('deploy.finished', {
      description: 'A deploy finished.',
      payloadSchema: z.object({ id: z.string() }),
      emitOnly: true,
    })
    const mcp = new FastMCP({ name: 'events' }).addExtension(events)
    await mcp.run({ transport: 'http', port: 0 })
    cleanups.push(() => mcp.close())
    const client = await FastMCPClient.connect(`http://127.0.0.1:${mcp.address!.port}/mcp`, {
      capabilities: { extensions: { [EVENTS_EXTENSION_ID]: {} } },
      versionNegotiation: { mode: { pin: '2026-07-28' } },
    })
    cleanups.push(() => client.close())

    const subscription = await client.subscribeEvents<{ id: string }>({ name: 'deploy.finished', delivery: 'push' })
    deployed.emit({ data: { id: 'd-1' } })
    for await (const event of subscription) {
      expect(event.data).toEqual({ id: 'd-1' })
      break
    }
  })
})

it('closes while subscribers reconnect', async () => {
  const events = new EventsExtension()
  const deployed = events.registerEvent('deploy.finished', { description: 'A deploy.', payloadSchema: z.object({}), emitOnly: true })
  const mcp = new FastMCP({ name: 'events' }).addExtension(events)
  await mcp.run({ transport: 'http', port: 0 })
  const client = await FastMCPClient.connect(`http://127.0.0.1:${mcp.address!.port}/mcp`, {
    capabilities: { extensions: { [EVENTS_EXTENSION_ID]: {} } },
    versionNegotiation: { mode: { pin: '2026-07-28' } },
  })
  cleanups.push(() => client.close())
  // The client opens a new stream as soon as close() ends this one. Ending another
  // subscription first leaves it a free connection that is already accepted.
  const first = await client.subscribeEvents({ name: 'deploy.finished', delivery: 'push' })
  void deployed.emit({ data: {} })
  for await (const _event of first) break
  await client.subscribeEvents({ name: 'deploy.finished', delivery: 'push' })

  const closed = mcp.close().then(() => 'closed')
  const timeout = new Promise((resolve) => setTimeout(() => resolve('still open'), 4000))
  expect(await Promise.race([closed, timeout])).toBe('closed')
})

describe('extension methods and the rest of the server', () => {
  it('runs middleware around them and provides the request context', async () => {
    const methods: string[] = []
    const requests: string[] = []
    const record: Middleware = {
      async onRequest(ctx, next) {
        methods.push(ctx.method)
        return next()
      },
    }
    const mcp = new FastMCP({ name: 'events', middleware: [record] })
    mcp.addExtension(alerts(mcp, requests).events)
    const client = await connect(mcp)

    await client.request({ method: 'events/poll', params: { name: 'alert.fired', cursor: '0' } }, anyResult)
    expect(methods).toContain('events/poll')
    expect(requests).toHaveLength(1)
    expect(requests[0]).not.toBe('none')
  })

  it('keeps the error code of an extension through ErrorNormalizationMiddleware', async () => {
    const mcp = new FastMCP({ name: 'events', middleware: [new ErrorNormalizationMiddleware()] })
    const client = await connect(mcp.addExtension(alerts().events))

    await expect(client.request({ method: 'events/poll', params: { name: 'missing' } }, anyResult))
      .rejects.toMatchObject({ code: -32023 })
  })

  it('never serves a poll from CachingMiddleware', async () => {
    const { events, log } = alerts()
    const client = await connect(new FastMCP({ name: 'events', middleware: [new CachingMiddleware()] }).addExtension(events))
    const poll = () => client.request({ method: 'events/poll', params: { name: 'alert.fired', cursor: '1' } }, anyResult)

    expect(await poll()).toMatchObject({ events: [] })
    log.push({ eventId: 'alert-2', data: { project: 'web' } })
    expect(await poll()).toMatchObject({ events: [{ eventId: 'alert-2' }] })
  })

  it('is behind the server\'s authentication', async () => {
    const callers: Array<string | null> = []
    const events = new EventsExtension({ getPrincipal: (ctx) => ctx.http?.authInfo?.clientId ?? null })
    events.registerEvent('alert.fired', {
      description: 'An alert fired.',
      payloadSchema: z.object({}),
      check: (ctx) => {
        callers.push(ctx.principal)
        return { events: [], cursor: '0' }
      },
    })
    const mcp = new FastMCP({
      name: 'events',
      auth: {
        verify: async (token: string) => {
          if (token !== 'good') throw new AuthorizationError('bad token')
          return { token, clientId: 'ada', scopes: [], claims: {} }
        },
      },
    }).addExtension(events)
    const connection = await connectEra(mcp, combo('http-modern'), { httpHeaders: { Authorization: 'Bearer good' } })
    cleanups.push(connection.close)

    await connection.client.request({ method: 'events/poll', params: { name: 'alert.fired' } }, anyResult)
    expect(callers).toEqual(['ada'])

    const anonymous = await fetch(`http://127.0.0.1:${mcp.address!.port}/mcp`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream' },
      body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'events/list', params: {} }),
    })
    expect(anonymous.status).toBe(401)
  })
})

describe('addExtension with a custom extension', () => {
  it('advertises its settings, serves its method and wraps a tool call', async () => {
    const calls: string[] = []
    const mcp = new FastMCP({ name: 'custom' })
    mcp.tool({ name: 'ping', description: 'Answer.' }, () => 'pong')
    mcp.addExtension(custom('com.example/counter', (ctx) => {
      ctx.capability({ limit: 5 })
      ctx.setRequestHandler('counter/get', { params }, () => ({ count: calls.length }))
      ctx.use('tools/call', (request, requestCtx, next) => {
        calls.push(String(request.params?.name))
        return next(request, requestCtx)
      })
    }))
    const client = await connect(mcp)

    expect(client.getServerCapabilities()?.extensions).toEqual({ 'com.example/counter': { limit: 5 } })
    await client.callTool({ name: 'ping', arguments: {} })
    expect(await client.request({ method: 'counter/get', params: {} }, anyResult)).toMatchObject({ count: 1 })
  })

  it('refuses a second extension with the same id', () => {
    const mcp = new FastMCP({ name: 'custom' }).addExtension(custom('com.example/one', () => {}))
    expect(() => mcp.addExtension(custom('com.example/one', () => {}))).toThrow('already added')
  })

  it.each([
    ['a missing requirement', custom('com.example/bad', (ctx) => ctx.require('com.example/other')), 'needs "com.example/other"'],
    ['a method that is already served', custom('com.example/bad', (ctx) => ctx.setRequestHandler('tools/list', { params }, () => ({}))), 'tools/list'],
    ['an async setup', custom('com.example/bad', async () => {}), 'async setup'],
    ['the id of a built-in extension', custom('io.modelcontextprotocol/skills', () => {}), 'FastMCP already serves'],
  ])('refuses %s and keeps working without it', async (_name, extension, message) => {
    const mcp = new FastMCP({ name: 'custom' })
    expect(() => mcp.addExtension(extension)).toThrow(message)
    const client = await connect(mcp)
    expect(client.getServerCapabilities()?.extensions).toBeUndefined()
  })

  it('refuses an extension once the server is running', async () => {
    const mcp = new FastMCP({ name: 'custom' })
    await connect(mcp)
    expect(() => mcp.addExtension(custom('com.example/late', () => {}))).toThrow('before starting')
  })
})

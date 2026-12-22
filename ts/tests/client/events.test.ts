import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { toNodeHandler } from '@modelcontextprotocol/node'
import { McpServer, createMcpHandler } from '@modelcontextprotocol/server'
import { EventsExtension } from '@modelcontextprotocol/server/ext/events'
import { afterEach, describe, expect, it } from 'vitest'
import { z } from 'zod'
import { Client, EVENTS_EXTENSION_ID } from 'fastmcp-ts/client'
import type { ClientOptions } from 'fastmcp-ts/client'

const EVENTS_OPT_IN = { extensions: { [EVENTS_EXTENSION_ID]: {} } }

const cleanups: Array<() => Promise<void>> = []

afterEach(async () => {
  for (const cleanup of cleanups.splice(0).reverse()) await cleanup()
})

function buildEvents() {
  const events = new EventsExtension({ defaultNextPollMs: 50 })
  const deployFailed = events.registerEvent('deploy.failed', {
    description: 'A deployment failed.',
    emitOnly: true,
    inputSchema: z.object({ environment: z.string() }),
    payloadSchema: z.object({ deploymentId: z.string() }),
    match: (_ctx, _event, args) => args.environment === 'prd',
  })
  return { events, deployFailed }
}

async function connectModern(
  events: EventsExtension | undefined,
  options?: ClientOptions,
): Promise<Client> {
  const handler = createMcpHandler(
    () => new McpServer({ name: 'events', version: '1.0.0' }, { extensions: events ? [events] : [] }),
    { legacy: 'reject' },
  )
  const nodeHandler = toNodeHandler(handler)
  const httpServer = createServer((req, res) => {
    void nodeHandler(req, res)
  })
  await new Promise<void>((resolve) => httpServer.listen(0, '127.0.0.1', resolve))
  const port = (httpServer.address() as AddressInfo).port
  cleanups.push(async () => {
    await handler.close()
    await new Promise<void>((resolve) => httpServer.close(() => resolve()))
  })

  const client = await Client.connect(`http://127.0.0.1:${port}/mcp`, {
    capabilities: EVENTS_OPT_IN,
    versionNegotiation: { mode: { pin: '2026-07-28' } },
    ...options,
  })
  cleanups.push(() => client.close())
  return client
}

describe('Client events', () => {
  it('lists the event types the server publishes', async () => {
    const client = await connectModern(buildEvents().events)

    expect(client.supportsEvents()).toBe(true)
    const [descriptor] = await client.listEvents()
    expect(descriptor).toMatchObject({
      name: 'deploy.failed',
      description: 'A deployment failed.',
      inputSchema: { properties: { environment: { type: 'string' } } },
    })
    expect(descriptor?.delivery).toContain('poll')
  })

  it('delivers matching events to a poll subscription until it is cancelled', async () => {
    const { events, deployFailed } = buildEvents()
    const client = await connectModern(events)

    const subscription = await client.subscribeEvents<{ deploymentId: string }>({
      name: 'deploy.failed',
      arguments: { environment: 'prd' },
      delivery: 'poll',
    })
    await deployFailed.emit({ data: { deploymentId: 'dep-1' } })

    const iterator = subscription[Symbol.asyncIterator]()
    const first = await iterator.next()
    expect(first.done).toBe(false)
    expect(first.value?.data).toEqual({ deploymentId: 'dep-1' })
    expect(subscription.deliveryMode).toBe('poll')

    await subscription.cancel()
    expect((await iterator.next()).done).toBe(true)
  })

  it('installs the extension again on reconnect', async () => {
    const client = await connectModern(buildEvents().events)

    await client.close()
    await client.connect()

    expect((await client.listEvents()).map((event) => event.name)).toEqual(['deploy.failed'])
  })

  it('requires the client to opt into the extension', async () => {
    const client = await connectModern(buildEvents().events, { capabilities: {} })

    expect(client.supportsEvents()).toBe(false)
    await expect(client.listEvents()).rejects.toThrow('did not opt into the Events extension')
  })

  it('reports a server without the extension as unsupported', async () => {
    const client = await connectModern(undefined)

    expect(client.supportsEvents()).toBe(false)
    await expect(client.listEvents()).rejects.toThrow(
      `Server does not support the ${EVENTS_EXTENSION_ID} extension`,
    )
  })

  it('requires a connection', async () => {
    const client = new Client('http://127.0.0.1:1/mcp', { capabilities: EVENTS_OPT_IN })

    expect(client.supportsEvents()).toBe(false)
    await expect(client.listEvents()).rejects.toThrow('Client is not connected')
  })
})

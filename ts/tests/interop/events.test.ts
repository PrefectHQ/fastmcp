import { spawn } from 'node:child_process'
import { connect as dial, createServer } from 'node:net'
import type { AddressInfo, Socket } from 'node:net'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'
import { afterEach, describe, expect, it } from 'vitest'
import { z } from 'zod'
import { Client, EVENTS_EXTENSION_ID } from 'fastmcp-ts/client'
import { EventsExtension, FastMCP } from 'fastmcp-ts/server'

// Real clients on real sockets, through a proxy that cuts their connections.
const python = process.env.FASTMCP_PYTHON
const fixture = fileURLToPath(new URL('./events_python.py', import.meta.url))
const COUNT = 300
const sequence = Array.from({ length: COUNT }, (_, seq) => seq)

const cleanups: Array<() => Promise<void>> = []
afterEach(async () => { for (const close of cleanups.splice(0).reverse()) await close() })

const payloadSchema = z.object({ seq: z.number(), owner: z.string().optional() })

/** `row` is read from a history, and `tick` is emitted from memory. `produce` adds COUNT of each. */
async function serve() {
  const rows: number[] = []
  const events = new EventsExtension({ defaultNextPollMs: 50, checkIntervalMs: 20 })
  events.registerEvent('row', {
    description: 'A row was added.',
    payloadSchema,
    check: (ctx, _args, cursor) => {
      const start = cursor === null ? rows.length : Number(cursor)
      const end = Math.min(rows.length, start + (ctx.maxEvents ?? 100))
      const page = rows.slice(start, end).map((seq) => ({ eventId: `row-${seq}`, data: { seq } }))
      return { events: page, cursor: String(end), hasMore: end < rows.length }
    },
  })
  const tick = events.registerEvent('tick', { description: 'A tick.', payloadSchema, emitOnly: true })
  const mcp = new FastMCP({ name: 'events' }).addExtension(events)
  await mcp.run({ transport: 'http', port: 0 })
  cleanups.push(() => mcp.close())
  const produce = async () => {
    for (const seq of sequence) {
      rows.push(seq)
      void tick.emit({ data: { seq } })
      await new Promise((resolve) => setTimeout(resolve, 5))
    }
  }
  return { port: mcp.address!.port, produce }
}

/** Forward to `port`. `cut()` destroys every open connection and says how many there were. */
async function cuttableProxy(port: number) {
  const open = new Set<Socket>()
  const proxy = createServer((near) => {
    const far = dial(port, '127.0.0.1')
    const end = () => { open.delete(near); near.destroy(); far.destroy() }
    open.add(near)
    for (const socket of [near, far]) socket.on('error', end).on('close', end)
    near.pipe(far).pipe(near)
  })
  await new Promise<void>((resolve) => proxy.listen(0, '127.0.0.1', resolve))
  const cut = () => {
    const count = open.size
    for (const socket of open) socket.destroy()
    return count
  }
  cleanups.push(async () => {
    cut()
    await new Promise((resolve) => proxy.close(resolve))
  })
  return { url: `http://127.0.0.1:${(proxy.address() as AddressInfo).port}/mcp`, cut }
}

const optIn = { capabilities: { extensions: { [EVENTS_EXTENSION_ID]: {} } } }

describe('events over connections that drop', () => {
  it('reach a TypeScript client once each and in order', async () => {
    const { port, produce } = await serve()
    const { url, cut } = await cuttableProxy(port)
    const subscriptions = (['row', 'tick'] as const).flatMap((name) => (['push', 'poll'] as const).map(async (delivery) => {
      const client = await Client.connect(url, optIn)
      cleanups.push(() => client.close())
      return client.subscribeEvents<{ seq: number }>({ name, delivery })
    }))
    const received = (await Promise.all(subscriptions)).map(async (subscription) => {
      const seqs: number[] = []
      for await (const event of subscription) if (seqs.push(event.data.seq) === COUNT) break
      return seqs
    })
    let cuts = 0
    const cutter = setInterval(() => { cuts += cut() }, 500)
    cleanups.push(async () => clearInterval(cutter))
    await produce()
    // A cut poll retries after whole multiples of the interval above, so cuts that never stop
    // can catch every retry.
    clearInterval(cutter)

    expect(await Promise.all(received)).toEqual([sequence, sequence, sequence, sequence])
    expect(cuts).toBeGreaterThan(0)
  }, 30_000)

  it.skipIf(!python).each(['push', 'poll'])('reach a Python client by %s once each and in order', async (delivery) => {
    const { port, produce } = await serve()
    const { url, cut } = await cuttableProxy(port)
    const reader = spawn(python!, [fixture, url, delivery, String(COUNT)], { stdio: ['ignore', 'pipe', 'inherit'] })
    cleanups.push(async () => { reader.kill() })
    const producing = produce()
    const seqs: number[] = []
    let cuts = 0
    for await (const line of createInterface({ input: reader.stdout })) {
      // The Python client reopens a push stream that is cut. It gives up on a request that never
      // gets an answer, so cut only while a stream is open and nothing else is on its way.
      if (delivery === 'push' && seqs.length % 100 === 50) cuts += cut()
      seqs.push(Number(line))
    }
    await producing

    expect(seqs).toEqual(sequence)
    if (delivery === 'push') expect(cuts).toBeGreaterThan(0)
  }, 45_000)
})

it('gives each user only their own events, by push and by poll', async () => {
  const events = new EventsExtension({
    defaultNextPollMs: 50,
    getPrincipal: (ctx) => {
      const subject = ctx.http?.authInfo?.extra?.['sub']
      return typeof subject === 'string' ? subject : null
    },
  })
  const message = events.registerEvent('message', {
    description: 'A message for one user.',
    payloadSchema,
    emitOnly: true,
    match: (ctx, event) => event.data.owner === ctx.principal,
  })
  // Every token has the same client ID, as the users of one application do.
  const verify = async (token: string) => ({ token, clientId: 'app', scopes: [], claims: { sub: token } })
  const mcp = new FastMCP({ name: 'events', auth: { verify } }).addExtension(events)
  await mcp.run({ transport: 'http', port: 0 })
  cleanups.push(() => mcp.close())

  const users = ['ada', 'bob', 'cat', 'dan']
  const subscriptions = await Promise.all(users.map(async (user, index) => {
    const client = await Client.connect(`http://127.0.0.1:${mcp.address!.port}/mcp`, { ...optIn, auth: user })
    cleanups.push(() => client.close())
    const delivery = index % 2 === 0 ? 'push' as const : 'poll' as const
    return client.subscribeEvents<{ seq: number }>({ name: 'message', delivery })
  }))
  const reading = subscriptions.map(async (subscription) => {
    const seqs: number[] = []
    for await (const event of subscription) if (seqs.push(event.data.seq) === 10) break
    return seqs
  })
  for (let seq = 0; seq < 40; seq++) await message.emit({ data: { seq, owner: users[seq % 4]! } })
  expect(await Promise.all(reading)).toEqual(users.map((_, index) => Array.from({ length: 10 }, (_, i) => i * 4 + index)))
})

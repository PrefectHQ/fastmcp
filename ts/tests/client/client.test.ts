import { describe, it, expect, afterEach, assert } from 'vitest'
import { z } from 'zod/v4'
import { FastMCP } from 'fastmcp-ts/server'
import { Client, type CacheableRequestOptions } from 'fastmcp-ts/client'
import { Server, createMcpHandler } from '@modelcontextprotocol/server'
import { InMemoryTransport } from '@modelcontextprotocol/client'
import { toNodeHandler } from '@modelcontextprotocol/node'
import { once } from 'node:events'
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'

function makeServer(name = 'test') {
  const mcp = new FastMCP({ name, version: '1.0.0' })
  mcp.tool({ name: 'echo', description: 'a tool', input: z.object({ msg: z.string() }) }, ({ msg }) => msg)
  return mcp
}

describe('Client', () => {
  describe('lifecycle', () => {
    it('isConnected() returns false before connect', () => {
      const client = new Client(makeServer())
      expect(client.isConnected()).toBe(false)
    })

    it('isConnected() returns true after connect', async () => {
      const client = await Client.connect(makeServer())
      await using _ = client
      expect(client.isConnected()).toBe(true)
    })

    it('isConnected() returns false after close()', async () => {
      const client = await Client.connect(makeServer())
      await client.close()
      expect(client.isConnected()).toBe(false)
    })

    it('close() is idempotent when called multiple times', async () => {
      const client = await Client.connect(makeServer())
      await client.close()
      await expect(client.close()).resolves.toBeUndefined()
      expect(client.isConnected()).toBe(false)
    })

    it('reentrant connect() ref-counts — requires matching closes', async () => {
      const client = new Client(makeServer())
      await client.connect()
      await client.connect()
      expect(client.isConnected()).toBe(true)
      await client.close() // refCount → 1
      expect(client.isConnected()).toBe(true)
      await client.close() // refCount → 0, actually closes
      expect(client.isConnected()).toBe(false)
    })

    it.each(['modern', 'legacy'] as const)('rolls back both failed connect() calls before retrying (%s)', async (era) => {
      const mcp = new FastMCP({ name: 'retry', version: '1.0.0' })
      mcp.tool({ name: 'ping', description: 'Returns pong' }, () => 'pong')
      const handler = toNodeHandler(mcp)
      let healthy = false
      let attempts = 0
      let release!: () => void
      const gate = new Promise<void>((resolve) => { release = resolve })
      await using server = createServer(async (req, res) => {
        if (healthy) return handler(req, res)
        attempts++
        await gate
        res.writeHead(503).end('Unavailable')
      })
      await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
      const { port } = server.address() as AddressInfo
      const url = `http://127.0.0.1:${port}/mcp`
      const options = era === 'legacy' ? { versionNegotiation: { mode: 'legacy' as const } } : {}

      try {
        await using client = new Client(url, options)
        const first = client.connect()
        await once(server, 'request')
        const both = Promise.allSettled([first, client.connect()])
        release()
        const [starter, waiter] = await both
        expect(attempts).toBe(1)
        assert(starter.status === 'rejected')
        assert(waiter.status === 'rejected')
        expect(waiter.reason).toBe(starter.reason)
        expect(client.isConnected()).toBe(false)

        healthy = true
        await client.connect()
        expect(client.getProtocolEra()).toBe(era)
        expect(await client.listTools()).toMatchObject([{ name: 'ping' }])
        await client.close()
        expect(client.isConnected()).toBe(false)
        await expect(client.listTools()).rejects.toThrow('not connected')
      } finally {
        await mcp.close()
      }
    })

    it.each(['modern', 'legacy'] as const)('close() during connect() leaves nothing open (%s)', async (era) => {
      const mcp = new FastMCP({ name: 'slow', version: '1.0.0' })
      const handler = toNodeHandler(mcp)
      let release!: () => void
      const gate = new Promise<void>((resolve) => { release = resolve })
      await using server = createServer(async (req, res) => {
        await gate
        return handler(req, res)
      })
      await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
      const { port } = server.address() as AddressInfo
      const options = era === 'legacy' ? { versionNegotiation: { mode: 'legacy' as const } } : {}

      try {
        await using client = new Client(`http://127.0.0.1:${port}/mcp`, options)
        const rejected = expect(client.connect()).rejects.toThrow('closed while connecting')
        await once(server, 'request')
        await client.close()
        release()
        await rejected
        expect(client.isConnected()).toBe(false)

        await client.connect()
        expect(client.getProtocolEra()).toBe(era)
        await client.close()
        expect(client.isConnected()).toBe(false)
      } finally {
        await mcp.close()
      }
    })

    it('close() during connect() keeps the connection for a caller that joined since', async () => {
      const client = new Client(makeServer())
      const first = client.connect()
      await client.close()
      await Promise.all([first, client.connect()])
      expect(client.isConnected()).toBe(true)
      await client.close()
      expect(client.isConnected()).toBe(false)
    })

    it('ping() resolves when connected', async () => {
      const client = await Client.connect(makeServer())
      await using _ = client
      await expect(client.ping()).resolves.toBe(true)
    })

    it('throws when calling methods without connecting', async () => {
      const client = new Client(makeServer())
      await expect(client.listTools()).rejects.toThrow('not connected')
    })

    it('static Client.connect() returns a ready-to-use client', async () => {
      const client = await Client.connect(makeServer())
      await using _ = client
      expect(client.isConnected()).toBe(true)
      const tools = await client.listTools()
      expect(tools).toBeInstanceOf(Array)
    })

    it('advertises the configured client identity', async () => {
      const [serverTransport, clientTransport] = InMemoryTransport.createLinkedPair()
      const server = new Server({ name: 'server', version: '1.0.0' })
      await server.connect(serverTransport)

      const clientInfo = {
        name: 'embedded-client',
        title: 'Embedded Client',
        version: '2.0.0',
        websiteUrl: 'https://example.com',
      }
      const client = await Client.connect(clientTransport, {
        clientInfo,
        versionNegotiation: { mode: 'legacy' },
      })

      try {
        expect(server.getClientVersion()).toEqual(clientInfo)
      } finally {
        await client.close()
        await server.close()
      }
    })

    it('supports `await using` for automatic cleanup', async () => {
      let connectedDuringBlock = false
      {
        await using client = await Client.connect(makeServer())
        connectedDuringBlock = client.isConnected()
      }
      expect(connectedDuringBlock).toBe(true)
    })
  })

  describe('autoInitialize', () => {
    it('auto-initializes on connect by default', async () => {
      const client = await Client.connect(makeServer())
      await using _ = client
      await expect(client.listTools()).resolves.toBeInstanceOf(Array)
    })

    it.todo('skips MCP handshake when autoInitialize is false')
  })

  describe('in-process transport', () => {
    it('connects directly to a FastMCP server instance', async () => {
      const mcp = new FastMCP({ name: 'direct', version: '1.0.0' })
      mcp.tool({ name: 'greet', description: 'a tool', input: z.object({ name: z.string() }) }, ({ name }) => `hello ${name}`)

      const client = await Client.connect(mcp)
      await using _ = client

      const result = await client.callTool('greet', { name: 'world' })
      expect(result.content[0]).toMatchObject({ type: 'text', text: 'hello world' })
    })

    it('the auto default lands "legacy" in process — the InMemoryTransport pairing is a 2025-era wire, so the probe falls back', async () => {
      // The default is { mode: 'auto' }, but an in-process McpServerLike
      // connection routes through InMemoryTransport unless the modern era is
      // PINNED (see isPinnedModern in src/client/transports.ts). The probe
      // answers method-not-found over the 2025-era pairing and negotiation
      // falls back to legacy.
      const client = await Client.connect(makeServer())
      await using _ = client
      expect(client.getProtocolEra()).toBe('legacy')
    })

    it('pinning modern era routes through the server\'s _modernFetch instead of InMemoryTransport', async () => {
      const mcp = makeServer()
      const client = await Client.connect(mcp, {
        versionNegotiation: { mode: { pin: '2026-07-28' } },
      })
      await using _ = client
      expect(client.getProtocolEra()).toBe('modern')
      const tools = await client.listTools()
      expect(tools.some((t) => t.name === 'echo')).toBe(true)
    })
  })

  describe('era-aware ping()', () => {
    it('legacy era: resolves true via the ping RPC', async () => {
      const client = await Client.connect(makeServer())
      await using _ = client
      expect(client.getProtocolEra()).toBe('legacy')
      await expect(client.ping()).resolves.toBe(true)
    })

    it('modern era (pinned, in-process): resolves true via server/discover instead of ping', async () => {
      const client = await Client.connect(makeServer(), {
        versionNegotiation: { mode: { pin: '2026-07-28' } },
      })
      await using _ = client
      expect(client.getProtocolEra()).toBe('modern')
      await expect(client.ping()).resolves.toBe(true)
    })
  })

  describe('era-aware setLogLevel()', () => {
    it('legacy era: resolves (sends the logging/setLevel RPC)', async () => {
      const client = await Client.connect(makeServer())
      await using _ = client
      await expect(client.setLogLevel('info')).resolves.toBeUndefined()
    })

    it('modern era: resolves without error and does not break subsequent calls (no logging/setLevel RPC exists)', async () => {
      const client = await Client.connect(makeServer(), {
        versionNegotiation: { mode: { pin: '2026-07-28' } },
      })
      await using _ = client
      await expect(client.setLogLevel('debug')).resolves.toBeUndefined()
      // Subsequent requests must still work — the level is threaded into _meta
      // rather than sent as a (nonexistent, on modern era) RPC.
      const tools = await client.listTools()
      expect(tools.some((t) => t.name === 'echo')).toBe(true)
    })
  })

  describe('inputRequired passthrough', () => {
    it('accepts inputRequired options without throwing', async () => {
      const client = await Client.connect(makeServer(), {
        inputRequired: { autoFulfill: false, maxRounds: 3 },
      })
      await using _ = client
      expect(client.isConnected()).toBe(true)
    })
  })

  describe('response cache passthrough', () => {
    it.each<[string, (client: Client, options?: CacheableRequestOptions) => Promise<unknown>]>([
      ['listTools', (client, options) => client.listTools(options)],
      ['listResources', (client, options) => client.listResources(options)],
      ['listResourceTemplates', (client, options) => client.listResourceTemplates(options)],
      ['readResource', (client, options) => client.readResource('memo://a', options)],
      ['listPrompts', (client, options) => client.listPrompts(options)],
    ])('%s() asks the server again with cacheMode refresh', async (_name, request) => {
      const hint = { ttlMs: 60_000, cacheScope: 'private' as const }
      const mcp = new FastMCP({
        name: 'cached',
        version: '1.0.0',
        cacheHints: {
          'tools/list': hint,
          'resources/list': hint,
          'resources/templates/list': hint,
          'resources/read': hint,
          'prompts/list': hint,
        },
      })
      mcp.tool({ name: 'ping', description: 'ping' }, () => 'pong')
      mcp.resource({ uri: 'memo://a', name: 'a' }, () => 'a')
      mcp.resource({ uri: 'memo://item/{id}', name: 'item' }, () => 'item')
      mcp.prompt({ name: 'hello', description: 'hello' }, () => 'hello')
      const handler = toNodeHandler(mcp)
      let requests = 0
      await using server = createServer((req, res) => {
        requests++
        return handler(req, res)
      })
      await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
      const { port } = server.address() as AddressInfo

      try {
        await using client = new Client(`http://127.0.0.1:${port}/mcp`)
        await client.connect()
        await request(client)
        const first = requests
        await request(client)
        expect(requests).toBe(first)
        await request(client, { cacheMode: 'refresh' })
        expect(requests).toBe(first + 1)
      } finally {
        await mcp.close()
      }
    })

    it('accepts responseCacheStore/cachePartition/defaultCacheTtlMs without throwing', async () => {
      const client = await Client.connect(makeServer(), {
        cachePartition: 'principal-a',
        defaultCacheTtlMs: 1000,
      })
      await using _ = client
      expect(client.isConnected()).toBe(true)
      const tools = await client.listTools()
      expect(tools.some((t) => t.name === 'echo')).toBe(true)
    })
  })
})

// ---------------------------------------------------------------------------
// Default era negotiation over real HTTP: the library default is
// { mode: 'auto' } — one server/discover probe at connect, modern when the
// server offers it, legacy fallback otherwise. A FastMCP server is dual-era,
// so the default lands modern over HTTP; { mode: 'legacy' } is the explicit
// opt-out and skips the probe.
// ---------------------------------------------------------------------------

describe('Client — default era negotiation over HTTP', () => {
  let mcp: FastMCP | undefined
  let url: string

  async function startHttp(): Promise<string> {
    mcp = makeServer('http-era')
    await mcp.run({ transport: 'http', port: 0, host: '127.0.0.1' })
    const { port, path } = mcp.address!
    return `http://127.0.0.1:${port}${path}`
  }

  afterEach(async () => {
    await mcp?.close()
    mcp = undefined
  })

  it('the default (no versionNegotiation) negotiates modern against a dual-era FastMCP server', async () => {
    url = await startHttp()
    await using client = await Client.connect(url)
    expect(client.getProtocolEra()).toBe('modern')
    const tools = await client.listTools()
    expect(tools.some((t) => t.name === 'echo')).toBe(true)
  })

  it("explicit { mode: 'legacy' } opts out: the same HTTP path negotiates legacy with no probe", async () => {
    url = await startHttp()
    await using client = await Client.connect(url, {
      versionNegotiation: { mode: 'legacy' },
    })
    expect(client.getProtocolEra()).toBe('legacy')
    const tools = await client.listTools()
    expect(tools.some((t) => t.name === 'echo')).toBe(true)
  })
})

// ---------------------------------------------------------------------------
// setLogLevel() on modern era: verify the level actually reaches the server's
// _meta, not just that calls don't throw. Built directly on createMcpHandler
// (real HTTP, not in-process) since we need to inspect the raw incoming
// request's _meta — FastMCP's own McpContext doesn't expose it.
// ---------------------------------------------------------------------------

describe('Client — setLogLevel() modern-era _meta threading', () => {
  let cleanup: (() => Promise<void>) | undefined

  afterEach(async () => {
    await cleanup?.()
    cleanup = undefined
  })

  it('threads the level into _meta[io.modelcontextprotocol/logLevel] on subsequent requests', async () => {
    // The server lifts the per-request _meta envelope off `params` before the
    // handler runs and surfaces it at `ctx.mcpReq.envelope` instead — the
    // registered handler's `request.params._meta` is not where it lands.
    const receivedEnvelopes: Array<Record<string, unknown> | undefined> = []

    const server = new Server({ name: 'test', version: '1.0.0' }, { capabilities: { tools: {} } })
    server.setRequestHandler('tools/call', async (_request, ctx) => {
      receivedEnvelopes.push(
        (ctx as { mcpReq?: { envelope?: Record<string, unknown> } })?.mcpReq?.envelope,
      )
      return { content: [{ type: 'text', text: 'ok' }] }
    })
    server.setRequestHandler('tools/list', async () => ({
      tools: [{ name: 'noop', description: 'x', inputSchema: { type: 'object' } }],
    }))

    const handler = createMcpHandler(() => server, { legacy: 'reject' })
    const nodeHandler = toNodeHandler(handler)
    const httpServer = createServer((req, res) => { void nodeHandler(req, res) })
    await new Promise<void>((resolve) => httpServer.listen(0, '127.0.0.1', resolve))
    const port = (httpServer.address() as AddressInfo).port

    const client = await Client.connect(`http://127.0.0.1:${port}/mcp`, {
      versionNegotiation: { mode: { pin: '2026-07-28' } },
    })
    cleanup = async () => {
      await client.close()
      await handler.close()
      await new Promise<void>((resolve) => httpServer.close(() => resolve()))
    }

    expect(client.getProtocolEra()).toBe('modern')

    // Before setLogLevel: no log-level meta key.
    await client.callTool('noop', {})
    expect(receivedEnvelopes[0]?.['io.modelcontextprotocol/logLevel']).toBeUndefined()

    // After setLogLevel: the key rides along on the next request.
    await client.setLogLevel('debug')
    await client.callTool('noop', {})
    expect(receivedEnvelopes[1]?.['io.modelcontextprotocol/logLevel']).toBe('debug')
  })
})

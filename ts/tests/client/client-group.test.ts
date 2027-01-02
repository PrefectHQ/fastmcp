import { afterEach, assert, describe, expect, it, vi } from 'vitest'
import { z } from 'zod'
import { FastMCP, Skill } from 'fastmcp-ts/server'
import { Client, ClientGroup, SKILLS_EXTENSION_ID } from 'fastmcp-ts/client'

const cleanups: Array<() => Promise<void>> = []

afterEach(async () => {
  for (const cleanup of cleanups.splice(0).reverse()) await cleanup()
})

/** A server whose tools each answer with their own name and the server's. */
function makeServer(name: string, ...tools: string[]) {
  const mcp = new FastMCP({ name, version: '1.0.0' })
  for (const tool of tools) {
    mcp.tool({ name: tool, description: tool }, () => `${tool} from ${name}`)
  }
  return mcp
}

async function serveHttp(mcp: FastMCP): Promise<string> {
  await mcp.run({ transport: 'http', host: '127.0.0.1', port: 0 })
  cleanups.push(() => mcp.close())
  const { port, path } = mcp.address!
  return `http://127.0.0.1:${port}${path}`
}

const text = (value: string) => [{ type: 'text', text: value }]

describe('ClientGroup', () => {
  describe('tools', () => {
    it('lists and routes tools across clients that each keep their own era', async () => {
      const legacy = new Client(await serveHttp(makeServer('old-server', 'echo')), {
        versionNegotiation: { mode: 'legacy' },
      })
      const modern = new Client(await serveHttp(makeServer('new-server', 'echo')))
      await using group = new ClientGroup({ old: legacy, new: modern })
      await group.connect()

      expect(legacy.getProtocolEra()).toBe('legacy')
      expect(modern.getProtocolEra()).toBe('modern')
      expect((await group.listTools()).map((tool) => tool.name)).toEqual(['old_echo', 'new_echo'])
      expect((await group.callTool('old_echo')).content).toEqual(text('echo from old-server'))
      expect((await group.callTool('new_echo')).content).toEqual(text('echo from new-server'))

      const route = await group.resolveTool('new_echo')
      expect(route).toEqual({ serverName: 'new', client: modern, upstreamName: 'echo' })
    })

    it('routes by the listing when one server name is a prefix of another', async () => {
      await using group = new ClientGroup({
        team: new Client(makeServer('team', 'docs_search')),
        team_docs: new Client(makeServer('team_docs', 'other')),
      })
      await group.connect()

      expect((await group.callTool('team_docs_search')).content).toEqual(
        text('docs_search from team'),
      )
      expect((await group.callTool('team_docs_other')).content).toEqual(
        text('other from team_docs'),
      )
    })

    it('passes arguments through callTool() and callToolRaw()', async () => {
      const server = new FastMCP({ name: 'a', version: '1.0.0' })
      server.tool(
        { name: 'say', description: 'say', input: z.object({ word: z.string() }) },
        ({ word }) => word,
      )
      await using group = new ClientGroup({ a: new Client(server) })
      await group.connect()

      expect((await group.callTool('a_say', { word: 'hi' })).content).toEqual(text('hi'))
      expect((await group.callToolRaw('a_say', { word: 'hi' })).content).toEqual(text('hi'))
    })

    it('rejects two tools with the same final name', async () => {
      await using group = new ClientGroup({
        team: new Client(makeServer('team', 'docs_search')),
        team_docs: new Client(makeServer('team_docs', 'search')),
      })
      await group.connect()

      await expect(group.listTools()).rejects.toThrow('Tool name collision: "team_docs_search"')
    })

    it('honors a call timeout or signal while tools are still being listed', async () => {
      let release!: () => void
      const held = new Promise<void>((resolve) => (release = resolve))
      const slow = makeServer('slow').use({
        onListTools: async (_ctx, next) => {
          await held
          return next()
        },
      })
      await using group = new ClientGroup({
        a: new Client(makeServer('a', 'ping')),
        slow: new Client(slow),
      })
      await group.connect()

      const patient = group.callTool('a_ping')
      await expect(group.callTool('a_ping', {}, { timeout: 0.05 })).rejects.toThrow(
        'Request timed out',
      )
      await expect(
        group.callToolRaw('a_ping', {}, { signal: AbortSignal.timeout(50) }),
      ).rejects.toThrow('aborted due to timeout')

      release()
      expect((await patient).content).toEqual(text('ping from a'))
    })

    it('fails unknown names locally until listTools() refreshes the catalog', async () => {
      const server = makeServer('a', 'ping')
      const client = new Client(server)
      const list = vi.spyOn(client, 'listTools')
      await using group = new ClientGroup({ a: client })
      await group.connect()
      await group.listTools()

      server.tool({ name: 'added', description: 'added' }, () => 'new')
      await expect(group.callTool('a_added')).rejects.toThrow('Unknown tool: "a_added"')
      expect(list).toHaveBeenCalledTimes(1)

      await group.listTools()
      expect((await group.callTool('a_added')).content).toEqual(text('new'))
    })

    it('listTools() asks the servers again unless told to use the cache', async () => {
      const server = new FastMCP({
        name: 'a',
        version: '1.0.0',
        cacheHints: { 'tools/list': { ttlMs: 60_000, cacheScope: 'private' } },
      })
      server.tool({ name: 'ping', description: 'ping' }, () => 'pong')
      await using group = await ClientGroup.connect({ a: new Client(await serveHttp(server)) })
      await group.listTools()

      server.tool({ name: 'added', description: 'added' }, () => 'new')
      const cached = await group.listTools({ cacheMode: 'use' })
      expect(cached.map((tool) => tool.name)).toEqual(['a_ping'])

      const listed = await group.listTools()
      expect(listed.map((tool) => tool.name)).toEqual(['a_ping', 'a_added'])
      expect((await group.callTool('a_added')).content).toEqual(text('new'))
    })

    it('lets an explicit refresh replace concurrent cached discovery', async () => {
      const server = new FastMCP({
        name: 'a',
        version: '1.0.0',
        cacheHints: { 'tools/list': { ttlMs: 60_000, cacheScope: 'private' } },
      })
      server.tool({ name: 'ping', description: 'ping' }, () => 'pong')
      const client = new Client(await serveHttp(server))
      await using group = await ClientGroup.connect({ a: client })
      await client.listTools()
      server.tool({ name: 'added', description: 'added' }, () => 'new')

      const refresh = group.listTools()
      expect((await group.callTool('a_ping')).content).toEqual(text('pong'))
      expect((await refresh).map((tool) => tool.name)).toContain('a_added')
      expect((await group.callTool('a_added')).content).toEqual(text('new'))
    })

    it('keeps newly discovered tools when a concurrent refresh finishes first', async () => {
      const server = makeServer('a', 'ping')
      const client = new Client(server)
      await using group = await ClientGroup.connect({ a: client })
      const list = client.listTools.bind(client)
      let release!: () => void
      const held = new Promise<void>((resolve) => (release = resolve))
      vi.spyOn(client, 'listTools')
        .mockImplementationOnce(async (options) => {
          const tools = await list(options)
          server.tool({ name: 'added', description: 'added' }, () => 'new')
          return tools
        })
        .mockImplementationOnce(async (options) => {
          await held
          return list(options)
        })

      const refresh = group.listTools()
      const discovered = group.callTool('a_added')
      try {
        expect((await refresh).map((tool) => tool.name)).toEqual(['a_ping'])
      } finally {
        release()
      }
      expect((await discovered).content).toEqual(text('new'))
    })

    it('keeps routes from a newer listing when an older response arrives later', async () => {
      let capture!: () => void
      let release!: () => void
      const captured = new Promise<void>((resolve) => (capture = resolve))
      const held = new Promise<void>((resolve) => (release = resolve))
      let firstListing = true
      const server = makeServer('a', 'ping').use({
        onListTools: async (_ctx, next) => {
          const result = await next()
          if (firstListing) {
            firstListing = false
            capture()
            await held
          }
          return result
        },
      })
      await using group = await ClientGroup.connect({ a: new Client(server) })

      const older = group.listTools()
      try {
        await captured
        server.tool({ name: 'added', description: 'added' }, () => 'new')
        expect((await group.listTools()).map((tool) => tool.name)).toEqual(['a_ping', 'a_added'])
        expect((await group.callTool('a_added')).content).toEqual(text('new'))
      } finally {
        release()
        await older
      }

      expect((await older).map((tool) => tool.name)).toEqual(['a_ping'])
      expect((await group.callTool('a_added')).content).toEqual(text('new'))
    })

    it('needs every client connected to list tools', async () => {
      const connected = new Client(makeServer('a', 'ping'))
      await using _ = connected
      await connected.connect()
      const group = new ClientGroup({ a: connected, b: new Client(makeServer('b', 'ping')) })

      await expect(group.listTools()).rejects.toThrow('ClientGroup clients are not connected: "b"')
    })
  })

  describe('lifecycle', () => {
    it('keeps a client open while its caller still holds it', async () => {
      const held = new Client(makeServer('held', 'ping'))
      const owned = new Client(makeServer('owned', 'ping'))
      await held.connect()
      const group = new ClientGroup({ held, owned })

      await group.connect()
      await group.connect()
      await group.close()
      expect(owned.isConnected()).toBe(true)

      await group.close()
      expect(owned.isConnected()).toBe(false)
      expect(held.isConnected()).toBe(true)

      // An extra close() must not release the caller's own connection.
      await group.close()
      expect(held.isConnected()).toBe(true)
      await held.close()
      expect(held.isConnected()).toBe(false)
    })

    it('disconnects every client when one fails to connect, and can connect again', async () => {
      const server = makeServer('flaky', 'ping')
      let down = true
      const good = new Client(makeServer('good', 'ping'))
      const flaky = new Client({
        connect: async (transport) => {
          if (down) throw new Error('server down')
          await server.connect(transport)
        },
      })
      const group = new ClientGroup({ good, flaky })

      await expect(group.connect()).rejects.toThrow('server down')
      expect(good.isConnected()).toBe(false)

      down = false
      await group.connect()
      expect((await group.callTool('flaky_ping')).content).toEqual(text('ping from flaky'))
      await group.close()
      expect(good.isConnected()).toBe(false)
      expect(flaky.isConnected()).toBe(false)
    })

    it('names every server that failed to connect and keeps the original errors', async () => {
      const failing = (error: Error) =>
        new Client({
          connect: async () => {
            throw error
          },
        })
      const jiraError = new Error('jira down')
      const githubError = new Error('github down')
      const good = new Client(makeServer('good', 'ping'))

      const error = await ClientGroup.connect({
        jira: failing(jiraError),
        good,
        github: failing(githubError),
      }).catch((reason: unknown) => reason)

      assert(error instanceof AggregateError)
      expect(error.message).toBe(
        'ClientGroup could not connect: "jira" (jira down), "github" (github down)',
      )
      expect(error.errors).toEqual([jiraError, githubError])
      expect(good.isConnected()).toBe(false)
    })

    it('close() during connect() leaves nothing open, and spares a client its caller holds', async () => {
      const held = new Client(makeServer('held', 'ping'))
      await using _ = held
      await held.connect()
      const server = makeServer('slow', 'ping')
      let release!: () => void
      const gate = new Promise<void>((resolve) => (release = resolve))
      const slow = new Client({
        connect: async (transport) => {
          await gate
          await server.connect(transport)
        },
      })
      const group = new ClientGroup({ held, slow })

      const rejected = expect(group.connect()).rejects.toThrow('closed while connecting')
      await group.close()
      release()
      await rejected
      expect(slow.isConnected()).toBe(false)
      expect(held.isConnected()).toBe(true)

      await group.connect()
      expect(slow.isConnected()).toBe(true)
      await group.close()
      expect(slow.isConnected()).toBe(false)
      expect(held.isConnected()).toBe(true)
    })

    it('calls a known tool after close() with only its own client connected', async () => {
      const a = new Client(makeServer('a', 'ping'))
      const b = new Client(makeServer('b', 'ping'))
      const group = new ClientGroup({ a, b })
      await group.connect()
      await group.listTools()
      await group.close()

      await a.connect()
      await using _ = a
      expect((await group.callTool('a_ping')).content).toEqual(text('ping from a'))
      await expect(group.callTool('b_ping')).rejects.toThrow(
        'ClientGroup client for server "b" is not connected',
      )
    })

    it('rediscovers tools for an unknown name after reconnecting', async () => {
      const server = makeServer('a', 'ping')
      const group = new ClientGroup({ a: new Client(server) })
      await group.connect()
      await group.listTools()
      await group.close()

      server.tool({ name: 'added', description: 'added' }, () => 'new')
      await group.connect()
      await using _ = group
      expect((await group.callTool('a_added')).content).toEqual(text('new'))
    })
  })

  describe('skills', () => {
    const optIn = { capabilities: { extensions: { [SKILLS_EXTENSION_ID]: {} } } }

    async function skillServer(description: string): Promise<string> {
      const skill = await Skill.create({ name: 'review', description, instructions: '# Review\n' })
      return serveHttp(makeServer('skills').skills([skill]))
    }

    it('keys skills by server and reads each from the server named', async () => {
      const uri = 'skill://review/SKILL.md'
      await using group = new ClientGroup({
        docs: new Client(await skillServer('Docs review'), optIn),
        ops: new Client(await skillServer('Ops review'), optIn),
        optedOut: new Client(await skillServer('Not listed')),
        noSkills: new Client(await serveHttp(makeServer('plain')), optIn),
      })
      await group.connect()

      const listed = await group.listSkills()
      expect(Object.keys(listed)).toEqual(['docs', 'ops'])
      expect(listed.docs?.map((skill) => skill.uri)).toEqual([uri])

      expect((await group.getSkill('ops', uri)).frontmatter.description).toBe('Ops review')
      expect((await group.readSkill('docs', uri)).skill.frontmatter.description).toBe('Docs review')
      await expect(group.getSkill('missing', uri)).rejects.toThrow(
        'Unknown ClientGroup server: "missing"',
      )
    })
  })
})

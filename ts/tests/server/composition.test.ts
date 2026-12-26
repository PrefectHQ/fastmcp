import { describe, it, expect, afterEach, assert } from 'vitest'
import { Client as FastMCPClient } from 'fastmcp-ts/client'
import { PromptResult, ToolResult } from 'fastmcp-ts/server'
import { FastMCP } from '../../src/server/FastMCP'
import { createProxy } from '../../src/server/proxy'
import { Client, InMemoryTransport } from "@modelcontextprotocol/client";
import { z } from 'zod'

async function makeClient(server: FastMCP): Promise<Client> {
  const client = new Client({ name: 'test-client', version: '1.0.0' })
  const [clientTransport, serverTransport] = InMemoryTransport.createLinkedPair()
  await server.connect(serverTransport)
  await client.connect(clientTransport)
  return client
}

describe('Server — Composition', () => {
  const servers: FastMCP[] = []
  const clients: Client[] = []

  afterEach(async () => {
    for (const c of clients.splice(0)) await c.close().catch(() => {})
    for (const s of servers.splice(0)) await s.close().catch(() => {})
  })

  function track(server: FastMCP): FastMCP {
    servers.push(server)
    return server
  }

  async function trackedClient(server: FastMCP): Promise<Client> {
    const c = await makeClient(server)
    clients.push(c)
    return c
  }

  describe('mounting', () => {
    it("a mounted server's tools are accessible via the parent", async () => {
      const child = track(new FastMCP({ name: 'child' }))
      child.tool({ name: 'add', description: 'add numbers' }, () => 42)

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = await trackedClient(parent)
      const { tools } = await client.listTools()
      expect(tools.map((t) => t.name)).toContain('add')
    })

    it("a mounted server's tools advertise their auto-generated input and output schemas", async () => {
      const child = track(new FastMCP({ name: 'child' }))
      child.tool(
        {
          name: 'add',
          description: 'add numbers',
          input: z.object({ a: z.number(), b: z.number() }),
          output: z.object({ sum: z.number() }),
        },
        ({ a, b }) => ({ sum: a + b }),
      )

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = await trackedClient(parent)
      const { tools } = await client.listTools()
      const add = tools.find((t) => t.name === 'add')!
      expect(add.inputSchema).toMatchObject({
        type: 'object',
        properties: { a: { type: 'number' }, b: { type: 'number' } },
        required: ['a', 'b'],
      })
      expect(add.outputSchema).toMatchObject({
        type: 'object',
        properties: { sum: { type: 'number' } },
        required: ['sum'],
      })
    })

    it('a mounted tool validates in the child only, without re-validating the transformed arguments or result', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      child.tool(
        {
          name: 'length',
          description: 'length of the text',
          input: z.object({ text: z.string() }).transform(({ text }) => ({ size: text.length })),
          output: z.object({ size: z.number() }),
        },
        ({ size }) => ({ size }),
      )

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = await trackedClient(parent)
      const result = await client.callTool({ name: 'length', arguments: { text: 'abc' } })
      expect(result.structuredContent).toEqual({ size: 3 })
    })

    it('a tool mounted through an intermediate server validates once, at the leaf', async () => {
      const leaf = track(new FastMCP({ name: 'leaf' }))
      leaf.tool(
        {
          name: 'length',
          description: 'length of the text',
          input: z.object({ text: z.string() }).transform(({ text }) => ({ size: text.length })),
          output: z.object({ size: z.number() }),
        },
        ({ size }) => ({ size }),
      )

      const middle = track(new FastMCP({ name: 'middle' }))
      middle.mount(leaf)

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(middle)

      const client = await trackedClient(parent)
      const result = await client.callTool({ name: 'length', arguments: { text: 'abcd' } })
      expect(result.structuredContent).toEqual({ size: 4 })
    })

    it("a mounted server's resources are accessible via the parent", async () => {
      const child = track(new FastMCP({ name: 'child' }))
      child.resource({ uri: 'memo://readme', name: 'readme' }, () => 'hello')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = await trackedClient(parent)
      const { resources } = await client.listResources()
      expect(resources.map((r) => r.uri)).toContain('memo://readme')
    })

    it("a mounted server's prompts are accessible via the parent", async () => {
      const child = track(new FastMCP({ name: 'child' }))
      child.prompt({ name: 'greet', description: 'greet' }, () => 'hello')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = await trackedClient(parent)
      const { prompts } = await client.listPrompts()
      expect(prompts.map((p) => p.name)).toContain('greet')
    })

    it('tools added to a child server after mounting immediately appear in the parent', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      child.tool({ name: 'late_tool', description: 'added late' }, () => 'ok')

      const client = await trackedClient(parent)
      const { tools } = await client.listTools()
      expect(tools.map((t) => t.name)).toContain('late_tool')
    })

    it('resources added to a child server after mounting immediately appear in the parent', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      child.resource({ uri: 'memo://late', name: 'late' }, () => 'content')

      const client = await trackedClient(parent)
      const { resources } = await client.listResources()
      expect(resources.map((r) => r.uri)).toContain('memo://late')
    })

    it('prompts added to a child server after mounting immediately appear in the parent', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      child.prompt({ name: 'late_prompt', description: 'added late' }, () => 'hi')

      const client = await trackedClient(parent)
      const { prompts } = await client.listPrompts()
      expect(prompts.map((p) => p.name)).toContain('late_prompt')
    })

    it('replacing a component on a child replaces it in every server above, in place', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      const middle = track(new FastMCP({ name: 'middle' }))
      const top = track(new FastMCP({ name: 'top' }))
      const register = (version: string) => {
        child.tool({ name: 't', description: version }, () => version)
        child.resource({ uri: 'memo://r', name: 'r', description: version }, () => version)
        child.resource({ uri: 'memo://r/{id}', name: 'rt', description: version }, () => version)
        child.prompt({ name: 'p', description: version }, () => version)
      }
      register('v1')
      middle.mount(child, 'a')
      top.mount(middle, 'b')
      top.tool({ name: 'own', description: 'own' }, () => 'own')
      register('v2')

      const client = await trackedClient(top)
      const tools = (await client.listTools()).tools
      expect(tools.map((t) => [t.name, t.description])).toEqual([['b_a_t', 'v2'], ['own', 'own']])
      expect((await client.callTool({ name: 'b_a_t', arguments: {} })).content).toEqual([{ type: 'text', text: 'v2' }])
      expect((await client.listResources()).resources).toMatchObject([{ uri: 'memo://b/a/r', description: 'v2' }])
      expect((await client.listResourceTemplates()).resourceTemplates).toMatchObject([{ uriTemplate: 'memo://b/a/r/{id}', description: 'v2' }])
      expect((await client.listPrompts()).prompts).toMatchObject([{ name: 'b_a_p', description: 'v2' }])
    })

    it('a child cannot replace or remove a component the parent registered itself', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      const parent = track(new FastMCP({ name: 'parent' }))
      child.tool({ name: 't', description: 'child' }, () => 'child')
      parent.mount(child)
      parent.tool({ name: 't', description: 'parent' }, () => 'parent')

      expect(() => child.tool({ name: 't', description: 'again' }, () => 'again')).toThrow(/collision/)
      child._removeTool('t')

      const client = await trackedClient(parent)
      expect((await client.listTools()).tools).toMatchObject([{ name: 't', description: 'parent' }])
    })

    it('list_changed notifications from a child server are forwarded to the parent clients', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = new Client({ name: 'test-client', version: '1.0.0' })
      clients.push(client)
      const [clientTransport, serverTransport] = InMemoryTransport.createLinkedPair()
      await parent.connect(serverTransport)
      await client.connect(clientTransport)

      const notified = new Promise<void>((resolve) => {
        client.setNotificationHandler('notifications/tools/list_changed', () => { resolve() })
      })

      child.tool({ name: 'new_tool', description: 'triggers notification' }, () => 'ok')

      await expect(notified).resolves.toBeUndefined()
    })

    it('mounting the same child twice is a no-op', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      child.tool({ name: 'tool_a', description: 'tool a' }, () => 'a')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)
      parent.mount(child) // second mount should be ignored

      const client = await trackedClient(parent)
      const { tools } = await client.listTools()
      expect(tools.filter((t) => t.name === 'tool_a')).toHaveLength(1)
    })

    it('mounting a server onto itself throws', () => {
      const server = track(new FastMCP({ name: 'server' }))
      expect(() => server.mount(server)).toThrow('Cannot mount a server onto itself')
    })

    it('mounting two children with the same tool name and no prefix throws a collision error', () => {
      const childA = track(new FastMCP({ name: 'a' }))
      childA.tool({ name: 'search', description: 'search' }, () => 'a')

      const childB = track(new FastMCP({ name: 'b' }))
      childB.tool({ name: 'search', description: 'search' }, () => 'b')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(childA)
      expect(() => parent.mount(childB)).toThrow('Tool name collision on mount: "search"')
    })

    it('mounting two children with the same resource URI and no prefix throws a collision error', () => {
      const childA = track(new FastMCP({ name: 'a' }))
      childA.resource({ uri: 'memo://data', name: 'data' }, () => 'a')

      const childB = track(new FastMCP({ name: 'b' }))
      childB.resource({ uri: 'memo://data', name: 'data' }, () => 'b')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(childA)
      expect(() => parent.mount(childB)).toThrow('Resource URI collision on mount: "memo://data"')
    })

    it('a tool added to a grandchild after all mounts are in place propagates to the grandparent', async () => {
      const grandchild = track(new FastMCP({ name: 'grandchild' }))
      const child = track(new FastMCP({ name: 'child' }))
      const parent = track(new FastMCP({ name: 'parent' }))

      child.mount(grandchild)
      parent.mount(child)

      grandchild.tool({ name: 'late_deep', description: 'added late to grandchild' }, () => 'deep')

      const client = await trackedClient(parent)
      const { tools } = await client.listTools()
      expect(tools.map((t) => t.name)).toContain('late_deep')

      const result = await client.callTool({ name: 'late_deep', arguments: {} })
      expect(result.content).toEqual([{ type: 'text', text: 'deep' }])
    })
  })

  describe('namespacing', () => {
    it('a prefix applied at mount time prevents name collisions across mounted servers', async () => {
      const childA = track(new FastMCP({ name: 'a' }))
      childA.tool({ name: 'search', description: 'search in A' }, () => 'a')

      const childB = track(new FastMCP({ name: 'b' }))
      childB.tool({ name: 'search', description: 'search in B' }, () => 'b')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(childA, 'a')
      parent.mount(childB, 'b')

      const client = await trackedClient(parent)
      const { tools } = await client.listTools()
      const names = tools.map((t) => t.name)
      expect(names).toContain('a_search')
      expect(names).toContain('b_search')
      expect(names).not.toContain('search')
    })

    it('a prefixed tool call is correctly routed to the child server handler', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      child.tool(
        { name: 'greet', description: 'greet', input: z.object({ name: z.string() }) },
        ({ name }) => `hello ${name}`,
      )

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child, 'v1')

      const client = await trackedClient(parent)
      const result = await client.callTool({ name: 'v1_greet', arguments: { name: 'world' } })
      expect(result.content).toEqual([{ type: 'text', text: 'hello world' }])
    })

    it('a prefix is applied to resource names, prompt names, and resource URIs', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      child.resource({ uri: 'memo://readme', name: 'readme' }, () => 'hello')
      child.prompt({ name: 'greet', description: 'greet' }, () => 'hi')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child, 'v1')

      const client = await trackedClient(parent)

      const { resources } = await client.listResources()
      const resource = resources.find((r) => r.uri === 'memo://v1/readme')
      expect(resource).toBeDefined()
      expect(resource?.name).toBe('v1_readme')

      const { prompts } = await client.listPrompts()
      expect(prompts.map((p) => p.name)).toContain('v1_greet')
    })

    it('resources on a namespaced child are readable via their prefixed URI', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      child.resource({ uri: 'memo://readme', name: 'readme' }, () => 'hello from readme')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child, 'v1')

      const client = await trackedClient(parent)
      const result = await client.readResource({ uri: 'memo://v1/readme' })
      expect(result.contents[0]).toMatchObject({ text: 'hello from readme' })
    })

    it.each([true, false])('tool and prompt links open the mounted document (parent has its own copy: %s)', async (collision) => {
      const child = track(new FastMCP({ name: 'child' }))
      const link = { type: 'resource_link', name: 'readme', uri: 'memo://readme', mimeType: 'text/plain' } as const
      const text = { type: 'text', text: 'See the guide' } as const
      const tool = new ToolResult({ content: [text, link], structuredContent: { id: 1 }, _meta: { source: 'child' } })
      const prompt = new PromptResult([{ role: 'user', content: text }, { role: 'assistant', content: link }], 'Guide')
      child.resource({ name: link.name, uri: link.uri }, () => 'child document')
      child.tool({ name: 'lookup' }, () => tool)
      child.prompt({ name: 'help' }, () => prompt)
      const parent = track(new FastMCP({ name: 'parent' }))
      if (collision) parent.resource({ name: link.name, uri: link.uri }, () => 'parent document')
      parent.mount(child, 'billing')

      await using client = await FastMCPClient.connect(parent)
      const listed = (await client.listResources()).find(({ name }) => name === 'billing_readme')
      assert(listed)
      expect(listed.uri).toBe('memo://billing/readme')
      if (collision) expect(await client.readResource('memo://readme')).toMatchObject([{ text: 'parent document' }])
      const result = await client.callTool('billing_lookup')
      const rendered = await client.getPrompt('billing_help')
      expect(result).toMatchObject({ structuredContent: { id: 1 }, _meta: { source: 'child' } })
      expect(result.content[0]).toEqual(text)
      expect(rendered.description).toBe('Guide')
      expect(rendered.messages[0]).toEqual({ role: 'user', content: text })
      expect(rendered.messages[1].role).toBe('assistant')
      for (const block of [result.content[1], rendered.messages[1].content]) {
        assert(block.type === 'resource_link')
        expect(block).toEqual({ ...link, uri: listed.uri })
        expect(await client.readResource(block.uri)).toMatchObject([{ text: 'child document' }])
      }

      await using direct = await FastMCPClient.connect(child)
      expect((await direct.callTool('lookup')).content[1]).toMatchObject({ uri: 'memo://readme' })
      expect((await direct.getPrompt('help')).messages[1].content).toMatchObject({ uri: 'memo://readme' })
    })

    it('prefixes external scheme:// links once per call and preserves other URIs and text', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      const url = 'https://example.com/help'
      const link = { type: 'resource_link', name: 'help', uri: url } as const
      const contact = { type: 'resource_link', name: 'contact', uri: 'mailto:help@example.com' } as const
      const text = { type: 'text', text: url } as const
      const result = new ToolResult({ content: [link, contact, text], isError: true })
      child.tool({ name: 'lookup' }, () => result)
      child.prompt({ name: 'help' }, () => [{ role: 'user', content: link }, { role: 'assistant', content: contact }])
      const parent = track(new FastMCP({ name: 'parent' })).mount(child, 'v1')

      await using client = await FastMCPClient.connect(parent)
      const expected = { ...link, uri: 'https://v1/example.com/help' }
      for (let call = 0; call < 2; call++) {
        expect(await client.callToolRaw('v1_lookup')).toMatchObject({ content: [expected, contact, text], isError: true })
        const prompt = await client.getPrompt('v1_help')
        expect(prompt.messages.map(({ content }) => content)).toEqual([expected, contact])
      }
    })

    it('applies each mount prefix to concrete links from a proxied resource template', async () => {
      const remote = track(new FastMCP({ name: 'remote' }))
      const link = { type: 'resource_link', name: 'note', uri: 'memo://notes/42' } as const
      remote.resource({ name: 'note', uri: 'memo://notes/{id}' }, (params) => `note ${params?.id}`)
      remote.tool({ name: 'lookup' }, () => new ToolResult({ content: [link] }))
      remote.prompt({ name: 'help' }, () => ({ role: 'user', content: link }))
      await remote.run({ transport: 'http', port: 0 })
      const proxy = track(await createProxy({ type: 'http', url: `http://127.0.0.1:${remote.address!.port}/mcp` }))
      const middle = track(new FastMCP({ name: 'middle' })).mount(proxy, 'billing')
      const parent = track(new FastMCP({ name: 'parent' })).mount(middle, 'v1')

      await using client = await FastMCPClient.connect(parent)
      const [template] = await client.listResourceTemplates()
      expect(template.uriTemplate).toBe('memo://v1/billing/notes/{id}')
      const tool = await client.callTool('v1_billing_lookup')
      const prompt = await client.getPrompt('v1_billing_help')
      for (const block of [tool.content[0], prompt.messages[0].content]) {
        assert(block.type === 'resource_link')
        expect(block.uri).toBe(template.uriTemplate.replace('{id}', '42'))
        expect(await client.readResource(block.uri)).toMatchObject([{ text: 'note 42' }])
      }
    })
  })

  describe('middleware chain delegation', () => {
    it('child onCallTool middleware runs when a mounted tool is called via the parent', async () => {
      let childCalls = 0
      const child = track(
        new FastMCP({
          name: 'child',
          middleware: [{ onCallTool: (_ctx, next) => { childCalls++; return next() } }],
        }),
      )
      child.tool({ name: 'ping', description: 'ping' }, () => 'pong')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = await trackedClient(parent)
      await client.callTool({ name: 'ping', arguments: {} })
      expect(childCalls).toBe(1)
    })

    it('parent and child onCallTool middleware both run, parent first', async () => {
      const order: string[] = []
      const child = track(
        new FastMCP({
          name: 'child',
          middleware: [{ onCallTool: (_ctx, next) => { order.push('child'); return next() } }],
        }),
      )
      child.tool({ name: 'ping', description: 'ping' }, () => 'pong')

      const parent = track(
        new FastMCP({
          name: 'parent',
          middleware: [{ onCallTool: (_ctx, next) => { order.push('parent'); return next() } }],
        }),
      )
      parent.mount(child)

      const client = await trackedClient(parent)
      await client.callTool({ name: 'ping', arguments: {} })
      expect(order).toEqual(['parent', 'child'])
    })

    it('child onCallTool middleware can short-circuit a call before the handler runs', async () => {
      let handlerRan = false
      const child = track(
        new FastMCP({
          name: 'child',
          middleware: [{
            onCallTool: async (_ctx, _next) => ({
              content: [{ type: 'text' as const, text: 'blocked' }],
              isError: true,
            }),
          }],
        }),
      )
      child.tool({ name: 'blocked', description: 'blocked' }, () => { handlerRan = true; return 'ok' })

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = await trackedClient(parent)
      const result = await client.callTool({ name: 'blocked', arguments: {} })
      expect(result.isError).toBe(true)
      expect(handlerRan).toBe(false)
    })

    it('child onReadResource middleware runs when a mounted resource is read via the parent', async () => {
      let childCalls = 0
      const child = track(
        new FastMCP({
          name: 'child',
          middleware: [{ onReadResource: (_ctx, next) => { childCalls++; return next() } }],
        }),
      )
      child.resource({ uri: 'memo://data', name: 'data' }, () => 'hello')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = await trackedClient(parent)
      await client.readResource({ uri: 'memo://data' })
      expect(childCalls).toBe(1)
    })

    it('child onGetPrompt middleware runs when a mounted prompt is rendered via the parent', async () => {
      let childCalls = 0
      const child = track(
        new FastMCP({
          name: 'child',
          middleware: [{ onGetPrompt: (_ctx, next) => { childCalls++; return next() } }],
        }),
      )
      child.prompt({ name: 'greet', description: 'greet' }, () => 'hello')

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = await trackedClient(parent)
      await client.getPrompt({ name: 'greet' })
      expect(childCalls).toBe(1)
    })

    it('middleware at every level of a three-deep nested mount all run for a single call', async () => {
      const ran = { grandchild: false, child: false, parent: false }

      const grandchild = track(
        new FastMCP({
          name: 'gc',
          middleware: [{ onCallTool: (_ctx, next) => { ran.grandchild = true; return next() } }],
        }),
      )
      grandchild.tool({ name: 'deep', description: 'deep' }, () => 'deep')

      const child = track(
        new FastMCP({
          name: 'child',
          middleware: [{ onCallTool: (_ctx, next) => { ran.child = true; return next() } }],
        }),
      )
      child.mount(grandchild)

      const parent = track(
        new FastMCP({
          name: 'parent',
          middleware: [{ onCallTool: (_ctx, next) => { ran.parent = true; return next() } }],
        }),
      )
      parent.mount(child)

      const client = await trackedClient(parent)
      await client.callTool({ name: 'deep', arguments: {} })
      expect(ran).toEqual({ grandchild: true, child: true, parent: true })
    })

    it('ctx.log() called inside a mounted child handler reaches the parent client', async () => {
      const child = track(new FastMCP({ name: 'child' }))
      child.tool({ name: 'logger', description: 'logs' }, async () => {
        await child.getContext().info('hello from child')
        return 'done'
      })

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(child)

      const client = new Client({ name: 'test-client', version: '1.0.0' })
      clients.push(client)
      const [clientTransport, serverTransport] = InMemoryTransport.createLinkedPair()
      await parent.connect(serverTransport)
      await client.connect(clientTransport)

      const received: string[] = []
      client.setNotificationHandler('notifications/message', (notif) => {
        received.push(notif.params.data as string)
      })

      await client.callTool({ name: 'logger', arguments: {} })
      expect(received).toContain('hello from child')
    })
  })

  describe('proxying', () => {
    it('a remote HTTP server can be wrapped as a proxy and mounted', async () => {
      const remote = track(new FastMCP({ name: 'remote' }))
      remote.tool({ name: 'ping', description: 'ping' }, () => 'pong')
      await remote.run({ transport: 'http', port: 0 })

      const port = remote.address!.port
      const proxy = track(await createProxy({ type: 'http', url: `http://127.0.0.1:${port}/mcp` }))

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(proxy)

      const client = await trackedClient(parent)
      const { tools } = await client.listTools()
      expect(tools.map((t) => t.name)).toContain('ping')
    })

    it('a subprocess stdio server can be wrapped as a proxy and mounted', async () => {
      const { fileURLToPath } = await import('url')
      const { join, dirname } = await import('path')
      const fixturePath = join(dirname(fileURLToPath(import.meta.url)), '../helpers/stdio-server.mjs')

      const proxy = track(await createProxy({ type: 'stdio', command: 'node', args: [fixturePath] }))
      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(proxy)

      const client = await trackedClient(parent)
      const { tools } = await client.listTools()
      expect(tools.map((t) => t.name)).toContain('greet')

      const result = await client.callTool({ name: 'greet', arguments: {} })
      expect(result.content).toEqual([{ type: 'text', text: 'hello from stdio' }])
    })

    it('tools on the proxied server are callable via the parent', async () => {
      const remote = track(new FastMCP({ name: 'remote' }))
      remote.tool(
        { name: 'echo', description: 'echo', input: z.object({ message: z.string() }) },
        ({ message }) => message,
      )
      await remote.run({ transport: 'http', port: 0 })

      const port = remote.address!.port
      const proxy = track(await createProxy({ type: 'http', url: `http://127.0.0.1:${port}/mcp` }))

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(proxy)

      const client = await trackedClient(parent)
      const result = await client.callTool({ name: 'echo', arguments: { message: 'hello' } })
      expect(result.content).toEqual([{ type: 'text', text: 'hello' }])
    })

    it('resources on a proxied server are readable via the parent', async () => {
      const remote = track(new FastMCP({ name: 'remote' }))
      remote.resource({ uri: 'memo://note', name: 'note' }, () => 'proxied content')
      await remote.run({ transport: 'http', port: 0 })

      const port = remote.address!.port
      const proxy = track(await createProxy({ type: 'http', url: `http://127.0.0.1:${port}/mcp` }))

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(proxy)

      const client = await trackedClient(parent)
      const result = await client.readResource({ uri: 'memo://note' })
      expect(result.contents[0]).toMatchObject({ text: 'proxied content' })
    })

    it('prompts on a proxied server are renderable via the parent', async () => {
      const remote = track(new FastMCP({ name: 'remote' }))
      remote.prompt({ name: 'hello', description: 'hello prompt' }, () => 'hello from remote')
      await remote.run({ transport: 'http', port: 0 })

      const port = remote.address!.port
      const proxy = track(await createProxy({ type: 'http', url: `http://127.0.0.1:${port}/mcp` }))

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(proxy)

      const client = await trackedClient(parent)
      const result = await client.getPrompt({ name: 'hello' })
      expect(result.messages[0]).toMatchObject({ role: 'user', content: { type: 'text', text: 'hello from remote' } })
    })

    it('template resources on a proxied server are listed and readable via the parent', async () => {
      const remote = track(new FastMCP({ name: 'remote' }))
      remote.resource(
        { uri: 'memo://notes/{id}', name: 'note' },
        (params) => `note ${(params as { id: string }).id}`,
      )
      await remote.run({ transport: 'http', port: 0 })

      const port = remote.address!.port
      const proxy = track(await createProxy({ type: 'http', url: `http://127.0.0.1:${port}/mcp` }))

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(proxy)

      const client = await trackedClient(parent)
      const { resourceTemplates } = await client.listResourceTemplates()
      expect(resourceTemplates.map((r) => r.uriTemplate)).toContain('memo://notes/{id}')

      const result = await client.readResource({ uri: 'memo://notes/42' })
      expect(result.contents[0]).toMatchObject({ text: 'note 42' })
    })

    it('tools added to the remote after proxy creation are not immediately visible (snapshot is point-in-time)', async () => {
      const remote = track(new FastMCP({ name: 'remote' }))
      remote.tool({ name: 'original', description: 'original' }, () => 'ok')
      await remote.run({ transport: 'http', port: 0 })

      const port = remote.address!.port
      // cacheTtl: 0 disables TTL-based lazy resync so we can observe the snapshot before any resync
      const proxy = track(await createProxy({ type: 'http', url: `http://127.0.0.1:${port}/mcp`, cacheTtl: 0 }))

      // Verify initial snapshot contains what was there at creation time
      const proxyClient = await trackedClient(proxy)
      const { tools: initial } = await proxyClient.listTools()
      expect(initial.map((t) => t.name)).toContain('original')

      // Add a tool to remote AFTER proxy was created and synced
      remote.tool({ name: 'added_later', description: 'added after sync' }, () => 'late')

      // Without waiting for any async notification round-trip, proxy still shows the old snapshot
      const { tools: snapshot } = await proxyClient.listTools()
      expect(snapshot.map((t) => t.name)).not.toContain('added_later')
    })

    it('closing the parent closes owned proxy connections', async () => {
      const remote = track(new FastMCP({ name: 'remote' }))
      remote.tool({ name: 'ping', description: 'ping' }, () => 'pong')
      await remote.run({ transport: 'http', port: 0 })

      const port = remote.address!.port
      const proxy = track(await createProxy({ type: 'http', url: `http://127.0.0.1:${port}/mcp` }))

      const parent = track(new FastMCP({ name: 'parent' }))
      parent.mount(proxy)

      // Verify it works before close
      const clientBefore = await trackedClient(parent)
      const before = await clientBefore.callTool({ name: 'ping', arguments: {} })
      expect(before.content).toEqual([{ type: 'text', text: 'pong' }])

      await parent.close()

      // After parent closes, the proxy's underlying SDK client is closed.
      // Connecting a fresh client directly to the proxy and calling the tool returns isError.
      const clientAfter = new Client({ name: 'test', version: '1.0.0' })
      clients.push(clientAfter)
      const [ct, st] = InMemoryTransport.createLinkedPair()
      await proxy.connect(st)
      await clientAfter.connect(ct)

      const result = await clientAfter.callTool({ name: 'ping', arguments: {} })
      expect(result.isError).toBe(true)
    })
  })
})

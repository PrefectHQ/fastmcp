import { describe, it, expect } from 'vitest'
import { FastMCP, GenerativeUI } from 'fastmcp-ts/server'
import { createTestClient } from '../helpers/createTestClient'
import { createUiTestClient } from '../helpers/createUiTestClient'

describe('Apps — Generative UI', () => {
  describe('LLM-driven rendering', () => {
    it('the LLM is given a generate_ui tool to generate and execute UI component code at runtime', async () => {
      const genUI = new GenerativeUI()
      const server = new FastMCP({ name: 'test' })
      server.addProvider(genUI)

      const { client, close } = await createTestClient(server)
      try {
        const tools = await client.listTools()
        expect(tools.tools.map((t) => t.name)).toContain('generate_ui')
      } finally {
        await close()
      }
    })

    it('the LLM is given a search_components tool to discover available component APIs and signatures', async () => {
      const genUI = new GenerativeUI()
      const server = new FastMCP({ name: 'test' })
      server.addProvider(genUI)

      const { client, close } = await createTestClient(server)
      try {
        const tools = await client.listTools()
        expect(tools.tools.map((t) => t.name)).toContain('search_components')

        // Returns the full component catalog with type and description per entry
        const result = await client.callTool({ name: 'search_components', arguments: {} })
        expect(result.isError).toBeFalsy()
        // The catalog is delivered as JSON text (structuredContent must be a plain object per MCP spec)
        const catalog = JSON.parse(((result.content as { text: string }[])[0]).text) as Array<{ type: string; description: string }>
        expect(Array.isArray(catalog)).toBe(true)
        expect(catalog.some((c) => c.type === 'column')).toBe(true)
        expect(catalog.some((c) => c.type === 'text')).toBe(true)
        expect(catalog.some((c) => c.type === 'button')).toBe(true)
        // Every entry has a description for the LLM to use
        expect(catalog.every((c) => typeof c.description === 'string')).toBe(true)
      } finally {
        await close()
      }
    })

    it('generated component code executes in an isolated sandbox', async () => {
      const genUI = new GenerativeUI()
      const server = new FastMCP({ name: 'test' })
      server.addProvider(genUI)

      const { client, close } = await createUiTestClient(server)
      try {
        // Valid component expression executes and returns the component tree
        const result = await client.callTool({
          name: 'generate_ui',
          arguments: { code: "Column({}, [Text('Hello from generative UI')])" },
        })
        expect(result.isError).toBeFalsy()
        expect(result.structuredContent).toEqual({
          type: 'column',
          children: [{ type: 'text', props: { content: 'Hello from generative UI' } }],
        })

        // Sandbox blocks access to Node.js built-ins
        const malicious = await client.callTool({
          name: 'generate_ui',
          arguments: { code: "require('fs').readFileSync('/etc/passwd', 'utf8')" },
        })
        expect(malicious.isError).toBe(true)
      } finally {
        await close()
      }
    })
  })

  describe('interpreter isolation', () => {
    async function generate(code: string) {
      const server = new FastMCP({ name: 'test' })
      server.addProvider(new GenerativeUI())
      const { client, close } = await createUiTestClient(server)
      try {
        const result = await client.callTool({ name: 'generate_ui', arguments: { code } })
        const [content] = result.content as { text: string }[]
        return { isError: result.isError ?? false, text: content?.text, tree: result.structuredContent }
      } finally {
        await close()
      }
    }

    it.each([
      "Text.constructor('return typeof process')()",
      "If.constructor('return typeof process')()",
      "Text('x').constructor.constructor('return typeof process')()",
      "If('a', Text('x')).elif.constructor('return typeof process')()",
      "this.constructor.constructor('return typeof process')()",
      "(() => { try { Text(1n) } catch (e) { return e.constructor.constructor('return typeof process')() } })()",
      "(() => { try { null.x } catch (e) { return e.constructor.constructor('return typeof process')() } })()",
    ])('%s cannot reach the host process', async (code) => {
      expect(await generate(code)).toMatchObject({ isError: false, text: 'undefined' })
    })

    it('keeps changes to globals inside one call', async () => {
      await generate("Object.prototype.leaked = 1; globalThis.Text = () => ({ type: 'fake' }); Text()")
      expect(({} as Record<string, unknown>).leaked).toBeUndefined()
      expect((await generate("Text('x')")).tree).toEqual({ type: 'text', props: { content: 'x' } })
    })

    it.each([
      "Promise.resolve(Text('x'))",
      "Promise.reject(new Error('no'))",
      'new Promise(() => {})',
      "(async () => Text('x'))()",
    ])('rejects the promise from %s', async (code) => {
      expect(await generate(code)).toMatchObject({
        isError: true,
        text: expect.stringContaining('only synchronous expressions are supported'),
      })
    })

    it('supports JavaScript around the builders', async () => {
      const { tree } = await generate(
        "const names = ['a', 'b']; Column({ gap: 2 }, names.map((n) => If(n, Text(n)).elif('c', Badge('c')).else(Text('d'))))",
      )
      const branches = (name: string) => [
        { condition: name, node: { type: 'text', props: { content: name } } },
        { condition: 'c', node: { type: 'badge', props: { text: 'c' } } },
      ]
      const fallback = { type: 'text', props: { content: 'd' } }
      expect(tree).toEqual({
        type: 'column',
        props: { gap: 2 },
        children: [
          { type: 'if', branches: branches('a'), fallback },
          { type: 'if', branches: branches('b'), fallback },
        ],
      })
    })

    it.each([
      ['a loop of slow built-ins', "while (true) Text('a'.repeat(1e6))", /timed out/],
      ['unbounded allocation', 'new Uint8Array(3e8)', /out of memory/],
      ['unbounded recursion', '(function f() { return f() })()', /stack overflow/],
      ['deeply nested source', "eval('('.repeat(1e6))", /exhausted the interpreter/],
    ])('stops %s and stays usable', async (_name, code, message) => {
      const [stopped, concurrent] = await Promise.all([generate(code), generate("Text('concurrent')")])
      expect(stopped.isError).toBe(true)
      expect(stopped.text).toMatch(message)
      expect(concurrent.tree).toEqual({ type: 'text', props: { content: 'concurrent' } })
      expect((await generate("Text('after')")).tree).toEqual({ type: 'text', props: { content: 'after' } })
    }, 10_000)
  })

  describe('server integration', () => {
    it('GenerativeUI can be registered as a provider on a FastMCP server', async () => {
      const genUI = new GenerativeUI()
      const server = new FastMCP({ name: 'test' })
      server.addProvider(genUI)

      const { client, close } = await createTestClient(server)
      try {
        const tools = await client.listTools()
        const names = tools.tools.map((t) => t.name)
        expect(names).toContain('generate_ui')
        expect(names).toContain('search_components')
      } finally {
        await close()
      }
    })

    it('its tools are scoped and do not conflict with user-defined tools', async () => {
      const genUI = new GenerativeUI()
      const server = new FastMCP({ name: 'test' })
      server.tool({ name: 'my_tool', description: 'My tool' }, () => 'result')
      server.addProvider(genUI)

      const { client, close } = await createTestClient(server)
      try {
        const tools = await client.listTools()
        const names = tools.tools.map((t) => t.name)
        expect(names).toContain('my_tool')
        expect(names).toContain('generate_ui')
        expect(names).toContain('search_components')
      } finally {
        await close()
      }
    })
  })
})

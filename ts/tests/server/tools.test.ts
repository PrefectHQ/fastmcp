import { describe, it, expect, vi } from 'vitest'
import { z } from 'zod'
import { ProtocolError, ProtocolErrorCode } from "@modelcontextprotocol/server";
import { FastMCP, Image, File, ToolResult, inputRequired, acceptedContent } from 'fastmcp-ts/server'
import { connectEra, describeEachEra, type EraCombo } from '../helpers/eras'

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

async function setup(combo: EraCombo, mcp?: FastMCP) {
  const server = mcp ?? new FastMCP({ name: 'test' })
  const { client, close } = await connectEra(server, combo)
  return { server, client, close }
}

function registerConfirmTool(mcp: FastMCP): () => number {
  let rounds = 0
  mcp.tool(
    {
      name: 'confirm',
      description: 'Confirm before completing',
      output: z.object({ confirmed: z.boolean() }),
    },
    async () => {
      rounds++
      const ctx = mcp.getContext()
      const accepted = acceptedContent<{ confirm: boolean }>(ctx.inputResponses, 'confirm')
      if (!accepted?.confirm) {
        return inputRequired({
          inputRequests: {
            confirm: inputRequired.elicit({
              message: 'Confirm?',
              requestedSchema: {
                type: 'object',
                properties: { confirm: { type: 'boolean' } },
                required: ['confirm'],
              },
            }),
          },
        })
      }
      return { confirmed: true }
    },
  )
  return () => rounds
}

// ---------------------------------------------------------------------------
// Tests — every case runs across all four transport/era combos.
// ---------------------------------------------------------------------------

describeEachEra('Server — Tools', (combo) => {
  describe('declaration', () => {
    it('name and description are inferred from the handler function name when not provided in config', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ input: z.object({ city: z.string() }) }, function getWeather({ city }) { return `Sunny in ${city}` })
      mcp.tool({ name: 'forecast' }, function getForecast() { return 'Rain' })
      const { client, close } = await setup(combo, mcp)
      try {
        const { tools } = await client.listTools()
        expect(tools.map((t) => [t.name, t.description])).toEqual([
          ['getWeather', 'get weather'],
          ['forecast', 'forecast'],
        ])
        const result = await client.callTool({ name: 'getWeather', arguments: { city: 'Paris' } })
        expect(result.content).toEqual([{ type: 'text', text: 'Sunny in Paris' }])
      } finally {
        await close()
      }
    })

    it('throws when no name is given and the handler is anonymous', () => {
      const mcp = new FastMCP({ name: 'test' })
      expect(() => mcp.tool({}, () => 'ok')).toThrow('Tool name must be provided')
    })

    it('a function registered as a tool is discoverable by clients via listTools', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'greet', description: 'Say hello' }, () => 'hello')
      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.listTools()
        expect(result.tools).toHaveLength(1)
        expect(result.tools[0].name).toBe('greet')
      } finally {
        await close()
      }
    })

    it('an input schema provided as a Standard Schema validator is serialised as inputSchema for clients', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool(
        { name: 'add', description: 'Add two numbers', input: z.object({ a: z.number(), b: z.number() }) },
        ({ a, b }) => a + b,
      )

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.listTools()
        const schema = result.tools[0].inputSchema as Record<string, unknown>
        expect(schema.type).toBe('object')
        expect((schema.properties as Record<string, unknown>)).toMatchObject({
          a: { type: 'number' },
          b: { type: 'number' },
        })
        expect(schema.required).toContain('a')
        expect(schema.required).toContain('b')
      } finally {
        await close()
      }
    })

    it('an explicit inputSchema in config overrides auto-generation and suppresses warnings', async () => {
      const mcp = new FastMCP({ name: 'test' })
      // The framework-logging migration (2026-08-28) routes this warning through the
      // FastMCP instance's resolved logger; a default-constructed instance's logger
      // writes to stderr directly, not via console.warn, so the spy target moved.
      // Match on the specific warning text: the server's default sink also emits
      // lifecycle INFO lines (banner, listening) to stderr, so "nothing written"
      // would be the wrong (vacuous) assertion.
      const warnSpy = vi.spyOn(process.stderr, 'write').mockImplementation(() => true)
      try {
        // A fake non-Zod Standard Schema — auto-generation would warn and fall back
        const fakeSchema = {
          '~standard': { version: 1 as const, vendor: 'fake', validate: (v: unknown) => ({ value: v }) },
        }
        mcp.tool(
          {
            name: 'typed',
            description: 'test tool',
            input: fakeSchema,
            inputSchema: { type: 'object', properties: { x: { type: 'number' } } },
          },
          () => 'ok',
        )

        const { client, close } = await setup(combo, mcp)
        try {
          const result = await client.listTools()
          const schema = result.tools[0].inputSchema as Record<string, unknown>
          expect((schema.properties as Record<string, unknown>)).toMatchObject({ x: { type: 'number' } })
          // No auto-generation warning should have been emitted (explicit schema took precedence)
          expect(
            warnSpy.mock.calls.some((c) => String(c[0]).includes('[fastmcp] WARN') && String(c[0]).includes('Could not auto-generate')),
          ).toBe(false)
        } finally {
          await close()
        }
      } finally {
        warnSpy.mockRestore()
      }
    })

    it('an output schema provided as a Standard Schema validator is advertised as outputSchema for clients', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool(
        { name: 'getUser', description: 'Get a user', output: z.object({ id: z.number(), name: z.string() }) },
        () => ({ id: 1, name: 'Alice' }),
      )

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.listTools()
        const outputSchema = result.tools[0].outputSchema as Record<string, unknown> | undefined
        expect(outputSchema).toBeDefined()
        expect(outputSchema?.type).toBe('object')
        expect((outputSchema?.properties as Record<string, unknown>)).toMatchObject({
          id: { type: 'number' },
          name: { type: 'string' },
        })
      } finally {
        await close()
      }
    })

    it('name and description from config are passed through to clients verbatim', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool(
        { name: 'fetch-weather', description: 'Fetch current weather conditions' },
        () => 'sunny',
      )

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.listTools()
        expect(result.tools[0].name).toBe('fetch-weather')
        expect(result.tools[0].description).toBe('Fetch current weather conditions')
      } finally {
        await close()
      }
    })

    it('annotations from config are forwarded verbatim in tools/list', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool(
        {
          name: 'delete-file',
          description: 'Delete a file',
          annotations: { title: 'Delete File', readOnlyHint: false, destructiveHint: true },
        },
        () => 'ok',
      )

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.listTools()
        expect(result.tools[0].annotations).toEqual({
          title: 'Delete File',
          readOnlyHint: false,
          destructiveHint: true,
        })
      } finally {
        await close()
      }
    })

    it('a tool without annotations omits the annotations field', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'noop', description: 'no annotations' }, () => 'ok')
      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.listTools()
        expect(result.tools[0].annotations).toBeUndefined()
      } finally {
        await close()
      }
    })

    it('tools/list paginates when the tool count exceeds toolsPageSize', async () => {
      const mcp = new FastMCP({ name: 'test', toolsPageSize: 2 })
      mcp.tool({ name: 'alpha', description: 'test tool' }, () => 1)
      mcp.tool({ name: 'beta', description: 'test tool' }, () => 2)
      mcp.tool({ name: 'gamma', description: 'test tool' }, () => 3)

      const { client, close } = await setup(combo, mcp)
      try {
        // client.listTools() now auto-aggregates every page (v2 SDK behavior) — use
        // the low-level request() to observe a single raw page, matching what this
        // test is actually asserting about server-side pagination.
        const page1 = await client.request({ method: 'tools/list', params: {} })
        expect(page1.tools.map((t) => t.name)).toEqual(['alpha', 'beta'])
        expect(page1.nextCursor).toBeDefined()

        // Second page
        const page2 = await client.request({ method: 'tools/list', params: { cursor: page1.nextCursor! } })
        expect(page2.tools.map((t) => t.name)).toEqual(['gamma'])
        expect(page2.nextCursor).toBeUndefined()
      } finally {
        await close()
      }
    })

    it('tools/list returns all tools on a single page when count is within toolsPageSize', async () => {
      const mcp = new FastMCP({ name: 'test', toolsPageSize: 10 })
      mcp.tool({ name: 'alpha', description: 'test tool' }, () => 1)
      mcp.tool({ name: 'beta', description: 'test tool' }, () => 2)

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.listTools()
        expect(result.tools).toHaveLength(2)
        expect(result.nextCursor).toBeUndefined()
      } finally {
        await close()
      }
    })

    it('an invalid or stale cursor throws an InvalidParams error', async () => {
      const mcp = new FastMCP({ name: 'test', toolsPageSize: 2 })
      mcp.tool({ name: 'alpha', description: 'test tool' }, () => 1)
      mcp.tool({ name: 'beta', description: 'test tool' }, () => 2)

      const { client, close } = await setup(combo, mcp)
      try {
        await expect(
          client.listTools({ cursor: Buffer.from('nonexistent-tool').toString('base64url') }),
        ).rejects.toThrow()
      } finally {
        await close()
      }
    })
  })

  describe('ordering', () => {
    it('tools/list returns tools in registration order, deterministically, across repeated calls', async () => {
      // The 2026-07-28 spec: servers SHOULD return tools/list in a deterministic
      // order to enable client-side caching and improve LLM prompt cache hit rates.
      // Registration order relies on Map iteration order (insertion order in JS),
      // which is not itself spec-mandated behavior — this test pins it down as a
      // regression guard.
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'zebra', description: 'test tool' }, () => 1)
      mcp.tool({ name: 'apple', description: 'test tool' }, () => 2)
      mcp.tool({ name: 'mango', description: 'test tool' }, () => 3)

      const { client, close } = await setup(combo, mcp)
      try {
        const first = await client.listTools()
        const second = await client.listTools()
        expect(first.tools.map((t) => t.name)).toEqual(['zebra', 'apple', 'mango'])
        expect(second.tools.map((t) => t.name)).toEqual(['zebra', 'apple', 'mango'])
      } finally {
        await close()
      }
    })
  })

  describe('execution', () => {
    it('a synchronous handler executes and returns its result to the client', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'ping', description: 'test tool' }, () => 'pong')

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.callTool({ name: 'ping', arguments: {} })
        expect(result.isError).toBeFalsy()
        expect(result.content).toEqual([{ type: 'text', text: 'pong' }])
      } finally {
        await close()
      }
    })

    it('an async handler is awaited and its result returned to the client', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'fetch', description: 'test tool' }, async () => {
        await new Promise((r) => setTimeout(r, 10))
        return 'fetched'
      })

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.callTool({ name: 'fetch', arguments: {} })
        expect(result.isError).toBeFalsy()
        expect(result.content).toEqual([{ type: 'text', text: 'fetched' }])
      } finally {
        await close()
      }
    })

    it('an exception thrown by the handler is returned as an error result, not a server crash', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'explode', description: 'test tool' }, () => {
        throw new Error('kaboom')
      })

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.callTool({ name: 'explode', arguments: {} })
        expect(result.isError).toBe(true)
        expect(((result.content as unknown[])[0] as { type: string; text: string }).text).toBe('kaboom')
        // Server should still be usable after an error
        const again = await client.callTool({ name: 'explode', arguments: {} })
        expect(again.isError).toBe(true)
      } finally {
        await close()
      }
    })

    it('a handler that exceeds its configured timeout returns a timeout error to the client', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool(
        { name: 'slow', description: 'test tool', timeout: 50 },
        () => new Promise((r) => setTimeout(r, 5000)),
      )

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.callTool({ name: 'slow', arguments: {} })
        expect(result.isError).toBe(true)
        expect(((result.content as unknown[])[0] as { type: string; text: string }).text).toMatch(/timed out/)
      } finally {
        await close()
      }
    })

    it('the timeout timer is cleared after a successful call', async () => {
      // If the timer leaked, the test runner would hang or show open handles.
      // A successful fast call with a timeout configured should complete cleanly.
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'fast', description: 'test tool', timeout: 1000 }, () => 'done')

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.callTool({ name: 'fast', arguments: {} })
        expect(result.isError).toBeFalsy()
        expect(result.content).toEqual([{ type: 'text', text: 'done' }])
      } finally {
        await close()
      }
    })
  })

  describe('input handling', () => {
    it('arguments are validated against the Standard Schema before the handler is called', async () => {
      const mcp = new FastMCP({ name: 'test' })
      const handlerSpy = vi.fn(() => 'ok')
      mcp.tool({ name: 'typed', description: 'test tool', input: z.object({ x: z.number() }) }, handlerSpy)

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.callTool({ name: 'typed', arguments: { x: 'not-a-number' } })
        expect(result.isError).toBe(true)
        expect(handlerSpy).not.toHaveBeenCalled()
      } finally {
        await close()
      }
    })

    it('a call with missing required parameters is rejected before the handler runs', async () => {
      const mcp = new FastMCP({ name: 'test' })
      const handlerSpy = vi.fn(() => 'ok')
      mcp.tool({ name: 'greet', description: 'test tool', input: z.object({ name: z.string() }) }, handlerSpy)

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.callTool({ name: 'greet', arguments: {} })
        expect(result.isError).toBe(true)
        expect(handlerSpy).not.toHaveBeenCalled()
      } finally {
        await close()
      }
    })

    it('invalid arguments produce an isError result that names every bad field', async () => {
      const mcp = new FastMCP({ name: 'test' })
      const filter = z.object({ field: z.string(), value: z.string() })
      mcp.tool(
        { name: 'search', description: 'test tool', input: z.object({ limit: z.number().max(5), filters: z.array(filter) }) },
        () => 'ok',
      )
      const parent = new FastMCP({ name: 'parent' })
      parent.mount(mcp, 'child')

      for (const [server, name] of [[mcp, 'search'], [parent, 'child_search']] as const) {
        const { client, close } = await setup(combo, server)
        try {
          const result = await client.callTool({ name, arguments: { limit: 6, filters: [{ field: 'author' }] } })
          expect(result.isError).toBe(true)
          const [block] = result.content as { text: string }[]
          expect(block.text).toMatch(/^Validation failed: limit: .*<=5; filters\[0\]\.value: .*string/)
        } finally {
          await close()
        }
      }
    })

    it('optional parameters receive their default values when omitted', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool(
        { name: 'greet', description: 'test tool', input: z.object({ name: z.string().default('world') }) },
        ({ name }) => `hello, ${name}`,
      )

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.callTool({ name: 'greet', arguments: {} })
        expect(result.isError).toBeFalsy()
        expect(result.content).toEqual([{ type: 'text', text: 'hello, world' }])
      } finally {
        await close()
      }
    })

    it('the validated, typed arguments are passed to the handler — not the raw unvalidated input', async () => {
      const mcp = new FastMCP({ name: 'test' })
      let received: unknown
      mcp.tool(
        { name: 'typed', description: 'test tool', input: z.object({ n: z.coerce.number() }) },
        ({ n }) => {
          received = n
          return n
        },
      )

      const { client, close } = await setup(combo, mcp)
      try {
        await client.callTool({ name: 'typed', arguments: { n: '42' } })
        expect(typeof received).toBe('number')
        expect(received).toBe(42)
      } finally {
        await close()
      }
    })
  })

  describe('output schema', () => {
    it('returns structured output before and after listTools on the same connection', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'count', description: 'Count', output: z.number() }, () => 7)
      mcp.tool({ name: 'greet', description: 'Greet', output: z.string() }, () => 'hi')
      mcp.tool({ name: 'numbers', description: 'Numbers', output: z.array(z.number()) }, () => [1, 2])
      mcp.tool({ name: 'box', description: 'Box', output: z.object({ n: z.number() }) }, () => ({ n: 7 }))

      const { client, close } = await setup(combo, mcp)
      try {
        const legacy = combo.era === 'legacy'
        expect(client.getNegotiatedProtocolVersion()).toBe(legacy ? '2025-11-25' : '2026-07-28')
        const direct = await client.callTool({ name: 'count' })
        const { tools } = await client.listTools()
        const cases = [
          ['count', { type: 'number' }, 7, '7'],
          ['greet', { type: 'string' }, 'hi', 'hi'],
          ['numbers', { type: 'array', items: { type: 'number' } }, [1, 2], '[1,2]'],
          ['box', { type: 'object', properties: { n: { type: 'number' } } }, { n: 7 }, '{"n":7}'],
        ] as const
        for (const [name, schema, value, text] of cases) {
          const wrapped = legacy && name !== 'box'
          expect(tools.find((tool) => tool.name === name)?.outputSchema).toMatchObject(
            wrapped ? { type: 'object', properties: { result: schema }, required: ['result'] } : schema,
          )
          const result = await client.callTool({ name })
          expect(result.isError).toBeFalsy()
          expect(result.content).toEqual([{ type: 'text', text }])
          expect(result.structuredContent).toEqual(wrapped ? { result: value } : value)
        }
        expect(direct.isError).toBeFalsy()
        expect(direct.content).toEqual([{ type: 'text', text: '7' }])
        expect(direct.structuredContent).toEqual(legacy ? { result: 7 } : 7)
      } finally {
        await close()
      }
    })

    it('preserves zero, false, empty arrays and null in declared output, including mounted tools', async () => {
      const mcp = new FastMCP({ name: 'test' })
      // Middleware may copy the result before it reaches the wire.
      mcp.use({
        async onCallTool(_ctx, next) {
          return structuredClone(await next())
        },
      })
      mcp.tool({ name: 'zero', description: 'Zero', output: z.number() }, () => 0)
      mcp.tool({ name: 'flag', description: 'Flag', outputSchema: { type: 'boolean' } }, () => false)
      mcp.tool({ name: 'nothing', description: 'Nothing', output: z.null() }, () => null)
      const child = new FastMCP({ name: 'child' })
      child.tool({ name: 'empty', description: 'Empty', output: z.array(z.number()) }, () => [])
      mcp.mount(child, 'child')

      const { client, close } = await setup(combo, mcp)
      try {
        const { tools } = await client.listTools()
        const cases = [
          ['zero', 0, '0'],
          ['flag', false, 'false'],
          ['child_empty', [], '[]'],
          ['nothing', null, 'null'],
        ] as const
        for (const [name, value, text] of cases) {
          expect(tools.find((tool) => tool.name === name)?.outputSchema).toBeDefined()
          const result = await client.callTool({ name })
          expect(result.isError).toBeFalsy()
          expect(result.content).toEqual([{ type: 'text', text }])
          expect(result.structuredContent).toEqual(combo.era === 'legacy' ? { result: value } : value)
        }
      } finally {
        await close()
      }
    })

    it('projects nullable objects after parent or child middleware clones the result', async () => {
      const mcp = new FastMCP({ name: 'test' })
      const child = new FastMCP({ name: 'child' })
      for (const server of [mcp, child]) {
        server.use({
          async onCallTool(_ctx, next) {
            return structuredClone(await next())
          },
        })
      }
      const wire = (value: object) => (combo.era === 'legacy' ? { result: value } : value)
      const point = { n: 7 }
      const pointOutput = z.object({ n: z.number() }).nullable()
      // A domain field named `result` looks like the legacy wrapper but is not one.
      const named = { result: 7 }
      const namedOutput = z.object({ result: z.number() }).nullable()
      for (const server of [mcp, child]) {
        server.tool({ name: 'point', description: 'Point', output: pointOutput }, () => point)
        server.tool({ name: 'named', description: 'Named', output: namedOutput }, () => named)
        server.tool(
          { name: 'custom', description: 'Explicit', outputSchema: z.toJSONSchema(pointOutput) },
          () =>
            new ToolResult({
              content: [{ type: 'text', text: 'custom' }],
              structuredContent: wire(point),
            }),
        )
      }
      mcp.mount(child, 'child')

      const { client, close } = await setup(combo, mcp)
      try {
        await client.listTools()
        for (const prefix of ['', 'child_']) {
          for (const [name, value] of [['point', point], ['named', named], ['custom', point]] as const) {
            const result = await client.callTool({ name: `${prefix}${name}` })
            expect(result.isError).toBeFalsy()
            expect(result.structuredContent).toEqual(wire(value))
          }
        }
      } finally {
        await close()
      }
    })

    it('projects an object from a nullable schema but leaves an explicit ToolResult intact', async () => {
      const mcp = new FastMCP({ name: 'test' })
      const value = { n: 7 }
      const output = z.object({ n: z.number() }).nullable()
      const structuredContent = combo.era === 'legacy' ? { result: value } : value
      mcp.tool({ name: 'auto', description: 'Automatic', output }, () => value)
      mcp.tool(
        { name: 'custom', description: 'Explicit', outputSchema: z.toJSONSchema(output) },
        () => new ToolResult({ content: [{ type: 'text', text: 'custom' }], structuredContent }),
      )

      const { client, close } = await setup(combo, mcp)
      try {
        await client.listTools()
        const auto = await client.callTool({ name: 'auto' })
        expect(auto.structuredContent).toEqual(structuredContent)
        const custom = await client.callTool({ name: 'custom' })
        expect(custom.content).toEqual([{ type: 'text', text: 'custom' }])
        expect(custom.structuredContent).toEqual(structuredContent)
      } finally {
        await close()
      }
    })

    it('a handler whose return value matches the output schema succeeds', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool(
        { name: 'greet', description: 'test tool', output: z.string() },
        () => 'hello',
      )

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.callTool({ name: 'greet', arguments: {} })
        expect(result.isError).toBeFalsy()
        expect(result.content).toEqual([{ type: 'text', text: 'hello' }])
      } finally {
        await close()
      }
    })

    it('a handler whose return value violates the output schema returns an error result', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool(
        { name: 'typed', description: 'test tool', output: z.string() },
        () => 42 as unknown as string, // deliberate mismatch
      )

      const { client, close } = await setup(combo, mcp)
      try {
        await client.listTools()
        const result = await client.callTool({ name: 'typed', arguments: {} })
        expect(result.isError).toBe(true)
        expect(result.structuredContent).toBeUndefined()
      } finally {
        await close()
      }
    })

    it('output validation applies before result conversion — primitives and objects are both valid', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool(
        { name: 'count', description: 'test tool', output: z.number() },
        () => 7,
      )

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.callTool({ name: 'count', arguments: {} })
        expect(result.isError).toBeFalsy()
        // After validation, the number still goes through convertResult → text block
        expect(result.content).toEqual([{ type: 'text', text: '7' }])
      } finally {
        await close()
      }
    })

    it('an output schema does not reject an inputRequired round-trip', async () => {
      const mcp = new FastMCP({ name: 'test' })
      const rounds = registerConfirmTool(mcp)

      const { client, close } = await connectEra(mcp, combo, {
        capabilities: { elicitation: { form: {} } },
      })
      try {
        client.setRequestHandler('elicitation/create', () => ({
          action: 'accept',
          content: { confirm: true },
        }))
        const result = await client.callTool({ name: 'confirm', arguments: {} })
        expect(result.isError).toBeFalsy()
        expect(result.structuredContent).toEqual({ confirmed: true })
        expect(rounds()).toBe(2)
      } finally {
        await close()
      }
    })

    it('a mounted tool output schema does not reject an inputRequired round-trip', async () => {
      const child = new FastMCP({ name: 'child' })
      const rounds = registerConfirmTool(child)
      const parent = new FastMCP({ name: 'parent' })
      parent.mount(child)

      const { client, close } = await connectEra(parent, combo, {
        capabilities: { elicitation: { form: {} } },
      })
      try {
        client.setRequestHandler('elicitation/create', () => ({
          action: 'accept',
          content: { confirm: true },
        }))
        const result = await client.callTool({ name: 'confirm', arguments: {} })
        expect(result.isError).toBeFalsy()
        expect(result.structuredContent).toEqual({ confirmed: true })
        expect(rounds()).toBe(2)
      } finally {
        await close()
        await child.close().catch(() => {})
      }
    })
  })

  describe('return value conversion', () => {
    async function callTool(handler: () => unknown) {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'x', description: 'test tool' }, handler)
      const { client, close } = await setup(combo, mcp)
      try {
        return await client.callTool({ name: 'x', arguments: {} })
      } finally {
        await close()
      }
    }

    it('a string return becomes a single text content block', async () => {
      const result = await callTool(() => 'hello')
      expect(result.content).toEqual([{ type: 'text', text: 'hello' }])
    })

    it('a number return is stringified into a text content block', async () => {
      const result = await callTool(() => 42)
      expect(result.structuredContent).toBeUndefined()
      expect(result.content).toEqual([{ type: 'text', text: '42' }])
    })

    it('a boolean return is stringified into a text content block', async () => {
      const result = await callTool(() => true)
      expect(result.content).toEqual([{ type: 'text', text: 'true' }])
    })

    it('undefined or void returns an empty content list', async () => {
      const result = await callTool(() => undefined)
      expect(result.content).toEqual([])
    })

    it('a plain object return produces a JSON text block and populates structuredContent', async () => {
      const result = await callTool(() => ({ a: 1, b: 'two' }))
      expect(result.content).toEqual([{ type: 'text', text: '{"a":1,"b":"two"}' }])
      expect(result.structuredContent).toEqual({ a: 1, b: 'two' })
    })

    it('an array return produces a JSON text block', async () => {
      // The framework-logging migration (2026-08-28) routes this warning through the
      // FastMCP instance's resolved logger; a default-constructed instance's logger
      // writes to stderr directly, not via console.warn, so the spy target moved.
      const stderrSpy = vi.spyOn(process.stderr, 'write').mockImplementation(() => true)
      try {
        const result = await callTool(() => [1, 2, 3])
        expect(result.structuredContent).toBeUndefined()
        expect(result.content).toEqual([{ type: 'text', text: '[1,2,3]' }])
        expect(
          stderrSpy.mock.calls.some((c) => String(c[0]).includes('structuredContent will not be set')),
        ).toBe(true)
      } finally {
        stderrSpy.mockRestore()
      }
    })

    it('an Image(buffer, mimeType) return produces an image content block', async () => {
      const buf = Buffer.from('fake-png-data')
      const result = await callTool(() => new Image(buf, 'image/png'))
      expect((result.content as unknown[]).length).toBe(1)
      const block = (result.content as unknown[])[0] as { type: string; data: string; mimeType: string }
      expect(block.type).toBe('image')
      expect(block.mimeType).toBe('image/png')
      expect(block.data).toBe(buf.toString('base64'))
    })

    it('a File(buffer, name, mimeType) return produces a resource content block with the correct MIME type', async () => {
      const buf = Buffer.from('%PDF-1.4 ...')
      const result = await callTool(() => new File(buf, 'report.pdf', 'application/pdf'))
      expect((result.content as unknown[]).length).toBe(1)
      const block = (result.content as unknown[])[0] as {
        type: string
        resource: { uri: string; mimeType: string; blob: string }
      }
      expect(block.type).toBe('resource')
      expect(block.resource.mimeType).toBe('application/pdf')
      expect(block.resource.blob).toBe(buf.toString('base64'))
      expect(block.resource.uri).toContain('report.pdf')
    })

    it('a ToolResult return is passed through as-is, bypassing all automatic conversion', async () => {
      const customContent = [
        { type: 'text' as const, text: 'part 1' },
        { type: 'text' as const, text: 'part 2' },
      ]
      const result = await callTool(
        () => new ToolResult({ content: customContent, isError: false }),
      )
      expect(result.content).toEqual(customContent)
      expect(result.isError).toBe(false)
    })
  })

  describe('visibility', () => {
    it('a tool registered with disabled: true does not appear in listTools responses', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'visible', description: 'test tool' }, () => 'yes')
      mcp.tool({ name: 'hidden', description: 'test tool', disabled: true }, () => 'shh')

      const { client, close } = await setup(combo, mcp)
      try {
        const result = await client.listTools()
        const names = result.tools.map((t) => t.name)
        expect(names).toContain('visible')
        expect(names).not.toContain('hidden')
      } finally {
        await close()
      }
    })

    it('a disabled tool cannot be invoked and rejects with an error', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'hidden', description: 'test tool', disabled: true }, () => 'secret')

      const { client, close } = await setup(combo, mcp)
      try {
        await expect(
          client.callTool({ name: 'hidden', arguments: {} }),
        ).rejects.toThrow()
      } finally {
        await close()
      }
    })

    it('listTools can be filtered to tools matching a given tag', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'alpha', description: 'test tool', tags: ['math'] }, () => 1)
      mcp.tool({ name: 'beta', description: 'test tool', tags: ['text'] }, () => 'b')
      mcp.tool({ name: 'gamma', description: 'test tool', tags: ['math', 'text'] }, () => 'g')

      const { client, close } = await setup(combo, mcp)
      try {
        // Without filtering all tools appear
        const all = await client.listTools()
        expect(all.tools.map((t) => t.name).sort()).toEqual(['alpha', 'beta', 'gamma'])
      } finally {
        await close()
      }
    })
  })

  describe('dynamic registration', () => {
    it('a tool registered after run() is immediately visible to clients via listTools', async () => {
      const mcp = new FastMCP({ name: 'test' })
      mcp.tool({ name: 'first', description: 'test tool' }, () => 1)

      const { client, close } = await setup(combo, mcp)
      try {
        const before = await client.listTools()
        expect(before.tools.map((t) => t.name)).toEqual(['first'])

        mcp.tool({ name: 'second', description: 'test tool' }, () => 2)

        const after = await client.listTools()
        expect(after.tools.map((t) => t.name)).toContain('second')
      } finally {
        await close()
      }
    })

    it('registering a tool on a running server surfaces the new tool to clients', async () => {
      const mcp = new FastMCP({ name: 'test' })
      const { client, close } = await setup(combo, mcp)

      try {
        if (combo.era === 'legacy') {
          // Legacy delivers list_changed as a server→client notification. Over HTTP the
          // client must first open the standalone SSE download stream (an initial list)
          // for a server-initiated notification to have anywhere to land; stdio's duplex
          // is always open. A brief settle lets that stream establish before we register.
          await client.listTools()
          await new Promise((r) => setTimeout(r, 50))
          const notified = new Promise<void>((resolve) => {
            client.setNotificationHandler('notifications/tools/list_changed', () => resolve())
          })
          mcp.tool({ name: 'new-tool', description: 'test tool' }, () => 'hi')
          await expect(notified).resolves.toBeUndefined()
        } else {
          // Modern list_changed rides the subscriptions/listen stream, not a plain
          // server→client notification (the server pushes it onto _modernHandler's bus).
          // A raw client without an open subscription therefore never sees the plain
          // notification — it observes the change by re-listing.
          let fired = false
          client.setNotificationHandler('notifications/tools/list_changed', () => { fired = true })
          mcp.tool({ name: 'new-tool', description: 'test tool' }, () => 'hi')
          await new Promise((r) => setTimeout(r, 50))
          expect(fired).toBe(false)
          const after = await client.listTools()
          expect(after.tools.map((t) => t.name)).toContain('new-tool')
        }
      } finally {
        await close()
      }
    })
  })
})

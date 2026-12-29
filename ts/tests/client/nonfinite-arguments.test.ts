import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { z } from 'zod/v4'
import { FastMCP } from 'fastmcp-ts/server'
import { Client } from 'fastmcp-ts/client'

describe('Client: NaN and Infinity in tool arguments', () => {
  let received: unknown[]
  let server: FastMCP
  let url: string

  beforeEach(async () => {
    received = []
    server = new FastMCP({ name: 'sensors', version: '1.0.0' })
    server.tool({ name: 'record', input: z.object({ reading: z.any() }) }, ({ reading }) => {
      received.push(reading)
      return 'ok'
    })
    await server.run({ transport: 'http', port: 0, host: '127.0.0.1' })
    url = `http://127.0.0.1:${server.address!.port}/mcp`
  })

  afterEach(() => server.close())

  it.each([
    [NaN, 'reading', 'NaN'],
    [Infinity, 'reading', 'Infinity'],
    [-Infinity, 'reading', '-Infinity'],
    [[1, NaN], 'reading[1]', 'NaN'],
    [{ values: [{ low: NaN }] }, 'reading.values[0].low', 'NaN'],
    [{ toJSON: () => ({ low: NaN }) }, 'reading.low', 'NaN'],
  ])('throws for %o without running the tool', async (reading, path, value) => {
    await using client = await Client.connect(url)

    await expect(client.callTool('record', { reading })).rejects.toThrow(
      `Argument '${path}' of tool 'record' is ${value}`,
    )
    expect(received).toEqual([])
  })

  it('throws for a multi-server client', async () => {
    await using client = await Client.connect({ mcpServers: { a: { url }, b: { url } } })

    await expect(client.callTool('a_record', { reading: NaN })).rejects.toThrow(
      "Argument 'reading' of tool 'a_record' is NaN",
    )
    expect(received).toEqual([])
  })

  it.each([
    [null, null],
    ['NaN', 'NaN'],
    [[1.5, null, 'x'], [1.5, null, 'x']],
    [new Date(0), '1970-01-01T00:00:00.000Z'],
    [{ kept: 1, missing: undefined }, { kept: 1 }],
  ])('still sends %o', async (reading, sent) => {
    await using client = await Client.connect(url)

    await client.callTool('record', { reading })
    expect(received).toEqual([sent])
  })
})

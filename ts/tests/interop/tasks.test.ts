import { execFile } from 'node:child_process'
import { once } from 'node:events'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'
import { expect, it } from 'vitest'
import { z } from 'zod'
import { FastMCP, acceptedContent, inputRequired } from 'fastmcp-ts/server'

const python = process.env.FASTMCP_PYTHON
const fixture = fileURLToPath(new URL('./tasks_python.py', import.meta.url))

it.skipIf(!python)('a Python client runs, answers and cancels tasks on a TypeScript server', async () => {
  const mcp = new FastMCP({ name: 'tasks', requestState: { key: 'k'.repeat(32) } })
  const output = z.string()
  const task = { pollIntervalMs: 20 }
  let stopped = false
  mcp.tool({ name: 'build', input: z.object({ target: z.string() }), output, task }, async ({ target }) => `built ${target}`)
  mcp.tool({ name: 'ask', output, task }, async () => {
    const ctx = mcp.getContext()
    const names = ctx.requestState<string[]>() ?? []
    const answer = acceptedContent<{ name: string }>(ctx.inputResponses, 'name')
    if (answer) names.push(answer.name)
    if (names.length === 2) return names.join(' and ')
    const name = inputRequired.elicit({
      message: `Name for ${['ada', 'bob'][names.length]}`,
      requestedSchema: { type: 'object', properties: { name: { type: 'string' } }, required: ['name'] },
    })
    return inputRequired({ inputRequests: { name }, requestState: await ctx.mintRequestState(names) })
  })
  mcp.tool({ name: 'wait', task }, async () => {
    await once(mcp.getContext().signal, 'abort')
    stopped = true
    return 'stopped'
  })
  await mcp.run({ transport: 'http', port: 0 })
  try {
    const { stdout } = await promisify(execFile)(python!, [fixture, `http://127.0.0.1:${mcp.address!.port}/mcp`])
    expect(JSON.parse(stdout)).toEqual(['built docs', 'ada and bob', 'cancelled'])
    expect(stopped).toBe(true)
  } finally {
    await mcp.close()
  }
}, 30_000)

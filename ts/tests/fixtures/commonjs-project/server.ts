// The package.json beside this file has no "type", which is what `npm init`
// writes, so tsx compiles these imports to `require()` calls.
import { FastMCP } from '@prefecthq/fastmcp-ts/server'
import { z } from 'zod'

export const server = new FastMCP({ name: 'commonjs-server', version: '1.0.0' })

server.tool(
  {
    name: 'add',
    description: 'Add two numbers',
    input: z.object({ a: z.number(), b: z.number() }),
  },
  ({ a, b }) => a + b,
)

import { hostHeaderValidationResponse } from '@modelcontextprotocol/server'
import { FastMCP } from '@prefecthq/fastmcp-ts/server'
import { Hono } from 'hono'
import { bearerAuth } from 'hono/bearer-auth'
import { cors } from 'hono/cors'
import { z } from 'zod'

const endpointHosts = ['127.0.0.1']
const browserOrigins = ['http://127.0.0.1:4173']
const mcpPath = '/mcp'

const server = new FastMCP({ name: 'fastmcp-workers-example' })
server.tool(
  {
    name: 'echo',
    description: 'Return the supplied text.',
    input: z.object({ text: z.string() }),
    output: z.object({ echoed: z.string() }),
  },
  ({ text }) => ({ echoed: text }),
)

type WorkerEnv = { Bindings: { DEMO_TOKEN?: string } }

const app = new Hono<WorkerEnv>()

// Validate both preflights and actual MCP requests. Native clients may omit Origin.
app.use(mcpPath, async (c, next) => {
  const invalidHost = hostHeaderValidationResponse(c.req.raw, endpointHosts)
  if (invalidHost) return invalidHost

  const origin = c.req.header('Origin')
  if (origin !== undefined && !browserOrigins.includes(origin)) {
    return c.text('Origin not allowed', 403, { Vary: 'Origin' })
  }
  return next()
})

// Answer preflight before auth. Also attach CORS headers to auth and MCP responses.
app.use(
  mcpPath,
  cors({
    origin: browserOrigins,
    allowMethods: ['GET', 'POST', 'DELETE'],
    allowHeaders: [
      'Accept',
      'Authorization',
      'Content-Type',
      'Mcp-Protocol-Version',
      'Mcp-Method',
      'Mcp-Name',
      'Mcp-Session-Id',
      'Last-Event-ID',
    ],
    exposeHeaders: ['WWW-Authenticate', 'Retry-After', 'Mcp-Protocol-Version', 'Mcp-Session-Id'],
  }),
)

app.use(mcpPath, async (c, next) => {
  const token = c.env.DEMO_TOKEN
  if (!token) return c.text('Set DEMO_TOKEN in .dev.vars to run this example.', 503)
  return bearerAuth<WorkerEnv>({ token, realm: 'fastmcp-workers-example' })(c, next)
})

app.all(mcpPath, (c) => server.fetch(c.req.raw))

export default app

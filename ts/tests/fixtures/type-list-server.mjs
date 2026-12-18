import { Server } from '@modelcontextprotocol/server'
import { StdioServerTransport } from '@modelcontextprotocol/server/stdio'

const server = new Server(
  { name: 'type-list-server', version: '1.0.0' },
  { capabilities: { tools: {}, resources: {}, prompts: {} } },
)

const properties = {
  label: { type: ['string', 'null'] },
  options: { type: ['object', 'string'] },
  items: { type: ['string', 'array'] },
  count: { type: ['integer', 'string'] },
  active: { type: ['string', 'boolean'] },
  amount: { type: ['string', 'number'] },
  code: { type: ['string', 'integer'] },
  single: { type: 'integer' },
}

server.setRequestHandler('resources/list', async () => ({ resources: [] }))
server.setRequestHandler('prompts/list', async () => ({ prompts: [] }))
server.setRequestHandler('tools/list', async () => ({
  tools: [{ name: 'echo', inputSchema: { type: 'object', properties } }],
}))
server.setRequestHandler('tools/call', async ({ params }) => ({
  content: [{ type: 'text', text: JSON.stringify(params.arguments) }],
}))

await server.connect(new StdioServerTransport())

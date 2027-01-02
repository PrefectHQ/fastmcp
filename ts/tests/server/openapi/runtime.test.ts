import { createServer } from 'node:http'
import type { IncomingMessage, Server, ServerResponse } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { Client } from 'fastmcp-ts/client'
import { createOpenAPIServer } from 'fastmcp-ts/server'
import type { FastMCP, RouteMap } from 'fastmcp-ts/server'
import { createTestClient } from '../../helpers/createTestClient'
import type { TestClient } from '../../helpers/createTestClient'

interface CapturedRequest {
  method: string
  path: string
  query: URLSearchParams
  headers: Record<string, string | string[] | undefined>
  body: string
}

/** Tiny upstream API the generated server calls. */
function makeStub() {
  const requests: CapturedRequest[] = []

  const handler = (req: IncomingMessage, res: ServerResponse, body: string): void => {
    const url = new URL(req.url as string, 'http://stub')
    requests.push({
      method: req.method as string,
      path: url.pathname,
      query: url.searchParams,
      headers: req.headers,
      body,
    })

    const respondJson = (status: number, value: unknown): void => {
      res.writeHead(status, { 'content-type': 'application/json' })
      res.end(JSON.stringify(value))
    }

    switch (url.pathname.replace(/^\/(\d+)$/, '/:id')) {
      case '/objects/42':
        respondJson(200, { id: 42, ok: true })
        return
      case '/list':
        respondJson(200, ['a', 'b'])
        return
      case '/anon':
        respondJson(200, [1, 2, 3])
        return
      case '/text':
        res.writeHead(200, { 'content-type': 'text/plain' })
        res.end('plain result')
        return
      case '/scalar':
        respondJson(200, 42)
        return
      case '/error':
        respondJson(404, { detail: 'missing' })
        return
      case '/slow':
        setTimeout(() => respondJson(200, { late: true }), 500)
        return
      case '/echo':
        respondJson(200, JSON.parse(body || 'null'))
        return
      case '/form':
      case '/upload':
        respondJson(200, { received: body.length > 0 })
        return
      case '/res-json':
        respondJson(200, { kind: 'json resource' })
        return
      case '/res-vendor-json':
        res.writeHead(200, { 'content-type': 'application/vnd.api+json; charset=utf-8' })
        res.end('{"kind":"vendor json resource"}')
        return
      case '/res-empty':
        // FastAPI can label an empty 204 response as JSON.
        res.writeHead(204, { 'content-type': 'application/json' })
        res.end()
        return
      case '/res-csv':
        res.writeHead(200, { 'content-type': 'text/csv' })
        res.end('a,b\n1,2\n')
        return
      case '/res-yaml':
        res.writeHead(200, { 'content-type': 'application/yaml' })
        res.end('name: demo\n')
        return
      case '/res-atom':
        res.writeHead(200, { 'content-type': 'application/atom+xml; charset=utf-8' })
        res.end('<feed><title>demo</title></feed>')
        return
      case '/res-ndjson':
        res.writeHead(200, { 'content-type': 'application/x-ndjson' })
        res.end('{"id":1}\n{"id":2}\n')
        return
      case '/res-atom-latin1':
        res.writeHead(200, { 'content-type': 'application/atom+xml; charset=iso-8859-1' })
        res.end(Buffer.from('<title>Z\u00fcrich</title>', 'latin1'))
        return
      case '/res-yaml-bad':
        res.writeHead(200, { 'content-type': 'application/yaml' })
        res.end(Buffer.from([0x61, 0x3a, 0x20, 0xff, 0x0a]))
        return
      case '/res-dtd':
        res.writeHead(200, { 'content-type': 'application/xml-dtd' })
        res.end('<!ELEMENT note (#PCDATA)>')
        return
      case '/res-entity':
        res.writeHead(200, { 'content-type': 'application/xml-external-parsed-entity' })
        res.end('<note>hi</note>')
        return
      case '/res-svg':
        res.writeHead(200, { 'content-type': 'image/svg+xml' })
        res.end('<svg/>')
        return
      case '/res-bin':
        res.writeHead(200, { 'content-type': 'application/octet-stream' })
        res.end(Buffer.from([1, 2, 3]))
        return
      case '/items/5':
        respondJson(200, { itemId: 5 })
        return
      default:
        respondJson(500, { unexpected: url.pathname })
    }
  }

  const server: Server = createServer((req, res) => {
    const chunks: Buffer[] = []
    req.on('data', (chunk: Buffer) => chunks.push(chunk))
    req.on('end', () => handler(req, res, Buffer.concat(chunks).toString('utf8')))
  })

  return {
    requests,
    async listen(): Promise<string> {
      await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
      const address = server.address()
      if (address === null || typeof address === 'string') throw new Error('no address')
      return `http://127.0.0.1:${address.port}`
    },
    async close(): Promise<void> {
      server.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        server.close((err) => (err ? reject(err) : resolve())),
      )
    },
    lastRequest(): CapturedRequest {
      if (requests.length === 0) throw new Error('no requests captured')
      return requests[requests.length - 1]
    },
  }
}

const RUNTIME_SPEC: Record<string, unknown> = {
  openapi: '3.1.0',
  info: { title: 'Runtime', version: '1.0.0' },
  paths: {
    '/objects/{id}': {
      get: {
        operationId: 'getObject',
        parameters: [{ name: 'id', in: 'path', required: true, schema: { type: 'integer' } }],
        responses: {
          '200': {
            description: 'ok',
            content: {
              'application/json': {
                schema: {
                  type: 'object',
                  properties: { id: { type: 'integer' }, ok: { type: 'boolean' } },
                },
              },
            },
          },
        },
      },
    },
    '/list': {
      get: {
        operationId: 'getList',
        parameters: [
          {
            name: 'ids',
            in: 'query',
            schema: { type: 'array', items: { type: 'integer' } },
          },
          { name: 'flag', in: 'query', schema: { type: 'boolean' } },
          {
            name: 'filter',
            in: 'query',
            content: {
              'application/json': {
                schema: { type: 'object', properties: { status: { type: 'string' } } },
              },
            },
          },
          {
            name: 'groups',
            in: 'query',
            content: {
              'application/vnd.api+json; charset=utf-8': {
                schema: { type: 'array', items: { type: 'integer' } },
              },
            },
          },
          { name: 'X-Trace', in: 'header', schema: { type: 'string' } },
          {
            name: 'cursor',
            in: 'query',
            content: { 'application/json': { schema: { type: ['string', 'null'] } } },
          },
          {
            name: 'X-Filter',
            in: 'header',
            content: {
              'application/json': {
                schema: {
                  type: ['object', 'null'],
                  properties: { status: { type: 'string' }, tags: { type: 'array', items: {} } },
                },
              },
            },
          },
          {
            name: 'X-Name',
            in: 'header',
            content: { 'application/vnd.api+json': { schema: { type: 'string' } } },
          },
          {
            name: 'X-Plain',
            in: 'header',
            content: { 'text/plain': { schema: { type: 'string' } } },
          },
        ],
        responses: {
          '200': {
            description: 'ok',
            content: {
              'application/json': { schema: { type: 'array', items: { type: 'string' } } },
            },
          },
        },
      },
    },
    '/anon': {
      get: { operationId: 'getAnon', responses: { '204': { description: 'no schema' } } },
    },
    '/text': {
      get: {
        operationId: 'getText',
        responses: {
          '200': {
            description: 'ok',
            content: { 'text/plain': { schema: { type: 'string' } } },
          },
        },
      },
    },
    '/scalar': {
      get: {
        operationId: 'getScalar',
        responses: {
          '200': {
            description: 'ok',
            content: { 'application/json': { schema: { type: 'integer' } } },
          },
        },
      },
    },
    '/error': {
      get: { operationId: 'getError', responses: { '200': { description: 'never' } } },
    },
    '/slow': {
      get: { operationId: 'getSlow', responses: { '200': { description: 'slow' } } },
    },
    '/echo': {
      post: {
        operationId: 'postEcho',
        requestBody: {
          required: true,
          content: {
            'application/json': {
              schema: {
                type: 'object',
                properties: { a: { type: 'string' }, n: { type: 'integer' } },
              },
            },
          },
        },
        responses: {
          '200': {
            description: 'ok',
            content: { 'application/json': { schema: { type: 'object' } } },
          },
        },
      },
    },
    '/form': {
      post: {
        operationId: 'postForm',
        requestBody: {
          required: true,
          content: {
            'application/x-www-form-urlencoded': {
              schema: {
                type: 'object',
                properties: { a: { type: 'string' }, b: { type: 'boolean' } },
              },
            },
          },
        },
        responses: { '200': { description: 'ok' } },
      },
    },
    '/upload': {
      post: {
        operationId: 'postUpload',
        requestBody: {
          required: true,
          content: {
            'multipart/form-data': {
              schema: {
                type: 'object',
                properties: {
                  file: { type: 'string', format: 'binary' },
                  label: { type: 'string' },
                },
              },
            },
          },
        },
        responses: { '200': { description: 'ok' } },
      },
    },
    '/res-json': {
      get: {
        operationId: 'resJson',
        responses: {
          '200': {
            description: 'ok',
            content: { 'application/json': { schema: { type: 'object' } } },
          },
        },
      },
    },
    '/res-vendor-json': {
      get: {
        operationId: 'resVendorJson',
        responses: {
          '200': {
            description: 'ok',
            content: { 'application/vnd.api+json': { schema: { type: 'object' } } },
          },
        },
      },
    },
    '/res-empty': {
      get: {
        operationId: 'resEmpty',
        responses: {
          '204': {
            description: 'no content',
            content: { 'application/json': { schema: { type: 'object' } } },
          },
        },
      },
    },
    '/res-csv': {
      get: {
        operationId: 'resCsv',
        responses: {
          '200': {
            description: 'ok',
            content: { 'text/csv': { schema: { type: 'string' } } },
          },
        },
      },
    },
    '/res-yaml': {
      get: {
        operationId: 'resYaml',
        responses: {
          '200': { description: 'ok', content: { 'application/yaml': { schema: { type: 'string' } } } },
        },
      },
    },
    '/res-atom': {
      get: {
        operationId: 'resAtom',
        responses: {
          '200': { description: 'ok', content: { 'application/atom+xml': { schema: { type: 'string' } } } },
        },
      },
    },
    '/res-ndjson': {
      get: {
        operationId: 'resNdjson',
        responses: {
          '200': { description: 'ok', content: { 'application/x-ndjson': { schema: { type: 'string' } } } },
        },
      },
    },
    '/res-atom-latin1': {
      get: {
        operationId: 'resAtomLatin1',
        responses: {
          '200': { description: 'ok', content: { 'application/atom+xml': { schema: { type: 'string' } } } },
        },
      },
    },
    '/res-yaml-bad': {
      get: {
        operationId: 'resYamlBad',
        responses: {
          '200': { description: 'ok', content: { 'application/yaml': { schema: { type: 'string' } } } },
        },
      },
    },
    '/res-dtd': {
      get: {
        operationId: 'resDtd',
        responses: {
          '200': { description: 'ok', content: { 'application/xml-dtd': { schema: { type: 'string' } } } },
        },
      },
    },
    '/res-entity': {
      get: {
        operationId: 'resEntity',
        responses: {
          '200': { description: 'ok', content: { 'application/xml-external-parsed-entity': { schema: { type: 'string' } } } },
        },
      },
    },
    '/res-svg': {
      get: {
        operationId: 'resSvg',
        responses: {
          '200': { description: 'ok', content: { 'image/svg+xml': { schema: { type: 'string' } } } },
        },
      },
    },
    '/res-bin': {
      get: {
        operationId: 'resBin',
        responses: {
          '200': {
            description: 'ok',
            content: { 'application/octet-stream': { schema: { type: 'string', format: 'binary' } } },
          },
        },
      },
    },
    '/users/{userId}': {
      delete: {
        operationId: 'deleteUser',
        parameters: [
          { name: 'userId', in: 'path', required: true, schema: { type: 'integer' } },
          { name: 'userId', in: 'query', schema: { type: 'string' } },
        ],
        responses: { '200': { description: 'ok' } },
      },
    },
    '/items/{itemId}': {
      get: {
        operationId: 'getItem',
        parameters: [
          { name: 'itemId', in: 'path', required: true, schema: { type: 'integer' } },
        ],
        responses: {
          '200': {
            description: 'ok',
            content: { 'application/json': { schema: { type: 'object' } } },
          },
        },
      },
    },
  },
}

const RESOURCE_MAPS: RouteMap[] = [
  { methods: ['GET'], pattern: '^/res-', mcpType: 'resource' },
  { methods: ['GET'], pattern: '^/items/', mcpType: 'resourceTemplate' },
]

function respondWith(text: string, contentType = 'text/plain; charset=utf-8') {
  return {
    baseUrl: 'https://example.com',
    fetch: async () => new Response(text, { headers: { 'content-type': contentType } }),
  }
}

describe.each(['legacy', 'modern'] as const)('OpenAPI text responses (%s)', (era) => {
  it.each(['1.10', 'true', 'v1'])('preserves %s before and after discovery', async (text) => {
    const server = createOpenAPIServer({ spec: RUNTIME_SPEC, client: respondWith(text) })
    await using client = new Client(server, {
      versionNegotiation: { mode: era === 'legacy' ? 'legacy' : { pin: '2026-07-28' } },
    })
    await client.connect()
    expect(client.getProtocolEra()).toBe(era)
    const before = await client.callTool('getText')
    const tools = await client.listTools()
    const after = await client.callTool('getText')

    const tool = tools.find((tool) => tool.name === 'getText')
    expect(tool).toBeDefined()
    expect(tool).not.toHaveProperty('outputSchema')
    for (const result of [before, after]) {
      expect(result.content).toEqual([{ type: 'text', text }])
      expect(result.structuredContent).toBeNull()
    }
  })
})

describe('OpenAPI response media types', () => {
  it.each([
    ['text/plain', '{"version":1}', { version: 1 }],
    ['text/plain', '{"result":"1.10"}', { result: '1.10' }],
    ['text/plain', '[1,2]', [1, 2]],
    ['application/json', '"1.10"', '1.10'],
    ['text/json', 'true', true],
    ['text/vendor+json; charset=utf-8', '42', 42],
  ] as const)('wraps %s body %s on a text route', async (type, body, expected) => {
    const server = createOpenAPIServer({ spec: RUNTIME_SPEC, client: respondWith(body, type) })
    await using client = new Client(server)
    await client.connect()
    await client.listTools()
    const result = await client.callTool('getText')
    expect(result.structuredContent).toEqual({ result: expected })
    expect(result._meta?.fastmcp).toEqual({ wrap_result: true })
  })

  it('keeps JSON objects wrapped with output validation disabled', async () => {
    const server = createOpenAPIServer({
      spec: RUNTIME_SPEC,
      client: respondWith('{"version":1}'),
      validateOutput: false,
    })
    await using client = new Client(server)
    await client.connect()
    const before = await client.callTool('getText')
    await client.listTools()
    const after = await client.callTool('getText')

    for (const result of [before, after]) {
      expect(result.structuredContent).toEqual({ result: { version: 1 } })
      expect(result._meta?.fastmcp).toEqual({ wrap_result: true })
    }
  })

  it('keeps JSON scalars structured when the response has no schema', async () => {
    const responses = { '200': { description: 'ok', content: { 'text/plain': {} } } }
    const server = createOpenAPIServer({
      spec: {
        ...RUNTIME_SPEC,
        paths: { '/text': { get: { operationId: 'getText', responses } } },
      },
      client: respondWith('true'),
    })
    await using client = new Client(server)
    await client.connect()
    await client.listTools()
    const result = await client.callTool('getText')
    expect(result.structuredContent).toEqual({ result: true })
    expect(result).not.toHaveProperty('_meta.fastmcp.wrap_result')
  })

  it('omits structured content even with output validation disabled', async ({ onTestFinished }) => {
    const server = createOpenAPIServer({
      spec: RUNTIME_SPEC,
      client: respondWith('1.10'),
      validateOutput: false,
    })
    const { client, close } = await createTestClient(server)
    onTestFinished(close)
    await client.listTools()
    const result = await client.callTool({ name: 'getText' })
    expect(result.content).toEqual([{ type: 'text', text: '1.10' }])
    expect(result).not.toHaveProperty('structuredContent')
  })

  it('honors an explicit output schema on a text route', async () => {
    const outputSchema = {
      type: 'object',
      properties: { result: { type: 'boolean' } },
      required: ['result'],
      'x-fastmcp-wrap-result': true,
    }
    const server = createOpenAPIServer({
      spec: RUNTIME_SPEC,
      client: respondWith('true'),
      componentFn: (_route, component) => {
        if (component.kind === 'tool' && component.name === 'getText') {
          component.outputSchema = outputSchema
        }
      },
    })
    await using client = new Client(server)
    await client.connect()
    const tools = await client.listTools()
    expect(tools.find((tool) => tool.name === 'getText')?.outputSchema).toEqual(outputSchema)
    expect((await client.callTool('getText')).structuredContent).toEqual({ result: true })
  })
})

describe('OpenAPI runtime over the MCP wire', () => {
  const stub = makeStub()
  let mcp: FastMCP
  let tc: TestClient

  beforeAll(async () => {
    const baseUrl = await stub.listen()
    mcp = createOpenAPIServer({
      spec: RUNTIME_SPEC,
      routeMaps: RESOURCE_MAPS,
      client: {
        baseUrl,
        timeoutMs: 150,
        headers: { 'x-default': 'client', 'x-trace': 'default-trace' },
        auth: { getHeaders: async () => ({ authorization: 'Bearer secret-token' }) },
      },
    })
    tc = await createTestClient(mcp)
  })

  afterAll(async () => {
    await tc.close()
    await stub.close()
  })

  async function call(name: string, args: Record<string, unknown> = {}) {
    return tc.client.callTool({ name, arguments: args })
  }

  it('returns JSON object responses as structuredContent', async () => {
    const result = await call('getObject', { id: 42 })
    expect(result.isError ?? false).toBe(false)
    expect(result.structuredContent).toEqual({ id: 42, ok: true })
    expect(stub.lastRequest()).toMatchObject({ method: 'GET', path: '/objects/42' })
  })

  it('wraps array responses per the x-fastmcp-wrap-result marker', async () => {
    const result = await call('getList')
    expect(result.structuredContent).toEqual({ result: ['a', 'b'] })
  })

  it('wraps non-object JSON when no output schema exists', async () => {
    const result = await call('getAnon')
    expect(result.structuredContent).toEqual({ result: [1, 2, 3] })
  })

  it('wraps scalar JSON responses', async () => {
    const result = await call('getScalar')
    expect(result.structuredContent).toEqual({ result: 42 })
  })

  it('returns non-JSON responses as plain text', async () => {
    const result = await call('getText')
    expect(result.structuredContent).toBeUndefined()
    expect(result.content).toEqual([{ type: 'text', text: 'plain result' }])
  })

  it('sends query, header, auth, and default headers correctly', async () => {
    await call('getList', { ids: [1, 2], flag: true, 'X-Trace': 'from-arg' })
    const request = stub.lastRequest()
    expect(request.query.getAll('ids')).toEqual(['1', '2'])
    expect(request.query.get('flag')).toBe('true')
    // Client default headers ride along; per-request parameter headers win.
    expect(request.headers['x-default']).toBe('client')
    expect(request.headers['x-trace']).toBe('from-arg')
    expect(request.headers.authorization).toBe('Bearer secret-token')
  })

  it('sends each JSON query parameter as one value alongside form parameters', async () => {
    await call('getList', { filter: { status: 'active' }, groups: [1, 2], ids: [3, 4] })
    const { query } = stub.lastRequest()
    expect(query.getAll('filter')).toEqual(['{"status":"active"}'])
    expect(query.has('status')).toBe(false)
    expect(query.getAll('groups')).toEqual(['[1,2]'])
    expect(query.getAll('ids')).toEqual(['3', '4'])
  })

  it('sends JSON headers as JSON', async () => {
    const filter = { status: 'open', tags: ['a', 1] }
    await call('getList', { 'X-Filter': filter, 'X-Name': 'Zoë 🐱', 'X-Plain': 'as is' })
    const { headers } = stub.lastRequest()
    expect(JSON.parse(headers['x-filter'] as string)).toEqual(filter)
    // fetch rejects a header value outside Latin-1, so the JSON is escaped.
    expect(headers['x-name']).toBe('"Zo\\u00eb \\ud83d\\udc31"')
    expect(headers['x-plain']).toBe('as is')
  })

  it('sends null in JSON parameters whose schema allows it', async () => {
    await call('getList', { cursor: null, 'X-Filter': null })
    const { query, headers } = stub.lastRequest()
    expect(query.get('cursor')).toBe('null')
    expect(headers['x-filter']).toBe('null')

    await call('getList')
    expect(stub.lastRequest().query.has('cursor')).toBe(false)
    expect(stub.lastRequest().headers).not.toHaveProperty('x-filter')
  })

  it('sends JSON bodies with the right content type', async () => {
    const result = await call('postEcho', { a: 'x', n: 7 })
    expect(result.structuredContent).toEqual({ a: 'x', n: 7 })
    const request = stub.lastRequest()
    expect(request.headers['content-type']).toBe('application/json')
    expect(JSON.parse(request.body)).toEqual({ a: 'x', n: 7 })
  })

  it('sends urlencoded bodies', async () => {
    await call('postForm', { a: 'x', b: true })
    const request = stub.lastRequest()
    expect(request.headers['content-type']).toContain('application/x-www-form-urlencoded')
    expect(request.body).toBe('a=x&b=true')
  })

  it('sends multipart bodies', async () => {
    await call('postUpload', { file: 'bytes', label: 'tag' })
    const request = stub.lastRequest()
    expect(request.headers['content-type']).toContain('multipart/form-data')
    expect(request.body).toContain('name="label"')
    expect(request.body).toContain('tag')
  })

  it.each([
    ['getObject', {}, 'id'],
    ['getObject', { id: null }, 'id'],
    ['deleteUser', { userId__path: null, userId__query: 'x' }, 'userId__path'],
  ])('rejects %s with %j as missing %s before sending a request', async (name, args, argument) => {
    const sent = stub.requests.length
    const result = await call(name, args)
    expect(result.isError).toBe(true)
    expect((result.content as Array<{ text: string }>)[0].text).toBe(
      `Missing required arguments: ${argument}`,
    )
    expect(stub.requests.length).toBe(sent)
  })

  it('maps HTTP errors to Python-compatible tool errors', async () => {
    const result = await call('getError')
    expect(result.isError).toBe(true)
    const text = (result.content as Array<{ text: string }>)[0].text
    expect(text).toContain('HTTP error 404: Not Found')
    expect(text).toContain('{"detail":"missing"}')
  })

  it('maps timeouts to a timed-out tool error', async () => {
    const result = await call('getSlow')
    expect(result.isError).toBe(true)
    expect((result.content as Array<{ text: string }>)[0].text).toContain(
      'HTTP request timed out (TimeoutError)',
    )
  })

  it('reads JSON resources', async () => {
    const result = await tc.client.readResource({ uri: 'resource://resJson' })
    expect(result.contents).toEqual([
      {
        uri: 'resource://resJson',
        mimeType: 'application/json',
        text: JSON.stringify({ kind: 'json resource' }),
      },
    ])
  })

  it('reads vendor JSON resources as JSON text', async () => {
    const result = await tc.client.readResource({ uri: 'resource://resVendorJson' })
    expect(result.contents).toEqual([
      {
        uri: 'resource://resVendorJson',
        mimeType: 'application/vnd.api+json',
        text: '{"kind":"vendor json resource"}',
      },
    ])
  })

  it('reads an empty 204 JSON response as empty text', async () => {
    const result = await tc.client.readResource({ uri: 'resource://resEmpty' })
    expect(result.contents).toEqual([
      { uri: 'resource://resEmpty', mimeType: 'application/json', text: '' },
    ])
  })

  it('reads text resources with the declared MIME type', async () => {
    const result = await tc.client.readResource({ uri: 'resource://resCsv' })
    expect(result.contents).toEqual([
      { uri: 'resource://resCsv', mimeType: 'text/csv', text: 'a,b\n1,2\n' },
    ])
  })

  it('reads YAML, +xml and NDJSON resources as text', async () => {
    const cases = [
      ['resource://resYaml', 'application/yaml', 'name: demo\n'],
      ['resource://resAtom', 'application/atom+xml', '<feed><title>demo</title></feed>'],
      ['resource://resNdjson', 'application/x-ndjson', '{"id":1}\n{"id":2}\n'],
    ] as const
    for (const [uri, mimeType, text] of cases) {
      const result = await tc.client.readResource({ uri })
      expect(result.contents).toEqual([{ uri, mimeType, text }])
    }
  })

  it('decodes text resources with their declared charset', async () => {
    const result = await tc.client.readResource({ uri: 'resource://resAtomLatin1' })
    expect(result.contents).toEqual([
      { uri: 'resource://resAtomLatin1', mimeType: 'application/atom+xml', text: '<title>Z\u00fcrich</title>' },
    ])
  })

  it('keeps text resources that do not decode as base64 blobs', async () => {
    const result = await tc.client.readResource({ uri: 'resource://resYamlBad' })
    expect(result.contents).toEqual([
      {
        uri: 'resource://resYamlBad',
        mimeType: 'application/yaml',
        blob: Buffer.from([0x61, 0x3a, 0x20, 0xff, 0x0a]).toString('base64'),
      },
    ])
  })

  it('still reads XML DTD and entity resources as text', async () => {
    const cases = [
      ['resource://resDtd', 'application/xml-dtd', '<!ELEMENT note (#PCDATA)>'],
      ['resource://resEntity', 'application/xml-external-parsed-entity', '<note>hi</note>'],
    ] as const
    for (const [uri, mimeType, text] of cases) {
      const result = await tc.client.readResource({ uri })
      expect(result.contents).toEqual([{ uri, mimeType, text }])
    }
  })

  it('keeps SVG resources as base64 blobs', async () => {
    const result = await tc.client.readResource({ uri: 'resource://resSvg' })
    expect(result.contents).toEqual([
      {
        uri: 'resource://resSvg',
        mimeType: 'image/svg+xml',
        blob: Buffer.from('<svg/>').toString('base64'),
      },
    ])
  })

  it('reads binary resources as base64 blobs', async () => {
    const result = await tc.client.readResource({ uri: 'resource://resBin' })
    expect(result.contents).toEqual([
      {
        uri: 'resource://resBin',
        mimeType: 'application/octet-stream',
        blob: Buffer.from([1, 2, 3]).toString('base64'),
      },
    ])
  })

  it('reads resource templates with path parameters routed to the HTTP path', async () => {
    const result = await tc.client.readResource({ uri: 'resource://getItem/5' })
    expect(result.contents).toEqual([
      {
        uri: 'resource://getItem/5',
        mimeType: 'application/json',
        text: JSON.stringify({ itemId: 5 }),
      },
    ])
    expect(stub.lastRequest()).toMatchObject({ method: 'GET', path: '/items/5' })
  })
})

describe('connection failures', () => {
  it('maps connection errors to a request-error tool error', async () => {
    const mcp = createOpenAPIServer({
      spec: {
        openapi: '3.1.0',
        info: { title: 'X', version: '1' },
        paths: {
          '/x': { get: { operationId: 'getX', responses: { '200': { description: 'ok' } } } },
        },
      },
      client: { baseUrl: 'http://127.0.0.1:1', timeoutMs: 2000 },
    })
    const { client, close } = await createTestClient(mcp)
    try {
      const result = await client.callTool({ name: 'getX' })
      expect(result.isError).toBe(true)
      expect((result.content as Array<{ text: string }>)[0].text).toContain('Request error (')
    } finally {
      await close()
    }
  })
})

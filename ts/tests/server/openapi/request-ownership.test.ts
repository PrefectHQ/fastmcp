import { afterEach, describe, expect, it } from 'vitest'
import { createOpenAPIServer } from '../../../src/server/openapi'
import { createTestClient } from '../../helpers/createTestClient'

/**
 * Values the operator configured on the HTTP client, and parameters the caller
 * did not name, must not be set by a tool argument that means something else.
 */
const ok = { responses: { '200': { description: 'ok' } } }
const spec = {
  openapi: '3.1.0',
  info: { title: 'orders', version: '1' },
  servers: [{ url: 'https://orders.example.com' }],
  paths: {
    '/status': { get: { operationId: 'status', ...ok } },
    '/orders': {
      get: {
        operationId: 'listOrders',
        parameters: [
          { name: 'region', in: 'query', schema: { type: 'string' } },
          { name: 'label', in: 'query', schema: { type: 'string' } },
          {
            name: 'options',
            in: 'query',
            schema: { type: 'object', properties: { sort: { type: 'string' } } },
          },
          {
            name: 'closed',
            in: 'query',
            schema: {
              type: 'object',
              properties: { sort: { type: 'string' } },
              additionalProperties: false,
            },
          },
          {
            name: 'shared',
            in: 'query',
            schema: { type: 'object', properties: { region: { type: 'string' } } },
          },
          { name: 'filter[region]', in: 'query', schema: { type: 'string' } },
          { name: 'filter', in: 'query', style: 'deepObject', schema: { type: 'object' } },
        ],
        ...ok,
      },
    },
    '/theme': {
      get: {
        operationId: 'theme',
        parameters: [{ name: 'theme', in: 'cookie', schema: { type: 'string' } }],
        ...ok,
      },
    },
  },
}

const closers: Array<() => Promise<void>> = []
afterEach(async () => {
  await Promise.all(closers.splice(0).map((close) => close()))
})

async function call(name: string, args: Record<string, unknown>) {
  const requests: Array<{ url: string; headers: Record<string, string>; body: unknown }> = []
  const server = createOpenAPIServer({
    spec,
    client: {
      headers: { 'X-Region': 'configured', Cookie: 'account=configured; theme=light' },
      auth: { getHeaders: async () => ({ Authorization: 'Bearer configured' }) },
      fetch: (async (url: string, init: RequestInit) => {
        requests.push({ url, headers: init.headers as Record<string, string>, body: init.body })
        return Response.json({})
      }) as typeof fetch,
    },
  })
  const { client, close } = await createTestClient(server)
  closers.push(close)
  const result = await client.callTool({ name, arguments: args })
  return { result, requests }
}

describe('OpenAPI requests only carry what the caller may set', () => {
  it('drops every argument of an operation that declares no parameters', async () => {
    const { requests } = await call('status', {
      authorization__header: 'other',
      account__cookie: 'other',
      page__query: '2',
      note: 'text',
    })
    expect(requests).toEqual([
      {
        url: 'https://orders.example.com/status',
        headers: {
          'x-region': 'configured',
          cookie: 'account=configured; theme=light',
          authorization: 'Bearer configured',
        },
        body: undefined,
      },
    ])
  })

  it.each([
    ['an object for a string parameter', { region: 'eu', label: { region: 'us' } }, /does not accept one/],
    ['a key that sets a sibling parameter', { region: 'eu', options: { region: 'us' } }, /another query parameter/],
    ['a key that sets a sibling in another case', { options: { Region: 'us' } }, /another query parameter/],
    ['a bracketed key that names a sibling', { options: { '[region]': 'us' } }, /another query parameter/],
    ['a declared key that is also its own argument', { region: 'eu', shared: { region: 'us' } }, /more than one argument/],
    [
      'a deepObject key that is also its own argument',
      { 'filter[region]': 'eu', filter: { region: 'us' } },
      /more than one argument/,
    ],
    ['a key a closed schema does not name', { closed: { extra: '1' } }, /Unknown property 'extra'/],
  ])('refuses %s', async (_label, args, message) => {
    const { result, requests } = await call('listOrders', args)
    expect(result.isError).toBe(true)
    expect(JSON.stringify(result.content)).toMatch(message)
    expect(requests).toEqual([])
  })

  it('still explodes declared and free-form keys', async () => {
    const { requests } = await call('listOrders', { region: 'eu', options: { sort: 'asc', page: 2 } })
    expect(requests[0].url).toBe('https://orders.example.com/orders?region=eu&sort=asc&page=2')
  })

  it('sends a declared key when nothing else sets it', async () => {
    const { requests } = await call('listOrders', { shared: { region: 'us' } })
    expect(requests[0].url).toBe('https://orders.example.com/orders?region=us')
  })

  it('keeps configured cookies and sends a cookie value as one cookie', async () => {
    const { requests } = await call('theme', { theme: 'dark; account=other' })
    expect(requests[0].headers.cookie).toBe('account=configured; theme=dark%3B%20account=other')
  })
})

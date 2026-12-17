import { expect, test } from '@playwright/test'
import { BearerAuth, Client } from '@prefecthq/fastmcp-ts/client'
import { build } from 'esbuild'
import { once } from 'node:events'
import { createServer, type Server } from 'node:http'
import { fileURLToPath } from 'node:url'
import app from './worker.js'

const endpoint = 'http://127.0.0.1:8797/mcp'
const origin = 'http://127.0.0.1:4173'
const token = 'example-test'
const preflightHeaders = {
  Origin: origin,
  'Access-Control-Request-Method': 'POST',
  'Access-Control-Request-Headers': 'authorization,content-type,mcp-protocol-version,mcp-method,mcp-name',
}

test('validates preflights and MCP requests on the MCP route', async ({ request }) => {
  const preflight = await request.fetch(endpoint, { method: 'OPTIONS', headers: preflightHeaders })
  expect(preflight.status()).toBe(204)
  expect(preflight.headers()['access-control-allow-origin']).toBe(origin)
  expect(preflight.headers()['vary']).toMatch(/\borigin\b/i)
  expect(preflight.headers()['access-control-allow-credentials']).toBeUndefined()

  for (const unlistedOrigin of ['http://127.0.0.1:4174', 'null']) {
    for (const method of ['OPTIONS', 'POST']) {
      const denied = await request.fetch(endpoint, {
        method,
        headers: method === 'OPTIONS'
          ? { ...preflightHeaders, Origin: unlistedOrigin }
          : { Origin: unlistedOrigin, Authorization: `Bearer ${token}` },
      })
      expect(denied.status()).toBe(403)
      expect(denied.headers()['access-control-allow-origin']).toBeUndefined()
    }
  }

  // Wrangler may normalize Host at its local proxy. Check what the Worker does with it.
  for (const method of ['OPTIONS', 'POST']) {
    const response = await app.fetch(new Request(endpoint, {
      method,
      headers: { ...preflightHeaders, Host: 'unlisted.example' },
    }), { DEMO_TOKEN: token })
    expect(response.status).toBe(403)
  }

  const otherRoute = await request.fetch(new URL('/other', endpoint).href, {
    method: 'OPTIONS',
    headers: preflightHeaders,
  })
  expect(otherRoute.status()).toBe(404)
  expect(otherRoute.headers()['access-control-allow-origin']).toBeUndefined()

  const unconfigured = await app.fetch(new Request(endpoint, {
    method: 'POST',
    headers: { Host: '127.0.0.1', Origin: origin },
  }), {})
  expect(unconfigured.status).toBe(503)
  expect(unconfigured.headers.get('access-control-allow-origin')).toBe(origin)
  expect(unconfigured.headers.get('access-control-expose-headers')).toMatch(/\bretry-after\b/i)
})

let frontend: Server | undefined

test.beforeAll(async () => {
  const bundle = await build({
    entryPoints: [fileURLToPath(new URL('../../src/client/index.ts', import.meta.url))],
    format: 'esm',
    platform: 'browser',
    bundle: true,
    write: false,
  })
  // A separate HTTP origin lets Chromium send its own preflights to the Worker.
  frontend = createServer((request, response) => {
    if (request.url === '/client.js') {
      response.writeHead(200, { 'Content-Type': 'text/javascript' })
      response.end(bundle.outputFiles[0].text)
    } else {
      response.writeHead(200, { 'Content-Type': 'text/html' })
      response.end('<!doctype html><title>FastMCP CORS test</title>')
    }
  })
  const url = new URL(origin)
  await once(frontend.listen(Number(url.port), url.hostname), 'listening')
})

test.afterAll(async () => {
  const server = frontend
  if (server?.listening) {
    await new Promise<void>((resolve, reject) => server.close((error) => {
      if (error) reject(error)
      else resolve()
    }))
  }
})

for (const era of ['legacy', 'modern'] as const) {
  const versionNegotiation = { mode: era === 'legacy' ? 'legacy' as const : { pin: '2026-07-28' as const } }

  test(`calls a tool from a browser and a native ${era} client`, async ({ page }) => {
    const native = new Client(endpoint, { auth: new BearerAuth(token), versionNegotiation })
    try {
      await native.connect()
      expect(native.getProtocolEra()).toBe(era)
      expect((await native.callTool('echo', { text: 'from Node' })).structuredContent)
        .toEqual({ echoed: 'from Node' })
    } finally {
      await native.close()
    }

    await page.goto(origin)

    const result = await page.evaluate(async ({ endpoint, token, versionNegotiation }) => {
      const challenge = await fetch(endpoint, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: '{}',
      })
      const module = '/client.js'
      const { BearerAuth, Client } = await import(module) as typeof import('@prefecthq/fastmcp-ts/client')
      const client = new Client(endpoint, { auth: new BearerAuth(token), versionNegotiation })
      try {
        await client.connect()
        return {
          status: challenge.status,
          challenge: challenge.headers.get('www-authenticate'),
          era: client.getProtocolEra(),
          echo: (await client.callTool('echo', { text: 'from Chromium' })).structuredContent,
        }
      } finally {
        await client.close()
      }
    }, { endpoint, token, versionNegotiation })
    expect(result).toEqual({
      status: 401,
      challenge: 'Bearer realm="fastmcp-workers-example"',
      era,
      echo: { echoed: 'from Chromium' },
    })
  })
}

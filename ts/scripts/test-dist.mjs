/**
 * Smoke test for compiled dist artifacts.
 *
 * Run with plain `node` (no transpiler) so module resolution matches what a
 * consumer's Node.js runtime actually does. This catches ERR_MODULE_NOT_FOUND
 * errors that TypeScript compilation and Vitest (via tsx/Vite) both miss.
 *
 * Add new imports here whenever a new public export is introduced.
 */

import { Client, ClientGroup, MultiServerClient, BearerAuth, OAuth, StdioTransport } from '../dist/client.js'
import { FastMCP, createProxy, createOpenAPIServer, forwardableHeaders } from '../dist/server.js'
import { InMemoryTransport } from '@modelcontextprotocol/client'
import { Server } from '@modelcontextprotocol/server'
import { existsSync, readFileSync } from 'node:fs'
import { spawnSync } from 'node:child_process'
import { createRequire } from 'node:module'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { Readable, Writable } from 'node:stream'

const required = { Client, ClientGroup, MultiServerClient, BearerAuth, OAuth, StdioTransport, FastMCP, createProxy, createOpenAPIServer, forwardableHeaders }
const missing = Object.entries(required).filter(([, v]) => v === undefined).map(([k]) => k)

if (missing.length) {
  console.error(`✗ Missing exports: ${missing.join(', ')}`)
  process.exit(1)
}

const { version: packageVersion, peerDependenciesMeta } = JSON.parse(
  readFileSync(new URL('../package.json', import.meta.url), 'utf8'),
)

// Published types can't import a package the consumer may not have installed:
// `tsc` would fail for them unless they set skipLibCheck.
const optionalPeers = Object.keys(peerDependenciesMeta).filter((name) => peerDependenciesMeta[name].optional)
for (const file of ['server.d.ts', 'client.d.ts']) {
  const types = readFileSync(new URL(`../dist/${file}`, import.meta.url), 'utf8')
  const imported = optionalPeers.filter((name) => new RegExp(`['"]${name}(/[^'"]*)?['"]`).test(types))
  if (imported.length) throw new Error(`dist/${file} imports optional packages: ${imported.join(', ')}`)
}

const [serverTransport, clientTransport] = InMemoryTransport.createLinkedPair()
const identityServer = new Server({ name: 'identity-smoke', version: '1.0.0' })
await identityServer.connect(serverTransport)
const identityClient = await Client.connect(clientTransport, {
  versionNegotiation: { mode: 'legacy' },
})
try {
  const clientInfo = identityServer.getClientVersion()
  if (clientInfo?.name !== 'fastmcp-ts' || clientInfo.version !== packageVersion) {
    throw new Error(
      `Default client identity does not match package version: ${JSON.stringify(clientInfo)}`,
    )
  }
} finally {
  await identityClient.close()
  await identityServer.close()
}

const stdioServer = new FastMCP({ name: 'dist-stdio-smoke', version: '1.0.0' })
await stdioServer.run({ transport: 'stdio', stdin: Readable.from([]), stdout: new Writable({ write(_chunk, _encoding, callback) { callback() } }) })
await stdioServer.close()

const httpServer = new FastMCP({ name: 'dist-http-smoke', version: '1.0.0' })
await httpServer.run({ transport: 'http', host: '127.0.0.1', port: 0 })

const { host, port, path } = httpServer.address
const httpProxy = await createProxy({ type: 'http', url: `http://${host}:${port}${path}` })
await httpProxy.close()
await httpServer.close()

const backendScript = `const { FastMCP } = await import(${JSON.stringify(new URL('../dist/server.js', import.meta.url).href)})
await new FastMCP({ name: 'dist-proxy-backend', version: '1.0.0' }).run({ transport: 'stdio' })`
const stdioProxy = await createProxy({
  type: 'stdio',
  command: process.execPath,
  args: ['--input-type=module', '-e', backendScript],
})
await stdioProxy.close()

// OpenAPI generation resolves and registers from a minimal spec.
const openapiServer = createOpenAPIServer({
  spec: {
    openapi: '3.1.0',
    info: { title: 'dist-openapi-smoke', version: '1.0.0' },
    servers: [{ url: 'https://smoke.invalid' }],
    paths: {
      '/ping': { get: { operationId: 'ping', responses: { 200: { description: 'ok' } } } },
    },
  },
})
await openapiServer.run({ transport: 'stdio', stdin: Readable.from([]), stdout: new Writable({ write(_chunk, _encoding, callback) { callback() } }) })
await openapiServer.close()

// The CLI reports the MCP SDK version baked in at build time (also used in
// `inspect` manifests). It must be the installed version, not the declared
// range, wherever npm placed the package.
let installedSdkVersion
for (let dir = dirname(fileURLToPath(import.meta.url)); ; dir = dirname(dir)) {
  const candidate = join(dir, 'node_modules/@modelcontextprotocol/server/package.json')
  if (existsSync(candidate)) {
    installedSdkVersion = JSON.parse(readFileSync(candidate, 'utf8')).version
    break
  }
  if (dirname(dir) === dir) throw new Error('@modelcontextprotocol/server is not installed')
}
// `fastmcp version` writes to stderr; stdout is kept for machine output.
const versionOutput = spawnSync(process.execPath, [fileURLToPath(new URL('../dist/cli/index.cjs', import.meta.url)), 'version'], { encoding: 'utf8' }).stderr
const reportedSdkVersion = versionOutput.match(/^mcp-sdk\s+(\S+)/m)?.[1]
if (reportedSdkVersion !== installedSdkVersion) {
  throw new Error(`CLI reports MCP SDK ${reportedSdkVersion}, but ${installedSdkVersion} is installed`)
}

// A project without `"type": "module"` reaches the package through `require()`,
// so every entrypoint has to resolve that way as well as through `import`.
const require = createRequire(import.meta.url)
for (const entrypoint of ['server', 'client']) {
  require(`@prefecthq/fastmcp-ts/${entrypoint}`)
  await import(`@prefecthq/fastmcp-ts/${entrypoint}`)
}

console.log('✓ dist exports, run transports, and proxy transports resolve')

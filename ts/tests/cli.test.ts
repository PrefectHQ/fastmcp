import { once } from 'node:events'
import { createServer, type AddressInfo } from 'node:net'
import { describe, it, expect, beforeAll, afterAll, vi } from 'vitest'
import { execa, type ResultPromise } from 'execa'
import { mkdtemp, mkdir, writeFile, rm, readFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import yaml from 'yaml'
import {
  ProtocolError,
  MissingRequiredClientCapabilityError,
  UnsupportedProtocolVersionError,
} from '@modelcontextprotocol/client'
import { runCli } from './helpers/cli.js'
import { formatError } from '../src/cli/utils/error.js'

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

async function withTempDir<T>(fn: (dir: string) => Promise<T>): Promise<T> {
  const tmp = await mkdtemp(join(tmpdir(), 'fastmcp-test-'))
  try {
    return await fn(tmp)
  } finally {
    await rm(tmp, { recursive: true, force: true })
  }
}

// Path to the built simple-server fixture
const SIMPLE_SERVER = resolve(import.meta.dirname, 'fixtures/simple-server.mjs')
const COMMONJS_PROJECT_SERVER = resolve(import.meta.dirname, 'fixtures/commonjs-project/server.ts')
const ERROR_SERVER = resolve(import.meta.dirname, 'fixtures/error-server.mjs')
const EMPTY_SERVER = resolve(import.meta.dirname, 'fixtures/empty-server.mjs')
const HTTP_SERVER = resolve(import.meta.dirname, 'fixtures/http-server.mjs')
const FASTMCP_HTTP_SERVER = resolve(import.meta.dirname, 'fixtures/fastmcp-http-server.ts')
const AUTH_HTTP_SERVER = resolve(import.meta.dirname, 'fixtures/auth-http-server.ts')
const ENV_SERVER = resolve(import.meta.dirname, 'fixtures/env-server.mjs')
const ENTRYPOINT_NAMED_SERVER = resolve(import.meta.dirname, 'fixtures/entrypoint-named-server.ts')
const ENTRYPOINT_DEFAULT_SERVER = resolve(import.meta.dirname, 'fixtures/entrypoint-default-server.ts')
const ENTRYPOINT_FACTORY_SERVER = resolve(import.meta.dirname, 'fixtures/entrypoint-factory-server.ts')
const ENTRYPOINT_ALREADY_RUNNING_SERVER = resolve(import.meta.dirname, 'fixtures/entrypoint-already-running-server.ts')
const ENTRYPOINT_INVALID_EXPORT = resolve(import.meta.dirname, 'fixtures/entrypoint-invalid-export.ts')
const ENTRYPOINT_AUTODETECT_SKIP = resolve(import.meta.dirname, 'fixtures/entrypoint-autodetect-skip-fixture.ts')
const KILLED_SERVER = resolve(import.meta.dirname, 'fixtures/killed-server.ts')
const SLOW_SHUTDOWN_SERVER = resolve(import.meta.dirname, 'fixtures/slow-shutdown-server.ts')
const MANIFEST_SERVER = resolve(import.meta.dirname, 'fixtures/manifest-server.ts')

// Claude Desktop's config directory is OS-specific (mirrors the branching in
// src/cli/utils/config-paths.ts). Resolve it relative to HOME on the current
// platform rather than hardcoding the macOS location, so these tests pass on
// Linux and Windows CI as well as macOS.
const CLAUDE_DESKTOP_DIR =
  process.platform === 'darwin'
    ? ['Library', 'Application Support', 'Claude']
    : process.platform === 'win32'
      ? ['AppData', 'Roaming', 'Claude']
      : ['.config', 'Claude']

/** Spawn an HTTP fixture and resolve with the actual bound port once it prints "listening on". */
function waitForPort(subprocess: ResultPromise): Promise<number> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(
      () => reject(new Error('HTTP server did not report port within 7 s')),
      7_000,
    )
    let buf = ''
    subprocess.stderr!.on('data', (chunk: Buffer) => {
      buf += chunk.toString()
      const m = buf.match(/listening on http:\/\/[^:]+:(\d+)/)
      if (m) { clearTimeout(timer); resolve(parseInt(m[1], 10)) }
    })
    subprocess.nodeChildProcess.on('exit', () => {
      clearTimeout(timer)
      reject(new Error('HTTP server exited before reporting port'))
    })
  })
}

// ---------------------------------------------------------------------------
// version
// ---------------------------------------------------------------------------

describe.sequential('CLI — version', () => {
  it('prints fastmcp, mcp-sdk, node version, and platform info', async () => {
    const { exitCode, stderr } = await runCli(['version'])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/fastmcp/)
    expect(stderr).toMatch(/mcp-sdk/)
    expect(stderr).toMatch(/node/)
    expect(stderr).toMatch(/platform/)
  })

  it('--json outputs machine-readable JSON with the same fields', async () => {
    const { exitCode, stdout } = await runCli(['version', '--json'])
    expect(exitCode).toBe(0)
    const data = JSON.parse(stdout)
    expect(data).toHaveProperty('fastmcp')
    expect(data).toHaveProperty('mcp-sdk')
    expect(data).toHaveProperty('node')
    expect(data).toHaveProperty('platform')
  })

  it('--version flag reports the version from package.json', async () => {
    const { version } = JSON.parse(
      await readFile(resolve(import.meta.dirname, '../package.json'), 'utf8'),
    ) as { version: string }
    const { exitCode, stdout, stderr } = await runCli(['--version'])
    expect(exitCode).toBe(0)
    expect(stdout + stderr).toContain(version)
  })
})

// ---------------------------------------------------------------------------
// inspect
// ---------------------------------------------------------------------------

describe.sequential('CLI — inspect', () => {
  it('lists tools with their names and descriptions', async () => {
    const { exitCode, stderr } = await runCli(['inspect', '--file', SIMPLE_SERVER])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
    expect(stderr).toMatch(/add/)
    expect(stderr).toMatch(/Tools/)
  })

  it('lists resources with their URIs', async () => {
    const { exitCode, stderr } = await runCli(['inspect', '--file', SIMPLE_SERVER])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/memo:\/\/greeting/)
    expect(stderr).toMatch(/Resources/)
  })

  it('lists prompts with their names', async () => {
    const { exitCode, stderr } = await runCli(['inspect', '--file', SIMPLE_SERVER])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/greet/)
    expect(stderr).toMatch(/Prompts/)
  })

  it('--json outputs tools, resources, and prompts as machine-readable JSON', async () => {
    const { exitCode, stdout } = await runCli(['--quiet', 'inspect', '--file', SIMPLE_SERVER, '--json'])
    expect(exitCode).toBe(0)
    const data = JSON.parse(stdout)
    expect(Array.isArray(data.tools)).toBe(true)
    expect(data.tools.map((t: { name: string }) => t.name)).toContain('echo')
    expect(Array.isArray(data.resources)).toBe(true)
    expect(data.resources[0].uri).toBe('memo://greeting')
    expect(Array.isArray(data.prompts)).toBe(true)
    expect(data.prompts[0].name).toBe('greet')
  })

  it('exits non-zero with an error message when the file does not exist', async () => {
    const { exitCode, stderr } = await runCli(['inspect', '--file', 'nonexistent-file.ts'])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/not found|File not found/i)
  })

  it('--command lists tools from a stdio server', async () => {
    const { exitCode, stderr } = await runCli([
      'inspect', '--command', `node ${SIMPLE_SERVER}`,
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
    expect(stderr).toMatch(/Tools/)
    expect(stderr).toMatch(/Resources/)
    expect(stderr).toMatch(/Prompts/)
  })

  it('--url lists tools, resources, and prompts from an HTTP server', async () => {
    const subprocess = execa('node', [HTTP_SERVER], {
      reject: false,
      timeout: 15_000,
      env: { ...process.env, MCP_TRANSPORT: 'http', MCP_PORT: '0' },
    })

    const port = await waitForPort(subprocess)

    const { exitCode, stderr } = await runCli([
      'inspect', '--url', `http://localhost:${port}/mcp`,
    ])

    subprocess.kill()
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
    expect(stderr).toMatch(/Tools/)
    expect(stderr).toMatch(/Resources/)
    expect(stderr).toMatch(/Prompts/)
  })

  it('exits non-zero with an error when no connection flag is given', async () => {
    const { exitCode, stderr } = await runCli(['inspect'])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/--url|--command|--file/i)
  })
})

// ---------------------------------------------------------------------------
// inspect --format fastmcp (Python-compatible manifest)
// ---------------------------------------------------------------------------

describe.sequential('CLI — inspect --format fastmcp', () => {
  it('emits the Python fastmcp manifest: snake_case keys and the Python field set', async () => {
    const { exitCode, stdout } = await runCli(
      ['--quiet', 'inspect', '--file', MANIFEST_SERVER, '--format', 'fastmcp'],
      { timeout: 25_000 },
    )
    expect(exitCode).toBe(0)
    const data = JSON.parse(stdout)

    // Top-level structure, in Python's field order.
    expect(Object.keys(data)).toEqual([
      'server', 'environment', 'tools', 'prompts', 'resources', 'templates',
    ])

    // server — matches Python's `server` section field-for-field.
    expect(Object.keys(data.server)).toEqual([
      'name', 'instructions', 'version', 'website_url', 'icons', 'generation', 'capabilities',
    ])
    expect(data.server.name).toBe('manifest-fixture')
    expect(data.server.version).toBe('2.3.4')
    expect(data.server.instructions).toBeNull()
    expect(data.server.website_url).toBeNull()
    expect(data.server.icons).toBeNull()
    expect(data.server.generation).toBe(2) // --file entrypoint is a FastMCP server
    expect(data.server.capabilities.tools).toEqual({ listChanged: true })

    // environment — versions of the generating CLI, like Python's section.
    const { version } = JSON.parse(
      await readFile(resolve(import.meta.dirname, '../package.json'), 'utf8'),
    ) as { version: string }
    expect(data.environment.fastmcp).toBe(version)
    expect(typeof data.environment.mcp).toBe('string')
    expect(data.environment.mcp.length).toBeGreaterThan(0)

    // tools — Python ToolInfo field set, snake_case, `{prefix}:{name}@` keys.
    const toolFields = [
      'key', 'name', 'description', 'input_schema', 'output_schema',
      'annotations', 'tags', 'title', 'icons', 'meta',
    ]
    const echo = data.tools.find((t: { name: string }) => t.name === 'echo')
    expect(Object.keys(echo)).toEqual(toolFields)
    expect(echo.key).toBe('tool:echo@')
    expect(echo.title).toBe('Echo')
    expect(echo.input_schema.type).toBe('object')
    expect(echo.input_schema.properties.message).toBeDefined()
    expect(echo.output_schema).toBeNull()
    expect(echo.tags).toBeNull()

    const add = data.tools.find((t: { name: string }) => t.name === 'add')
    expect(add.output_schema.properties.sum).toEqual({ type: 'number' })
    expect(add.title).toBeNull()

    // prompts — arguments in Python's {name, description, required} shape.
    expect(Object.keys(data.prompts[0])).toEqual([
      'key', 'name', 'description', 'arguments', 'tags', 'title', 'icons', 'meta',
    ])
    expect(data.prompts[0].key).toBe('prompt:greet@')
    expect(data.prompts[0].arguments).toEqual([
      { name: 'name', description: 'Who to greet', required: true },
      { name: 'tone', description: null, required: null },
    ])

    // resources — URI-keyed, mime_type snake_cased, annotations passed through.
    expect(Object.keys(data.resources[0])).toEqual([
      'key', 'uri', 'name', 'description', 'mime_type', 'annotations',
      'tags', 'title', 'icons', 'meta',
    ])
    expect(data.resources[0].key).toBe('resource:memo://greeting@')
    expect(data.resources[0].mime_type).toBe('text/plain')
    expect(data.resources[0].annotations).toEqual({ audience: ['user'], priority: 0.5 })

    // templates — listed (unlike the default output), Python TemplateInfo shape.
    expect(Object.keys(data.templates[0])).toEqual([
      'key', 'uri_template', 'name', 'description', 'mime_type', 'parameters',
      'annotations', 'tags', 'title', 'icons', 'meta',
    ])
    expect(data.templates[0].key).toBe('template:user://{id}@')
    expect(data.templates[0].uri_template).toBe('user://{id}')
    expect(data.templates[0].parameters).toBeNull()
    expect(data.templates[0].mime_type).toBeNull()

    // No camelCase leaks anywhere in the manifest.
    expect(stdout).not.toMatch(/"inputSchema"|"outputSchema"|"mimeType"|"uriTemplate"|"websiteUrl"/)
  }, 30_000)

  it('implies JSON output without --json and matches the --json variant', async () => {
    const bare = await runCli(['--quiet', 'inspect', '--file', SIMPLE_SERVER, '--format', 'fastmcp'])
    expect(bare.exitCode).toBe(0)
    const withJson = await runCli(['--quiet', 'inspect', '--file', SIMPLE_SERVER, '--format', 'fastmcp', '--json'])
    expect(withJson.exitCode).toBe(0)
    expect(JSON.parse(bare.stdout)).toEqual(JSON.parse(withJson.stdout))

    const data = JSON.parse(bare.stdout)
    expect(data.server.name).toBe('test-server')
    expect(data.server.version).toBe('1.0.0')
    // A generic SDK server over --file still yields the full field set.
    expect(data.tools.map((t: { key: string }) => t.key)).toContain('tool:echo@')
  })

  it('the manifest is era-invariant except negotiated capabilities: default (auto → modern) vs --legacy', async () => {
    // Regression guard for the auto-negotiation default: the fastmcp manifest
    // must not depend on which era the inspection connection negotiated. The
    // default probes and lands modern (FastMCP servers are dual-era); --legacy
    // skips the probe and runs the 2025 handshake.
    //
    // One justified difference exists, asserted explicitly below: the legacy
    // initialize result advertises `resources.subscribe: true`, while the
    // modern discover result does not — the 2026-07-28 era removes the
    // resources/subscribe RPC in favor of a subscriptions/listen stream, so
    // the flag is a per-era negotiated capability, not server metadata.
    // Everything else must match field-for-field.
    const auto = await runCli(
      ['--quiet', 'inspect', '--file', MANIFEST_SERVER, '--format', 'fastmcp'],
      { timeout: 25_000 },
    )
    expect(auto.exitCode).toBe(0)
    const legacy = await runCli(
      ['--quiet', 'inspect', '--file', MANIFEST_SERVER, '--format', 'fastmcp', '--legacy'],
      { timeout: 25_000 },
    )
    expect(legacy.exitCode).toBe(0)

    const autoData = JSON.parse(auto.stdout)
    const legacyData = JSON.parse(legacy.stdout)

    // resources.subscribe is advertised on both eras (#88): on legacy it gates
    // the resources/subscribe RPC, on modern the subscriptions/listen filter —
    // so the manifest is now era-invariant here too. Asserted exactly.
    expect(legacyData.server.capabilities.resources).toEqual({ listChanged: true, subscribe: true })
    expect(autoData.server.capabilities.resources).toEqual({ listChanged: true, subscribe: true })

    // Field-for-field equality everywhere else.
    delete autoData.server.capabilities.resources
    delete legacyData.server.capabilities.resources
    expect(autoData).toEqual(legacyData)
  }, 60_000)

  it('rejects an unknown --format value', async () => {
    const { exitCode, stderr } = await runCli(['inspect', '--file', SIMPLE_SERVER, '--format', 'yaml'])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/Unknown format "yaml"/)
    expect(stderr).toMatch(/fastmcp/)
  })

  it('leaves the default --json output unchanged (camelCase, no manifest sections)', async () => {
    const { exitCode, stdout } = await runCli(['--quiet', 'inspect', '--file', SIMPLE_SERVER, '--json'])
    expect(exitCode).toBe(0)
    const data = JSON.parse(stdout)
    expect(Object.keys(data)).toEqual(['tools', 'resources', 'prompts'])
    expect(data.tools[0].inputSchema).toBeDefined()
    expect(stdout).not.toMatch(/"input_schema"|"server"|"environment"|"templates"/)
  })
})

// ---------------------------------------------------------------------------
// list
// ---------------------------------------------------------------------------

describe.sequential('CLI — list', () => {
  it('prints tool names and descriptions when connecting via --command', async () => {
    const { exitCode, stderr } = await runCli([
      'list',
      '--command', `node ${SIMPLE_SERVER}`,
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
    expect(stderr).toMatch(/add/)
  })

  it('--resources includes resource entries in the output', async () => {
    const { exitCode, stderr } = await runCli([
      'list',
      '--command', `node ${SIMPLE_SERVER}`,
      '--resources',
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/memo:\/\/greeting/)
    expect(stderr).toMatch(/Resources/)
  })

  it('--prompts includes prompt entries in the output', async () => {
    const { exitCode, stderr } = await runCli([
      'list',
      '--command', `node ${SIMPLE_SERVER}`,
      '--prompts',
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/greet/)
    expect(stderr).toMatch(/Prompts/)
  })

  it('--json outputs the full tool/resource/prompt list as machine-readable JSON', async () => {
    const { exitCode, stdout } = await runCli([
      '--quiet', 'list',
      '--command', `node ${SIMPLE_SERVER}`,
      '--resources',
      '--prompts',
      '--json',
    ])
    expect(exitCode).toBe(0)
    const data = JSON.parse(stdout)
    expect(Array.isArray(data.tools)).toBe(true)
    expect(data.tools.map((t: { name: string }) => t.name)).toContain('echo')
    expect(Array.isArray(data.resources)).toBe(true)
    expect(Array.isArray(data.prompts)).toBe(true)
  })

  it('--input-schema prints the JSON input schema for each tool', async () => {
    const { exitCode, stderr } = await runCli([
      'list',
      '--command', `node ${SIMPLE_SERVER}`,
      '--input-schema',
    ])
    expect(exitCode).toBe(0)
    // Schema for `echo` includes a `message` string property
    expect(stderr).toMatch(/message/)
    // Schema for `add` includes `a` and `b` number properties
    expect(stderr).toMatch(/\ba\b/)
    expect(stderr).toMatch(/\bb\b/)
  })

  it('exits non-zero with an error when the server is unreachable', async () => {
    const { exitCode, stderr } = await runCli(['list', '--url', 'http://127.0.0.1:19999/mcp'])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/refused|unreachable|failed/i)
  })

  it('--file lists tools from an in-process server file', async () => {
    const { exitCode, stderr } = await runCli(['list', '--file', SIMPLE_SERVER])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
    expect(stderr).toMatch(/add/)
  })

  it('--file --json outputs tools as machine-readable JSON', async () => {
    const { exitCode, stdout } = await runCli(['--quiet', 'list', '--file', SIMPLE_SERVER, '--json'])
    expect(exitCode).toBe(0)
    const data = JSON.parse(stdout)
    expect(Array.isArray(data.tools)).toBe(true)
    expect(data.tools.map((t: { name: string }) => t.name)).toContain('echo')
  })
})

// ---------------------------------------------------------------------------
// call
// ---------------------------------------------------------------------------

describe.sequential('CLI — call prompt arguments', () => {
  function call(target: string, ...args: string[]) {
    return withTempDir(async (dir) => {
      const file = join(dir, 'app.mjs')
      const server = new URL('../dist/server.js', import.meta.url).href
      await writeFile(file, `
        import { FastMCP } from '${server}'
        export const app = new FastMCP({ name: 'tickets' })
        const echo = ({ id }) => typeof id + ':' + id
        app.prompt({ name: 'ticket', arguments: [{ name: 'id', required: true }] }, echo)
        app.prompt({ name: 'echo' }, () => 'prompt')
        app.tool({ name: 'echo', inputSchema: { type: 'object', properties: { id: {} } } }, echo)
      `)
      return runCli(['call', target, ...args, '--file', file, '--export', 'app', '--json'])
    })
  }

  it.each([
    [['id=42'], '42'],
    [['id=42', '--legacy'], '42'],
    [['id=42', '--pin', '2026-07-28'], '42'],
    [['id=false'], 'false'],
    [['id=9007199254740993'], '9007199254740993'],
    [['id=a=b'], 'a=b'],
    [['id="42"'], '42'],
    [['id=ignored', '--input-json', '{"id":"42"}'], '42'],
  ] as const)('passes %j to the prompt as text', async (args, expected) => {
    const { exitCode, stdout, stderr } = await call('ticket', ...args)
    expect(exitCode, stderr).toBe(0)
    expect(JSON.parse(stdout).messages[0].content.text).toBe(`string:${expected}`)
  })

  it('rejects a non-string prompt argument in --input-json', async () => {
    const { exitCode, stderr } = await call('ticket', '--input-json', '{"id":42}')
    expect(exitCode).toBe(3)
    expect(stderr).toMatch(/expected string/i)
  })

  it('keeps numeric input for a tool that shares a name with a prompt', async () => {
    const { exitCode, stdout, stderr } = await call('echo', 'id=42')
    expect(exitCode, stderr).toBe(0)
    expect(JSON.parse(stdout).content[0].text).toBe('number:42')
  })
})

describe.sequential('CLI — call', () => {
  it('invokes the named tool and prints a text result', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'echo',
      '--command', `node ${SIMPLE_SERVER}`,
      'message=hello',
    ])
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/hello/)
  })

  it('coerces numeric string values to numbers for number-typed fields', async () => {
    const { exitCode, stdout } = await runCli([
      '--quiet', 'call', 'add',
      '--command', `node ${SIMPLE_SERVER}`,
      'a=4', 'b=6',
    ])
    expect(exitCode).toBe(0)
    // The add tool returns { sum: 10 } — rendered as JSON via log.raw
    const data = JSON.parse(stdout)
    expect(data.sum).toBe(10)
  })

  it('coerces a number-looking value to string when the schema declares string type', async () => {
    // message=42 would JSON.parse to the number 42; schema says string → must coerce back
    const { exitCode, stdout } = await runCli([
      'call', 'echo',
      '--command', `node ${SIMPLE_SERVER}`,
      'message=42',
    ])
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/42/)
  })

  it('does not include --file or --auth values as kv args', async () => {
    // Before fix, args.file value ("server.ts") and args.auth value ("any-token") leaked
    // into the parsed kv set; they should be excluded from tool input.
    const { exitCode, stdout } = await runCli([
      'call', 'echo',
      '--file', FASTMCP_HTTP_SERVER,
      '--auth', 'any-token',
      'message=hello',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/hello/)
  })

  it('--input-json accepts a JSON object as the argument set', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'echo',
      '--command', `node ${SIMPLE_SERVER}`,
      '--input-json', JSON.stringify({ message: 'from-json' }),
    ])
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/from-json/)
  })

  it('--input-json preserves values whose type is explicitly allowed alongside string', async () => {
    const server = resolve(import.meta.dirname, 'fixtures/type-list-server.mjs')
    const input = {
      label: null, options: { k: 1 }, items: [1, 2], count: 42, active: false, amount: 1.5, code: '007',
    }
    const { exitCode, stdout } = await runCli([
      '--quiet', 'call', 'echo', '--command', `node ${server}`,
      '--input-json', JSON.stringify(input),
    ])
    expect(exitCode).toBe(0)
    expect(JSON.parse(stdout)).toEqual(input)
  })

  it('still coerces input when its type is absent from the declared types', async () => {
    const server = resolve(import.meta.dirname, 'fixtures/type-list-server.mjs')
    const args = ['--quiet', 'call', 'echo', '--command', `node ${server}`]
    const json = await runCli([...args, '--input-json', '{"count":1.5,"single":"42"}'])
    expect(json.exitCode).toBe(0)
    expect(JSON.parse(json.stdout)).toEqual({ count: '1.5', single: 42 })

    const kv = await runCli([...args, 'count=1.5', 'label=null'])
    expect(kv.exitCode).toBe(0)
    expect(JSON.parse(kv.stdout)).toEqual({ count: '1.5', label: 'null' })
  })

  it('--input-json takes precedence when both --input-json and key=value args are present', async () => {
    const { exitCode, stdout } = await runCli([
      '--quiet', 'call', 'echo',
      '--command', `node ${SIMPLE_SERVER}`,
      '--input-json', JSON.stringify({ message: 'from-json' }),
      'message=ignored',
    ])
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/from-json/)
  })

  it('reads a resource by URI and prints its content', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'memo://greeting',
      '--command', `node ${SIMPLE_SERVER}`,
    ])
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/Hello from resource/)
  })

  it('reads a concrete URI served by a resource template', async () => {
    await withTempDir(async (dir) => {
      const file = join(dir, 'app.mjs')
      const server = new URL('../dist/server.js', import.meta.url).href
      await writeFile(file, `
        import { FastMCP } from '${server}'
        export const app = new FastMCP({ name: 'reports', version: '1' })
        app.resource({ name: 'user', uri: 'user://{id}' }, ({ id }) => 'User ' + id)
      `)
      const { exitCode, stdout, stderr } = await runCli([
        'call', 'user://42',
        '--file', file, '--export', 'app',
      ])
      expect(exitCode, stderr).toBe(0)
      expect(stdout).toMatch(/User 42/)
    })
  })

  it('prefers a tool, exact resource, or prompt over a template match', async () => {
    await withTempDir(async (dir) => {
      const file = join(dir, 'app.mjs')
      const server = new URL('../dist/server.js', import.meta.url).href
      await writeFile(file, `
        import { FastMCP } from '${server}'
        export const app = new FastMCP({ name: 'reports', version: '1' })
        app.resource({ name: 'user', uri: 'user://{id}' }, ({ id }) => 'Template ' + id)
        app.resource({ name: 'exact', uri: 'user://42' }, () => 'Exact resource')
        app.tool({ name: 'user://7', description: 'tool' }, () => 'Tool result')
        app.prompt({ name: 'user://8', description: 'prompt' }, () => 'Prompt result')
      `)
      const base = ['call', '--file', file, '--export', 'app']

      const exact = await runCli([...base, 'user://42'])
      expect(exact.exitCode, exact.stderr).toBe(0)
      expect(exact.stdout).toMatch(/Exact resource/)

      const tool = await runCli([...base, 'user://7'])
      expect(tool.exitCode, tool.stderr).toBe(0)
      expect(tool.stdout).toMatch(/Tool result/)

      const prompt = await runCli([...base, 'user://8'])
      expect(prompt.exitCode, prompt.stderr).toBe(0)
      expect(prompt.stdout).toMatch(/Prompt result/)
    })
  })

  it('gets a prompt by name and prints rendered messages', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'greet',
      '--command', `node ${SIMPLE_SERVER}`,
    ])
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/Hello from prompt/)
  })

  it('suggests the closest match when the tool name is not found', async () => {
    const { exitCode, stderr } = await runCli([
      'call', 'ech',
      '--command', `node ${SIMPLE_SERVER}`,
    ])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/Did you mean/)
    expect(stderr).toMatch(/echo/)
  })

  it('--json outputs the raw tool result as machine-readable JSON', async () => {
    const { exitCode, stdout } = await runCli([
      '--quiet', 'call', 'echo',
      '--command', `node ${SIMPLE_SERVER}`,
      '--json',
      'message=test',
    ])
    expect(exitCode).toBe(0)
    const data = JSON.parse(stdout)
    expect(Array.isArray(data.content)).toBe(true)
  })

  it('exits non-zero when the server returns a tool error', async () => {
    const { exitCode, stderr } = await runCli([
      'call', 'always-fails',
      '--command', `node ${ERROR_SERVER}`,
    ])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/error|failed/i)
  })

  it('--command: spawned server inherits the parent process environment (PATH not stripped)', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'echo_env',
      '--command', `node ${ENV_SERVER}`,
      'name=PATH',
    ])
    expect(exitCode).toBe(0)
    // PATH must be non-empty for the child process to have resolved `node`
    expect(stdout.trim()).not.toBe('')
  })

  it('--file: spawned in-process server inherits the parent process environment', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'echo_env',
      '--file', ENV_SERVER,
      'name=PATH',
    ])
    expect(exitCode).toBe(0)
    expect(stdout.trim()).not.toBe('')
  })
})

// ---------------------------------------------------------------------------
// discover
// ---------------------------------------------------------------------------

describe.sequential('CLI — discover', () => {
  it('finds MCP servers in a local mcp.json file', async () => {
    await withTempDir(async (dir) => {
      await writeFile(
        join(dir, 'mcp.json'),
        JSON.stringify({ mcpServers: { 'my-tool': { command: 'node server.js' } } }),
      )
      const { exitCode, stderr } = await runCli(['discover'], {
        cwd: dir,
        env: { ...process.env, HOME: dir },
      })
      expect(exitCode).toBe(0)
      expect(stderr).toMatch(/my-tool/)
      expect(stderr).toMatch(/stdio/)
    })
  })

  it('finds MCP servers in a Claude Code config file', async () => {
    await withTempDir(async (dir) => {
      await writeFile(
        join(dir, '.claude.json'),
        JSON.stringify({ mcpServers: { 'claude-tool': { command: 'node c.js' } } }),
      )
      const { exitCode, stderr } = await runCli(['discover'], {
        cwd: dir,
        env: { ...process.env, HOME: dir },
      })
      expect(exitCode).toBe(0)
      expect(stderr).toMatch(/claude-tool/)
    })
  })

  it('finds MCP servers in a Cursor config file', async () => {
    await withTempDir(async (dir) => {
      await mkdir(join(dir, '.cursor'), { recursive: true })
      await writeFile(
        join(dir, '.cursor', 'mcp.json'),
        JSON.stringify({ mcpServers: { 'cursor-tool': { command: 'node cursor.js' } } }),
      )
      const { exitCode, stderr } = await runCli(['discover'], {
        cwd: dir,
        env: { ...process.env, HOME: dir },
      })
      expect(exitCode).toBe(0)
      expect(stderr).toMatch(/cursor-tool/)
    })
  })

  it('finds MCP servers in a Claude Desktop config file', async () => {
    await withTempDir(async (dir) => {
      const configDir = join(dir, ...CLAUDE_DESKTOP_DIR)
      await mkdir(configDir, { recursive: true })
      await writeFile(
        join(configDir, 'claude_desktop_config.json'),
        JSON.stringify({ mcpServers: { 'desktop-tool': { command: 'node d.js' } } }),
      )
      const { exitCode, stderr } = await runCli(['discover'], {
        cwd: dir,
        env: { ...process.env, HOME: dir },
      })
      expect(exitCode).toBe(0)
      expect(stderr).toMatch(/desktop-tool/)
    })
  })

  it('finds MCP servers in a Gemini config file', async () => {
    await withTempDir(async (dir) => {
      await mkdir(join(dir, '.gemini'), { recursive: true })
      await writeFile(
        join(dir, '.gemini', 'settings.json'),
        JSON.stringify({ mcpServers: { 'gemini-tool': { command: 'node g.js' } } }),
      )
      const { exitCode, stderr } = await runCli(['discover'], {
        cwd: dir,
        env: { ...process.env, HOME: dir },
      })
      expect(exitCode).toBe(0)
      expect(stderr).toMatch(/gemini-tool/)
    })
  })

  it('finds MCP servers in a Goose config file', async () => {
    await withTempDir(async (dir) => {
      await mkdir(join(dir, '.config', 'goose'), { recursive: true })
      await writeFile(
        join(dir, '.config', 'goose', 'config.yaml'),
        yaml.stringify({ extensions: { 'goose-tool': { cmd: 'node goose.js', enabled: true, type: 'stdio' } } }),
      )
      const { exitCode, stderr } = await runCli(['discover'], {
        cwd: dir,
        env: { ...process.env, HOME: dir },
      })
      expect(exitCode).toBe(0)
      expect(stderr).toMatch(/goose-tool/)
    })
  })

  it('--source filters results to only the specified config source', async () => {
    await withTempDir(async (dir) => {
      await writeFile(
        join(dir, '.claude.json'),
        JSON.stringify({ mcpServers: { 'claude-only': { command: 'node c.js' } } }),
      )
      await writeFile(
        join(dir, 'mcp.json'),
        JSON.stringify({ mcpServers: { 'local-only': { command: 'node l.js' } } }),
      )
      const { exitCode, stderr } = await runCli(['discover', '--source', 'claude-code'], {
        cwd: dir,
        env: { ...process.env, HOME: dir },
      })
      expect(exitCode).toBe(0)
      expect(stderr).toMatch(/claude-only/)
      expect(stderr).not.toMatch(/local-only/)
    })
  })

  it('--json outputs all discovered servers as machine-readable JSON', async () => {
    await withTempDir(async (dir) => {
      await writeFile(
        join(dir, 'mcp.json'),
        JSON.stringify({ mcpServers: { 'json-tool': { command: 'node j.js' } } }),
      )
      const { exitCode, stdout } = await runCli(['discover', '--json'], {
        cwd: dir,
        env: { ...process.env, HOME: dir },
      })
      expect(exitCode).toBe(0)
      const data = JSON.parse(stdout)
      expect(Array.isArray(data)).toBe(true)
      expect(data.some((s: { name: string }) => s.name === 'json-tool')).toBe(true)
    })
  })

  it('shows an empty state when no known config files exist', async () => {
    await withTempDir(async (dir) => {
      const { exitCode, stderr } = await runCli(['discover'], {
        cwd: dir,
        env: { ...process.env, HOME: dir },
      })
      expect(exitCode).toBe(0)
      expect(stderr).toMatch(/No MCP servers/i)
    })
  })
})

// ---------------------------------------------------------------------------
// install mcp-json
// ---------------------------------------------------------------------------

describe.sequential('CLI — install mcp-json', () => {
  it('creates a new mcp.json and writes the server entry', async () => {
    await withTempDir(async (dir) => {
      const { exitCode } = await runCli(
        ['install', 'mcp-json', 'my-server', 'node server.js'],
        { cwd: dir },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(await readFile(join(dir, 'mcp.json'), 'utf8'))
      expect(config.mcpServers['my-server'].command).toBe('node server.js')
    })
  })

  it('adds to an existing mcp.json without removing other entries', async () => {
    await withTempDir(async (dir) => {
      await writeFile(
        join(dir, 'mcp.json'),
        JSON.stringify({ mcpServers: { existing: { command: 'node existing.js' } } }),
      )
      const { exitCode } = await runCli(
        ['install', 'mcp-json', 'new-server', 'node new.js', '--force'],
        { cwd: dir },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(await readFile(join(dir, 'mcp.json'), 'utf8'))
      expect(config.mcpServers['existing']).toBeDefined()
      expect(config.mcpServers['new-server'].command).toBe('node new.js')
    })
  })

  it('--force overwrites an existing entry without prompting', async () => {
    await withTempDir(async (dir) => {
      await writeFile(
        join(dir, 'mcp.json'),
        JSON.stringify({ mcpServers: { 'my-server': { command: 'node old.js' } } }),
      )
      const { exitCode } = await runCli(
        ['install', 'mcp-json', 'my-server', 'node new.js', '--force'],
        { cwd: dir },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(await readFile(join(dir, 'mcp.json'), 'utf8'))
      expect(config.mcpServers['my-server'].command).toBe('node new.js')
    })
  })

  it('--args are stored correctly in the installed config', async () => {
    await withTempDir(async (dir) => {
      const { exitCode } = await runCli(
        ['install', 'mcp-json', 'my-server', 'node server.js', '--args', '--debug --port 8080'],
        { cwd: dir },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(await readFile(join(dir, 'mcp.json'), 'utf8'))
      expect(config.mcpServers['my-server'].args).toEqual(['--debug', '--port', '8080'])
    })
  })

  it('--env variables are stored correctly in the installed config', async () => {
    await withTempDir(async (dir) => {
      const { exitCode } = await runCli(
        ['install', 'mcp-json', 'my-server', 'node server.js', '--env', 'API_KEY=secret,DEBUG=true'],
        { cwd: dir },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(await readFile(join(dir, 'mcp.json'), 'utf8'))
      expect(config.mcpServers['my-server'].env).toEqual({ API_KEY: 'secret', DEBUG: 'true' })
    })
  })

  it('exits non-zero when entry already exists and --force is not set (non-TTY)', async () => {
    await withTempDir(async (dir) => {
      await writeFile(
        join(dir, 'mcp.json'),
        JSON.stringify({ mcpServers: { 'my-server': { command: 'node old.js' } } }),
      )
      const { exitCode, stderr } = await runCli(
        ['install', 'mcp-json', 'my-server', 'node new.js'],
        { cwd: dir, env: { ...process.env, CI: 'true' } },
      )
      expect(exitCode).not.toBe(0)
      expect(stderr).toMatch(/already exists|Use --force/i)
    })
  })
})

// ---------------------------------------------------------------------------
// install claude-code
// ---------------------------------------------------------------------------

describe.sequential('CLI — install claude-code', () => {
  it('writes the server entry to the Claude Code config file', async () => {
    await withTempDir(async (dir) => {
      const { exitCode } = await runCli(
        ['install', 'claude-code', 'my-server', 'node server.js'],
        { env: { ...process.env, HOME: dir } },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(await readFile(join(dir, '.claude.json'), 'utf8'))
      expect(config.mcpServers['my-server'].command).toBe('node server.js')
    })
  })

  it('--force overwrites a pre-existing entry', async () => {
    await withTempDir(async (dir) => {
      await writeFile(
        join(dir, '.claude.json'),
        JSON.stringify({ mcpServers: { 'my-server': { command: 'node old.js' } } }),
      )
      const { exitCode } = await runCli(
        ['install', 'claude-code', 'my-server', 'node new.js', '--force'],
        { env: { ...process.env, HOME: dir } },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(await readFile(join(dir, '.claude.json'), 'utf8'))
      expect(config.mcpServers['my-server'].command).toBe('node new.js')
    })
  })
})

// ---------------------------------------------------------------------------
// install claude-desktop
// ---------------------------------------------------------------------------

describe.sequential('CLI — install claude-desktop', () => {
  it('writes the server entry to the Claude Desktop config file', async () => {
    await withTempDir(async (dir) => {
      await mkdir(join(dir, ...CLAUDE_DESKTOP_DIR), { recursive: true })
      const { exitCode } = await runCli(
        ['install', 'claude-desktop', 'my-server', 'node server.js'],
        { env: { ...process.env, HOME: dir } },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(
        await readFile(
          join(dir, ...CLAUDE_DESKTOP_DIR, 'claude_desktop_config.json'),
          'utf8',
        ),
      )
      expect(config.mcpServers['my-server'].command).toBe('node server.js')
    })
  })

  it('--force overwrites a pre-existing entry', async () => {
    await withTempDir(async (dir) => {
      const configDir = join(dir, ...CLAUDE_DESKTOP_DIR)
      await mkdir(configDir, { recursive: true })
      await writeFile(
        join(configDir, 'claude_desktop_config.json'),
        JSON.stringify({ mcpServers: { 'my-server': { command: 'node old.js' } } }),
      )
      const { exitCode } = await runCli(
        ['install', 'claude-desktop', 'my-server', 'node new.js', '--force'],
        { env: { ...process.env, HOME: dir } },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(
        await readFile(join(configDir, 'claude_desktop_config.json'), 'utf8'),
      )
      expect(config.mcpServers['my-server'].command).toBe('node new.js')
    })
  })
})

// ---------------------------------------------------------------------------
// install cursor
// ---------------------------------------------------------------------------

describe.sequential('CLI — install cursor', () => {
  it('writes the server entry to the Cursor config file', async () => {
    await withTempDir(async (dir) => {
      const { exitCode } = await runCli(
        ['install', 'cursor', 'my-server', 'node server.js'],
        { env: { ...process.env, HOME: dir } },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(await readFile(join(dir, '.cursor', 'mcp.json'), 'utf8'))
      expect(config.mcpServers['my-server'].command).toBe('node server.js')
    })
  })
})

// ---------------------------------------------------------------------------
// install gemini
// ---------------------------------------------------------------------------

describe.sequential('CLI — install gemini', () => {
  it('writes the server entry to the Gemini config file', async () => {
    await withTempDir(async (dir) => {
      const { exitCode } = await runCli(
        ['install', 'gemini', 'my-server', 'node server.js'],
        { env: { ...process.env, HOME: dir } },
      )
      expect(exitCode).toBe(0)
      const config = JSON.parse(await readFile(join(dir, '.gemini', 'settings.json'), 'utf8'))
      expect(config.mcpServers['my-server'].command).toBe('node server.js')
    })
  })
})

// ---------------------------------------------------------------------------
// install goose
// ---------------------------------------------------------------------------

describe.sequential('CLI — install goose', () => {
  it('writes the entry to Goose YAML config with enabled: true and type: stdio', async () => {
    await withTempDir(async (dir) => {
      const { exitCode } = await runCli(
        ['install', 'goose', 'my-server', 'node server.js'],
        { env: { ...process.env, HOME: dir } },
      )
      expect(exitCode).toBe(0)
      const raw = await readFile(join(dir, '.config', 'goose', 'config.yaml'), 'utf8')
      const config = yaml.parse(raw)
      expect(config.extensions['my-server'].cmd).toBe('node server.js')
      expect(config.extensions['my-server'].enabled).toBe(true)
      expect(config.extensions['my-server'].type).toBe('stdio')
    })
  })

  it('--args become the YAML args array', async () => {
    await withTempDir(async (dir) => {
      const { exitCode } = await runCli(
        ['install', 'goose', 'my-server', 'node server.js', '--args', '--debug --verbose'],
        { env: { ...process.env, HOME: dir } },
      )
      expect(exitCode).toBe(0)
      const raw = await readFile(join(dir, '.config', 'goose', 'config.yaml'), 'utf8')
      const config = yaml.parse(raw)
      expect(config.extensions['my-server'].args).toEqual(['--debug', '--verbose'])
    })
  })
})

// ---------------------------------------------------------------------------
// inspect — FastMCP server that hardcodes transport: 'http'
// ---------------------------------------------------------------------------

describe.sequential('CLI — inspect (FastMCP HTTP fixture)', () => {
  it('connects via stdio even when the server hardcodes transport: http', async () => {
    const { exitCode, stderr } = await runCli(['inspect', '--file', FASTMCP_HTTP_SERVER], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
    expect(stderr).toMatch(/Tools/)
  })
})

// ---------------------------------------------------------------------------
// call — --file flag (inprocess mode)
// ---------------------------------------------------------------------------

describe.sequential('CLI — call (--file flag)', () => {
  it('calls a tool on a FastMCP server file that hardcodes transport: http', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'echo',
      '--file', FASTMCP_HTTP_SERVER,
      'message=hello',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/hello/)
  })

  it('exits non-zero with a suggestion when the tool name is not found', async () => {
    const { exitCode, stderr } = await runCli([
      'call', 'ech',
      '--file', FASTMCP_HTTP_SERVER,
    ], { timeout: 20_000 })
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/Did you mean/)
    expect(stderr).toMatch(/echo/)
  })

  it('exits non-zero with an error when the file does not exist', async () => {
    const { exitCode, stderr } = await runCli([
      'call', 'echo',
      '--file', 'nonexistent-server.ts',
    ])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/not found|File not found/i)
  })
})

// ---------------------------------------------------------------------------
// era negotiation — stdio / in-process (auto default, --legacy, --pin;
// --modern is a deprecated no-op)
// ---------------------------------------------------------------------------

describe.sequential('CLI — era negotiation (stdio / in-process)', () => {
  it('default (no era flags) over --file probes and negotiates against a dual-era FastMCP server', async () => {
    // The default is { mode: 'auto' } on every transport. The CLI does not
    // print the negotiated era; the library tests assert the negotiation
    // itself, so this asserts the probing default connects and lists.
    const { exitCode, stderr } = await runCli([
      'list', '--file', FASTMCP_HTTP_SERVER,
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('--file --modern is a deprecated no-op (auto-negotiation is already the default)', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--file', FASTMCP_HTTP_SERVER, '--modern',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('--command against a legacy-only stdio server still succeeds (the default probe falls back)', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--command', `node ${SIMPLE_SERVER}`,
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('--file --pin 2026-07-28 against a dual-era FastMCP server succeeds', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--file', FASTMCP_HTTP_SERVER, '--pin', '2026-07-28',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('--modern and --pin together: --pin governs and the connection succeeds', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--file', FASTMCP_HTTP_SERVER, '--modern', '--pin', '2026-07-28',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('call --file --pin: the pin value is not treated as a tool key=value argument', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'echo',
      '--file', FASTMCP_HTTP_SERVER,
      '--pin', '2026-07-28',
      'message=hello',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stdout.trim()).toBe('hello')
  })

  it('inspect --modern against a dual-era FastMCP server succeeds', async () => {
    const { exitCode, stderr } = await runCli([
      'inspect', '--file', FASTMCP_HTTP_SERVER, '--modern',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('default over --file against a legacy-only server still succeeds (the probe falls back to legacy)', async () => {
    const { exitCode, stderr } = await runCli(['list', '--file', SIMPLE_SERVER])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
    expect(stderr).toMatch(/add/)
  })

  it('--file --legacy skips the probe and connects over the plain legacy handshake', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--file', FASTMCP_HTTP_SERVER, '--legacy',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('--legacy and --pin together: --pin governs and the connection succeeds', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--file', FASTMCP_HTTP_SERVER, '--legacy', '--pin', '2026-07-28',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('--file --pin <version the server does not offer> exits non-zero with the mapped message', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--file', FASTMCP_HTTP_SERVER, '--pin', '2027-01-01',
    ], { timeout: 20_000 })
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/does not support protocol version/i)
    expect(stderr).toMatch(/--pin/)
  })
})

// ---------------------------------------------------------------------------
// run
// ---------------------------------------------------------------------------

describe.sequential('CLI — run', () => {
  it('starts the server process and does not immediately exit', async () => {
    const subprocess = execa('node', [process.env['FASTMCP_BIN']!, 'run', SIMPLE_SERVER], {
      reject: false,
      timeout: 5_000,
    })

    // Give the server a moment to start, then verify it's still running
    const stillRunning = await Promise.race([
      new Promise<boolean>((resolve) => {
        subprocess.stderr!.on('data', () => resolve(true))
      }),
      new Promise<boolean>((resolve) => setTimeout(() => resolve(true), 2_000)),
      subprocess.then(() => false),
    ])

    subprocess.kill()
    expect(stillRunning).toBe(true)
  })

  it('exits non-zero with an error when the server file does not exist', async () => {
    const { exitCode, stderr } = await runCli(['run', 'nonexistent-server.ts'])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/not found|File not found/i)
  })

  it('run --transport http starts an HTTP server reachable via list --url', async () => {
    const subprocess = execa(
      'node',
      [process.env['FASTMCP_BIN']!, 'run', HTTP_SERVER, '--transport', 'http', '--port', '0'],
      { reject: false, timeout: 15_000, env: { ...process.env } },
    )

    const port = await waitForPort(subprocess)

    const { exitCode, stderr } = await runCli([
      'list', '--url', `http://localhost:${port}/mcp`,
    ])

    subprocess.kill()
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })
})

describe.sequential('CLI — run stops its server', () => {
  it.each([
    ['TypeScript', ENTRYPOINT_NAMED_SERVER],
    ['JavaScript', HTTP_SERVER],
  ])('SIGTERM ends a %s server and frees its port', async (_, file) => {
    const subprocess = execa(
      'node',
      [process.env['FASTMCP_BIN']!, 'run', file, '--transport', 'http', '--port', '0'],
      { reject: false, timeout: 9_000 },
    )
    const port = await waitForPort(subprocess)

    subprocess.kill('SIGTERM')
    expect((await subprocess).exitCode).toBe(0)
    await expect(fetch(`http://127.0.0.1:${port}/mcp`)).rejects.toThrow()
  })

  it('waits for the server to finish its own cleanup', async () => {
    const subprocess = execa(
      'node',
      [process.env['FASTMCP_BIN']!, 'run', SLOW_SHUTDOWN_SERVER, '--transport', 'http', '--port', '0'],
      { reject: false, timeout: 9_000 },
    )
    await waitForPort(subprocess)

    subprocess.kill('SIGTERM')
    const { exitCode, stderr } = await subprocess
    expect(exitCode).toBe(0)
    expect(stderr).toContain('cleanup finished')
  })

  it('passes a second signal on to a server that is stuck in cleanup', async () => {
    const subprocess = execa(
      'node',
      [process.env['FASTMCP_BIN']!, 'run', SLOW_SHUTDOWN_SERVER, '--transport', 'http', '--port', '0'],
      { reject: false, timeout: 9_000, env: { CLEANUP_MS: '60000' } },
    )
    const port = await waitForPort(subprocess)

    subprocess.kill('SIGTERM')
    await new Promise((resolve) => setTimeout(resolve, 1_200))
    subprocess.kill('SIGTERM')
    expect((await subprocess).exitCode).toBe(0)
    await expect(fetch(`http://127.0.0.1:${port}/mcp`)).rejects.toThrow()
  })

  it('exits with a failure when the server is killed by a signal', async () => {
    const { exitCode } = await runCli(['run', KILLED_SERVER])
    expect(exitCode).toBe(137)
  })

  it('exits cleanly when a stop reaches the server before the CLI', async () => {
    const { exitCode } = await runCli(['run', KILLED_SERVER], { env: { DIE_BY: 'SIGTERM' } })
    expect(exitCode).toBe(0)
  })

  it('--reload restarts a TypeScript server on the same port', async () => {
    // Inside the package so the copy resolves its imports like the fixtures do.
    const dir = await mkdtemp(join(import.meta.dirname, 'fixtures/reload-'))
    const file = join(dir, 'server.ts')
    const source = (name: string): string =>
      `import { FastMCP } from '../../../src/server/index.js'\n` +
      `export const server = new FastMCP({ name: '${name}', version: '1.0.0' })\n`
    await writeFile(file, source('before-edit'))

    // Port 0 would hide a port that is still held, so reserve a real one.
    const probe = createServer().listen(0, '127.0.0.1')
    await once(probe, 'listening')
    const { port } = probe.address() as AddressInfo
    probe.close()

    const subprocess = execa(
      'node',
      [process.env['FASTMCP_BIN']!, 'run', file, '--transport', 'http', '--port', String(port), '--reload'],
      { reject: false, timeout: 14_000 },
    )
    let stderr = ''
    subprocess.stderr!.on('data', (chunk: Buffer) => { stderr += chunk.toString() })
    try {
      await waitForPort(subprocess)
      await writeFile(file, source('after-edit'))
      await vi.waitFor(() => {
        expect(stderr).toMatch(/starting after-edit[\s\S]*listening on/)
      }, { timeout: 7_000 })
    } finally {
      subprocess.kill('SIGTERM')
      await subprocess
      await rm(dir, { recursive: true, force: true })
    }
  }, 15_000)
})

// ---------------------------------------------------------------------------
// entrypoint exports — file:export / --export resolve a FastMCP export
// rather than requiring the file to call .run()/.connect() itself
// ---------------------------------------------------------------------------

describe.sequential('CLI — entrypoint exports', () => {
  it('inspect auto-detects a named `server` export with no explicit --export', async () => {
    const { exitCode, stderr } = await runCli(['inspect', '--file', ENTRYPOINT_NAMED_SERVER])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('call loads a server from a project without "type": "module"', async () => {
    const { exitCode, stdout, stderr } = await runCli([
      'call', 'add', '--file', COMMONJS_PROJECT_SERVER, 'a=2', 'b=3',
    ])
    expect(stderr).not.toMatch(/ERR_PACKAGE_PATH_NOT_EXPORTED/)
    expect(exitCode).toBe(0)
    expect(stdout.trim()).toBe('5')
  })

  it('inspect resolves an explicit export via file:export colon syntax', async () => {
    const { exitCode, stderr } = await runCli([
      'inspect', '--file', `${ENTRYPOINT_NAMED_SERVER}:server`,
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('inspect resolves an explicit export via --export, overriding auto-detection', async () => {
    const { exitCode, stderr } = await runCli([
      'inspect', '--file', ENTRYPOINT_NAMED_SERVER, '--export', 'server',
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('inspect auto-detects a `default` export', async () => {
    const { exitCode, stderr } = await runCli(['inspect', '--file', ENTRYPOINT_DEFAULT_SERVER])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('list resolves a named export via --export', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--file', ENTRYPOINT_NAMED_SERVER, '--export', 'server',
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('call invokes a tool on a named export resolved via --export', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'echo',
      '--file', ENTRYPOINT_NAMED_SERVER, '--export', 'server',
      'message=hello-entrypoint',
    ])
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/hello-entrypoint/)
  })

  it('run starts a server resolved from a named export via file:export', async () => {
    const subprocess = execa(
      'node',
      [process.env['FASTMCP_BIN']!, 'run', `${ENTRYPOINT_NAMED_SERVER}:server`],
      { reject: false, timeout: 5_000 },
    )

    const stillRunning = await Promise.race([
      new Promise<boolean>((resolve) => { subprocess.stderr!.on('data', () => resolve(true)) }),
      new Promise<boolean>((resolve) => setTimeout(() => resolve(true), 2_000)),
      subprocess.then(() => false),
    ])

    subprocess.kill()
    expect(stillRunning).toBe(true)
  })

  it('run --transport http starts an exported FastMCP server reachable via list --url', async () => {
    const subprocess = execa(
      'node',
      [
        process.env['FASTMCP_BIN']!, 'run', `${ENTRYPOINT_NAMED_SERVER}:server`,
        '--transport', 'http', '--port', '0',
      ],
      { reject: false, timeout: 15_000 },
    )

    const port = await waitForPort(subprocess)

    const { exitCode, stderr } = await runCli(['list', '--url', `http://localhost:${port}/mcp`])

    subprocess.kill()
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('run --host and --path are honored for an exported FastMCP server', async () => {
    const subprocess = execa(
      'node',
      [
        process.env['FASTMCP_BIN']!, 'run', `${ENTRYPOINT_NAMED_SERVER}:server`,
        '--transport', 'http', '--host', '127.0.0.1', '--port', '0', '--path', '/custom-mcp',
      ],
      { reject: false, timeout: 15_000 },
    )

    const port = await waitForPort(subprocess)

    // A wrong --path (still defaulting to /mcp) would 404 here, so success
    // confirms both --host and --path were passed through to the server.
    const { exitCode, stderr } = await runCli(['list', '--url', `http://127.0.0.1:${port}/custom-mcp`])

    subprocess.kill()
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('resolves a sync factory function export via --export', async () => {
    const { exitCode, stderr } = await runCli([
      'inspect', '--file', ENTRYPOINT_FACTORY_SERVER, '--export', 'createServer',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('resolves an async factory function export via --export', async () => {
    const { exitCode, stderr } = await runCli([
      'inspect', '--file', ENTRYPOINT_FACTORY_SERVER, '--export', 'createServerAsync',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('does not call .run() twice when the file already self-started the exported server', async () => {
    // If the bootstrap incorrectly called .run() a second time on an
    // already-running stdio server, the second stdio connect would error and
    // inspect would fail or hang instead of cleanly listing tools.
    const { exitCode, stderr } = await runCli([
      'inspect', '--file', ENTRYPOINT_ALREADY_RUNNING_SERVER,
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('exits non-zero with a clear error when an explicit --export is not found', async () => {
    const { exitCode, stderr } = await runCli([
      'inspect', '--file', ENTRYPOINT_NAMED_SERVER, '--export', 'doesNotExist',
    ])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/doesNotExist/)
    expect(stderr).toMatch(/not found/i)
  })

  it('exits non-zero with a clear error when an explicit --export is not a FastMCP server', async () => {
    const { exitCode, stderr } = await runCli([
      'inspect', '--file', ENTRYPOINT_INVALID_EXPORT, '--export', 'server',
    ])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/not a FastMCP server/i)
  })

  it('exits non-zero with a clear error when an explicit --export is not a function or object', async () => {
    const { exitCode, stderr } = await runCli([
      'inspect', '--file', ENTRYPOINT_INVALID_EXPORT, '--export', 'notAFunction',
    ])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/not a FastMCP server/i)
  })

  it('auto-detect skips a non-instance `default` and a function-valued `mcp` to find `server`', async () => {
    // entrypoint-autodetect-skip-fixture.ts exports, in auto-detect order:
    // a non-FastMCP `default`, a function-valued `mcp` (whose body throws if
    // ever called), and a real FastMCP instance as `server`. If auto-detect
    // committed to the first name match instead of skipping invalid
    // candidates, or if it invoked `mcp` speculatively, this would fail.
    const { exitCode, stderr } = await runCli(['inspect', '--file', ENTRYPOINT_AUTODETECT_SKIP])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('falls back quietly instead of erroring when auto-detect matches a non-FastMCP `server` export', async () => {
    // entrypoint-invalid-export.ts exports `server` (matching the auto-detect
    // name) but it isn't a FastMCP instance, and the file has no other
    // side effects. With no explicit --export, this should be treated as a
    // "nothing to start" legacy case rather than an error.
    const subprocess = execa(
      'node',
      [process.env['FASTMCP_BIN']!, 'run', ENTRYPOINT_INVALID_EXPORT],
      { reject: false, timeout: 5_000 },
    )
    const result = await subprocess
    expect(result.exitCode).toBe(0)
  })
})

// ---------------------------------------------------------------------------
// list — URL mode
// ---------------------------------------------------------------------------

describe.sequential('CLI — list (URL mode)', () => {
  it('--url connects to an HTTP server and lists tools', async () => {
    const subprocess = execa('node', [HTTP_SERVER], {
      reject: false,
      timeout: 15_000,
      env: { ...process.env, MCP_TRANSPORT: 'http', MCP_PORT: '0' },
    })

    const port = await waitForPort(subprocess)

    const { exitCode, stderr } = await runCli([
      'list', '--url', `http://localhost:${port}/mcp`,
    ])

    subprocess.kill()
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
    expect(stderr).toMatch(/add/)
  })

  it('--url default (auto) falls back to legacy against a legacy-only server', async () => {
    const subprocess = execa('node', [HTTP_SERVER], {
      reject: false,
      timeout: 15_000,
      env: { ...process.env, MCP_TRANSPORT: 'http', MCP_PORT: '0' },
    })

    const port = await waitForPort(subprocess)

    const { exitCode, stderr } = await runCli([
      'list', '--url', `http://localhost:${port}/mcp`,
    ])

    subprocess.kill()
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })
})

// ---------------------------------------------------------------------------
// era negotiation — HTTP (auto default, --legacy opt-out, --pin override;
// --modern is a deprecated no-op)
// ---------------------------------------------------------------------------

describe.sequential('CLI — era negotiation (HTTP)', () => {
  let subprocess: ReturnType<typeof execa>
  let port: number

  beforeAll(async () => {
    subprocess = execa(
      'node',
      [process.env['FASTMCP_BIN']!, 'run', FASTMCP_HTTP_SERVER, '--transport', 'http', '--port', '0'],
      { reject: false, timeout: 30_000, env: { ...process.env } },
    )
    port = await waitForPort(subprocess)
  }, 30_000)

  afterAll(() => {
    subprocess.kill()
  })

  it('--url default (auto) connects to a dual-era FastMCP server', async () => {
    const { exitCode, stderr } = await runCli(['list', '--url', `http://localhost:${port}/mcp`])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('--url --pin 2026-07-28 connects at the pinned modern revision', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--url', `http://localhost:${port}/mcp`, '--pin', '2026-07-28',
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('--url --modern is a deprecated no-op (every transport defaults to auto)', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--url', `http://localhost:${port}/mcp`, '--modern',
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('--url --legacy opts out of the probe and connects over the plain legacy handshake', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--url', `http://localhost:${port}/mcp`, '--legacy',
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('--url --pin <version the server does not offer> exits non-zero with the mapped message', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--url', `http://localhost:${port}/mcp`, '--pin', '2027-01-01',
    ])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/does not support protocol version/i)
    expect(stderr).toMatch(/--pin/)
  })
})

// ---------------------------------------------------------------------------
// inspect / list — empty state
// ---------------------------------------------------------------------------

describe.sequential('CLI — empty state', () => {
  it('inspect exits 0 and shows an empty-state message when the server has no components', async () => {
    const { exitCode, stderr } = await runCli(['inspect', '--file', EMPTY_SERVER])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/no tools|0 tools|empty/i)
  })

  it('list exits 0 when the server has no tools', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--command', `node ${EMPTY_SERVER}`,
    ])
    expect(exitCode).toBe(0)
    // Should not crash; no tool entries should appear
    expect(stderr).not.toMatch(/echo/)
  })
})

// ---------------------------------------------------------------------------
// call — spinner does not contaminate --json stdout in non-TTY environments
// ---------------------------------------------------------------------------

describe.sequential('CLI — spinner in non-TTY', () => {
  it('call --json produces clean JSON without --quiet when stdout is a pipe', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'echo',
      '--command', `node ${SIMPLE_SERVER}`,
      '--json',
      'message=hello',
    ])
    expect(exitCode).toBe(0)
    // Should parse cleanly — no spinner characters mixed into stdout
    const data = JSON.parse(stdout)
    expect(Array.isArray(data.content)).toBe(true)
  })
})

// ---------------------------------------------------------------------------
// auth — --url mode (end-to-end: HTTP Bearer token enforced by server)
// ---------------------------------------------------------------------------

describe.sequential('CLI — auth (--url mode)', () => {
  let subprocess: ReturnType<typeof execa>
  let port: number

  beforeAll(async () => {
    subprocess = execa(
      'node',
      [process.env['FASTMCP_BIN']!, 'run', AUTH_HTTP_SERVER, '--transport', 'http', '--port', '0'],
      { reject: false, timeout: 30_000, env: { ...process.env } },
    )
    port = await waitForPort(subprocess)
  }, 30_000)

  afterAll(() => {
    subprocess.kill()
  })

  it('call: tool call succeeds with a valid --auth token', async () => {
    const { exitCode, stdout } = await runCli([
      '--quiet', 'call', 'protected_tool',
      '--url', `http://localhost:${port}/mcp`,
      '--auth', 'valid-token',
      'msg=hello',
    ])
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/protected: hello/)
  })

  it('call: exits non-zero when --auth is omitted on a protected server', async () => {
    const { exitCode, stderr } = await runCli([
      'call', 'protected_tool',
      '--url', `http://localhost:${port}/mcp`,
    ])
    expect(exitCode).not.toBe(0)
    expect(stderr).toMatch(/failed|refused|401|auth|connect|token|missing/i)
  })

  it('call: exits non-zero when an invalid token is supplied', async () => {
    const { exitCode } = await runCli([
      'call', 'protected_tool',
      '--url', `http://localhost:${port}/mcp`,
      '--auth', 'bad-token',
    ])
    expect(exitCode).not.toBe(0)
  })

  it('list: protected tools are visible with a valid --auth token', async () => {
    const { exitCode, stderr } = await runCli([
      'list', '--url', `http://localhost:${port}/mcp`,
      '--auth', 'valid-token',
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/protected_tool/)
    expect(stderr).toMatch(/public_tool/)
  })

  it('list: exits non-zero when --auth is omitted on a protected server', async () => {
    const { exitCode } = await runCli([
      'list', '--url', `http://localhost:${port}/mcp`,
    ])
    expect(exitCode).not.toBe(0)
  })
})

// ---------------------------------------------------------------------------
// auth — --command and --file modes (wiring: auth forwarded, no crash)
// stdio does not carry HTTP headers so the server cannot enforce auth, but
// passing --auth must not break the connection.
// ---------------------------------------------------------------------------

describe.sequential('CLI — auth (--command and --file wiring)', () => {
  it('call --command: passing --auth does not break an unauthenticated server', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'echo',
      '--command', `node ${SIMPLE_SERVER}`,
      '--auth', 'any-token',
      'message=wired',
    ])
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/wired/)
  })

  it('list --command: passing --auth does not break an unauthenticated server', async () => {
    const { exitCode, stderr } = await runCli([
      'list',
      '--command', `node ${SIMPLE_SERVER}`,
      '--auth', 'any-token',
    ])
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/echo/)
  })

  it('call --file: passing --auth does not break an unauthenticated server', async () => {
    const { exitCode, stdout } = await runCli([
      'call', 'echo',
      '--file', FASTMCP_HTTP_SERVER,
      '--auth', 'any-token',
      'message=wired',
    ], { timeout: 20_000 })
    expect(exitCode).toBe(0)
    expect(stdout).toMatch(/wired/)
  })
})

// ---------------------------------------------------------------------------
// formatError — era protocol error mapping (-32020 / -32021 / -32022)
// ---------------------------------------------------------------------------

describe('formatError — era protocol errors', () => {
  it('maps -32020 HeaderMismatch to a plain-language message', () => {
    const err = new ProtocolError(-32020, 'Header mismatch')
    const message = formatError(err)
    expect(message).toMatch(/protocol version header/i)
    expect(message).toMatch(/does not match/i)
  })

  it('maps -32021 MissingRequiredClientCapability and includes the capability name', () => {
    const err = new MissingRequiredClientCapabilityError({ requiredCapabilities: { sampling: {} } })
    const message = formatError(err)
    expect(message).toMatch(/client capability/i)
    expect(message).toMatch(/sampling/)
  })

  it('maps -32021 MissingRequiredClientCapability with a plural capability list using agreeing grammar', () => {
    const err = new MissingRequiredClientCapabilityError({ requiredCapabilities: { sampling: {}, roots: {} } })
    const message = formatError(err)
    expect(message).toMatch(/client capability/i)
    expect(message).toMatch(/did not declare these capabilities: sampling, roots/i)
  })

  it('maps -32021 MissingRequiredClientCapability without a data payload', () => {
    const err = new MissingRequiredClientCapabilityError({ requiredCapabilities: {} })
    const message = formatError(err)
    expect(message).toMatch(/client capability/i)
  })

  it('maps -32022 UnsupportedProtocolVersion and hints at --pin', () => {
    const err = new UnsupportedProtocolVersionError({ supported: ['2026-07-28'], requested: '2027-01-01' })
    const message = formatError(err)
    expect(message).toMatch(/does not support protocol version/i)
    expect(message).toMatch(/2027-01-01/)
    expect(message).toMatch(/--pin/)
  })

  it('keeps the existing fallbacks working for non-era errors', () => {
    expect(formatError(new Error('connect ECONNREFUSED 127.0.0.1:1234'))).toMatch(/Connection refused/)
    expect(formatError(new Error('401 unauthorized'))).toMatch(/Authentication failed/)
    expect(formatError('not an Error instance')).toBe('not an Error instance')
  })
})

// ---------------------------------------------------------------------------
// dev apps
// ---------------------------------------------------------------------------

describe.sequential('CLI — dev apps', () => {
  it.todo('starts the browser preview UI and does not immediately exit')
  it.todo('mounts all app tools and resources from the server file')
  it.todo('exits non-zero when the server file does not exist')
})

// ---------------------------------------------------------------------------
// generate-cli
// ---------------------------------------------------------------------------

describe.sequential('CLI — generate-cli', () => {
  it.todo('scaffolds a typed CLI file from a server with tools')
  it.todo('--output writes the generated file to the specified path')
  it.todo('generated file includes a command for each registered tool')
  it.todo('exits non-zero when the server file does not exist')
})

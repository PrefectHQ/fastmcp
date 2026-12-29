import { mkdir, mkdtemp, readFile, realpath, rm, symlink, writeFile } from 'node:fs/promises'
import { homedir, tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { pathToFileURL } from 'node:url'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import yaml from 'yaml'
import { Client, StdioTransport } from '../../src/client/index.js'
import { runCli } from '../helpers/cli.js'

const PACKAGE_ROOT = resolve(import.meta.dirname, '../..')
const FIXTURES = join(PACKAGE_ROOT, 'tests/fixtures')

const CLAUDE_DESKTOP_DIR =
  process.platform === 'darwin'
    ? 'Library/Application Support/Claude'
    : process.platform === 'win32'
      ? 'AppData/Roaming/Claude'
      : '.config/Claude'

const CONFIG_FILES: Record<string, string> = {
  'claude-code': '.claude.json',
  'claude-desktop': `${CLAUDE_DESKTOP_DIR}/claude_desktop_config.json`,
  cursor: '.cursor/mcp.json',
  gemini: '.gemini/settings.json',
  goose: '.config/goose/config.yaml',
  'mcp-json': 'mcp.json',
}

interface Entry {
  command: string
  args: string[]
  env?: Record<string, string>
}

let home: string

beforeEach(async () => {
  // macOS's temp directory is a symlink, and the CLI sees the real path.
  home = await realpath(await mkdtemp(join(tmpdir(), 'fastmcp-install-')))
})

afterEach(async () => {
  await rm(home, { recursive: true, force: true })
})

/** Run `fastmcp install` with `home` as both the home and working directory. */
function install(...args: string[]) {
  return runCli(['install', ...args], { cwd: home, env: { ...process.env, HOME: home, USERPROFILE: home } })
}

async function readEntries(target: string): Promise<Record<string, Entry>> {
  const raw = await readFile(join(home, CONFIG_FILES[target]!), 'utf8')
  if (target !== 'goose') return JSON.parse(raw).mcpServers
  const extensions = yaml.parse(raw).extensions as Record<string, Entry & { cmd: string }>
  return Object.fromEntries(Object.entries(extensions).map(([k, v]) => [k, { ...v, command: v.cmd }]))
}

/** Put a server file in a directory whose name has a space. */
async function writeServer(filename: string, source = ''): Promise<string> {
  await mkdir(join(home, 'my dir'), { recursive: true })
  const path = join(home, 'my dir', filename)
  await writeFile(path, source)
  return path
}

describe.sequential('CLI: install a server file', () => {
  it.each(Object.keys(CONFIG_FILES))('writes the whole path as one argument for %s', async (target) => {
    const path = await writeServer('server.mjs')
    const { exitCode } = await install(target, 'my dir/server.mjs', '--name', 'demo', '--env', 'MODE=x,TAG=y')

    expect(exitCode).toBe(0)
    const { demo } = await readEntries(target)
    expect(demo!.command).toBe('node')
    expect(demo!.args).toEqual([expect.stringMatching(/index\.cjs$/), 'run', path])
    expect(demo!.env).toEqual({ MODE: 'x', TAG: 'y' })
  })

  it('stores a command that starts the server from another directory', async () => {
    await writeServer(
      'server.ts',
      `import { FastMCP } from ${JSON.stringify(pathToFileURL(join(PACKAGE_ROOT, 'dist/server.js')).href)}
       const name: string = process.env.SERVER_NAME ?? 'unset'
       export function build() {
         const server = new FastMCP({ name })
         server.tool({ name: 'ping', description: 'Ping' }, async () => 'pong')
         return server
       }`,
    )
    const { exitCode, stderr } = await install('cursor', 'my dir/server.ts:build', '--env', 'SERVER_NAME=Dice Roller')
    expect(exitCode, stderr).toBe(0)

    // The name is the server's own, read with the env that --env stores.
    const entry = (await readEntries('cursor'))['Dice Roller']!
    const client = new Client(
      new StdioTransport(entry.command, entry.args, {
        cwd: homedir(),
        env: { ...(process.env as Record<string, string>), ...entry.env },
      }),
    )
    await client.connect()
    try {
      expect((await client.listTools()).map((tool) => tool.name)).toEqual(['ping'])
    } finally {
      await client.close()
    }
  }, 30_000)

  it('replaces characters that Claude Code rejects in names', async () => {
    await writeServer('server.mjs')
    await install('claude-code', 'my dir/server.mjs', '--name', 'Dice Roller 1.0')
    expect(Object.keys(await readEntries('claude-code'))).toEqual(['Dice-Roller-1-0'])
  })

  it('reads the name of a file that starts its own server', async () => {
    await install('cursor', join(FIXTURES, 'simple-server.mjs'))
    expect(Object.keys(await readEntries('cursor'))).toEqual(['test-server'])
  })

  it('falls back to the file name when the server does not start', async () => {
    await writeServer('weather.mjs', 'throw new Error("no API key")')
    const { exitCode, stderr } = await install('cursor', 'my dir/weather.mjs')
    expect(exitCode).toBe(0)
    expect(stderr).toMatch(/no API key/)
    expect(stderr).toMatch(/installed as "weather"/)
    expect(Object.keys(await readEntries('cursor'))).toEqual(['weather'])
  })

  it("uses the CLI installed in the server's project", async () => {
    await writeServer('server.mjs')
    const scope = join(home, 'node_modules/@prefecthq')
    await mkdir(scope, { recursive: true })
    await symlink(PACKAGE_ROOT, join(scope, 'fastmcp-ts'), 'junction')

    await install('cursor', 'my dir/server.mjs', '--name', 'demo')
    const { demo } = await readEntries('cursor')
    expect(demo!.args[0]).toBe(join(scope, 'fastmcp-ts/dist/cli/index.cjs'))
  })

  it.each([
    ['a lone name', ['my-server'], /File not found.*my-server[\s\S]*give a name first/],
    ['a directory', ['.'], /Not a file/],
    ['--args without a command', ['my dir/server.mjs', '--args', 'x'], /--args needs a command/],
    ['--name with a command', ['demo', 'node', '--name', 'other'], /--name applies only to a server file/],
  ])('rejects %s and writes nothing', async (_, args, message) => {
    await writeServer('server.mjs')
    const { exitCode, stderr } = await install('cursor', ...args)
    expect(exitCode).toBe(1)
    expect(stderr).toMatch(message)
    await expect(readEntries('cursor')).rejects.toThrow(/ENOENT/)
  })

  it('treats two arguments as a name and a command, even if the name is a file', async () => {
    await writeFile(join(home, 'server.mjs'), '')
    const { exitCode } = await install('cursor', 'server.mjs', 'node', '--args', 'a.mjs b')
    expect(exitCode).toBe(0)
    expect(await readEntries('cursor')).toEqual({ 'server.mjs': { command: 'node', args: ['a.mjs', 'b'] } })
  })
})

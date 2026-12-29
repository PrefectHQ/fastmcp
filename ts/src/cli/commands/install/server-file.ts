import { existsSync, statSync } from 'node:fs'
import { dirname, join, parse } from 'node:path'
import { Client } from '@modelcontextprotocol/client'
import { StdioClientTransport } from '@modelcontextprotocol/client/stdio'
import { parseFileSpec } from '../../utils/file-spec.js'
import { log } from '../../ui/output.js'
import type { ServerEntry } from './shared.js'

// The CLI is bundled to CJS, so `__dirname` is dist/cli/ at runtime.
declare const __dirname: string

const NAME_TIMEOUT_MS = 10_000

/**
 * Turn a server file into the entry a client needs to start it from any
 * directory: `node <this CLI> run <absolute path>`. Going through `run` covers
 * TypeScript files and files that only export a server.
 */
export async function resolveServerFile(
  spec: string,
  opts: { name?: string; env?: Record<string, string> },
): Promise<ServerEntry & { args: string[] }> {
  const { filePath, exportName, explicitExport } = parseFileSpec(spec)
  if (!statSync(filePath).isFile()) throw new Error(`Not a file: ${filePath}`)

  const command = 'node'
  const args = [findCli(filePath), 'run', explicitExport ? `${filePath}:${exportName}` : filePath]
  let name = opts.name
  if (!name) {
    name = await readServerName(command, args, opts.env)
    if (!name) {
      name = parse(filePath).name
      log.warn(`Could not start the server to read its name, so it is installed as "${name}". Use --name to choose a name.`)
    }
  }
  return { name, command, args, env: opts.env }
}

/**
 * The CLI to write into the client's config. The copy installed in the server's
 * own project is preferred, because it lasts as long as the server does. The
 * running CLI can sit in the npx cache or in one Node version's global folder.
 * The path is not resolved through symlinks: pnpm's real path has the version
 * in it and stops existing after an upgrade.
 */
function findCli(filePath: string): string {
  for (let dir = dirname(filePath); ; dir = dirname(dir)) {
    const cliDir = join(dir, 'node_modules', '@prefecthq', 'fastmcp-ts', 'dist', 'cli')
    // Versions without the bootstrap can't start a file that only exports a server.
    if (existsSync(join(cliDir, 'index.cjs')) && existsSync(join(cliDir, 'entrypoint-runtime.cjs'))) {
      return join(cliDir, 'index.cjs')
    }
    if (dirname(dir) === dir) return join(__dirname, 'index.cjs')
  }
}

/** Start the server the way the client will and ask for its name. */
async function readServerName(
  command: string,
  args: string[],
  env?: Record<string, string>,
): Promise<string | undefined> {
  const transport = new StdioClientTransport({
    command,
    args,
    env: { ...(process.env as Record<string, string>), ...env },
  })
  // The SDK client, because ours has no limit on how long connecting may take.
  const client = new Client({ name: 'fastmcp-install', version: '0' }, { versionNegotiation: { mode: 'legacy' } })
  try {
    await client.connect(transport, { timeout: NAME_TIMEOUT_MS })
    return client.getServerVersion()?.name
  } catch {
    return undefined
  } finally {
    await transport.close()
  }
}

import { execFileSync } from 'node:child_process'
import { existsSync } from 'node:fs'
import { createRequire } from 'node:module'
import { delimiter, dirname, isAbsolute, join } from 'node:path'
import { pathToFileURL } from 'node:url'
import type { FileSpec } from './file-spec.js'

// The CLI is bundled to CJS (see tsup.config.ts), so `__dirname` refers to the
// bundle's own output directory (dist/cli/) at runtime — `import.meta.url`
// isn't usable here since esbuild leaves it empty for cjs output.
declare const __dirname: string

/**
 * Absolute path to the bundled entrypoint bootstrap script that `run`,
 * `inspect`, `list`, `call`, and `dev inspector` spawn instead of the user's
 * server file directly (see `src/cli/entrypoint-runtime.ts`). tsup emits it as
 * `entrypoint-runtime.cjs`, a sibling of this bundle's own output file
 * (`dist/cli/index.cjs`), so it's resolved relative to that directory rather
 * than hardcoded.
 */
export function resolveEntrypointBootstrapPath(): string {
  return join(__dirname, 'entrypoint-runtime.cjs')
}

/** Environment variables consumed by the entrypoint bootstrap. */
export function buildEntrypointEnv(spec: {
  filePath: string
  exportName: string
  explicitExport: boolean
}): Record<string, string> {
  const env: Record<string, string> = {
    FASTMCP_ENTRYPOINT_FILE: spec.filePath,
  }
  if (spec.explicitExport) {
    env['FASTMCP_ENTRYPOINT_EXPORT'] = spec.exportName
  }
  return env
}

/**
 * Command and arguments that run the entrypoint bootstrap for a server file.
 *
 * The spawned process has to be the server itself, or pass signals on to it.
 * `npx tsx <file>` does neither: npm runs it through `sh -c`, and a shell that
 * forks (dash, the `sh` on Debian and Ubuntu) dies on SIGTERM without telling
 * the server, which then keeps running with its port held.
 */
export function resolveEntrypointCommand(spec: FileSpec): [command: string, args: string[]] {
  const bootstrapPath = resolveEntrypointBootstrapPath()
  if (!spec.isTypeScript) return [process.execPath, [bootstrapPath]]

  const loader = resolveTsxLoader(spec.filePath) ?? (process.platform === 'win32' ? windowsTsxLoader() : undefined)
  if (loader) return [process.execPath, ['--import', pathToFileURL(loader).href, bootstrapPath]]

  // Installed globally: the tsx command passes signals on to its child.
  const pathDirs = (process.env['PATH'] ?? '').split(delimiter)
  if (pathDirs.some((dir) => dir && existsSync(join(dir, 'tsx')))) return ['tsx', [bootstrapPath]]

  // Not installed: npx downloads it, and `exec` replaces npm's shell with tsx.
  const quotedPath = `'${bootstrapPath.replaceAll("'", `'\\''`)}'`
  return ['npx', ['--package=tsx', '-c', `exec tsx ${quotedPath}`]]
}

/** The tsx loader nearest the server file, the working directory, or this CLI. */
function resolveTsxLoader(filePath: string): string | undefined {
  for (const from of [filePath, join(process.cwd(), 'index.js'), join(__dirname, 'index.cjs')]) {
    try {
      return createRequire(from).resolve('tsx')
    } catch {
      // Not installed here; try the next location.
    }
  }
  return undefined
}

function loaderOnPath(path: string): string | undefined {
  for (const dir of path.split(delimiter)) {
    const shim = join(dir, 'tsx.cmd')
    if (!isAbsolute(dir) || !existsSync(shim)) continue
    try {
      return createRequire(shim).resolve('tsx')
    } catch {
      // Some package managers keep the loader outside the shim's module tree.
    }
  }
  return undefined
}

function windowsTsxLoader(): string {
  const path = process.env['PATH'] ?? ''
  const globalLoader = loaderOnPath(path)
  if (globalLoader) return globalLoader

  // Use npm only to locate tsx. The CLI must own the server process directly
  // so stopping or reloading it doesn't leave a server behind a .cmd shim.
  const nodeDir = dirname(process.execPath)
  const npx = [...path.split(delimiter), nodeDir]
    .filter((dir) => isAbsolute(dir) && existsSync(join(dir, 'npx.cmd')))
    .map((dir) => join(dir, 'node_modules', 'npm', 'bin', 'npx-cli.js'))
    .find((file) => existsSync(file))
  if (!npx) throw new Error('Could not find npx. Install tsx locally with npm install tsx.')

  const output = execFileSync(process.execPath, [npx, '--package=tsx', '-c', 'node -p process.env.PATH'], {
    env: { ...process.env, PATH: [nodeDir, path].filter(Boolean).join(delimiter) },
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'inherit'],
    timeout: 60_000,
  })
  const loader = loaderOnPath(output.trim().split('\n').pop() ?? '')
  if (!loader) throw new Error('Could not resolve tsx from npx. Install tsx locally with npm install tsx.')
  return loader
}

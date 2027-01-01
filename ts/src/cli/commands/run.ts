import { defineCommand } from 'citty'
import { spawn, type ChildProcess } from 'node:child_process'
import { constants } from 'node:os'
import { parseFileSpec, type FileSpec } from '../utils/file-spec.js'
import { resolveEntrypointCommand, buildEntrypointEnv } from '../utils/entrypoint-bootstrap.js'
import { cliError, formatError } from '../utils/error.js'
import { log } from '../ui/output.js'
import { theme } from '../ui/theme.js'
import { symbols } from '../ui/symbols.js'
import { createStartupReporter } from '../ui/startup.js'

/**
 * Whether the startup reporter should animate a spinner for this run.
 *
 * The stdio transport never animates: it is the default transport (see the
 * `transport` arg below and MCP_TRANSPORT's fallback in FastMCP.run), a spawned
 * stdio child never emits any of the reporter's sniff words on stderr (they only
 * ever appear in an HTTP server's "listening" line), and buffering its stderr
 * behind a live spinner would hide all output for the process lifetime on a TTY.
 * `--reload` also disables animation: the reporter re-fires on every restart.
 *
 * `transport` here is always the resolved value — `spawnServer` unconditionally
 * sets the spawned child's MCP_TRANSPORT to it (see transportEnv below),
 * overriding anything already in the shell's environment — so no separate
 * MCP_TRANSPORT lookup is needed.
 */
export function shouldAnimateStartup(transport: string, reload: boolean, platform: NodeJS.Platform = process.platform): boolean {
  // Clack can leave Windows stdin in raw mode, preventing Ctrl-C from reaching the CLI.
  return platform !== 'win32' && transport !== 'stdio' && !reload
}

function spawnServer(
  spec: FileSpec,
  env: NodeJS.ProcessEnv,
): ChildProcess {
  const [cmd, args] = resolveEntrypointCommand(spec)
  return spawn(cmd, args, {
    env: { ...process.env, ...buildEntrypointEnv(spec), ...env },
    stdio: ['inherit', 'pipe', 'pipe'],
  })
}

/** Ask the server to stop, and resolve once it has exited. */
function stopServer(child: ChildProcess): Promise<void> {
  return new Promise((resolve) => {
    if (child.exitCode !== null || child.signalCode !== null) return resolve()
    child.once('exit', () => resolve())
    child.kill()
  })
}

// One Ctrl-C can arrive twice: once from the terminal and once from npm when
// this CLI runs under npx. Only a later signal is a second request to stop, and
// it goes to the server like the first: SIGKILL would end a tsx or npx launcher
// without the server it started.
const REPEAT_SIGNAL_MS = 1_000

export default defineCommand({
  meta: { name: 'run', description: 'Start an MCP server from a file' },
  args: {
    spec: { type: 'positional', description: 'File spec (e.g. server.ts or server.ts:app)', required: true },
    transport: { type: 'string', description: 'Transport type (stdio|http|sse)', default: 'stdio' },
    host: { type: 'string', description: 'HTTP host to bind to (for http transport)' },
    port: { type: 'string', description: 'HTTP port (for http/sse transports)' },
    path: { type: 'string', description: 'HTTP path to serve on (for http transport)' },
    reload: { type: 'boolean', description: 'Restart on file change', default: false },
  },
  async run({ args }) {
    let fileSpec
    try {
      fileSpec = parseFileSpec(args.spec)
    } catch (err) {
      cliError(formatError(err))
    }

    const transportEnv: Record<string, string> = {
      MCP_TRANSPORT: args.transport,
    }
    if (args.host) transportEnv['MCP_HOST'] = args.host
    if (args.port) transportEnv['MCP_PORT'] = args.port
    if (args.path) transportEnv['MCP_PATH'] = args.path

    let child = spawnServer(fileSpec, transportEnv)
    let stoppingSince: number | undefined

    function attachHandlers(proc: ChildProcess): void {
      const reporter = createStartupReporter({ animate: shouldAnimateStartup(args.transport, args.reload) })

      // A character can be split across two chunks; the stream's decoder joins it.
      proc.stdout?.setEncoding('utf8')
      proc.stderr?.setEncoding('utf8')

      proc.stdout?.on('data', (chunk: string) => {
        reporter.onStdout(chunk)
      })

      proc.stderr?.on('data', (chunk: string) => {
        reporter.onStderr(chunk)
      })

      proc.on('exit', (code, signal) => {
        if (!reporter.done) reporter.fail()
        if (args.reload || stoppingSince !== undefined) return
        // Ctrl-C reaches the server and this CLI together, and the server can be
        // gone before our own handler runs, so these two always mean a stop.
        if (signal === 'SIGINT' || signal === 'SIGTERM') return
        // A crash by signal (out of memory, abort) has no exit code. Report it
        // the way a shell does, so a supervisor sees a failure and restarts.
        const status = signal ? 128 + constants.signals[signal] : code
        if (status) process.exit(status)
      })
    }

    attachHandlers(child)

    if (args.reload) {
      const { watch } = await import('chokidar')
      const watcher = watch(fileSpec.filePath, { ignoreInitial: true })

      let reloading = false
      watcher.on('change', async () => {
        // The new server needs the old one's port, so wait for it to exit. A
        // change made while waiting is picked up by the server about to start.
        if (reloading || stoppingSince !== undefined) return
        reloading = true
        process.stderr.write(`${theme.muted(symbols.reload)} Reloading…\n`)
        await stopServer(child)
        reloading = false
        if (stoppingSince !== undefined) return
        child = spawnServer(fileSpec, transportEnv)
        attachHandlers(child)
      })
    }

    await new Promise<void>((_, reject) => {
      const shutdown = (): void => {
        if (stoppingSince === undefined) {
          stoppingSince = Date.now()
          void stopServer(child).then(() => process.exit(0))
        } else if (Date.now() - stoppingSince > REPEAT_SIGNAL_MS) {
          child.kill()
        }
      }
      process.on('SIGINT', shutdown)
      process.on('SIGTERM', shutdown)
      child.on('error', reject)
    })
  },
})

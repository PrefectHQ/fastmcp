import { mkdirSync, existsSync } from 'node:fs'
import { dirname } from 'node:path'
import { defineCommand } from 'citty'
import { Listr } from 'listr2'
import { confirm } from '@clack/prompts'
import { getConfigPaths, readConfig, writeConfig } from '../../utils/config-paths.js'
import type { ConfigFormat } from '../../utils/config-paths.js'
import { cliError, formatError } from '../../utils/error.js'
import { resolveServerFile } from './server-file.js'

export interface ServerEntry {
  name: string
  command: string
  args?: string[]
  env?: Record<string, string>
}

export function parseArgList(raw: string): string[] {
  return raw.trim().split(/\s+/).filter(Boolean)
}

export function parseEnvMap(raw: string): Record<string, string> {
  return Object.fromEntries(
    raw.split(',').map((kv) => {
      const i = kv.indexOf('=')
      return i === -1 ? [kv, ''] : [kv.slice(0, i), kv.slice(i + 1)]
    }),
  )
}

type ConfigWriter = (config: Record<string, unknown>, entry: ServerEntry) => void

/**
 * Build the `install` subcommand for one client.
 *
 * One positional argument is a server file, and the CLI builds the command that
 * starts it. Two are the entry's name and the command to store as given. The
 * count alone decides: the command used to be required, so a call with one
 * argument always failed and none that worked can change meaning.
 */
export function defineInstallCommand(opts: {
  target: string
  description: string
  configSection?: string
  configWriter?: ConfigWriter
  /** Adjust a server's name to one this client accepts. */
  toEntryName?: (name: string) => string
}) {
  return defineCommand({
    meta: { name: opts.target, description: opts.description },
    args: {
      server: {
        type: 'positional',
        description: 'Server file (e.g. server.ts or server.ts:app), or a server name if COMMAND is given',
        required: true,
      },
      command: { type: 'positional', description: 'Command that starts the server', required: false },
      name: { type: 'string', description: "Name for a server file's entry (default: the server's own name)" },
      args: { type: 'string', description: 'Space-separated arguments for COMMAND (quoted)' },
      env: { type: 'string', description: 'Comma-separated KEY=VALUE env vars' },
      force: { type: 'boolean', description: 'Overwrite existing entry without prompting', default: false },
    },
    async run({ args }) {
      const env = args.env ? parseEnvMap(args.env) : undefined
      let entry: ServerEntry

      if (args.command !== undefined) {
        if (args.name) {
          cliError('--name applies only to a server file.', {
            hint: `The first argument, "${args.server}", is already the name.`,
          })
        }
        entry = {
          name: args.server,
          command: args.command,
          args: args.args ? parseArgList(args.args) : undefined,
          env,
        }
      } else {
        if (args.args) {
          cliError('--args needs a command.', {
            hint: `Use: fastmcp install ${opts.target} <name> <command> --args "..."`,
          })
        }
        try {
          entry = await resolveServerFile(args.server, { name: args.name, env })
        } catch (err) {
          cliError(formatError(err), {
            hint: `To install a command, give a name first: fastmcp install ${opts.target} <name> <command>`,
          })
        }
        if (opts.toEntryName) entry.name = opts.toEntryName(entry.name)
      }

      const { path, format } = getConfigPaths()[opts.target]!
      await installServer({
        configPath: path,
        format,
        force: args.force,
        configSection: opts.configSection,
        configWriter: opts.configWriter,
        entry,
      })
    },
  })
}

function ensureDir(path: string): void {
  const dir = dirname(path)
  if (!existsSync(dir)) {
    mkdirSync(dir, { recursive: true })
  }
}

type InstallCtx = {
  config: Record<string, unknown>
  exists: boolean
  overwrite: boolean
}

export async function installServer(opts: {
  configPath: string
  format: ConfigFormat
  entry: ServerEntry
  force?: boolean
  configSection?: string
  configWriter?: ConfigWriter
}): Promise<void> {
  const { configPath, format, entry } = opts
  const configSection = opts.configSection ?? 'mcpServers'

  const tasks = new Listr<InstallCtx>(
    [
      {
        title: 'Resolving config file',
        task: async (ctx) => {
          ctx.exists = existsSync(configPath)
          if (!ctx.exists) {
            ensureDir(configPath)
            ctx.config = {}
          } else {
            try {
              ctx.config = (readConfig(configPath, format) as Record<string, unknown>) ?? {}
            } catch {
              throw new Error(`Could not parse ${configPath} — is it valid ${format.toUpperCase()}?`)
            }
          }
        },
      },
      {
        title: 'Checking for existing entry',
        task: async (ctx, task) => {
          const section = ctx.config[configSection] as Record<string, unknown> | undefined
          if (section?.[entry.name]) {
            if (opts.force) {
              ctx.overwrite = true
              return
            }
            if (!process.stdin.isTTY || process.env['CI']) {
              throw new Error(`Server "${entry.name}" already exists. Use --force to overwrite.`)
            }
            const overwrite = await confirm({
              message: `Server "${entry.name}" already exists. Overwrite?`,
            })
            if (!overwrite || typeof overwrite !== 'boolean') {
              task.skip('Skipped — entry unchanged')
              ctx.overwrite = false
              return
            }
          }
          ctx.overwrite = true
        },
      },
      {
        title: `Writing "${entry.name}" to ${configPath}`,
        skip: (ctx) => !ctx.overwrite,
        task: async (ctx) => {
          if (opts.configWriter) {
            opts.configWriter(ctx.config, entry)
          } else {
            if (!ctx.config[configSection]) ctx.config[configSection] = {}
            ;(ctx.config[configSection] as Record<string, unknown>)[entry.name] = {
              command: entry.command,
              ...(entry.args ? { args: entry.args } : {}),
              ...(entry.env ? { env: entry.env } : {}),
            }
          }
          writeConfig(configPath, ctx.config, format)
        },
      },
      {
        title: 'Verifying config',
        skip: (ctx) => !ctx.overwrite,
        task: async () => {
          try {
            readConfig(configPath, format)
          } catch {
            throw new Error(`Config verification failed — ${configPath} may be malformed`)
          }
        },
      },
    ],
    { rendererOptions: { collapseErrors: false } },
  )

  try {
    await tasks.run()
  } catch (err) {
    cliError(err instanceof Error ? err.message : String(err))
  }
}

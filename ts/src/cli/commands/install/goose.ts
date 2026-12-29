import { defineInstallCommand } from './shared.js'

export default defineInstallCommand({
  target: 'goose',
  description: 'Install MCP server into Goose (~/.config/goose/config.yaml)',
  configSection: 'extensions',
  configWriter: (config, entry) => {
    if (!config['extensions']) config['extensions'] = {}
    ;(config['extensions'] as Record<string, unknown>)[entry.name] = {
      cmd: entry.command,
      ...(entry.args?.length ? { args: entry.args } : {}),
      ...(entry.env ? { env: entry.env } : {}),
      enabled: true,
      type: 'stdio',
    }
  },
})

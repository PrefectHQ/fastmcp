import { defineInstallCommand } from './shared.js'

export default defineInstallCommand({
  target: 'claude-code',
  description: 'Install MCP server into Claude Code (~/.claude.json)',
  // Claude Code rejects spaces and dots in server names.
  toEntryName: (name) => name.replaceAll(/[ .]/g, '-'),
})

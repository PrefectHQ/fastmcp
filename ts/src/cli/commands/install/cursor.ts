import { defineInstallCommand } from './shared.js'

export default defineInstallCommand({
  target: 'cursor',
  description: 'Install MCP server into Cursor (~/.cursor/mcp.json)',
})

import { defineInstallCommand } from './shared.js'

export default defineInstallCommand({
  target: 'gemini',
  description: 'Install MCP server into Gemini CLI (~/.gemini/settings.json)',
})

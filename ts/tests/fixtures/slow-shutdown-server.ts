/** Exported FastMCP server that takes a moment to clean up on SIGTERM. */
import { FastMCP } from '../../src/server/index.js'

process.once('SIGTERM', () => {
  setTimeout(() => {
    console.error('cleanup finished')
    process.exit(0)
  }, Number(process.env['CLEANUP_MS'] ?? 300))
})

export const server = new FastMCP({ name: 'slow-shutdown-fixture', version: '1.0.0' })

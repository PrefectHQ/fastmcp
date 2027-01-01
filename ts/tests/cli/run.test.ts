import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { shouldAnimateStartup } from '../../src/cli/commands/run.js'
import { runCli } from '../helpers/cli.js'

// Regression: `fastmcp run server.ts` defaults to the stdio transport (see the
// `transport` arg's default in run.ts). A stdio child never emits any of the
// startup reporter's sniff words on stderr (they only ever appear in an HTTP
// server's "listening" line), so animating for stdio buffers all child stderr
// output — including real errors — for the process lifetime on a TTY.
describe('shouldAnimateStartup', () => {
  it('never animates for the stdio transport, the default', () => {
    expect(shouldAnimateStartup('stdio', false, 'linux')).toBe(false)
  })

  it('animates for http when not reloading', () => {
    expect(shouldAnimateStartup('http', false, 'linux')).toBe(true)
  })

  it('animates for sse when not reloading', () => {
    expect(shouldAnimateStartup('sse', false, 'linux')).toBe(true)
  })

  it('keeps Ctrl-C available on Windows by skipping the startup spinner', () => {
    expect(shouldAnimateStartup('http', false, 'win32')).toBe(false)
    expect(shouldAnimateStartup('sse', false, 'win32')).toBe(false)
  })

  it('never animates with --reload, regardless of transport', () => {
    expect(shouldAnimateStartup('http', true, 'linux')).toBe(false)
    expect(shouldAnimateStartup('stdio', true, 'linux')).toBe(false)
  })
})

describe('fastmcp run over stdio', () => {
  it('relays characters that are split across output chunks', async () => {
    const dir = await mkdtemp(join(tmpdir(), 'fastmcp-run-'))
    try {
      // Three-byte characters never line up with the pipe's chunk size.
      const file = join(dir, 'print.mjs')
      await writeFile(file, `process.stdout.write('語'.repeat(200_000))`)
      const { stdout } = await runCli(['run', file])
      expect(stdout === '語'.repeat(200_000)).toBe(true)
    } finally {
      await rm(dir, { recursive: true, force: true })
    }
  })
})

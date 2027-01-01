import { execa } from 'execa'
import { fork } from 'node:child_process'
import { copyFile, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { delimiter, join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest'

describe.runIf(process.platform === 'win32')('Windows CLI without local tsx', () => {
  let dir: string
  let cli: string
  const env = { ...process.env }
  for (const key of Object.keys(env)) {
    if (['PATH', 'NODE_PATH'].includes(key.toUpperCase())) delete env[key]
  }

  beforeAll(async () => {
    dir = await mkdtemp(join(tmpdir(), 'fastmcp windows '))
    const dist = join(import.meta.dirname, '../../dist')
    cli = join(dir, 'index.cjs')
    for (const name of ['index.cjs', 'entrypoint-runtime.cjs']) {
      await copyFile(join(dist, 'cli', name), join(dir, name))
    }
    await writeFile(join(dir, 'package.json'), '{"type":"module"}')
    expect(() => createRequire(cli).resolve('tsx')).toThrow()

    // Reproduce the npx cache layout without downloading anything in CI.
    const bin = join(dir, 'cache', 'node_modules', '.bin')
    const pkg = join(dir, 'cache', 'node_modules', 'tsx')
    const npm = join(dir, 'tools', 'node_modules', 'npm', 'bin')
    for (const path of [bin, pkg, npm]) await mkdir(path, { recursive: true })
    const loader = pathToFileURL(createRequire(import.meta.url).resolve('tsx')).href
    await writeFile(join(bin, 'tsx.cmd'), '@exit /b 1')
    await writeFile(join(pkg, 'package.json'), '{"exports":"./loader.mjs"}')
    await writeFile(join(pkg, 'loader.mjs'), `import ${JSON.stringify(loader)}`)
    await writeFile(join(dir, 'tools', 'npx.cmd'), '@exit /b 1')
    // npx runs the PATH probe in a shell even when the CLI was started by absolute path.
    await writeFile(join(npm, 'npx-cli.js'), `
      require('node:child_process').execSync('node -p process.env.PATH')
      console.log(${JSON.stringify(bin)})
    `)
    env['PATH'] = [join(dir, 'tools'), join(process.env['SystemRoot']!, 'System32')].join(delimiter)
    env['npm_config_offline'] = 'true'

    await writeFile(join(dir, 'server.ts'), `
      import { FastMCP } from ${JSON.stringify(pathToFileURL(join(dist, 'server.js')).href)}
      enum Name { Add = 'add' }
      const server = new FastMCP({ name: 'windows-cli', version: '1.0.0' })
      server.tool(
        { name: Name.Add, inputSchema: { type: 'object', properties: { a: { type: 'number' }, b: { type: 'number' } } } },
        ({ a, b }: { a: number; b: number }) => a + b,
      )
      export default server
    `)
  })

  afterAll(async () => {
    if (dir) await rm(dir, { recursive: true, force: true, maxRetries: 5 })
  })

  it.each(['inspect', 'list', 'call'])('%s loads a TypeScript server', async (command) => {
    const args = command === 'call' ? ['add', 'a=2', 'b=3'] : []
    const { stdout, stderr } = await execa(process.execPath, [cli, command, ...args, '--file', 'server.ts'], {
      cwd: dir, env, extendEnv: false, timeout: 15_000,
    })
    if (command === 'call') expect(stdout.trim()).toBe('5')
    else expect(stdout + stderr).toMatch(/\badd\b/)
  }, 20_000)

  it('run releases the listening port on shutdown', async () => {
    // Killing a Windows process bypasses its signal handlers. Trigger the CLI's
    // Ctrl-C handler over IPC after confirming the server is reachable.
    const stop = join(dir, 'stop.cjs')
    await writeFile(stop, "process.once('message', () => process.emit('SIGINT'))")
    const child = fork(cli, ['run', 'server.ts', '--transport', 'http', '--host', '127.0.0.1', '--port', '0'], {
      cwd: dir, env, silent: true, execArgv: ['--require', stop], timeout: 20_000,
    })
    const exited = new Promise<number | null>((resolve) => child.once('exit', resolve))
    let stderr = ''
    child.stderr!.on('data', (chunk: Buffer) => { stderr += chunk.toString() })
    try {
      const url = await vi.waitFor(() => {
        const match = stderr.match(/listening on (http:\/\/127\.0\.0\.1:\d+)/)
        expect(match, stderr).not.toBeNull()
        return match![1]!
      }, { timeout: 15_000 })
      const response = await fetch(url, { headers: { connection: 'close' }, signal: AbortSignal.timeout(1500) })
      await response.body?.cancel()
      child.send('stop')
      expect(await exited).toBe(0)
      await expect(fetch(url)).rejects.toThrow()
    } finally {
      if (child.connected) child.send('stop')
      await exited
    }
  }, 25_000)
})

// Real-Windows check for ts/src/client/auth.ts openBrowser (#7367).
import { spawn } from 'node:child_process'
import { existsSync, readFileSync, rmSync } from 'node:fs'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'

const here = new URL('.', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
const received = join(here, 'received.txt')
const canary = join(process.env.RUNNER_TEMP, 'fmcp-canary.txt')
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const rundll32 = `${process.env.SystemRoot}\\System32\\rundll32.exe`
let failed = false
const check = (ok, msg) => { console.log(`${ok ? 'PASS' : 'FAIL'}: ${msg}`); if (!ok) failed = true }
const reset = () => { rmSync(canary, { force: true }); rmSync(received, { force: true }) }

async function waitFor(file, ms = 15000) {
  for (let t = 0; t < ms; t += 250) { if (existsSync(file)) return true; await sleep(250) }
  return false
}

// 1. The shipped code path: OAuth.redirectToAuthorization -> openBrowser on win32.
const { OAuth } = await import(pathToFileURL(join(process.cwd(), 'ts/dist/client.js')).href)
reset()
const hostile = new URL('https://example.invalid/authorize?a=1&fmcpcanary&b=%COMSPEC%|x^y&c="q"')
const oauth = new OAuth({ callbackPort: 0 })
oauth._bind('https://api.example.com')
await oauth.redirectToAuthorization(hostile)
await sleep(8000)
oauth['_stopCallbackServer']()
check(!existsSync(canary), `OAuth on win32 ran nothing extra for ${hostile.href}`)

// 2. Same spawn arguments as openBrowser, with a recording URL handler, to see the URL arrive.
for (const raw of [
  'fmcptest://cb/plain?x=1',
  'fmcptest://cb/authorize?a=1&fmcpcanary&b=%COMSPEC%|x^y&c="q"&d=%41',
]) {
  reset()
  const href = new URL(raw).href
  spawn(rundll32, ['url.dll,FileProtocolHandler', href], { detached: true, stdio: 'ignore' })
  const arrived = await waitFor(received)
  const got = arrived ? readFileSync(received, 'utf8').trim() : '(nothing arrived)'
  check(got === href, `URL arrived intact: sent ${href} got ${got}`)
  await sleep(2000)
  check(!existsSync(canary), `nothing extra ran for ${href}`)
}

// 3. Control: the old `cmd /c start` launch must trip the canary, proving the canary works.
reset()
spawn('cmd', ['/c', 'start', '', hostile.href], { detached: true, stdio: 'ignore' })
check(await waitFor(canary), 'control: old cmd /c start runs the injected command (canary works)')

process.exit(failed ? 1 : 0)

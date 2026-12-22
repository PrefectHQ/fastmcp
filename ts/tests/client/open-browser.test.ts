import { afterEach, describe, expect, it, vi } from 'vitest'
import { OAuth } from 'fastmcp-ts/client'

const spawn = vi.hoisted(() => vi.fn())
vi.mock('child_process', () => ({ spawn, default: { spawn } }))

describe('OAuth — opening the system browser', () => {
  afterEach(() => {
    vi.unstubAllEnvs()
    vi.restoreAllMocks()
    spawn.mockReset()
  })

  async function launch(platform: NodeJS.Platform, url: string) {
    vi.spyOn(process, 'platform', 'get').mockReturnValue(platform)
    const oauth = new OAuth({ callbackPort: 0 })
    oauth._bind('https://api.example.com')
    try {
      await oauth.redirectToAuthorization(new URL(url))
    } finally {
      oauth['_stopCallbackServer']()
    }
    expect(spawn).toHaveBeenCalledTimes(1)
    return spawn.mock.calls[0] as [string, string[], { shell?: unknown }]
  }

  const URL_WITH_SHELL_SYNTAX = 'https://as.example/authorize?a=1&calc.exe&b=%COMSPEC%|c^d'

  it('opens the URL on Windows without a command interpreter', async () => {
    vi.stubEnv('SystemRoot', 'D:\\Windows')
    const [command, args, options] = await launch('win32', URL_WITH_SHELL_SYNTAX)
    expect(command).toBe('D:\\Windows\\System32\\rundll32.exe')
    expect(args).toEqual(['url.dll,FileProtocolHandler', new URL(URL_WITH_SHELL_SYNTAX).href])
    expect(options.shell).toBeFalsy()
  })

  it.each([
    ['darwin', 'open'],
    ['linux', 'xdg-open'],
  ] as const)('passes the URL as one argument on %s', async (platform, expected) => {
    const [command, args, options] = await launch(platform, URL_WITH_SHELL_SYNTAX)
    expect(command).toBe(expected)
    expect(args).toEqual([new URL(URL_WITH_SHELL_SYNTAX).href])
    expect(options.shell).toBeFalsy()
  })
})

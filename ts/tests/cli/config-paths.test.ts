import { homedir } from 'node:os'
import { join } from 'node:path'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { getConfigPaths } from '../../src/cli/utils/config-paths.js'

describe('Goose config path', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllEnvs()
  })

  it('is under APPDATA on Windows', () => {
    vi.spyOn(process, 'platform', 'get').mockReturnValue('win32')
    vi.stubEnv('APPDATA', 'roaming')

    expect(getConfigPaths()['goose']!.path).toBe(join('roaming', 'Block', 'goose', 'config', 'config.yaml'))
  })

  it('falls back to the default roaming folder when APPDATA is unset', () => {
    vi.spyOn(process, 'platform', 'get').mockReturnValue('win32')
    vi.stubEnv('APPDATA', undefined)

    expect(getConfigPaths()['goose']!.path).toBe(
      join(homedir(), 'AppData', 'Roaming', 'Block', 'goose', 'config', 'config.yaml'),
    )
  })

  it.each(['linux', 'darwin'] as const)('is under ~/.config on %s', (platform) => {
    vi.spyOn(process, 'platform', 'get').mockReturnValue(platform)

    expect(getConfigPaths()['goose']!.path).toBe(join(homedir(), '.config', 'goose', 'config.yaml'))
  })
})

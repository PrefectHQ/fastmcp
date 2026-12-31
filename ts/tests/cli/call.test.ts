import { describe, expect, it } from 'vitest'
import { resolveCallTarget } from '../../src/cli/commands/call.js'

describe('CLI call target resolution', () => {
  const catalog = {
    tools: [{ name: 'greet' }],
    resources: [{ uri: 'config://app' }],
    resourceTemplates: [
      { uriTemplate: 'user://{id}' },
      { uriTemplate: 'files://{path*}' },
      { uriTemplate: 'search://items{?q,lang}' },
    ],
    prompts: [{ name: 'summarize' }],
  }

  it('matches a concrete URI against an advertised resource template', () => {
    const resolved = resolveCallTarget('user://42', catalog)
    expect(resolved).toEqual({
      kind: 'resourceTemplate',
      template: { uriTemplate: 'user://{id}' },
    })
  })

  it('matches wildcard and query RFC 6570 resource templates', () => {
    expect(resolveCallTarget('files://docs/api/readme.md', catalog)).toEqual({
      kind: 'resourceTemplate',
      template: { uriTemplate: 'files://{path*}' },
    })
    expect(resolveCallTarget('search://items?q=fastmcp&lang=en', catalog)).toEqual({
      kind: 'resourceTemplate',
      template: { uriTemplate: 'search://items{?q,lang}' },
    })
  })

  it('prefers exact static resources over templates', () => {
    const withOverlap = {
      ...catalog,
      resources: [{ uri: 'user://me' }],
    }
    expect(resolveCallTarget('user://me', withOverlap)).toEqual({
      kind: 'resource',
      resource: { uri: 'user://me' },
    })
  })

  it('still resolves tools and prompts', () => {
    expect(resolveCallTarget('greet', catalog)).toEqual({
      kind: 'tool',
      tool: { name: 'greet' },
    })
    expect(resolveCallTarget('summarize', catalog)).toEqual({
      kind: 'prompt',
      prompt: { name: 'summarize' },
    })
  })

  it('returns null when nothing matches', () => {
    expect(resolveCallTarget('unknown://item', catalog)).toBeNull()
  })
})
